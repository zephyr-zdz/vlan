package tunnel

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// A generation owns its own queues. Only the test driver changes the
// coordinator transport. The nodes still choose direct vs relay themselves.
type recoveryLab struct {
	sim     simnet.Network
	mu      sync.Mutex
	changed chan struct{}
	active  *labSession
	offset  int // coordinator return slots are never reused across lab sessions
	clients int // first N use HTTPS
	keys    [2]wire.Key
	sockets [3]*recoveryConn // two clients and the coordinator
	blocked atomic.Int32
	denied  [2]atomic.Uint32
}

type recoveryConn struct {
	lab    *recoveryLab
	index  int
	host   *simnet.Host
	udp    labQueue
	closed chan struct{}
	once   sync.Once
	joined chan struct{}
}

const coordinatorIndex = 2

func newRecoveryLab(t *testing.T) *recoveryLab {
	l := &recoveryLab{changed: make(chan struct{})}
	ips := [3]netip.Addr{addr("198.51.100.1"), addr("198.51.100.2"), serverAddr.Addr()}
	l.sim.SetDrop(func(from, to netip.AddrPort) bool {
		for i, ip := range ips[:l.blocked.Load()] {
			if from.Addr() == ip && to == serverAddr {
				l.denied[i].Add(1)
			}
			if ip == from.Addr() || ip == to.Addr() {
				return true
			}
		}
		return false
	})
	for i, ip := range ips {
		nat := simnet.PortRestricted
		if i == coordinatorIndex {
			nat = simnet.Open
		}
		l.openSocket(t, i, ip, nat)
	}
	t.Cleanup(func() {
		for _, c := range l.sockets {
			c.Close()
			<-c.joined
		}
		if l.active != nil {
			l.active.shutdown()
		}
	})
	return l
}

// The previous socket and its reader must be stopped before replacement.
func (l *recoveryLab) openSocket(t *testing.T, i int, ip netip.Addr, nat simnet.NAT) {
	c := &recoveryConn{lab: l, index: i, host: l.sim.Host(ip.String(), nat), udp: make(labQueue, labDepth), closed: make(chan struct{}), joined: make(chan struct{})}
	l.sockets[i] = c
	go func() {
		defer close(c.joined)
		buf := make([]byte, wire.MaxPacket)
		for {
			n, src, err := c.host.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			if err = c.udp.put(src, buf[:n]); err != nil {
				t.Error("simnet receive overflow")
				return
			}
		}
	}()
}

func (c *recoveryConn) Close() error {
	c.once.Do(func() { close(c.closed); c.host.Close() })
	return nil
}

func (c *recoveryConn) SetReadDeadline(t time.Time) error {
	if t.After(time.Now()) {
		return errors.ErrUnsupported
	}
	return c.Close()
}

func (c *recoveryConn) WriteToUDPAddrPort(b []byte, to netip.AddrPort) (int, error) {
	l := c.lab
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
	}
	if c.index < l.clients {
		return l.active.peers[c.index].WriteToUDPAddrPort(b, to)
	}
	if !wire.UsableEndpoint(to) {
		if c.index == coordinatorIndex {
			for i := 0; i < l.clients; i++ {
				if to == labSlot(l.offset+i) {
					return l.active.WriteToUDPAddrPort(b, labSlot(i))
				}
			}
		}
		return 0, labDenied
	}
	return c.host.WriteToUDPAddrPort(b, to)
}

func (c *recoveryConn) ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error) {
	l := c.lab
	for {
		l.mu.Lock()
		changed, s, n, offset := l.changed, l.active, l.clients, l.offset
		var pipe labQueue
		if c.index < n {
			pipe = s.peers[c.index].in
		}
		if c.index == coordinatorIndex && n > 0 {
			pipe = s.server
		}
		l.mu.Unlock()
		var f labFrame
		select {
		case <-c.closed:
			return 0, netip.AddrPort{}, net.ErrClosed
		case <-changed:
			continue
		case f = <-c.udp:
			if c.index < n || !wire.UsableEndpoint(f.src) {
				continue
			}
		case f = <-pipe:
			if s.ctx.Err() != nil {
				continue
			}
			if c.index == coordinatorIndex {
				// Only the previously authenticated TLS slot supplies this
				// internal return label. It confers no VLAN authority.
				i := int(f.src.Port()) - 1
				if i < 0 || i >= n || f.src != labSlot(i) {
					continue
				}
				f.src = labSlot(offset + i)
			}
		}
		// Recheck after dequeue so an old queue cannot populate a new session.
		l.mu.Lock()
		if changed == l.changed && (pipe == nil || s.ctx.Err() == nil) {
			select {
			case <-c.closed:
				l.mu.Unlock()
				return 0, netip.AddrPort{}, net.ErrClosed
			default:
			}
			size := copy(b, f.data)
			l.mu.Unlock()
			return size, f.src, nil
		}
		l.mu.Unlock()
	}
}

