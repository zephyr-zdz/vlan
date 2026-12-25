package tunnel

import (
	"bytes"
	"context"
	"fmt"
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

var (
	serverAddr = netip.MustParseAddrPort("203.0.113.1:1000")
	network    = netip.MustParsePrefix("10.77.0.0/24")
)

// member is a complete node: n0 has the virtual IP 10.77.0.2 and so on.
type member struct {
	*fakeTUN
	node *node.Node
	ip   netip.Addr
}

func start(t testing.TB, server coord.Conn, addr netip.AddrPort, conns ...node.Conn) []member {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(context.Background())
	identity := func() *wire.Identity {
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	serverID := identity()
	var ids []*wire.Identity
	var configs []coord.NodeConfig
	for i := range conns {
		ids = append(ids, identity())
		configs = append(configs, coord.NodeConfig{
			Name: fmt.Sprint("n", i), PublicKey: ids[i].Public(), IP: netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 2)}),
		})
	}
	s, err := coord.New(serverID, coord.Config{Network: network, Nodes: configs}, log)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	run := func(f func() error) { go func() { done <- f() }() }
	run(func() error { return s.Serve(ctx, server) })
	var members []member
	for i, conn := range conns {
		m := member{fakeTUN: newFakeTUN(), ip: configs[i].IP}
		tunnel := New(ids[i], m.fakeTUN, func(ip netip.Addr, prefix netip.Prefix) error {
			if ip != m.ip || prefix != network {
				return fmt.Errorf("got address %v in %v", ip, prefix)
			}
			return nil
		}, log)
		m.node, err = node.New(node.Config{
			Identity: ids[i], ServerKey: serverID.Public(), Log: log, OnTunnel: tunnel.Deliver,
			Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{addr}, nil },
			LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		run(func() error { return m.node.Run(ctx, conn) })
		run(func() error { return tunnel.Run(ctx, m.node) })
		members = append(members, m)
	}
	t.Cleanup(func() {
		cancel()
		for range 1 + 2*len(conns) {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	})
	return members
}

func (m member) expect(t *testing.T, want []byte) {
	t.Helper()
	select {
	case got := <-m.toOS:
		if !bytes.Equal(got, want) {
			t.Fatalf("%v: got %x, want %x", m.ip, got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%v: got nothing", m.ip)
	}
}

// waitForPath waits until m reaches the named peer in the given way.
func (m member) waitForPath(t *testing.T, peer string, want node.PathKind) {
	t.Helper()
	var last node.Status
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		last = m.node.Status()
		for _, p := range last.Peers {
			if p.Name == peer && p.Path == want {
				return
			}
		}
	}
	t.Fatalf("no %v path to %s: %+v", want, peer, last)
}

func (m member) expectNothing(t *testing.T) {
	t.Helper()
	select {
	case got := <-m.toOS:
		t.Fatalf("%v: got unexpected packet %x", m.ip, got)
	case <-time.After(500 * time.Millisecond):
	}
}

// These tests run in real time: wireguard-go uses finalizers, which synctest does
// not support.
func TestTunnel(t *testing.T) {
	tests := []struct {
		name string
		nat  simnet.NAT // of n0 and n1; n2 can reach both
		want node.PathKind
	}{
		{"direct", simnet.PortRestricted, node.PathDirect},
		{"relayed by a peer", simnet.Symmetric, node.PathRelay},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var sim simnet.Network
			const secret = "a payload that nobody else may see"
			sim.SetTap(func(data []byte) {
				if bytes.Contains(data, []byte(secret)) {
					t.Error("plaintext on the network")
				}
			})
			m := start(t, sim.Host("203.0.113.1", simnet.Open), serverAddr,
				sim.Host("198.51.100.1", test.nat), sim.Host("198.51.100.2", test.nat),
				sim.Host("198.51.100.3", simnet.FullCone))
			m[0].waitForPath(t, "n1", test.want)
			m[1].waitForPath(t, "n0", test.want)
			m[0].waitForPath(t, "n2", node.PathDirect)

			there, back := udp(m[0].ip, m[1].ip, secret), udp(m[1].ip, m[0].ip, secret+"!")
			m[0].fromOS <- there
			m[1].expect(t, there)
			m[1].fromOS <- back
			m[0].expect(t, back)

			// A full-size packet must fit.
			large := udp(m[0].ip, m[1].ip, string(bytes.Repeat([]byte("x"), MTU-headerLen-8)))
			m[0].fromOS <- large
			m[1].expect(t, large)

			for _, dst := range []string{"10.77.0.255", "255.255.255.255", "224.0.0.251"} {
				p := udp(m[0].ip, addr(dst), secret)
				m[0].fromOS <- p
				if dst == "10.77.0.255" && newLAN(nil, nil).limitedOnly {
					p = bytes.Clone(p)
					setDestination(p, limitedBroadcast)
				}
				m[1].expect(t, p)
				m[2].expect(t, p)
			}
			for _, member := range m {
				member.expectNothing(t) // in particular, no duplicates or echoes
			}
		})
	}
}

// The tunnel must survive a change of path without a new handshake.
func TestTunnelFollowsPathChange(t *testing.T) {
	t.Parallel()
	var sim simnet.Network
	a, b := addr("198.51.100.1"), addr("198.51.100.2")
	m := start(t, sim.Host("203.0.113.1", simnet.Open), serverAddr,
		sim.Host(a.String(), simnet.PortRestricted), sim.Host(b.String(), simnet.PortRestricted),
		sim.Host("198.51.100.3", simnet.PortRestricted))
	m[0].waitForPath(t, "n1", node.PathDirect)
	p := udp(m[0].ip, m[1].ip, "one")
	m[0].fromOS <- p
	m[1].expect(t, p)

	sim.SetDrop(func(from, to netip.AddrPort) bool {
		return from.Addr() == a && to.Addr() == b || from.Addr() == b && to.Addr() == a
	})
	m[0].waitForPath(t, "n1", node.PathRelay)
	m[1].waitForPath(t, "n0", node.PathRelay)
	p = udp(m[0].ip, m[1].ip, "two")
	m[0].fromOS <- p
	m[1].expect(t, p)
	p = udp(m[1].ip, m[0].ip, "three")
	m[1].fromOS <- p
	m[0].expect(t, p)
}

// BenchmarkLoopback measures one direction over real UDP sockets on one machine.
func BenchmarkLoopback(b *testing.B) {
	listen := func() *net.UDPConn {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			b.Fatal(err)
		}
		return conn
	}
	server := listen()
	m := start(b, server, server.LocalAddr().(*net.UDPAddr).AddrPort(), listen(), listen())
	p := udp(m[0].ip, m[1].ip, string(bytes.Repeat([]byte("x"), MTU-headerLen-8)))
	for received := false; !received; { // until the tunnel is up
		m[0].fromOS <- p
		select {
		case <-m[1].toOS:
			received = true
		case <-time.After(100 * time.Millisecond):
		}
	}
	b.SetBytes(int64(len(p)))
	const window = 64
	inFlight, lost := 0, 0
	b.ResetTimer()
	for range b.N {
		m[0].fromOS <- p
		if inFlight++; inFlight < window {
			continue
		}
		select {
		case <-m[1].toOS:
			inFlight--
		case <-time.After(100 * time.Millisecond):
			lost += inFlight
			inFlight = 0
		}
	}
	b.ReportMetric(float64(lost)/float64(b.N), "lost/op")
}
