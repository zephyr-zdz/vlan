package node_test

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

var serverAddr = netip.MustParseAddrPort("203.0.113.1:1000")

func identity(t *testing.T) *wire.Identity {
	t.Helper()
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type options struct {
	inspect      func(t *testing.T, server *wire.Identity, nodes []*wire.Identity) // before starting the simulation
	serverRelays bool
	noRelay      int // index of a node that does not relay, if not 0
	onTunnel     func(node int, message []byte, from node.Source)
	services     func(node int) []uint16
	resolve      func() []netip.AddrPort // instead of the one address
	offers       [][]wire.Offer          // of each node
}

// start runs a server and one node per conn, and stops them with the test. The
// server does not relay, which is the default.
func start(t *testing.T, server coord.Conn, addr netip.AddrPort, conns ...node.Conn) []*node.Node {
	t.Helper()
	return startWith(t, options{}, server, addr, conns...)
}

func startWith(t *testing.T, o options, server coord.Conn, addr netip.AddrPort, conns ...node.Conn) []*node.Node {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(context.Background())
	serverID := identity(t)
	var ids []*wire.Identity
	var members []coord.NodeConfig
	for i := range conns {
		ids = append(ids, identity(t))
		members = append(members, coord.NodeConfig{
			Name: fmt.Sprint("n", i), PublicKey: ids[i].Public(), IP: netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 2)}),
		})
	}
	if o.inspect != nil {
		o.inspect(t, serverID, ids)
	}
	s, err := coord.New(serverID, coord.Config{
		Network: netip.MustParsePrefix("10.77.0.0/24"), Nodes: members, Relay: o.serverRelays,
	}, log)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, len(conns)+1)
	go func() { done <- s.Serve(ctx, server) }()
	var nodes []*node.Node
	for i, conn := range conns {
		var onTunnel func([]byte, node.Source)
		if o.onTunnel != nil {
			onTunnel = func(message []byte, from node.Source) { o.onTunnel(i, message, from) }
		}
		var services func() []uint16
		if o.services != nil {
			services = func() []uint16 { return o.services(i) }
		}
		var offers []wire.Offer
		if i < len(o.offers) {
			offers = o.offers[i]
		}
		n, err := node.New(node.Config{
			Offers:   offers,
			Identity: ids[i], ServerKey: serverID.Public(), Log: log, OnTunnel: onTunnel, Services: services,
			Resolve: func(context.Context) ([]netip.AddrPort, error) {
				if o.resolve != nil {
					return o.resolve(), nil
				}
				return []netip.AddrPort{addr}, nil
			},
			LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil },
			NoRelay:        i > 0 && i == o.noRelay,
		})
		if err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, n)
		go func() { done <- n.Run(ctx, conn) }()
	}
	t.Cleanup(func() {
		cancel()
		for range len(conns) + 1 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	})
	return nodes
}

func wantPath(t *testing.T, n *node.Node, want node.PathKind) {
	t.Helper()
	s := n.Status()
	if len(s.Peers) != 1 || s.Peers[0].Path != want {
		t.Fatalf("%s: got peers %+v, want one with path %q", s.Name, s.Peers, want)
	}
}

func TestPathByNATType(t *testing.T) {
	tests := []struct {
		name string
		a, b simnet.NAT
		want node.PathKind
	}{
		{"port-restricted both", simnet.PortRestricted, simnet.PortRestricted, node.PathDirect},
		{"full cone and symmetric", simnet.FullCone, simnet.Symmetric, node.PathDirect},
		{"port-restricted and symmetric", simnet.PortRestricted, simnet.Symmetric, node.PathNone},
		{"symmetric both", simnet.Symmetric, simnet.Symmetric, node.PathNone},
	}
	for i := range 2 * len(tests) {
		test, relay := tests[i/2], i%2 == 1
		if relay && test.want == node.PathNone {
			test.want = node.PathRelay
		}
		t.Run(fmt.Sprintf("%s, relay %v", test.name, relay), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var network simnet.Network
				nodes := startWith(t, options{serverRelays: relay}, network.Host("203.0.113.1", simnet.Open), serverAddr,
					network.Host("198.51.100.1", test.a), network.Host("198.51.100.2", test.b))
				time.Sleep(5 * time.Second)
				for _, n := range nodes {
					wantPath(t, n, test.want)
				}
				// The path must also be stable once punching has stopped.
				time.Sleep(10 * time.Minute)
				for _, n := range nodes {
					wantPath(t, n, test.want)
				}
			})
		})
	}
}

func TestFallsBackToRelayAndRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network simnet.Network
		nodes := startWith(t, options{serverRelays: true}, network.Host("203.0.113.1", simnet.Open), serverAddr,
			network.Host("198.51.100.1", simnet.PortRestricted), network.Host("198.51.100.2", simnet.PortRestricted))
		time.Sleep(5 * time.Second)
		wantPath(t, nodes[0], node.PathDirect)

		network.SetDrop(func(from, to netip.AddrPort) bool { return from != serverAddr && to != serverAddr })
		time.Sleep(40 * time.Second)
		wantPath(t, nodes[0], node.PathRelay)
		wantPath(t, nodes[1], node.PathRelay)

		network.SetDrop(nil)
		time.Sleep(90 * time.Second)
		wantPath(t, nodes[0], node.PathDirect)
		wantPath(t, nodes[1], node.PathDirect)
	})
}

func TestServerOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network simnet.Network
		nodes := start(t, network.Host("203.0.113.1", simnet.Open), serverAddr,
			network.Host("198.51.100.1", simnet.PortRestricted), network.Host("198.51.100.2", simnet.PortRestricted))
		time.Sleep(5 * time.Second)

		network.SetDrop(func(from, to netip.AddrPort) bool { return from == serverAddr || to == serverAddr })
		time.Sleep(10 * time.Minute)
		if nodes[0].Status().Connected {
			t.Fatal("still reports a connection to the server")
		}
		wantPath(t, nodes[0], node.PathDirect) // existing paths outlive the server

		network.SetDrop(nil)
		time.Sleep(5 * time.Second)
		if !nodes[0].Status().Connected {
			t.Fatal("did not reconnect to the server")
		}
	})
}

// path returns the status that n reports for the peer with the given name.
func path(t *testing.T, n *node.Node, peer string) node.PeerStatus {
	t.Helper()
	for _, p := range n.Status().Peers {
		if p.Name == peer {
			return p
		}
	}
	t.Fatalf("%s does not know %s", n.Status().Name, peer)
	return node.PeerStatus{}
}

// n0 and n1 cannot reach each other directly; n2 can reach both.
func TestPeersRelayForEachOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network simnet.Network
		nodes := startWith(t, options{serverRelays: true}, network.Host("203.0.113.1", simnet.Open), serverAddr,
			network.Host("198.51.100.1", simnet.Symmetric), network.Host("198.51.100.2", simnet.Symmetric),
			network.Host("198.51.100.3", simnet.FullCone))
		network.SetLatency(func(from, to netip.Addr) time.Duration {
			if from == serverAddr.Addr() || to == serverAddr.Addr() {
				return 100 * time.Millisecond
			}
			return 10 * time.Millisecond
		})
		time.Sleep(90 * time.Second)
		if p := path(t, nodes[0], "n1"); p.Path != node.PathRelay || p.Via != "n2" {
			t.Fatalf("got %+v, want the faster relay n2", p)
		}

		// The relay keeps working without the server.
		network.SetDrop(func(from, to netip.AddrPort) bool { return from == serverAddr || to == serverAddr })
		time.Sleep(10 * time.Minute)
		if p := path(t, nodes[0], "n1"); p.Path != node.PathRelay || p.Via != "n2" {
			t.Fatalf("got %+v, want relay n2 without the server", p)
		}

		// If the relaying peer disappears, the server takes over again.
		network.SetDrop(func(from, to netip.AddrPort) bool {
			gone := netip.MustParseAddr("198.51.100.3")
			return from.Addr() == gone || to.Addr() == gone
		})
		time.Sleep(90 * time.Second)
		if p := path(t, nodes[0], "n1"); p.Path != node.PathRelay || p.Via != "server" {
			t.Fatalf("got %+v, want the server as relay", p)
		}
	})
}

