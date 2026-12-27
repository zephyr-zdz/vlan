package node

import (
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

type probeCounter struct {
	Conn
	destinations []netip.AddrPort
}

func (c *probeCounter) WriteToUDPAddrPort(data []byte, to netip.AddrPort) (int, error) {
	c.destinations = append(c.destinations, to)
	return len(data), nil
}

func TestNATPoolOnHealthyDirectPath(t *testing.T) {
	synctest.Test(t, testNATPoolOnHealthyDirectPath)
}

func testNATPoolOnHealthyDirectPath(t *testing.T) {
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	remote, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	channel, err := id.Channel(remote.Public())
	if err != nil {
		t.Fatal(err)
	}
	addr := netip.MustParseAddrPort("[2001:db8::1]:1234")
	extra := netip.MustParseAddrPort("192.0.2.1:1234")
	known := []netip.AddrPort{addr}
	for i := range 12 {
		known = append(known, netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 0, byte(i + 1)}), 1234))
	}
	now := time.Now()
	p := &peer{
		info: wire.Peer{Time: 1, Key: remote.Public(), Endpoints: known}, infoAt: now,
		channel: channel, probes: map[uint64]probe{}, directAddr: addr, active: route{addr: addr},
		direct: path{lastPing: now, lastPong: now},
	}
	var conn probeCounter
	n := Node{cfg: Config{Identity: id}, conn: &conn, self: wire.Registered{Time: 1}, peers: map[wire.Key]*peer{remote.Public(): p}}
	update := p.info
	update.Time++
	update.Endpoints = slices.Concat(known, []netip.AddrPort{extra})
	n.handlePeerInfo(update)
	for range punchFor / punchPing {
		time.Sleep(punchPing)
		at := time.Now()
		// A healthy peer keeps answering its ordinary keepalives. Count
		// only the extra probes caused by the new candidate list.
		p.direct.lastPing, p.direct.lastPong, p.direct.waiting = at, at, time.Time{}
		n.maintain(p, at)
	}
	if !slices.Equal(conn.destinations, []netip.AddrPort{extra}) {
		t.Fatalf("sent %d probes for one new address on a healthy path", len(conn.destinations))
	}
	conn.destinations = nil
	update.Time++
	update.Endpoints = slices.Concat([]netip.AddrPort{extra}, known)
	n.handlePeerInfo(update)
	if len(conn.destinations) != 0 {
		t.Fatal("reordering known candidates triggered more probes")
	}
	p.direct, p.active = path{}, route{}
	update.Time++
	update.Endpoints = known
	n.handlePeerInfo(update)
	if !slices.Equal(conn.destinations, known) {
		t.Fatalf("without a direct path probed %d of %d addresses", len(conn.destinations), len(known))
	}
}
