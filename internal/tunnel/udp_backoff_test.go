package tunnel

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

type retryStatus struct {
	transport, reason string
	trial             int
	at                time.Time
	delay             time.Duration
}

// Only A opts into the private endpoint. B remains on simnet. The controller
// has no outage schedule or access to the test filter through its inputs.
type udpRetry struct {
	a, b        member
	choose      func(*labSession, int)
	ready       func(int) bool
	key         wire.Key
	trust       *labTrust
	replacement <-chan *labTrust
	events      chan retryStatus
}

func retryWait(ctx context.Context, d time.Duration, ok func() bool) bool {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if ok() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-ticker.C:
		}
	}
	return false
}

func registeredUDP(m member) bool {
	st := m.node.Status()
	return st.Connected && st.IP == m.ip && len(st.Observed) == 1 && wire.UsableEndpoint(st.Observed[0])
}

func (r udpRetry) run(ctx context.Context) {
	defer close(r.events)
	var session *labSession
	defer func() {
		if session != nil {
			session.shutdown()
		}
	}()
	delay := time.Second
	// At most four UDP windows, four fallbacks and one replacement.
	replaced := false
	for trial := 1; trial <= 4 && ctx.Err() == nil; trial++ {
		r.choose(nil, 0)
		// Moved clears observations and outstanding registration requests.
		// Connected alone could still describe the previous HTTPS registration.
		r.a.node.Moved()
		r.events <- retryStatus{"udp-probe", "checking", trial, time.Now(), 0}
		if retryWait(ctx, time.Second, func() bool { return registeredUDP(r.a) }) {
			if retryWait(ctx, 10*time.Second, func() bool { return r.ready(0) }) {
				r.events <- retryStatus{"direct-udp", "registered", trial, time.Now(), 0}
			}
			return
		}
		if !registeredUDP(r.b) || ctx.Err() != nil {
			return
		}
		reason := "udp-timeout"
		for {
			session = newLab(ctx)
			if session.start(r.trust, 0, r.key, r.trust.client(0)) != nil {
				return
			}
			r.choose(session, 1)
			r.a.node.Moved()
			if !retryWait(session.ctx, 10*time.Second, func() bool { return r.ready(1) }) {
				return
			}
			if trial == 4 {
				r.events <- retryStatus{"https/server/udp", "retry-limit", trial, time.Now(), 0}
				select {
				case <-ctx.Done():
				case <-session.ctx.Done():
				}
				return
			}
			at := time.Now()
			timer := time.NewTimer(delay)
			r.events <- retryStatus{"https/server/udp", reason, trial, at, delay}
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-session.ctx.Done():
				timer.Stop()
				if replaced || ctx.Err() != nil {
					return
				}
				// A dead endpoint is not permission to trust a new one.
				next := time.NewTimer(2 * time.Second)
				select {
				case trust := <-r.replacement:
					next.Stop()
					if trust == nil || trust == r.trust {
						return
					}
					r.trust = trust
				case <-ctx.Done():
					next.Stop()
					return
				case <-next.C:
					return
				}
				session.shutdown()
				replaced = true
				reason = "reenrolled"
				r.b.node.Moved()
				continue
			case <-timer.C:
				if session.ctx.Err() != nil {
					return
				}
			}
			session.shutdown()
			session = nil
			delay = min(2*delay, 2*time.Second)
			break
		}
	}
}

