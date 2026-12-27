package node

import (
	"encoding/json"
	"log/slog"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

type relayRecorder struct {
	Conn
	writes int
}

func (r *relayRecorder) WriteToUDPAddrPort(b []byte, _ netip.AddrPort) (int, error) {
	r.writes++
	return len(b), nil
}

func relayFixture(t *testing.T) (*Node, *peer, *peer, *wire.Channel) {
	t.Helper()
	id := func() *wire.Identity {
		i, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	local, a, b := id(), id(), id()
	channel := func(from, to *wire.Identity) *wire.Channel {
		c, err := from.Channel(to.Public())
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	n := &Node{cfg: Config{Log: slog.New(slog.DiscardHandler), ServerKey: wire.Key{1}},
		conn: &relayRecorder{}, peers: map[wire.Key]*peer{}}
	for i, remote := range []*wire.Identity{a, b} {
		addr := netip.AddrPortFrom(netip.MustParseAddr("192.0.2.1"), uint16(1000+i))
		n.peers[remote.Public()] = &peer{info: wire.Peer{Key: remote.Public()}, channel: channel(local, remote),
			directAddr: addr, direct: path{lastPong: time.Now()}, active: route{addr: addr},
			probes: map[uint64]probe{}, relays: map[wire.Key]*path{}}
	}
	return n, n.peers[a.Public()], n.peers[b.Public()], channel(a, local)
}

func TestRelayForwardingPolicy(t *testing.T) {
	n, a, b, c := relayFixture(t)
	body := wire.RelayBody(b.info.Key, c.Seal(wire.TypePing, nil))
	message := make([]byte, 32)
	message[0] = 4
	frame := c.SealTunnel(wire.TypeRelay, b.info.Key, message)
	for _, refuse := range []bool{true, false} {
		n.cfg.NoRelay = refuse
		n.forward(a, body, time.Now())
		n.handleTunnelFrame(a.info.Key, frame)
		want := 2
		if refuse {
			want = 0
		}
		if got := n.conn.(*relayRecorder).writes; got != want {
			t.Fatalf("refuse %v: %d writes, want %d", refuse, got, want)
		}
	}
}

func TestRelayAnnouncements(t *testing.T) {
	n, a, b, c := relayFixture(t)
	now := time.Now()
	key := a.info.Key
	b.direct = path{}
	b.active = route{via: key}
	b.relays[key] = &path{lastPong: now, waiting: now.Add(-2 * time.Second)}
	b.probes[1] = probe{route: b.active, sent: now}
	for tx, age := range map[uint64]time.Duration{1: time.Second, 2: time.Second / 2, 3: 4 * time.Second, 4: time.Millisecond, 5: 0} {
		a.probes[tx] = probe{route: a.active, sent: now.Add(-age)}
	}
	answer := func(tx uint64, offer *bool, corrupt bool) {
		packet, err := c.SealJSON(wire.TypePong, wire.Pong{Tx: tx, Relay: offer})
		if err != nil {
			t.Fatal(err)
		}
		if corrupt {
			packet[len(packet)-1] ^= 1
		}
		n.handlePeer(key, a.active, packet)
	}
	answer(2, new(false), true)
	answer(99, new(false), false)
	answer(3, new(false), false)
	if a.relayWillingness(now) != nil || b.active.via != key {
		t.Fatal("accepted forged, unsolicited or expired refusal")
	}
	answer(2, new(false), false)
	answer(1, new(true), false)
	if a.canRelay(now) || len(b.relays) != 0 || len(b.probes) != 0 || b.active.kind() != PathNone {
		t.Fatal("withdrawn relay still usable")
	}
	expired := a.relayProbe.Add(pathTimeout)
	if a.relayWillingness(expired) != nil || !a.canRelay(expired) {
		t.Fatal("expired refusal should allow probing on a live hop")
	}
	answer(4, new(true), false)
	if offer := a.relayWillingness(now); offer == nil || !*offer {
		t.Fatal("missing resumption")
	}
	n.choose(b, now)
	if b.active.kind() != PathNone {
		t.Fatal("resumed without a new end-to-end measurement")
	}
	answer(5, nil, false)
	if a.relayWillingness(now) != nil || !a.canRelay(now) {
		t.Fatal("legacy relay not eligible")
	}
	b.relays[key] = &path{lastPong: now}
	n.choose(b, now)
	if b.active.via != key {
		t.Fatal("measured legacy relay not selected")
	}
	a.direct.lastPong = now.Add(-pathTimeout)
	b.relays[key].waiting = now.Add(-2 * time.Second)
	// A stale coordinator measurement cannot prove recovery during this outage.
	b.relays[n.cfg.ServerKey] = &path{lastPong: now.Add(-3 * time.Second), steady: now.Add(-time.Minute)}
	n.choose(b, now)
	if b.active.kind() != PathNone {
		t.Fatal("kept failing route through sleeping relay")
	}
}

// An older member answers with just the transaction ID. It must still receive
// an end-to-end probe, even if the previous version of that member refused.
func TestLegacyRelayProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, a, b, c := relayFixture(t)
		var network simnet.Network
		n.conn = network.Host("192.0.2.3", simnet.Open)
		legacy := network.Host(a.directAddr.Addr().String(), simnet.Open)
		a.relayOffer, a.relayProbe = new(false), time.Now().Add(-time.Second)
		n.ping(a, a.active, time.Now())
		var buf [1500]byte
		size, src, err := legacy.ReadFromUDPAddrPort(buf[:])
		if err != nil {
			t.Fatal(err)
		}
		kind, body, err := c.Open(buf[:size])
		var ping wire.Ping
		if err != nil || kind != wire.TypePing || json.Unmarshal(body, &ping) != nil {
			t.Fatal("expected direct ping")
		}
		reply, err := c.SealJSON(wire.TypePong, map[string]uint64{"tx": ping.Tx})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := legacy.WriteToUDPAddrPort(reply, src); err != nil {
			t.Fatal(err)
		}
		size, src, err = n.conn.ReadFromUDPAddrPort(buf[:])
		if err != nil {
			t.Fatal(err)
		}
		n.handle(src, buf[:size])
		n.maintain(b, time.Now())
		if a.relayWillingness(time.Now()) != nil || b.relays[a.info.Key] == nil {
			t.Fatal("legacy response did not enable probing")
		}
		size, _, err = legacy.ReadFromUDPAddrPort(buf[:])
		if err != nil {
			t.Fatal(err)
		}
		if kind, _, err := c.Open(buf[:size]); err != nil || kind != wire.TypeRelay {
			t.Fatal("expected a relay probe")
		}
	})
}