// A third node helps out when the direct path works but is bad, and only then.
func TestRelaysAroundBadDirectPath(t *testing.T) {
	a, b := netip.MustParseAddr("198.51.100.1"), netip.MustParseAddr("198.51.100.2")
	between := func(from, to netip.Addr) bool { return from == a && to == b || from == b && to == a }
	latency := func(direct time.Duration) func(from, to netip.Addr) time.Duration {
		return func(from, to netip.Addr) time.Duration {
			if between(from, to) {
				return direct
			}
			return 10 * time.Millisecond
		}
	}
	random := rand.New(rand.NewPCG(1, 2)) // called with the network locked
	tests := []struct {
		name  string
		apply func(*simnet.Network)
		want  node.PathKind
	}{
		{"somewhat slower", func(n *simnet.Network) { n.SetLatency(latency(35 * time.Millisecond)) }, node.PathDirect},
		{"much slower", func(n *simnet.Network) { n.SetLatency(latency(150 * time.Millisecond)) }, node.PathRelay},
		{"lossy", func(n *simnet.Network) {
			n.SetDrop(func(from, to netip.AddrPort) bool {
				return between(from.Addr(), to.Addr()) && random.IntN(5) == 0
			})
		}, node.PathRelay},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var network simnet.Network
				nodes := start(t, network.Host("203.0.113.1", simnet.Open), serverAddr,
					network.Host(a.String(), simnet.PortRestricted), network.Host(b.String(), simnet.PortRestricted),
					network.Host("198.51.100.3", simnet.PortRestricted))
				time.Sleep(time.Minute)
				if p := path(t, nodes[0], "n1"); p.Path != node.PathDirect || p.Loss != 0 {
					t.Fatalf("got %+v, want a direct path without loss", p)
				}

				test.apply(&network)
				time.Sleep(3 * time.Minute)
				if p := path(t, nodes[0], "n1"); p.Path != test.want || p.Path == node.PathRelay && (p.Via != "n2" || p.Loss != 0) {
					t.Fatalf("got %+v, want %v", p, test.want)
				}

				network.SetLatency(nil)
				network.SetDrop(nil)
				time.Sleep(10 * time.Minute)
				if p := path(t, nodes[0], "n1"); p.Path != node.PathDirect {
					t.Fatalf("got %+v, want the direct path back", p)
				}
			})
		})
	}
}

func TestNoRelayIsRespected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network simnet.Network
		nodes := startWith(t, options{noRelay: 2}, network.Host("203.0.113.1", simnet.Open), serverAddr,
			network.Host("198.51.100.1", simnet.Symmetric), network.Host("198.51.100.2", simnet.Symmetric),
			network.Host("198.51.100.3", simnet.FullCone))
		time.Sleep(5 * time.Minute)
		if p := path(t, nodes[0], "n1"); p.Path != node.PathNone {
			t.Fatalf("got %+v, but nobody relays", p)
		}
		if p := path(t, nodes[0], "n2"); p.Path != node.PathDirect {
			t.Fatalf("got %+v, want a direct path to n2", p)
		}
	})
}

