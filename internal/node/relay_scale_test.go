package node

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

type traffic struct {
	packets, bytes atomic.Int64
}

func (c *traffic) add(size int) {
	c.packets.Add(1)
	c.bytes.Add(int64(size))
}

// Count UDP payload at the selector's socket, separately from all simulated hops.
type scaleSocket struct {
	Conn
	tx, rx traffic
}

func (s *scaleSocket) WriteToUDPAddrPort(p []byte, to netip.AddrPort) (int, error) {
	s.tx.add(len(p))
	return s.Conn.WriteToUDPAddrPort(p, to)
}

func (s *scaleSocket) ReadFromUDPAddrPort(p []byte) (int, netip.AddrPort, error) {
	n, from, err := s.Conn.ReadFromUDPAddrPort(p)
	if err == nil {
		s.rx.add(n)
	}
	return n, from, err
}

type scaleMesh struct {
	net       simnet.Network
	socket    scaleSocket
	all       traffic
	nodes     []*Node
	delivered chan byte
}

func scaleAddr(i int) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{198, 51, 100, byte(i + 1)}), 1000)
}

func (m *scaleMesh) key(i int) wire.Key { return m.nodes[i].cfg.Identity.Public() }

// Only member 0 runs a selector. The other members process real sealed packets
// with Node.readLoop, including both forwarding paths, but originate no scans.
func newScaleMesh(t *testing.T, size int) *scaleMesh {
	m := &scaleMesh{delivered: make(chan byte, 16)}
	m.net.SetTap(func(p []byte) { m.all.add(len(p)) })
	// Spread simultaneous replies across virtual instants to avoid overflowing
	// simnet's finite inbox during a full scan.
	m.net.SetLatency(func(from, to netip.Addr) time.Duration {
		return 5*time.Millisecond + time.Duration(70*int(from.As4()[3])+int(to.As4()[3]))*time.Microsecond
	})
	server, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for range size {
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		n, err := New(Config{Identity: id, ServerKey: server.Public(), Log: slog.New(slog.DiscardHandler),
			Resolve:        func(context.Context) ([]netip.AddrPort, error) { return nil, nil },
			LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		m.nodes = append(m.nodes, n)
	}
	m.nodes[1].cfg.OnTunnel = func(msg []byte, from Source) {
		if from.Origin == m.key(0) && !from.Addr.IsValid() && len(msg) == 64 && msg[0] == 4 {
			m.delivered <- msg[4]
		}
	}
	for i, n := range m.nodes {
		n.conn = m.net.Host(scaleAddr(i).Addr().String(), simnet.Open)
		for j := range m.nodes {
			if i == j {
				continue
			}
			c, err := n.cfg.Identity.Channel(m.key(j))
			if err != nil {
				t.Fatal(err)
			}
			addr := scaleAddr(j)
			p := &peer{channel: c, info: wire.Peer{Key: m.key(j), Endpoints: []netip.AddrPort{addr}},
				probes: map[uint64]probe{}, relays: map[wire.Key]*path{}}
			if i != 0 {
				// Model always-connected responder links for this bounded run.
				// Never seed the selector's direct or relayed measurements.
				p.directAddr, p.direct.lastPong = addr, time.Now().Add(time.Hour)
			}
			n.peers[m.key(j)] = p
		}
	}
	m.socket.Conn = m.nodes[0].conn
	ctx, cancel := context.WithCancel(context.Background())
	for _, n := range m.nodes[1:] {
		go n.readLoop(ctx, n.conn)
	}
	done := make(chan error, 1)
	go func() { done <- m.nodes[0].Run(ctx, &m.socket) }()
	t.Cleanup(func() {
		cancel()
		for _, n := range m.nodes[1:] {
			n.conn.Close()
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return m
}

func (m *scaleMesh) direct(t *testing.T) int {
	n := m.nodes[0]
	n.mu.Lock()
	defer n.mu.Unlock()
	entries := 0
	for _, p := range n.peers {
		if p.active.kind() != PathDirect || !p.direct.alive(time.Now()) {
			t.Fatal("expected live direct mesh")
		}
		entries += len(p.relays)
	}
	return entries
}

func (m *scaleMesh) cut(sleep bool) {
	m.net.SetDrop(func(from, to netip.AddrPort) bool {
		return from == scaleAddr(0) && to == scaleAddr(1) || from == scaleAddr(1) && to == scaleAddr(0) ||
			sleep && (from == scaleAddr(3) || to == scaleAddr(3))
	})
}

// The clock stops only on authenticated relayed delivery at member 1. Neither
// the selected route nor a successful probe is evidence of data delivery.
func (m *scaleMesh) delivery(t *testing.T, tag byte) time.Duration {
	start := time.Now()
	msg := make([]byte, 64)
	msg[0], msg[4] = 4, tag
	for time.Since(start) < 5*time.Second {
		m.nodes[0].SendTunnel(m.key(1), [][]byte{msg})
		select {
		case got := <-m.delivered:
			if got == tag {
				return time.Since(start)
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatal("no matching relayed delivery within 5s")
	return 0
}

func (m *scaleMesh) failures(t *testing.T) time.Duration {
	rng := rand.New(rand.NewPCG(37, 1))
	epoch := time.Now()
	var delays []time.Duration
	for trial := range 20 {
		offset := time.Duration(trial)*85*time.Second + time.Duration(rng.IntN(2000))*time.Millisecond
		time.Sleep(time.Until(epoch.Add(offset)))
		m.direct(t)
		m.cut(false)
		delays = append(delays, m.delivery(t, byte(trial+1)))
		m.net.SetDrop(nil)
	}
	time.Sleep(80 * time.Second) // allow recovery before the diagnostic ticks
	m.direct(t)
	slices.Sort(delays)
	t.Logf("sorted delivery delays: %v", delays)
	return delays[18] // nearest-rank p95 of 20
}

func TestRelayScaleSmoke(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newScaleMesh(t, 5)
		time.Sleep(15 * time.Second)
		m.direct(t)
		if m.socket.tx.packets.Load() == 0 || m.socket.rx.bytes.Load() == 0 || m.all.bytes.Load() <= m.socket.tx.bytes.Load() {
			t.Fatal("missing control traffic")
		}
		SetNoRelay(m.nodes[2], true)
		m.net.SetLatency(func(from, to netip.Addr) time.Duration {
			if from == scaleAddr(4).Addr() || to == scaleAddr(4).Addr() {
				return 35 * time.Millisecond
			}
			return 5 * time.Millisecond
		})
		m.net.SetDrop(func(from, to netip.AddrPort) bool { return from == scaleAddr(3) || to == scaleAddr(3) })
		time.Sleep(15 * time.Second)
		if offer, candidate := RelayCandidate(m.nodes[0], m.key(1), m.key(2)); offer == nil || *offer || candidate {
			t.Fatal("muted member offered as relay")
		}
		if offer, _ := RelayCandidate(m.nodes[0], m.key(1), m.key(3)); offer != nil {
			t.Fatal("sleeping member's offer did not expire")
		}
		checkRelay := func(want int) {
			t.Helper()
			n := m.nodes[0]
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.peers[m.key(1)].active.via != m.key(want) {
				t.Fatalf("expected relay %d", want)
			}
		}
		m.cut(true)
		m.delivery(t, 1)
		checkRelay(4)
		m.cut(false) // wake the faster relay while keeping the direct path down
		time.Sleep(90 * time.Second)
		m.delivery(t, 2)
		checkRelay(3)
	})
}
