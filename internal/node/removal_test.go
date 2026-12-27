package node_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// club is a network whose server can restart with other members.
type club struct {
	t           *testing.T
	network     simnet.Network
	server      *wire.Identity
	ids         []*wire.Identity
	nodes       []*node.Node
	halt        []context.CancelFunc // of the nodes
	stop        context.CancelFunc   // of the server
	running     sync.WaitGroup
	ips         []string // public addresses of the nodes
	saved       []atomic.Pointer[node.State]
	storageDown atomic.Bool
	mailbox     string // its URL
	office      office
	locate      func(url string) (string, error)
}

func newClub(t *testing.T, nats ...simnet.NAT) *club {
	c := &club{t: t, server: identity(t)}
	for range nats {
		c.ids = append(c.ids, identity(t))
	}
	c.ips, c.saved = make([]string, len(nats)), make([]atomic.Pointer[node.State], len(nats))
	c.nodes, c.halt = make([]*node.Node, len(nats)), make([]context.CancelFunc, len(nats))
	for i, nat := range nats {
		c.ips[i] = fmt.Sprint("198.51.100.", i+1)
		c.start(i, nat)
	}
	t.Cleanup(func() {
		for _, halt := range c.halt {
			halt()
		}
		c.stop()
		c.running.Wait()
	})
	return c
}

// start starts a node, or restarts it.
func (c *club) start(i int, nat simnet.NAT) {
	c.t.Helper()
	if c.halt[i] != nil {
		c.halt[i]()
		time.Sleep(time.Second)
	}
	n, err := node.New(node.Config{
		Identity: c.ids[i], ServerKey: c.server.Public(), Log: slog.New(slog.DiscardHandler),
		Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{serverAddr}, nil },
		LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil },
		Exchange:       c.office.exchange,
		ResolveSTUN:    func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{stunAddr}, nil },
		Saved:          c.saved[i].Load(),
		Save: func(s node.State) bool {
			if c.storageDown.Load() {
				return false
			}
			c.saved[i].Store(&s)
			return true
		},
		Version: fmt.Sprint("v1.0.", i),
		Locate: func(_ context.Context, url string) (string, error) {
			if c.locate == nil {
				return "", errors.New("not in this test")
			}
			return c.locate(url)
		},
	})
	if err != nil {
		c.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.nodes[i], c.halt[i] = n, cancel
	conn := c.network.Host(c.ips[i], nat)
	c.running.Go(func() {
		if err := n.Run(ctx, conn); err != nil {
			c.t.Error(err)
		}
	})
}

// serve starts the server, and stops the previous one shortly before.
func (c *club) serve(members ...int) {
	c.serveNamed(nil, members...)
}

func (c *club) serveNamed(names map[int]string, members ...int) {
	c.t.Helper()
	if c.stop != nil {
		c.stop()
		time.Sleep(300 * time.Millisecond)
	}
	var configs []coord.NodeConfig
	for _, i := range members {
		name := names[i]
		if name == "" {
			name = fmt.Sprint("n", i)
		}
		configs = append(configs, coord.NodeConfig{
			Name: name, PublicKey: c.ids[i].Public(), IP: netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 2)}),
		})
	}
	s, err := coord.New(c.server, coord.Config{Network: netip.MustParsePrefix("10.77.0.0/24"), Nodes: configs, Mailbox: c.mailbox}, slog.New(slog.DiscardHandler))
	if err != nil {
		c.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.stop = cancel
	conn := c.network.Host("203.0.113.1", simnet.Open)
	c.running.Go(func() {
		if err := s.Serve(ctx, conn); err != nil {
			c.t.Error(err)
		}
	})
}

// want checks the paths from one node, given as the names of its peers.
func (c *club) want(from int, paths map[string]node.PathKind) {
	c.t.Helper()
	got := map[string]node.PathKind{}
	for _, p := range c.nodes[from].Status().Peers {
		got[p.Name] = p.Path
	}
	if fmt.Sprint(got) != fmt.Sprint(paths) {
		c.t.Errorf("n%d: got %v, want %v", from, got, paths)
	}
}

type paths = map[string]node.PathKind

func TestRemovedMember(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.PortRestricted, simnet.PortRestricted, simnet.PortRestricted)
		if c.nodes[0].Names() != nil {
			t.Error("names without a server")
		}
		c.serve(0, 1, 2)
		time.Sleep(20 * time.Second)
		c.want(0, paths{"n1": node.PathDirect, "n2": node.PathDirect})
		if got := fmt.Sprint(c.nodes[0].Names()); got != "map[n0:10.77.0.2 n1:10.77.0.3 n2:10.77.0.4]" {
			t.Errorf("names: %s", got)
		}

		c.serve(0, 1)
		time.Sleep(3 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})
		if got := fmt.Sprint(c.nodes[0].Names()); got != "map[n0:10.77.0.2 n1:10.77.0.3]" {
			t.Errorf("names after the removal: %s", got)
		}
		c.want(1, paths{"n0": node.PathDirect})
		time.Sleep(10 * time.Minute) // n2 goes on trying
		c.want(0, paths{"n1": node.PathDirect})

		c.serve(0, 1, 2)
		time.Sleep(30 * time.Second)
		c.want(0, paths{"n1": node.PathDirect, "n2": node.PathDirect})
		c.want(2, paths{"n0": node.PathDirect, "n1": node.PathDirect})
	})
}

func TestRemovedRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.Symmetric, simnet.Symmetric, simnet.Open, simnet.Open)
		c.serve(0, 1, 2, 3)
		time.Sleep(20 * time.Second)
		c.want(0, paths{"n1": node.PathRelay, "n2": node.PathDirect, "n3": node.PathDirect})
		c.serve(0, 1, 3)
		time.Sleep(6 * time.Second)
		c.want(0, paths{"n1": node.PathRelay, "n3": node.PathDirect})
		c.serve(0, 1)
		time.Sleep(6 * time.Second)
		c.want(0, paths{"n1": node.PathNone})
	})
}

func TestRemovalWithoutGoodbye(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.PortRestricted, simnet.PortRestricted, simnet.PortRestricted)
		c.serve(0, 1, 2)
		time.Sleep(20 * time.Second)
		c.network.SetDrop(func(from, _ netip.AddrPort) bool { return from == serverAddr })
		c.stop()
		time.Sleep(time.Second)
		c.network.SetDrop(nil)
		c.serve(0, 1)
		time.Sleep(26 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})
	})
}

// While the server is away nobody is removed, and everything goes on working.
func TestServerStopsForLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.PortRestricted, simnet.PortRestricted)
		c.serve(0, 1)
		time.Sleep(20 * time.Second)
		c.stop()
		time.Sleep(time.Hour)
		c.want(0, paths{"n1": node.PathDirect})
	})
}

func TestReplayDoesNotRestoreMember(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.PortRestricted, simnet.PortRestricted, simnet.PortRestricted)
		var captured [][]byte // called with the network locked
		c.network.SetTap(func(data []byte) { captured = append(captured, append([]byte(nil), data...)) })
		c.serve(0, 1, 2)
		time.Sleep(20 * time.Second)
		c.network.SetTap(nil)
		c.serve(0, 1)
		time.Sleep(3 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})

		c.stop()
		time.Sleep(time.Second)
		attacker := c.network.Host("203.0.113.1", simnet.Open)
		for i, packet := range captured {
			attacker.WriteToUDPAddrPort(packet, netip.MustParseAddrPort("198.51.100.1:1000"))
			if i%100 == 0 {
				time.Sleep(50 * time.Millisecond)
			}
			for _, p := range c.nodes[0].Status().Peers {
				if p.Name == "n2" {
					t.Fatal("old packets restored a removed member")
				}
			}
		}
		if len(captured) < 50 {
			t.Errorf("captured only %d packets", len(captured))
		}
	})
}

// The same after a restart, when the node has forgotten everything or remembers the
// present members.
func TestReplayToRestartedNode(t *testing.T) {
	for _, remembers := range []bool{false, true} {
		t.Run(fmt.Sprint("remembers ", remembers), func(t *testing.T) { testReplayToRestartedNode(t, remembers) })
	}
}

func testReplayToRestartedNode(t *testing.T, remembers bool) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.Open, simnet.PortRestricted, simnet.PortRestricted)
		var captured [][]byte
		c.network.SetTap(func(data []byte) { captured = append(captured, append([]byte(nil), data...)) })
		c.serve(0, 1, 2)
		time.Sleep(20 * time.Second)
		c.network.SetTap(nil)
		c.serve(0, 1)
		time.Sleep(3 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})

		c.stop()
		c.halt[0]()
		time.Sleep(time.Second)
		remembered := paths{"n1": node.PathDirect}
		if !remembers {
			c.saved[0].Store(nil)
			remembered = paths{}
		}
		c.start(0, simnet.Open)
		time.Sleep(time.Second)
		for i, packet := range captured {
			c.network.Inject(serverAddr, netip.MustParseAddrPort("198.51.100.1:1000"), packet)
			if i%100 == 0 {
				time.Sleep(50 * time.Millisecond)
			}
		}
		time.Sleep(5 * time.Second)
		c.want(0, remembered)
		c.serve(0, 1)
		time.Sleep(10 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})
	})
}