// Keep the nodes, managed identities and tunnels alive across a real
// coordinator rebuild. Only the simulated server socket is replaced.
func retryMembers(t *testing.T, l *recoveryLab) ([]member, func(), [2]chan node.Source) {
	log := slog.New(slog.DiscardHandler)
	identity := func() *wire.Identity {
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	server := identity()
	ids := [2]*wire.Identity{identity(), identity()}
	cfg := coord.Config{Network: network, Relay: true}
	ip := network.Addr().Next().Next()
	for i, id := range ids {
		l.keys[i] = id.Public()
		cfg.Nodes = append(cfg.Nodes, coord.NodeConfig{Name: []string{"a", "b"}[i], PublicKey: id.Public(), IP: ip})
		ip = ip.Next()
	}
	var stop context.CancelFunc
	serve := func() {
		s, err := coord.New(server, cfg, log)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		c := l.sockets[coordinatorIndex]
		go func() { done <- s.Serve(ctx, c) }()
		stop = func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
			<-c.joined
		}
	}
	serve()
	t.Cleanup(func() { stop() })
	restart := func() {
		stop()
		stop = func() {}
		l.openSocket(t, coordinatorIndex, serverAddr.Addr(), simnet.Open)
		serve()
	}
	var data [2]chan node.Source
	m := make([]member, 2)
	for i, id := range ids {
		m[i] = member{fakeTUN: newFakeTUN(), ip: cfg.Nodes[i].IP}
		tunnel := New(id, m[i].fakeTUN, func(ip netip.Addr, prefix netip.Prefix) error {
			if ip != m[i].ip || prefix != network {
				return labDenied
			}
			return nil
		}, log)
		data[i] = make(chan node.Source, 4)
		n, err := node.New(node.Config{
			Identity: id, ServerKey: server.Public(), Log: log, NoRelay: true,
			Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{serverAddr}, nil },
			LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil },
			OnTunnel: func(p []byte, src node.Source) {
				if len(p) > 32 && p[0] == 4 {
					select {
					case data[i] <- src:
					default:
						t.Error("unexpected DATA volume")
					}
				}
				tunnel.Deliver(p, src)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		m[i].node = n
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 2)
		go func() { done <- n.Run(ctx, l.sockets[i]) }()
		go func() { done <- tunnel.Run(ctx, n) }()
		t.Cleanup(func() {
			cancel()
			for range 2 {
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
		})
	}
	return m, restart, data
}

func TestPrivateHTTPSBackoff(t *testing.T) {
	privateExperiment(t)
	for _, tc := range []struct {
		name    string
		restore int
		restart bool
	}{
		{"healthy", 0, false}, {"short", 1, false}, {"restart", 2, true}, {"persistent", -1, false}, {"withdrawn", -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newRecoveryLab(t)
			if tc.restore != 0 {
				l.blocked.Store(1)
			}
			m, restart, data := retryMembers(t, l)
			ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
			replacement := make(chan *labTrust, 1)
			r := udpRetry{a: m[0], b: m[1], key: l.keys[0], trust: newLabTrust(t), replacement: replacement,
				choose: l.selectTransport, ready: func(n int) bool { return l.ready(m, n) }, events: make(chan retryStatus, 12)}
			started := time.Now()
			go r.run(ctx)
			defer func() {
				cancel()
				for range r.events {
				}
			}()
			var due, probe time.Time
			var denied uint32
			var trials, samples int
			var rebuilt bool
			for e := range r.events {
				t.Logf("transport=%s reason=%s trial=%d backoff=%v elapsed=%v", e.transport, e.reason, e.trial, e.delay, e.at.Sub(started))
				if e.transport == "udp-probe" {
					trials++
					probe = e.at
					if trials != e.trial || e.at.Before(due) || e.reason != "checking" || e.delay != 0 {
						t.Fatal("early or extra probe")
					}
					continue
				}
				if e.trial != trials || !registeredUDP(m[1]) {
					t.Fatal("healthy client lost UDP")
				}
				direct := e.transport == "direct-udp"
				if direct != (tc.restore >= 0 && trials == tc.restore+1) {
					t.Fatal("unexpected transport")
				}
				if direct {
					if e.reason != "registered" || e.delay != 0 {
						t.Fatal("unexpected direct status")
					}
				} else {
					want := "udp-timeout"
					if trials == 4 {
						want = "retry-limit"
					} else if tc.restart && samples == 1 {
						want = "reenrolled"
					}
					if e.transport != "https/server/udp" || e.reason != want {
						t.Fatal("unexpected relay status")
					}
					if e.reason != "reenrolled" {
						got := l.denied[0].Load()
						if got <= denied || e.at.Sub(probe) < time.Second || l.denied[1].Load() != 0 {
							t.Fatal("wrong outage")
						}
						denied = got
					}
					if e.reason == "reenrolled" {
						rebuilt = true
					}
					if e.delay != []time.Duration{0, time.Second, 2 * time.Second, 2 * time.Second, 0}[trials] {
						t.Fatal("wrong backoff")
					}
					due = e.at.Add(e.delay)
				}
				samples++
				for i := range m {
					p := udp(m[i].ip, m[1-i].ip, tc.name+e.reason+string(rune('0'+samples)))
					m[i].fromOS <- p
					select {
					case got := <-m[1-i].toOS:
						if !bytes.Equal(got, p) {
							t.Fatal("stale payload")
						}
					case <-time.After(10 * time.Second):
						t.Fatal("missing payload")
					}
					select {
					case from := <-data[1-i]:
						if from.Addr.IsValid() != direct || !direct && from.Origin != l.keys[i] {
							t.Fatal("unexpected DATA path")
						}
					default:
						t.Fatal("missing DATA source")
					}
				}
				t.Logf("trial=%d delivered=2/2 elapsed=%v", trials, time.Since(started))
				if direct || e.reason == "retry-limit" {
					cancel()
					continue
				}
				if (tc.restart || tc.name == "withdrawn") && trials == 1 && !rebuilt {
					// Simulate endpoint loss and explicit operator reauthorization.
					l.mu.Lock()
					old, offset := l.active, l.offset
					l.mu.Unlock()
					if old == nil || offset != 2 || old.ctx.Err() != nil || !time.Now().Before(due) {
						t.Fatal("missed the first live relay window")
					}
					old.revoke()
					if tc.name == "withdrawn" {
						close(replacement)
						continue
					}
					restart()
					replacement <- newLabTrust(t)
				} else if tc.restore == trials {
					l.blocked.Store(0)
				}
			}
			expected := tc.restore + 1
			if tc.name == "withdrawn" {
				expected = 1
			} else if tc.restore < 0 {
				expected = 4
			}
			expectedTrials := expected
			if tc.restart {
				expected++
			}
			if ctx.Err() == context.DeadlineExceeded || samples != expected || rebuilt != tc.restart || trials != expectedTrials {
				t.Fatalf("incomplete run: %d samples", samples)
			}
		})
	}
}

