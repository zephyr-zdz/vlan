package coord

import (
	"crypto/sha256"
	"log/slog"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

type gatewayFixture struct {
	*Server
	server *wire.Identity
	cfg    Config
	a, b   *wire.Channel
	recorder
}

func newGateway(t *testing.T) *gatewayFixture {
	id, a, b := newID(t), newID(t), newID(t)
	cfg := Config{Network: network, Nodes: []NodeConfig{
		{"gateway", a.Public(), netip.MustParseAddr("10.77.0.1")},
		{"target", b.Public(), netip.MustParseAddr("10.77.0.2")},
		{"other", newID(t).Public(), netip.MustParseAddr("10.77.0.3")},
	}, GatewayTargets: map[wire.Key][]wire.Key{a.Public(): {b.Public()}}}
	f := &gatewayFixture{server: id, cfg: cfg, a: channel(t, a, id.Public()), b: channel(t, b, id.Public())}
	f.restart(t)
	return f
}

func (f *gatewayFixture) restart(t *testing.T) {
	t.Helper()
	s, err := New(f.server, f.cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	f.Server = s
}

func (f *gatewayFixture) bind(t *testing.T, src netip.AddrPort, seq int64) wire.GatewayQuery {
	t.Helper()
	f.sent = nil
	f.handle(&f.recorder, src, register(t, f.a, seq))
	if len(f.sent) == 0 {
		t.Fatal("missing registration")
	}
	packet := f.sent[0].packet
	if typ, _, err := f.a.Open(packet); err != nil || typ != wire.TypeRegistered {
		t.Fatal("missing authenticated registration")
	}
	return wire.GatewayQuery{Challenge: [16]byte{byte(seq)}, Binding: sha256.Sum256(packet), Keys: []wire.Key{f.cfg.Nodes[1].PublicKey}}
}

func (f *gatewayFixture) silent(t *testing.T, src netip.AddrPort, packet []byte) {
	t.Helper()
	f.sent = nil
	f.handle(&f.recorder, src, packet)
	if len(f.sent) != 0 {
		t.Fatal("unexpected reply")
	}
}

func (f *gatewayFixture) ask(t *testing.T, src netip.AddrPort, q wire.GatewayQuery, want ...wire.GatewayAccess) []byte {
	t.Helper()
	f.sent = nil
	req := f.a.Seal(wire.TypeGatewayQuery, q.Body(nil))
	f.handle(&f.recorder, src, req)
	if len(f.sent) != 1 || f.sent[0].to != src || len(f.sent[0].packet) != len(req) {
		t.Fatal("expected one equal-size reply to registered source")
	}
	typ, b, err := f.a.Open(f.sent[0].packet)
	got, ok := q.ParseGrant(b, f.cfg.Nodes[0].IP, network)
	if err != nil || typ != wire.TypeGatewayGrant || !ok || !slices.Equal(got, want) {
		t.Fatal("wrong grant")
	}
	return b
}

func TestGatewayBinding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newGateway(t)
		v6 := netip.MustParseAddrPort("[2001:db8::1]:1")
		f.handle(&f.recorder, addrB, register(t, f.b, 1))
		q := f.bind(t, addrA, 1)
		other := f.bind(t, v6, 2)
		packet := f.a.Seal(wire.TypeGatewayQuery, q.Body(nil))
		f.silent(t, netip.AddrPortFrom(addrA.Addr(), 2), packet)
		f.silent(t, v6, packet)
		f.silent(t, addrB, f.b.Seal(wire.TypeGatewayQuery, q.Body(nil)))
		forged := f.b.Seal(wire.TypeGatewayQuery, q.Body(nil))
		copy(forged[4:36], packet[4:36])
		f.silent(t, addrA, forged)
		f.silent(t, addrA, f.a.Seal(wire.TypeGatewayQuery, q.Body(nil)[:48]))
		f.silent(t, addrA, f.a.Seal(wire.TypeGatewayGrant, q.Body(nil)))
		yes := wire.GatewayAccess{IP: f.cfg.Nodes[1].IP, Seconds: 15}
		reply := f.ask(t, addrA, q, yes)
		f.silent(t, v6, f.a.Seal(wire.TypeGatewayQuery, other.Body(nil)))
		time.Sleep(time.Second)
		f.ask(t, v6, other, yes)
		time.Sleep(time.Second)
		f.silent(t, addrA, packet)
		f.silent(t, addrA, f.a.Seal(wire.TypeGatewayQuery, q.Body(nil)))
		newer := f.bind(t, evil, 3)
		q.Challenge = newer.Challenge
		old := f.a.Seal(wire.TypeGatewayQuery, q.Body(nil))
		f.silent(t, addrA, old)
		f.silent(t, evil, old)
		newer.Challenge[0] = 1
		if _, ok := newer.ParseGrant(reply, f.cfg.Nodes[0].IP, network); ok {
			t.Fatal("prior reply matched new binding")
		}
		newer.Challenge[0] = 3
		f.ask(t, evil, newer, yes)
		time.Sleep(time.Second)
		other.Challenge[0] = 4
		f.ask(t, v6, other, yes)
		f.restart(t)
		stale := f.a.Seal(wire.TypeGatewayQuery, newer.Body(nil))
		f.silent(t, evil, stale)
		fresh := f.bind(t, evil, 3)
		f.silent(t, evil, stale)
		f.ask(t, evil, fresh, wire.GatewayAccess{})
	})
}

func TestGatewaySubsetAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newGateway(t)
		a, b, c := f.cfg.Nodes[0], f.cfg.Nodes[1], f.cfg.Nodes[2]
		twin := b.PublicKey
		twin[31] ^= 1
		// A previously pinned key shares a prefix with today's member.
		f.cfg.GatewayTargets[a.PublicKey] = []wire.Key{twin}
		f.restart(t)
		f.handle(&f.recorder, addrB, register(t, f.b, 1))
		q := f.bind(t, addrA, 1)
		q.Keys = append(q.Keys, twin, c.PublicKey)
		no := wire.GatewayAccess{}
		f.ask(t, addrA, q, no, no, no)
		f.cfg.GatewayTargets[a.PublicKey] = []wire.Key{b.PublicKey, c.PublicKey}
		f.restart(t)
		f.cfg.GatewayTargets[a.PublicKey][0] = twin // policy was copied
		f.handle(&f.recorder, addrB, register(t, f.b, 1))
		time.Sleep(20 * time.Second)
		fresh := f.bind(t, addrA, 2)
		fresh.Keys = q.Keys
		f.ask(t, addrA, fresh, wire.GatewayAccess{IP: b.IP, Seconds: 12}, no, no)
		time.Sleep(12 * time.Second)
		fresh.Challenge[0]++
		f.ask(t, addrA, fresh, no, no, no)
		f.handle(&f.recorder, addrB, register(t, f.b, 2))
		time.Sleep(18*time.Second + 500*time.Millisecond)
		fresh.Challenge[0]++
		f.ask(t, addrA, fresh, wire.GatewayAccess{IP: b.IP, Seconds: 1}, no, no)
		time.Sleep(time.Second)
		fresh.Challenge[0]++
		f.silent(t, addrA, f.a.Seal(wire.TypeGatewayQuery, fresh.Body(nil)))
	})
}

type shortWrite struct{ recorder }

func (w *shortWrite) WriteToUDPAddrPort(p []byte, to netip.AddrPort) (int, error) {
	n, err := w.recorder.WriteToUDPAddrPort(p, to)
	return n - 1, err
}

func TestGatewayFailedWriteAndDefault(t *testing.T) {
	f := newGateway(t)
	q := f.bind(t, addrA, 1)
	var w shortWrite
	f.handle(&w, addrA, register(t, f.a, 2))
	f.silent(t, addrA, f.a.Seal(wire.TypeGatewayQuery, q.Body(nil)))
	q.Binding = sha256.Sum256(w.sent[0].packet)
	f.silent(t, addrA, f.a.Seal(wire.TypeGatewayQuery, q.Body(nil)))
	f.cfg.GatewayTargets = nil
	f.restart(t)
	q = f.bind(t, addrA, 3)
	if f.gateways != nil || len(f.sent) != 1 {
		t.Fatal("default allocated gateway state or sent extra traffic")
	}
	f.silent(t, addrA, f.a.Seal(wire.TypeGatewayQuery, q.Body(nil)))
	from := f.members[f.cfg.Nodes[0].PublicKey]
	body := q.Body(nil)
	if n := testing.AllocsPerRun(100, func() { f.gatewayQuery(&f.recorder, from, addrA, body) }); n != 0 {
		t.Fatalf("disabled handler allocated %v", n)
	}
}

func TestGatewayPolicy(t *testing.T) {
	f := newGateway(t)
	a, b := f.cfg.Nodes[0].PublicKey, f.cfg.Nodes[1].PublicKey
	for _, policy := range []map[wire.Key][]wire.Key{
		{wire.Key{}: {b}}, {a: nil}, {a: {a}}, {a: {{}}}, {a: {b, b}}, {a: make([]wire.Key, 17)},
	} {
		f.cfg.GatewayTargets = policy
		if _, err := New(f.server, f.cfg, slog.New(slog.DiscardHandler)); err == nil {
			t.Fatal("accepted bad policy")
		}
	}
}

func TestGatewayAddressReuse(t *testing.T) {
	f := newGateway(t)
	f.handle(&f.recorder, addrB, register(t, f.b, 1))
	before := f.bind(t, addrA, 1)
	ip := f.cfg.Nodes[1].IP
	// Keep the name, address and gateway policy but replace the member.
	replacement := newID(t)
	f.cfg.Nodes[1].PublicKey = replacement.Public()
	f.restart(t)
	c := channel(t, replacement, f.server.Public())
	f.handle(&f.recorder, addrB, register(t, c, 1))
	after := f.bind(t, addrA, 2)
	after.Keys = append(before.Keys, replacement.Public())
	if f.members[replacement.Public()].IP != ip {
		t.Fatal("address was not reused")
	}
	f.ask(t, addrA, after, wire.GatewayAccess{}, wire.GatewayAccess{})
}