func (l *recoveryLab) selectTransport(s *labSession, n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	close(l.changed)
	l.changed = make(chan struct{})
	if l.active != s && s != nil {
		l.offset += 2
	}
	l.active, l.clients = s, n
}

// Enroll only the original managed identities, never keys learned from a
// transport address. The replacement has fresh TLS trust and empty queues.
func (l *recoveryLab) enroll(t *testing.T, n int) *labSession {
	t.Helper()
	a := newLabTrust(t)
	s := newLab(context.Background())
	for i := 0; i < n; i++ {
		if err := s.start(a, i, l.keys[i], a.client(i)); err != nil {
			s.shutdown()
			t.Fatal("new HTTPS enrollment failed")
		}
	}
	l.selectTransport(s, n)
	return s
}

func (l *recoveryLab) ready(m []member, n int) bool {
	if n != l.clients || n > 0 && l.active.ctx.Err() != nil {
		return false
	}
	for i := range m {
		st := m[i].node.Status()
		if !st.Connected || st.IP != m[i].ip || len(st.Observed) != 1 || len(st.Peers) != 1 {
			return false
		}
		obs := st.Observed[0]
		if i < n && obs != labSlot(l.offset+i) || i >= n && !wire.UsableEndpoint(obs) {
			return false
		}
		p := st.Peers[0]
		if p.Key != l.keys[1-i] || p.IP != m[1-i].ip {
			return false
		}
		if n == 0 {
			if p.Path != node.PathDirect {
				return false
			}
		} else if p.Path != node.PathRelay || p.RelayKind != "server" {
			return false
		}
	}
	return true
}

func awaitRecovery(d time.Duration, ready func() bool) bool {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-tick.C:
		case <-deadline.C:
			return false
		}
	}
	return true
}

func movedPair(m []member) {
	for _, p := range m {
		p.node.Moved()
	}
}

// Leave an authenticated upload queued without a coordinator reader.
// Withdrawal must fence both the original queue and its old return label.
func TestPrivateHTTPSWithdrawQueued(t *testing.T) {
	privateExperiment(t)
	l := newRecoveryLab(t)
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	recipient, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	ch, err := id.Channel(recipient.Public())
	if err != nil {
		t.Fatal(err)
	}
	l.keys[0] = id.Public()
	old := l.enroll(t, 1)
	slot := labSlot(l.offset)
	if wire.UsableEndpoint(slot) {
		t.Fatal("dialable slot")
	}
	frame := ch.Seal(wire.TypePing, nil)
	if _, err = l.sockets[0].WriteToUDPAddrPort(frame, serverAddr); err != nil {
		t.Fatal(err)
	}
	if !awaitRecovery(time.Second, func() bool { return len(old.server) == 1 }) {
		t.Fatal("no pending work")
	}
	old.shutdown()
	buf := make([]byte, labBody)
	if _, _, err := old.ReadFromUDPAddrPort(buf); !errors.Is(err, net.ErrClosed) {
		t.Fatal("withdrawn upload escaped")
	}
	if _, err := l.sockets[0].WriteToUDPAddrPort(frame, serverAddr); !errors.Is(err, net.ErrClosed) {
		t.Fatal("accepted after withdrawal")
	}
	fresh := l.enroll(t, 1)
	if _, err := l.sockets[coordinatorIndex].WriteToUDPAddrPort(frame, slot); !errors.Is(err, labDenied) {
		t.Fatal("reused retired slot")
	}
	if len(fresh.server) != 0 {
		t.Fatal("stale upload")
	}
	next := ch.Seal(wire.TypePing, nil)
	if _, err = l.sockets[0].WriteToUDPAddrPort(next, serverAddr); err != nil {
		t.Fatal(err)
	}
	if !awaitRecovery(time.Second, func() bool { return len(fresh.server) == 1 }) {
		t.Fatal("missing fresh upload")
	}
	n, src, err := l.sockets[coordinatorIndex].ReadFromUDPAddrPort(buf)
	if err != nil || src == slot || wire.UsableEndpoint(src) || !bytes.Equal(buf[:n], next) {
		t.Fatal("wrong session")
	}
}

