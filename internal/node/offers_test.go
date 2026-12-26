package node_test

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestOffers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		photos := []wire.Offer{{Name: "Photos", Port: 8080, Protocol: "https"}, {Name: "Game", Port: 7777, Protocol: "udp"}}
		var network simnet.Network
		nodes := startWith(t, options{offers: [][]wire.Offer{nil, photos}}, network.Host("203.0.113.1", simnet.Open), serverAddr,
			network.Host("198.51.100.1", simnet.PortRestricted), network.Host("198.51.100.2", simnet.PortRestricted))
		time.Sleep(10 * time.Second)
		if s := nodes[0].Status(); len(s.Offers) != 0 || !slices.Equal(s.Peers[0].Offers, photos) {
			t.Errorf("n0 sees %+v", s)
		}
		if s := nodes[1].Status(); !slices.Equal(s.Offers, photos) || len(s.Peers[0].Offers) != 0 {
			t.Errorf("n1 sees %+v", s)
		}
		// Nobody can use the services of a device that is gone.
		network.SetDrop(between)
		time.Sleep(time.Minute)
		if p := nodes[0].Status().Peers[0]; p.Path != node.PathNone || len(p.Offers) != 0 {
			t.Errorf("an unreachable peer still offers %+v", p)
		}
		network.SetDrop(nil)
		time.Sleep(2 * time.Minute)
		if p := nodes[0].Status().Peers[0]; !slices.Equal(p.Offers, photos) {
			t.Errorf("after an outage: %+v", p)
		}
	})
}
