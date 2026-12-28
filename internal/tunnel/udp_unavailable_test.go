package tunnel

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/mailbox"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// No HTTP or DNS. Only the coordinator supplies this synthetic mailbox.
const outageBox = "https://mailbox.invalid/synthetic-test-fixture"

type outagePair struct {
	direct       [2]chan bool
	mu           sync.Mutex
	ids          [2]*wire.Identity
	sent         [2][]byte
	polls, reads [2]int
}

func (o *outagePair) configure(i int, cfg *node.Config) {
	o.mu.Lock()
	o.ids[i] = cfg.Identity
	o.mu.Unlock()
	// Capture the transport used by DATA before WireGuard decapsulation.
	// Handshakes and empty keepalives are not application delivery.
	o.direct[i] = make(chan bool, 16)
	deliver := cfg.OnTunnel
	cfg.OnTunnel = func(p []byte, from node.Source) {
		if len(p) > 32 && p[0] == 4 {
			o.direct[i] <- from.Addr.IsValid()
		}
		deliver(p, from)
	}
	cfg.ResolveSTUN = func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{outageSTUN}, nil }
	cfg.Exchange = func(_ context.Context, url string, r mailbox.Request) (mailbox.Reply, error) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if url != outageBox || r.For != mailbox.ID(url, o.ids[i].Public()) || !bytes.Equal(r.Token, mailbox.Token(url, o.ids[i])) {
			return mailbox.Reply{}, fmt.Errorf("unexpected mailbox request")
		}
		o.polls[i]++
		if r.Messages != nil {
			if o.ids[1-i] == nil || len(r.Messages) != 1 {
				return mailbox.Reply{}, fmt.Errorf("unexpected mailbox recipients")
			}
			o.sent[i] = r.Messages[mailbox.ID(url, o.ids[1-i].Public())]
		}
		reply := mailbox.Reply{Stored: o.sent[i] != nil}
		if p := o.sent[1-i]; p != nil {
			reply.Messages = [][]byte{p}
			o.reads[i]++
		}
		return reply, nil
	}
}

// Inspect a copy as the intended recipient, never feed decrypted data to a node.
func (o *outagePair) check(t *testing.T, posters, readers, endpointsPerPost int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var posts, fetched, candidates int
	for i, p := range o.sent {
		if o.reads[i] > 0 {
			fetched++
		}
		if p == nil {
			continue
		}
		posts++
		ch, err := o.ids[1-i].Channel(o.ids[i].Public())
		if err != nil {
			t.Fatal(err)
		}
		typ, body, err := ch.Open(p)
		var w wire.Whereabouts
		if err != nil || typ != wire.TypeWhereabouts || json.Unmarshal(body, &w) != nil || w.Time == 0 {
			t.Fatal("invalid whereabouts")
		}
		if len(w.Endpoints) != endpointsPerPost {
			t.Fatal("unexpected mailbox candidates")
		}
		candidates += len(w.Endpoints)
	}
	t.Logf("mail polls=%v reads=%v posting peers=%d latest endpoints=%d", o.polls, o.reads, posts, candidates)
	if posts != posters || fetched != readers || posters == 0 && o.polls != [2]int{} {
		t.Fatal("unexpected mailbox activity")
	}
}

var outageSTUN = netip.MustParseAddrPort("203.0.113.3:1000")

// Answer only simulated binding requests with the observed source mapping.
func serveOutageSTUN(t *testing.T, sim *simnet.Network) {
	h := sim.Host(outageSTUN.Addr().String(), simnet.Open)
	done := make(chan struct{})
	t.Cleanup(func() { h.Close(); <-done })
	go func() {
		defer close(done)
		buf := make([]byte, 1500)
		for {
			n, src, err := h.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			if n != 20 || binary.BigEndian.Uint16(buf) != 1 {
				t.Error("unexpected STUN request")
				return
			}
			response := append([]byte{1, 1, 0, 12}, buf[4:n]...)
			response = append(response, 0, 1, 0, 8, 0, 1)
			response = binary.BigEndian.AppendUint16(response, src.Port())
			response = append(response, src.Addr().AsSlice()...)
			if _, err := h.WriteToUDPAddrPort(response, src); err != nil {
				t.Error(err)
				return
			}
		}
	}()
}

