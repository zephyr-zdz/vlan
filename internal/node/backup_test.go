package node_test

import (
	"fmt"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// serverDown stops the server.
func (c *club) serverDown() {
	c.stop()
	time.Sleep(time.Second)
}

func TestRestartWithoutServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.PortRestricted, simnet.PortRestricted)
		c.serve(0, 1)
		time.Sleep(20 * time.Second)
		c.serverDown()
		c.start(0, simnet.PortRestricted)
		time.Sleep(2 * time.Second)
		if c.nodes[0].Names() != nil {
			t.Error("used the saved state before the server had a chance to answer")
		}
		time.Sleep(time.Minute)
		c.want(0, paths{"n1": node.PathDirect})
		c.want(1, paths{"n0": node.PathDirect})
		if got := fmt.Sprint(c.nodes[0].Names()); got != "map[n0:10.77.0.2 n1:10.77.0.3]" {
			t.Errorf("names: %s", got)
		}
		if ip, network, peers := c.nodes[0].Members(); ip.String() != "10.77.0.2" || network.String() != "10.77.0.0/24" || len(peers) != 1 {
			t.Errorf("members: %v %v %v", ip, network, peers)
		}
		if c.nodes[0].Status().Connected {
			t.Error("reports a connection to the server")
		}
		// All devices restart, for example after a power failure.
		c.start(0, simnet.Open)
		c.start(1, simnet.PortRestricted)
		time.Sleep(time.Minute)
		c.want(0, paths{"n1": node.PathDirect})

		c.serve(0, 1)
		time.Sleep(5 * time.Second)
		if !c.nodes[0].Status().Connected {
			t.Error("did not return to the server")
		}
		c.want(0, paths{"n1": node.PathDirect})
	})
}

// A device that comes back with another address finds one peer, which introduces it to
// the other. Those two could not find each other, because neither is reachable first.
func TestIntroduction(t *testing.T) {
	for _, helper := range []bool{true, false} {
		t.Run(fmt.Sprint("helper ", helper), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newClub(t, simnet.PortRestricted, simnet.Open, simnet.PortRestricted)
				c.serve(0, 1, 2)
				time.Sleep(20 * time.Second)
				c.serverDown()
				if !helper {
					c.halt[1]()
				}
				time.Sleep(5 * time.Minute)
				c.ips[0] = "198.51.100.11"
				c.start(0, simnet.PortRestricted)
				time.Sleep(20 * time.Second)
				if helper {
					c.want(0, paths{"n1": node.PathDirect, "n2": node.PathDirect})
					c.want(2, paths{"n0": node.PathDirect, "n1": node.PathDirect})
					time.Sleep(10 * time.Second)
					// It remembers where the other one is now.
					for _, p := range c.saved[2].Load().Peers {
						if p.Name == "n0" && p.Endpoints[0].String() != "198.51.100.11:1000" {
							t.Errorf("remembers %v", p.Endpoints)
						}
					}
					return
				}
				time.Sleep(5 * time.Minute)
				c.want(0, paths{"n1": node.PathNone, "n2": node.PathNone})
			})
		})
	}
}

func TestSavedStateExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.Open, simnet.Open)
		c.serve(0, 1)
		time.Sleep(20 * time.Second)
		c.serverDown()

		c.halt[0]()
		time.Sleep(time.Second)
		saved := *c.saved[0].Load()
		saved.Time = time.Now().Add(-7*24*time.Hour + 5*time.Minute)
		c.saved[0].Store(&saved)
		c.start(0, simnet.Open)
		time.Sleep(time.Minute)
		c.want(0, paths{"n1": node.PathDirect})
		time.Sleep(5 * time.Minute)
		c.want(0, paths{}) // it became too old

		c.start(0, simnet.Open)
		time.Sleep(time.Minute)
		if c.want(0, paths{}); c.nodes[0].Names() != nil {
			t.Error("used a state that is too old")
		}
		c.serve(0, 1)
		time.Sleep(10 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})
	})
}