// Run the real pipe workers against a slow inbox consumer. No coordinator
// processes these frames. This isolates transport pressure from registration.
func TestPrivateHTTPSSlowConsumer(t *testing.T) {
	privateExperiment(t)
	slowInbox(t, false)
}

func slowInbox(t *testing.T, drain bool) {
	a := newLabTrust(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := newLab(ctx)
	defer s.shutdown()
	var ids [2]*wire.Identity
	for i := range ids {
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = id
		if s.start(a, i, id.Public(), a.client(i)) != nil {
			t.Fatal("admission failed")
		}
	}
	ch, err := ids[0].Channel(ids[1].Public())
	if err != nil {
		t.Fatal(err)
	}
	send := func() []byte {
		frame := ch.Seal(wire.TypePing, nil)
		if _, err := s.peers[0].WriteToUDPAddrPort(frame, serverAddr); err != nil {
			t.Fatal(err)
		}
		return frame
	}
	var pending [labDepth][]byte
	for i := 0; i < labDepth-1; i++ {
		pending[i] = send()
	}
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	var buf [wire.MaxPacket]byte
	const rounds = 24
	for i := range rounds {
		pending[(i+labDepth-1)%labDepth] = send()
		if !retryWait(s.ctx, time.Second, func() bool { return len(s.server) == labDepth }) {
			t.Fatal("queue did not fill")
		}
		<-ticker.C
		n, from, err := s.ReadFromUDPAddrPort(buf[:])
		if err != nil || from != labSlot(0) || !bytes.Equal(buf[:n], pending[i%labDepth]) {
			t.Fatal("inbox lost FIFO order")
		}
	}
	pending[(rounds+labDepth-1)%labDepth] = send()
	if !retryWait(s.ctx, time.Second, func() bool { return len(s.server) == labDepth }) {
		t.Fatal("not saturated")
	}
	if drain {
		start := time.Now()
		for i := rounds; i < rounds+labDepth; i++ {
			n, from, err := s.ReadFromUDPAddrPort(buf[:])
			if err != nil || from != labSlot(0) || !bytes.Equal(buf[:n], pending[i%labDepth]) {
				t.Fatal("drain lost FIFO order")
			}
		}
		if len(s.server) != 0 {
			t.Fatal("unexpected backlog")
		}
		next := send()
		n, from, err := s.ReadFromUDPAddrPort(buf[:])
		if err != nil || from != labSlot(0) || !bytes.Equal(buf[:n], next) {
			t.Fatal("no fresh delivery")
		}
		elapsed := time.Since(start)
		s.shutdown()
		t.Logf("peak=%d queuedBodyBytes=%d drained=%d fresh=1 recovery=%v written=%v", labDepth, labDepth*len(next), rounds+labDepth, elapsed, s.budget.written)
		return
	}
	frame := send()
	select {
	case <-s.ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("overflow not revoked")
	}
	s.shutdown()
	if ctx.Err() != nil || len(s.server) != labDepth {
		t.Fatal("unexpected shutdown")
	}
	if _, _, err := s.ReadFromUDPAddrPort(buf[:]); err != net.ErrClosed {
		t.Fatal("stale read")
	}
	if _, err := s.peers[1].WriteToUDPAddrPort(frame, serverAddr); err != net.ErrClosed {
		t.Fatal("second worker not revoked")
	}
	b := &s.budget
	if b.written[0] <= 0 || b.written[1] <= 0 || b.written[0]+b.written[1] > b.used || b.used > labTotal {
		t.Fatal("budget violation")
	}
	t.Logf("drained=24 peak=%d written=%v reserved=%d", labDepth, b.written, b.used)
}