func (o *outagePair) transfer(t *testing.T, m []member, tag string, want, requireDirect bool) {
	var sent, direct [2]bool
	for i := range m {
		// No configured virtual interface before the first registration.
		if !m[i].node.Status().IP.IsValid() {
			if want {
				t.Fatal("missing virtual interface")
			}
			continue
		}
		p := udp(m[i].ip, m[1-i].ip, fmt.Sprintf("%s-%d", tag, i))
		m[i].fromOS <- p
		sent[i] = true
		if !want {
			continue
		}
		// As in TestTunnel, let the first direction establish the session
		// before sending the reply. Match plaintext and observe DATA ingress.
		m[1-i].expect(t, p)
		select {
		case direct[i] = <-o.direct[1-i]:
		default:
			t.Fatal("no corresponding tunnel DATA")
		}
		if requireDirect && !direct[i] {
			t.Fatal("expected direct DATA")
		}
	}
	if want {
		t.Logf("%s matched both, direct A/B=%v", tag, direct)
	} else {
		select {
		case <-m[0].toOS:
			t.Fatal("unexpected delivery to A")
		case <-m[1].toOS:
			t.Fatal("unexpected delivery to B")
		case <-time.After(time.Second):
		}
	}
	t.Logf("%s submitted A/B=%t/%t", tag, sent[0], sent[1])
}

func (box *outagePair) ready(t *testing.T, m []member, phase string) {
	start := time.Now()
	registered, sent := false, false
	// Include a full one-minute punch cycle. Registration may
	// recover well before both selectors return to direct UDP.
	for time.Since(start) < 90*time.Second {
		a, b := m[0].node.Status(), m[1].node.Status()
		if a.Connected && b.Connected {
			if !registered {
				registered = true
				t.Logf("%s both registered at %v", phase, time.Since(start))
			}
			if len(a.Peers) == 1 && len(b.Peers) == 1 {
				x, y := a.Peers[0].Path, b.Peers[0].Path
				if x == node.PathDirect && y == node.PathDirect {
					box.transfer(t, m, phase+"-direct", true, true)
					t.Logf("%s direct pair delivered at %v", phase, time.Since(start))
					return
				}
				if !sent && x != node.PathNone && y != node.PathNone {
					sent = true
					box.transfer(t, m, phase+"-first", true, false)
					t.Logf("%s first pair delivered at %v (selected %v/%v)", phase, time.Since(start), x, y)
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("registration and direct paths did not converge")
}

func TestUDPUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name    string
		warm    bool
		blocked int // first N clients lose all UDP, -1 isolates only the coordinator
	}{
		{"enabled", false, 0}, {"cold-one", false, 1}, {"cold-both", false, 2},
		{"warm-one", true, 1}, {"warm-both", true, 2}, {"mail-rediscovery", true, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.warm && os.Getenv("VLAN_UDP_OUTAGE") != "1" {
				t.Skip("longer than the 40 s registration timeout")
			}
			t.Parallel()
			var sim simnet.Network
			serveOutageSTUN(t, &sim)
			ips := []string{"198.51.100.1", "198.51.100.2"}
			hosts := []*simnet.Host{sim.Host(ips[0], simnet.PortRestricted), sim.Host(ips[1], simnet.PortRestricted)}
			block := func(from, to netip.AddrPort) bool {
				if tc.blocked < 0 {
					return from == serverAddr || to == serverAddr
				}
				for _, ip := range ips[:tc.blocked] {
					if from.Addr() == addr(ip) || to.Addr() == addr(ip) {
						return true
					}
				}
				return false
			}
			if !tc.warm {
				sim.SetDrop(block)
			}
			var box outagePair
			m := startWithCoordinator(t, coord.Config{Mailbox: outageBox, Relay: true}, box.configure,
				sim.Host(serverAddr.Addr().String(), simnet.Open), serverAddr, hosts[0], hosts[1])

			if tc.warm {
				box.ready(t, m, "before")
				sim.SetDrop(block)
				if tc.blocked < 0 {
					// Both old mappings must stop working. Do not tell the peers the new ones.
					for _, h := range hosts {
						h.Rebind()
					}
				}
				time.Sleep(52 * time.Second)
			} else {
				time.Sleep(8 * time.Second)
			}
			for i, member := range m {
				s := member.node.Status()
				connected := tc.blocked >= 0 && i >= tc.blocked
				direct := len(s.Peers) == 1 && s.Peers[0].Path == node.PathDirect
				t.Logf("%d connected=%t assigned=%t direct=%t", i, s.Connected, s.IP.IsValid(), direct)
				if s.Connected != connected || s.IP.IsValid() != (tc.warm || connected) ||
					direct != (tc.blocked <= 0) || tc.blocked > 0 && len(member.node.Reachable()) != 0 {
					t.Fatal("unexpected node state")
				}
			}
			switch {
			case !tc.warm:
				box.check(t, 0, 0, 0)
			case tc.blocked < 0:
				box.check(t, 2, 2, 1)
			case tc.blocked == 1:
				box.check(t, 1, 0, 0)
			default:
				box.check(t, 2, 2, 0)
			}
			box.transfer(t, m, "sample", tc.blocked <= 0, tc.blocked <= 0)
			if tc.blocked != 0 {
				sim.SetDrop(nil)
				box.ready(t, m, "restored")
			}
		})
	}
}