func TestPrivateHTTPSRecovery(t *testing.T) {
	privateExperiment(t)
	for _, tc := range []struct {
		name       string
		cold, down int
	}{
		{"udp-control", 0, 0}, {"mixed", 1, 1}, {"both", 2, 2}, {"established", 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newRecoveryLab(t)
			l.blocked.Store(int32(tc.cold))
			var s *labSession
			var a *labTrust
			if tc.cold > 0 {
				a = newLabTrust(t)
				s = newLab(context.Background())
				l.selectTransport(s, tc.cold)
			}
			var data [2]chan node.Source
			configure := func(i int, c *node.Config) {
				c.NoRelay = true
				l.keys[i] = c.Identity.Public()
				if i < tc.cold {
					if err := s.start(a, i, l.keys[i], a.client(i)); err != nil {
						t.Error("cold TLS setup failed")
					}
				}
				data[i] = make(chan node.Source, 4)
				deliver := c.OnTunnel
				c.OnTunnel = func(b []byte, from node.Source) {
					if len(b) > 32 && b[0] == 4 {
						select {
						case data[i] <- from:
						default:
							t.Error("unexpected DATA volume")
						}
					}
					deliver(b, from)
				}
			}
			start := time.Now()
			m := startWithCoordinator(t, coord.Config{Relay: true}, configure, l.sockets[2], serverAddr, l.sockets[0], l.sockets[1])
			transfer := func(reason string, n int) {
				t.Helper()
				direct := n == 0
				if !awaitRecovery(10*time.Second, func() bool { return l.ready(m, n) }) {
					t.Fatalf("%s: no confirmed path", reason)
				}
				for i := range m {
					p := udp(m[i].ip, m[1-i].ip, tc.name+"-"+reason)
					m[i].fromOS <- p
					select {
					case got := <-m[1-i].toOS:
						if !bytes.Equal(p, got) {
							t.Fatal("unexpected payload")
						}
					case <-time.After(10 * time.Second):
						t.Fatalf("%s: missing payload", reason)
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
				if !l.ready(m, n) {
					t.Fatal("transport changed during sample")
				}
				t.Logf("reason=%s transport=%s delivered=2/2 elapsed=%v", reason, [3]string{"direct-udp", "https/server/udp", "https/server/https"}[l.clients], time.Since(start))
			}
			if tc.cold == 0 {
				transfer("udp-available", 0)
			} else {
				transfer("udp-unavailable", tc.cold)
			}
			if tc.down == 0 {
				return
			}
			if tc.cold == 0 {
				start = time.Now()
				l.blocked.Store(int32(tc.down))
				s = l.enroll(t, tc.down)
				movedPair(m)
				transfer("udp-lost", tc.down)
			}
			if tc.name == "both" {
				s.shutdown()
				s = l.enroll(t, tc.down)
				movedPair(m)
				transfer("reenrolled", tc.down)
			}
			// Break before make. The first real registration trial must fail
			// under the filter. Only the fixture restores UDP before trial two.
			for trial, delay := range []time.Duration{250 * time.Millisecond, 500 * time.Millisecond} {
				<-time.After(delay)
				if trial == 1 {
					start = time.Now()
					l.blocked.Store(0)
				}
				for i := 0; i < tc.down; i++ {
					l.denied[i].Store(0)
				}
				l.selectTransport(s, 0)
				movedPair(m)
				ok := awaitRecovery(time.Second, func() bool {
					for _, p := range m {
						st := p.node.Status()
						if len(st.Observed) != 1 || !wire.UsableEndpoint(st.Observed[0]) {
							return false
						}
					}
					return true
				})
				if ok != (trial == 1) {
					t.Fatal("unexpected UDP registration result")
				}
				if !ok {
					for i := 0; i < tc.down; i++ {
						if l.denied[i].Load() == 0 {
							t.Fatal("no blocked UDP coordinator traffic")
						}
					}
					// Never reactivate queues left over from the suspended leg.
					s.shutdown()
					s = l.enroll(t, tc.down)
					movedPair(m)
					transfer("retry-failed", tc.down)
				}
			}
			transfer("udp-restored", 0)
			if s.ctx.Err() != nil {
				t.Fatal("premature HTTPS shutdown")
			}
			s.shutdown()
			l.selectTransport(nil, 0)
			used := s.budget.used
			transfer("https-retired", 0)
			if used != s.budget.used || used == 0 {
				t.Fatal("unexpected HTTPS accounting")
			}
		})
	}
}
