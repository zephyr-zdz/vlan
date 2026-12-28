package coord

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

type sent struct {
	to     netip.AddrPort
	packet []byte
}

// recorder is a Conn that records writes; tests call handle directly.
type recorder struct {
	Conn
	sent []sent
}

func (r *recorder) WriteToUDPAddrPort(packet []byte, to netip.AddrPort) (int, error) {
	r.sent = append(r.sent, sent{to, packet})
	return len(packet), nil
}

func newID(t *testing.T) *wire.Identity {
	t.Helper()
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func channel(t *testing.T, id *wire.Identity, peer wire.Key) *wire.Channel {
	t.Helper()
	c, err := id.Channel(peer)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func register(t *testing.T, c *wire.Channel, time int64, endpoints ...netip.AddrPort) []byte {
	t.Helper()
	packet, err := c.SealJSON(wire.TypeRegister, wire.Register{Time: time, Endpoints: endpoints})
	if err != nil {
		t.Fatal(err)
	}
	return packet
}

var (
	network = netip.MustParsePrefix("10.77.0.0/24")
	addrA   = netip.MustParseAddrPort("198.51.100.1:1")
	addrB   = netip.MustParseAddrPort("198.51.100.2:2")
	evil    = netip.MustParseAddrPort("192.0.2.9:9")
)

func setup(t *testing.T) (s *Server, a, b *wire.Channel, keyB wire.Key) {
	t.Helper()
	server, ida, idb := newID(t), newID(t), newID(t)
	s, err := New(server, Config{Network: network, Relay: true, Nodes: []NodeConfig{
		{"a", ida.Public(), netip.MustParseAddr("10.77.0.2")},
		{"b", idb.Public(), netip.MustParseAddr("10.77.0.3")},
	}}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return s, channel(t, ida, server.Public()), channel(t, idb, server.Public()), idb.Public()
}

func TestIgnoresUnknownAndReplayedPackets(t *testing.T) {
	s, a, _, _ := setup(t)
	var conn recorder
	stranger := newID(t)
	var serverKey wire.Key
	first := register(t, a, 100)
	for _, m := range s.members {
		// Any member channel reveals the server key as the sender it seals with.
		serverKey, _ = wire.Sender(m.channel.Seal(wire.TypePeer, nil))
	}
	s.handle(&conn, evil, register(t, channel(t, stranger, serverKey), 1))
	s.handle(&conn, evil, []byte("garbage"))
	if len(conn.sent) != 0 {
		t.Fatal("answered an unknown sender")
	}

	s.handle(&conn, addrA, first)
	if len(conn.sent) != 1 || conn.sent[0].to != addrA {
		t.Fatalf("got %d answers", len(conn.sent))
	}
	s.handle(&conn, evil, first)
	if len(conn.sent) != 1 {
		t.Fatal("accepted a replayed registration")
	}
}

func TestIntroducesPeersAndRelays(t *testing.T) {
	s, a, b, keyB := setup(t)
	var conn recorder
	local := netip.MustParseAddrPort("192.168.1.5:1")
	multicast := netip.MustParseAddrPort("224.0.0.1:1")
	s.handle(&conn, addrA, register(t, a, 1, local, multicast))
	conn.sent = nil
	s.handle(&conn, addrB, register(t, b, 1))

	// b gets its acknowledgement and a's record; a gets b's record.
	if len(conn.sent) != 3 {
		t.Fatalf("got %d packets, want 3", len(conn.sent))
	}
	typ, body, err := b.Open(conn.sent[1].packet)
	if err != nil || typ != wire.TypePeer {
		t.Fatalf("got %v %v", typ, err)
	}
	var peer wire.Peer
	if err := json.Unmarshal(body, &peer); err != nil {
		t.Fatal(err)
	}
	if peer.Name != "a" || len(peer.Endpoints) != 2 || peer.Endpoints[0] != local || peer.Endpoints[1] != addrA {
		t.Fatalf("got %+v", peer)
	}

	conn.sent = nil
	fromA, fromB := a.Seal(wire.TypePing, nil), b.Seal(wire.TypePing, nil)
	s.handle(&conn, addrA, a.Seal(wire.TypeRelay, wire.RelayBody(keyB, fromB)))
	if len(conn.sent) != 0 {
		t.Fatal("relayed a packet that the sender did not seal")
	}
	s.handle(&conn, addrA, a.Seal(wire.TypeRelay, wire.RelayBody(keyB, fromA)))
	if len(conn.sent) != 1 || conn.sent[0].to != addrB {
		t.Fatalf("relayed %d packets", len(conn.sent))
	}
	typ, body, err = b.Open(conn.sent[0].packet)
	from, inner, ok := wire.ParseRelayBody(body)
	if err != nil || typ != wire.TypeRelayed || !ok || from != peer.Key || !bytes.Equal(inner, fromA) {
		t.Fatalf("got %v %v %q %v", typ, from, inner, err)
	}

	message := append([]byte{4}, make([]byte, 40)...)
	conn.sent = nil
	s.handle(&conn, addrA, a.SealTunnel(wire.TypeRelay, keyB, message))
	if len(conn.sent) != 1 || conn.sent[0].to != addrB {
		t.Fatalf("relayed %d tunnel packets", len(conn.sent))
	}
	typ, from, inner, ok = b.OpenTunnel(conn.sent[0].packet)
	if !ok || typ != wire.TypeRelayed || from != peer.Key || !bytes.Equal(inner, message) {
		t.Fatalf("got %v %v %x %v", typ, from, inner, ok)
	}

	conn.sent = nil
	s.relay = false
	s.handle(&conn, addrA, a.SealTunnel(wire.TypeRelay, keyB, message))
	s.handle(&conn, addrA, a.Seal(wire.TypeRelay, wire.RelayBody(keyB, fromA)))
	if len(conn.sent) != 0 {
		t.Fatal("relayed although relaying is off")
	}
}

func TestNATPoolObservations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, b, key := setup(t)
		var conn recorder
		s.handle(&conn, addrA, register(t, a, 1))
		var seq int64
		announce := func(src netip.AddrPort, changed bool) {
			t.Helper()
			time.Sleep(time.Millisecond)
			seq++
			conn.sent = nil
			s.handle(&conn, src, register(t, b, seq))
			if len(conn.sent) < 2 || conn.sent[0].to != src || conn.sent[1].to != src {
				t.Fatal("registration replies must go to the current address")
			}
			if (len(conn.sent) == 3) != changed || len(conn.sent) > 3 {
				t.Fatalf("registration %d: got %d packets, expected broadcast=%v", seq, len(conn.sent), changed)
			}
		}
		want := func(addrs ...netip.AddrPort) {
			t.Helper()
			if got := s.members[key].record().Endpoints; !slices.Equal(got, addrs) {
				t.Fatalf("got %v, want %v", got, addrs)
			}
		}
		alt := netip.MustParseAddrPort("198.51.100.3:2")
		v6 := netip.MustParseAddrPort("[2001:db8::2]:2")
		announce(addrB, true)
		announce(alt, true)
		announce(v6, true)
		for range 20 {
			announce(addrB, false)
			announce(alt, false)
			want(addrB, alt, v6)
		}
		third := netip.MustParseAddrPort("198.51.100.4:2")
		announce(third, true) // evict the least recently seen IPv4 address
		want(third, alt, v6)
		moved := netip.AddrPortFrom(third.Addr(), 88)
		announce(moved, true)
		want(moved, alt, v6)
		time.Sleep(50 * time.Second)
		s.handle(&conn, addrA, register(t, a, 2))
		announce(moved, false)
		time.Sleep(31 * time.Second)
		want(moved)           // fresh records omit expired observations
		announce(moved, true) // tell existing peers about the expiration once
		announce(moved, false)
	})
}

func TestDualStackRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, b, keyB := setup(t)
		var conn recorder
		s.handle(&conn, addrA, register(t, a, 1))
		v6 := netip.MustParseAddrPort("[2001:db8::2]:6000")
		var seq int64
		announce := func(src netip.AddrPort) {
			t.Helper()
			seq++
			conn.sent = nil
			s.handle(&conn, src, register(t, b, seq))
			// Both the acknowledgement and the peer list take the return path.
			if len(conn.sent) < 2 || conn.sent[0].to != src || conn.sent[1].to != src {
				t.Fatalf("missing reply to %v", src)
			}
		}
		check := func(want netip.AddrPort) {
			t.Helper()
			conn.sent = nil
			inner := a.Seal(wire.TypePing, nil)
			s.handle(&conn, addrA, a.Seal(wire.TypeRelay, wire.RelayBody(keyB, inner)))
			message := append([]byte{4}, make([]byte, 40)...)
			s.handle(&conn, addrA, a.SealTunnel(wire.TypeRelay, keyB, message))
			if len(conn.sent) != 2 {
				t.Fatalf("forwarded %d packets, want 2", len(conn.sent))
			}
			for _, p := range conn.sent {
				if p.to != want {
					t.Errorf("forwarded to %v, want %v", p.to, want)
				}
			}
		}

		announce(addrB)
		announce(v6)
		check(v6) // legacy node, no information about the return path
		seq++
		first, err := b.SealJSON(wire.TypeRegister, wire.Register{Time: seq, Preferred: true})
		if err != nil {
			t.Fatal(err)
		}
		s.handle(&conn, addrB, first)
		announce(v6)
		check(addrB)
		time.Sleep(25 * time.Second)
		announce(v6)
		check(addrB)
		rebound := netip.AddrPortFrom(addrB.Addr(), 6001)
		announce(rebound)
		check(rebound)
		time.Sleep(25 * time.Second)
		announce(v6)
		time.Sleep(6 * time.Second) // IPv4 has missed a registration
		check(v6)
		announce(rebound)
		check(v6)

		// New nodes can say which family actually delivered their replies.
		seq++
		preferred, err := b.SealJSON(wire.TypeRegister, wire.Register{Time: seq, Preferred: true})
		if err != nil {
			t.Fatal(err)
		}
		s.handle(&conn, rebound, preferred)
		announce(v6)
		check(rebound)
		s.handle(&conn, addrB, preferred) // stale registration cannot move the port
		check(rebound)

		time.Sleep(onlineFor)
		s.handle(&conn, addrA, register(t, a, 2))
		announce(v6)
		check(v6)
		announce(addrB)
		check(addrB)
	})
}