// Old goodbyes must not keep a node from registering.
func TestReplayedGoodbyes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.Open, simnet.Open, simnet.Open)
		fromServer, err := c.ids[0].Channel(c.server.Public())
		if err != nil {
			t.Fatal(err)
		}
		var goodbyes [][]byte
		registrations := 0
		c.network.SetTap(func(data []byte) {
			if typ, _, err := fromServer.Open(data); err == nil && typ == wire.TypeGoodbye {
				goodbyes = append(goodbyes, append([]byte(nil), data...))
			}
		})
		c.serve(0, 1, 2)
		time.Sleep(20 * time.Second)
		c.serve(0, 1, 2)
		time.Sleep(20 * time.Second)
		if len(goodbyes) != 3 {
			t.Fatalf("got %d goodbyes", len(goodbyes))
		}
		toServer, err := c.server.Channel(c.ids[0].Public())
		if err != nil {
			t.Fatal(err)
		}
		c.network.SetTap(func(data []byte) {
			if typ, _, err := toServer.Open(data); err == nil && typ == wire.TypeRegister {
				registrations++
			}
		})
		replay := func(during time.Duration) {
			for range during / (300 * time.Millisecond) {
				c.network.Inject(serverAddr, netip.MustParseAddrPort("198.51.100.1:1000"), goodbyes[0])
				time.Sleep(300 * time.Millisecond)
			}
		}
		replay(time.Minute)
		if registrations > 3 {
			t.Errorf("old goodbyes caused %d registrations in a minute", registrations)
		}
		c.network.SetTap(nil)
		c.serve(0, 1)
		replay(3 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})
	})
}

// A relay may keep an answer that it should have delivered, and send it once it has
// been removed.
func TestLatePongFromRemovedRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.Symmetric, simnet.Symmetric, simnet.Open)
		c.serve(0, 1, 2)
		time.Sleep(20 * time.Second)
		c.want(0, paths{"n1": node.PathRelay, "n2": node.PathDirect})
		relay, err := c.ids[2].Channel(c.ids[1].Public())
		if err != nil {
			t.Fatal(err)
		}
		var kept [][]byte
		c.network.SetTap(func(data []byte) {
			if typ, body, err := relay.Open(data); err == nil && typ == wire.TypeRelay {
				if to, inner, ok := wire.ParseRelayBody(body); ok && to == c.ids[0].Public() {
					kept = append(kept, append([]byte(nil), inner...))
				}
			}
		})
		n0, n2 := netip.MustParseAddr("198.51.100.1"), netip.MustParseAddr("198.51.100.3")
		c.network.SetDrop(func(from, to netip.AddrPort) bool { return from.Addr() == n2 && to.Addr() == n0 })
		time.Sleep(time.Second)
		c.serve(0, 1)
		for len(c.nodes[0].Status().Peers) != 1 {
			time.Sleep(10 * time.Millisecond)
		}
		c.network.SetTap(nil)
		time.Sleep(50 * time.Millisecond)
		if len(kept) == 0 {
			t.Fatal("the relay got no answers")
		}
		for _, packet := range kept {
			for port := range uint16(10) {
				c.network.Inject(netip.AddrPortFrom(n2, 1000), netip.AddrPortFrom(n0, 1000+port), packet)
			}
		}
		time.Sleep(time.Second)
		c.want(0, paths{"n1": node.PathNone})
	})
}

// The record of a new member can overtake the list that contains it.
func TestNewMemberBeforeItsList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.Open, simnet.Open)
		fromServer, err := c.ids[0].Channel(c.server.Public())
		if err != nil {
			t.Fatal(err)
		}
		c.serve(0)
		time.Sleep(20 * time.Second)
		delay := 0
		c.network.SetTap(func(data []byte) {
			delay = 0
			if typ, _, err := fromServer.Open(data); err == nil && typ == wire.TypeRegistered {
				delay = 1
			}
		})
		c.network.SetLatency(func(_, _ netip.Addr) time.Duration { // called after the tap
			return time.Duration(10+20*delay) * time.Millisecond
		})
		c.serve(0, 1)
		time.Sleep(5 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})
	})
}

// A server that predates the member list must not make nodes drop everyone.
func TestServerWithoutMemberList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.PortRestricted)
		other, conn := identity(t), c.network.Host("203.0.113.1", simnet.Open)
		c.stop = func() { conn.Close() }
		channel, err := c.server.Channel(c.ids[0].Public())
		if err != nil {
			t.Fatal(err)
		}
		c.running.Go(func() {
			buf := make([]byte, wire.MaxPacket)
			for {
				length, from, err := conn.ReadFromUDPAddrPort(buf)
				if err != nil {
					return
				}
				_, body, err := channel.Open(buf[:length])
				var r wire.Register
				if err != nil || json.Unmarshal(body, &r) != nil {
					t.Error("cannot read the registration", err)
				}
				network := netip.MustParsePrefix("10.77.0.0/24")
				for typ, message := range map[wire.Type]any{
					wire.TypeRegistered: wire.Registered{Time: r.Time, Observed: from, Name: "n0", IP: netip.MustParseAddr("10.77.0.2"), Network: network},
					wire.TypePeer:       wire.Peer{Time: time.Now().UnixNano(), Key: other.Public(), Name: "old", IP: netip.MustParseAddr("10.77.0.9")},
				} {
					packet, err := channel.SealJSON(typ, message)
					if err != nil {
						t.Error(err)
					}
					conn.WriteToUDPAddrPort(packet, from)
				}
			}
		})
		time.Sleep(5 * time.Minute)
		c.want(0, paths{"old": node.PathNone})
		if !c.nodes[0].Status().Connected {
			t.Error("not connected to the server")
		}
	})
}