func TestRealSocketsOnLoopback(t *testing.T) {
	listen := func() *net.UDPConn {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	server := listen()
	nodes := start(t, server, server.LocalAddr().(*net.UDPAddr).AddrPort(), listen(), listen(), listen())
	deadline := time.Now().Add(10 * time.Second)
	for _, n := range nodes {
		for {
			s, direct := n.Status(), 0
			for _, p := range s.Peers {
				if p.Path == node.PathDirect {
					direct++
				}
			}
			if s.Connected && direct == len(nodes)-1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no full mesh: %+v", s)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func TestServices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network simnet.Network
		var ports atomic.Pointer[[]uint16]
		ports.Store(&[]uint16{22, 445})
		o := options{services: func(node int) []uint16 {
			if node == 0 {
				return nil
			}
			return *ports.Load()
		}}
		nodes := startWith(t, o, network.Host("203.0.113.1", simnet.Open), serverAddr,
			network.Host("198.51.100.1", simnet.PortRestricted), network.Host("198.51.100.2", simnet.PortRestricted))
		check := func(node int, want ...uint16) {
			t.Helper()
			if peers := nodes[node].Status().Peers; len(peers) != 1 || !slices.Equal(peers[0].Services, want) {
				t.Errorf("got %+v, want %v", peers, want)
			}
		}
		time.Sleep(20 * time.Second)
		check(0, 22, 445)
		check(1)
		if a, b := nodes[0].Status().Peers[0].OS, nodes[1].Status().Peers[0].OS; a != runtime.GOOS || b != "" {
			t.Errorf("operating systems %q and %q", a, b)
		}
		ports.Store(&[]uint16{445})
		time.Sleep(20 * time.Second)
		check(0, 445)
		ports.Store(&[]uint16{})
		time.Sleep(20 * time.Second)
		check(0)
	})
}

func TestRelayWithdrawal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network simnet.Network
		var delivered atomic.Int32
		nodes := startWith(t, options{noRelay: 3, onTunnel: func(i int, _ []byte, from node.Source) {
			if i == 1 && from.Origin != (wire.Key{}) {
				delivered.Add(1)
			}
		}}, network.Host("203.0.113.1", simnet.Open), serverAddr,
			network.Host(hostA.String(), simnet.Symmetric), network.Host(hostB.String(), simnet.Symmetric),
			network.Host("198.51.100.3", simnet.FullCone), network.Host("198.51.100.4", simnet.FullCone))
		time.Sleep(10 * time.Second)
		dest := path(t, nodes[0], "n1").Key
		via := path(t, nodes[0], "n2").Key
		check := func(i int, want string) {
			t.Helper()
			if p := path(t, nodes[i], "n1"); p.Path != node.PathRelay || p.Via != want {
				t.Fatalf("n%d to n1 via %s: got %+v", i, want, p)
			}
			message := make([]byte, 64)
			message[0] = 4
			delivered.Store(0)
			nodes[i].SendTunnel(dest, [][]byte{message})
			time.Sleep(100 * time.Millisecond)
			if delivered.Load() != 1 {
				t.Fatalf("no delivery from n%d via %s", i, want)
			}
		}
		check(0, "n2")
		node.SetNoRelay(nodes[3], false)
		node.SetNoRelay(nodes[2], true)
		time.Sleep(6 * time.Second)
		check(0, "n3")
		if offer, candidate := node.RelayCandidate(nodes[0], dest, via); offer == nil || *offer || candidate {
			t.Fatal("refusing member still probed as a relay or missing refusal")
		}

		// Make the refusing member itself depend on n3.
		laptop := netip.MustParseAddr("198.51.100.3")
		network.SetDrop(func(from, to netip.AddrPort) bool {
			return from.Addr() == laptop && to.Addr() == hostB || from.Addr() == hostB && to.Addr() == laptop
		})
		time.Sleep(15 * time.Second)
		check(2, "n3")

		// Sleep through the announcement lifetime, then resume with forwarding enabled.
		network.SetDrop(func(from, to netip.AddrPort) bool { return from.Addr() == laptop || to.Addr() == laptop })
		time.Sleep(15 * time.Second)
		if offer, _ := node.RelayCandidate(nodes[0], dest, via); offer != nil {
			t.Fatal("sleeping member retained refusal")
		}
		node.SetNoRelay(nodes[2], false)
		network.SetDrop(nil)
		time.Sleep(90 * time.Second)
		if offer, candidate := node.RelayCandidate(nodes[0], dest, via); offer == nil || !*offer || !candidate {
			t.Fatal("resumed member not probed")
		}
		backup := netip.MustParseAddr("198.51.100.4")
		network.SetDrop(func(from, to netip.AddrPort) bool { return from.Addr() == backup || to.Addr() == backup })
		time.Sleep(15 * time.Second)
		check(0, "n2")
	})
}