func TestDualStackDelayedPreference(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _, key := setup(t)
		m := s.members[key]
		var conn recorder
		v6 := netip.MustParseAddrPort("[2001:db8::2]:6000")
		s.register(&conn, m, addrB, wire.Register{Time: 2, Preferred: true}, nil)
		s.register(&conn, m, v6, wire.Register{Time: 1, Preferred: true}, nil)
		if got := m.relayTarget(); got != addrB {
			t.Errorf("delayed preference moved the relay to %s", got)
		}
		// A newer preference can move the relay. When both families miss
		// a cycle, a slightly later arrival is no evidence of recovery.
		s.register(&conn, m, v6, wire.Register{Time: 3, Preferred: true}, nil)
		time.Sleep(time.Millisecond)
		s.register(&conn, m, addrB, wire.Register{Time: 4}, nil)
		time.Sleep(relayFreshFor + time.Second)
		if got := m.relayTarget(); got != v6 {
			t.Errorf("fell back to an equally stale %s", got)
		}
		s.register(&conn, m, addrB, wire.Register{Time: 5}, nil)
		if got := m.relayTarget(); got != addrB {
			t.Errorf("ignored a fresh fallback and stayed on %s", got)
		}
	})
}

func TestNewRejectsBadMembership(t *testing.T) {
	id, k1, k2 := newID(t), newID(t).Public(), newID(t).Public()
	ip := netip.MustParseAddr
	similar := [2]wire.Key{k1, k1} // the same fingerprint
	similar[1][20] ^= 1
	tests := map[string][]NodeConfig{
		"duplicate name": {{"a", k1, ip("10.77.0.2")}, {"a", k2, ip("10.77.0.3")}},
		"duplicate ip":   {{"a", k1, ip("10.77.0.2")}, {"b", k2, ip("10.77.0.2")}},
		"duplicate key":  {{"a", k1, ip("10.77.0.2")}, {"b", k1, ip("10.77.0.3")}},
		"outside":        {{"a", k1, ip("10.78.0.2")}},
		"broadcast ip":   {{"a", k1, ip("10.77.0.255")}},
		"missing ip":     {{"a", k1, netip.Addr{}}},
		"similar key":    {{"a", similar[0], ip("10.77.0.2")}, {"b", similar[1], ip("10.77.0.3")}},
		"server key":     {{"a", id.Public(), ip("10.77.0.2")}},
		"zero key":       {{"a", wire.Key{}, ip("10.77.0.2")}},
	}
	for name, nodes := range tests {
		if _, err := New(id, Config{Network: network, Nodes: nodes}, slog.New(slog.DiscardHandler)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The largest network must still fit in one packet, with 48 bytes for IPv6 and UDP.
func TestMembersFitInOnePacket(t *testing.T) {
	id, node := newID(t), newID(t)
	name, large := strings.Repeat("<\"&", 21), netip.MustParsePrefix("100.100.100.0/24")
	nodes := []NodeConfig{{name, node.Public(), netip.MustParseAddr("100.100.100.254")}}
	for i := range wire.MaxMembers {
		nodes = append(nodes, NodeConfig{fmt.Sprint(i), newID(t).Public(), netip.AddrFrom4([4]byte{100, 100, 100, byte(i + 1)})})
	}
	log := slog.New(slog.DiscardHandler)
	s, err := New(id, Config{Network: large, Nodes: nodes[:wire.MaxMembers], Mailbox: "https://a.example/" + strings.Repeat("a", 102)}, log)
	if err != nil {
		t.Fatal(err)
	}
	c := channel(t, node, id.Public())
	var conn recorder
	long := netip.MustParseAddrPort("[2001:db8:1111:2222:3333:4444:5555:6666]:65535")
	seq := time.Now().UnixNano()
	s.handle(&conn, long, register(t, c, seq))
	if len(conn.sent) != 1 {
		t.Fatalf("got %d legacy responses", len(conn.sent))
	}
	legacy := len(conn.sent[0].packet)
	conn.sent = nil
	s.handle(&conn, long, receiptRegister(t, c, seq+1))
	if len(conn.sent) != 1 || len(conn.sent[0].packet) != legacy || legacy > 1280-48 {
		t.Fatal("expected one unchanged response within the IPv6 MTU")
	}
	t.Logf("sealed Registered with %d members: %d bytes with or without bare receipts", wire.MaxMembers, legacy)
	checked := func(server *Server, want bool) {
		t.Helper()
		req, err := c.SealJSON(wire.TypeRegister, wire.Register{Time: seq + 2, Checked: true})
		if err != nil {
			t.Fatal(err)
		}
		conn.sent = nil
		server.handle(&conn, long, req)
		if len(conn.sent) != 1 || len(conn.sent[0].packet) > 1280-48 {
			t.Fatal("unexpected size or extra packet")
		}
		_, body, err := c.Open(conn.sent[0].packet)
		var reply wire.RegisteredCheck
		if err != nil || json.Unmarshal(body, &reply) != nil || (len(reply.Check) == 12) != want || !slices.Equal(reply.Members, server.keys) {
			t.Fatal("incorrect extension or roster")
		}
		row := server.Membership().Members[0]
		if want && row.State != "pending" || !want && (row.State != "unsupported" || row.Reason != "packet_limit") {
			t.Fatal(row)
		}
		t.Logf("members %d, checked %t, %d bytes", len(server.members), want, len(conn.sent[0].packet))
	}
	checked(s, true)
	_, body, err := c.Open(conn.sent[0].packet)
	var r wire.Registered
	if err != nil || json.Unmarshal(body, &r) != nil {
		t.Fatal("cannot read the answer", err)
	}
	for i, n := range nodes {
		if r.Members.Contains(n.PublicKey) != (i < wire.MaxMembers) {
			t.Errorf("member %d is wrong in the list", i)
		}
	}
	// A longer escaped name fits the legacy packet but leaves no room for the extension.
	nodes[0].Name = strings.Repeat(`"`, 25) + strings.Repeat("a", 38)
	for _, count := range []int{70, 71} {
		other, err := New(id, Config{Network: large, Nodes: nodes[:count], Mailbox: s.mailbox}, log)
		if err != nil {
			t.Fatal(err)
		}
		checked(other, false)
	}
}

func TestReportsUnknownNodes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _, _ := setup(t)
		var log bytes.Buffer
		s.log = slog.New(slog.NewTextHandler(&log, nil))
		var serverKey wire.Key
		for _, m := range s.members {
			serverKey, _ = wire.Sender(m.channel.Seal(wire.TypePeer, nil))
		}
		stranger := newID(t)
		packet := register(t, channel(t, stranger, serverKey), 1)
		for range 5 {
			s.handle(&recorder{}, evil, packet)
		}
		if strings.Count(log.String(), "\n") != 1 || !strings.Contains(log.String(), stranger.Public().String()) {
			t.Errorf("log: %s", &log)
		}
		time.Sleep(unknownInterval)
		s.handle(&recorder{}, evil, packet)
		if strings.Count(log.String(), "\n") != 2 {
			t.Error("did not report again later")
		}
	})
}