func TestSavedStateOfAnotherNetwork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.Open, simnet.Open)
		c.serve(0, 1)
		time.Sleep(20 * time.Second)
		c.serverDown()
		c.halt[0]()
		time.Sleep(time.Second)
		good := *c.saved[0].Load()
		for name, change := range map[string]func(*node.State){
			"server":  func(s *node.State) { s.Server = identity(t).Public() },
			"node":    func(s *node.State) { s.Node = identity(t).Public() },
			"network": func(s *node.State) { s.Self.Network = netip.MustParsePrefix("0.0.0.0/0") },
			"address": func(s *node.State) { s.Self.IP = netip.MustParseAddr("10.78.0.2") },
			"empty":   func(s *node.State) { *s = node.State{} },
		} {
			bad := good
			change(&bad)
			c.saved[0].Store(&bad)
			c.start(0, simnet.Open)
			time.Sleep(10 * time.Second)
			if c.nodes[0].Names() != nil {
				t.Errorf("%s: used the state", name)
			}
		}
	})
}

// The server has the last word on a remembered member.
func TestRememberedMemberWasRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.Open, simnet.Open, simnet.Open)
		c.serve(0, 1, 2)
		time.Sleep(20 * time.Second)
		c.serverDown()
		c.start(0, simnet.Open)
		time.Sleep(time.Minute)
		c.want(0, paths{"n1": node.PathDirect, "n2": node.PathDirect})
		c.serve(0, 1)
		time.Sleep(5 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})
		time.Sleep(15 * time.Second)
		if s := c.saved[0].Load(); len(s.Peers) != 1 || s.Self.Members.Contains(c.ids[2].Public()) {
			t.Errorf("still remembers the removed member: %+v", s)
		}
	})
}

// A peer can point to other addresses of a member, but not bring in a stranger.
func TestIntroductionOfStranger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.Open, simnet.Open)
		c.serve(0, 1)
		time.Sleep(20 * time.Second)
		channel, err := c.ids[1].Channel(c.ids[0].Public())
		if err != nil {
			t.Fatal(err)
		}
		stranger := identity(t).Public()
		for _, key := range []wire.Key{stranger, c.ids[0].Public(), c.ids[1].Public(), c.server.Public(), {}} {
			packet, err := channel.SealJSON(wire.TypeIntroduced, wire.Introduced{Key: key, Endpoints: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:9")}})
			if err != nil {
				t.Fatal(err)
			}
			c.network.Inject(netip.MustParseAddrPort("198.51.100.2:1000"), netip.MustParseAddrPort("198.51.100.1:1000"), packet)
		}
		time.Sleep(time.Second)
		c.want(0, paths{"n1": node.PathDirect})
	})
}

func TestIntroductionFitsInOnePacket(t *testing.T) {
	id, other := identity(t), identity(t).Public()
	channel, err := id.Channel(other)
	if err != nil {
		t.Fatal(err)
	}
	long := netip.MustParseAddrPort("[2001:db8:1111:2222:3333:4444:5555:6666]:65535")
	r := wire.Introduced{Key: other}
	for range 16 {
		r.Endpoints = append(r.Endpoints, long)
	}
	packet, err := channel.SealJSON(wire.TypeIntroduced, r)
	if err != nil || len(packet) > 1280-48 {
		t.Errorf("%d bytes, %v", len(packet), err)
	}
}

func TestSaveAfterStorageRecovery(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(fmt.Sprintf("shutdown=%v", shutdown), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newClub(t, simnet.Open, simnet.Open)
				c.serve(0, 1)
				time.Sleep(20 * time.Second)
				if got := c.saved[0].Load(); got == nil || len(got.Peers) != 1 {
					t.Fatalf("initial state: %v", got)
				}
				c.storageDown.Store(true)
				c.serve(0)
				time.Sleep(time.Minute)
				c.want(0, paths{})
				c.serverDown()
				c.storageDown.Store(false)
				if !shutdown {
					time.Sleep(2 * time.Minute)
					if got := c.saved[0].Load(); len(got.Peers) != 0 {
						t.Fatal("periodic retry did not save removal")
					}
				}
				c.start(0, simnet.Open)
				time.Sleep(10 * time.Second)
				if got := fmt.Sprint(c.nodes[0].Names()); got != "map[n0:10.77.0.2]" {
					t.Fatalf("restored %s", got)
				}
			})
		})
	}
}
