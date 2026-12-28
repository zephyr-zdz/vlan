package coord

import (
	"crypto/sha256"
	"log/slog"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

type wakeFixture struct {
	*Server
	recorder
	id     *wire.Identity
	cfg    Config
	party  wire.WakeParties
	ch     [3]*wire.Channel
	addr   [3]netip.AddrPort
	digest [3][32]byte
}

func (f *wakeFixture) restart(t *testing.T) {
	t.Helper()
	s, err := New(f.id, f.cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	f.Server = s
}

func newWake(t *testing.T) *wakeFixture {
	t.Helper()
	f := &wakeFixture{id: newID(t), addr: [3]netip.AddrPort{addrA, addrB, evil}}
	f.cfg.Network = network
	for i, name := range []string{"requester", "helper", "target"} {
		id := newID(t)
		f.cfg.Nodes = append(f.cfg.Nodes, NodeConfig{name, id.Public(), netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 1)})})
		f.ch[i] = channel(t, id, f.id.Public())
	}
	f.party = wire.WakeParties{Requester: f.cfg.Nodes[0].PublicKey, Helper: f.cfg.Nodes[1].PublicKey, Target: f.cfg.Nodes[2].PublicKey}
	f.cfg.WakeRules = []wire.WakeParties{f.party}
	f.restart(t)
	return f
}

// Return the checked receipt separately to test a late or missing report.
func (f *wakeFixture) registerWake(t *testing.T, i int, seq int64) []byte {
	t.Helper()
	packet, err := f.ch[i].SealJSON(wire.TypeRegister, wire.Register{Time: seq, Checked: true})
	if err != nil {
		t.Fatal(err)
	}
	f.sent = nil
	f.handle(&f.recorder, f.addr[i], packet)
	if len(f.sent) == 0 {
		t.Fatal("missing registration")
	}
	p := f.sent[0].packet
	if typ, _, err := f.ch[i].Open(p); err != nil || typ != wire.TypeRegistered {
		t.Fatal("wrong response")
	}
	f.digest[i] = sha256.Sum256(p)
	return f.ch[i].Seal(wire.TypeMembershipReceipt, wire.CheckedReceipt(f.digest[i], f.roster))
}

func (f *wakeFixture) bind(t *testing.T, i int, seq int64) {
	t.Helper()
	f.handle(&f.recorder, f.addr[i], f.registerWake(t, i, seq))
}

func (f *wakeFixture) step(t *testing.T, i int, typ wire.Type, w wire.Wake, want wire.Type) wire.Wake {
	t.Helper()
	f.sent = nil
	f.handle(&f.recorder, f.addr[i], f.ch[i].Seal(typ, w.Body()))
	if want == 0 {
		if len(f.sent) != 0 {
			t.Fatalf("unexpected reply to %d", typ)
		}
		return wire.Wake{}
	}
	if len(f.sent) != 1 || f.sent[0].to != f.addr[i] {
		t.Fatalf("missing reply to %d", typ)
	}
	got, body, err := f.ch[i].Open(f.sent[0].packet)
	reply, ok := wire.ParseWake(body)
	if err != nil || got != want || !ok {
		t.Fatalf("bad reply to %d", typ)
	}
	switch want {
	case wire.TypeWakeChallenge:
		if reply.Ticket == [16]byte{} {
			t.Fatal("empty ticket")
		}
		w.Ticket = reply.Ticket
	case wire.TypeWakePermit:
		if reply.Permit == [16]byte{} {
			t.Fatal("empty permit")
		}
		w.Permit = reply.Permit
	}
	if w != reply {
		t.Fatal("uncorrelated reply")
	}
	return reply
}

func (f *wakeFixture) begin() wire.Wake {
	return wire.Wake{WakeParties: f.party, Binding: f.digest[0], Request: [16]byte{1}}
}

func (f *wakeFixture) ready(t *testing.T) wire.Wake {
	t.Helper()
	f.bind(t, 0, 1)
	f.bind(t, 1, 1)
	challenge := f.step(t, 0, wire.TypeWakeBegin, f.begin(), wire.TypeWakeChallenge)
	f.step(t, 0, wire.TypeWakeBegin, f.begin(), 0)
	q := f.step(t, 0, wire.TypeWakeConfirm, challenge, wire.TypeWakeReady)
	f.step(t, 0, wire.TypeWakeConfirm, challenge, 0)
	q.Binding, q.Nonce = f.digest[1], [16]byte{2}
	return q
}

func TestWakeObservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newWake(t)
		q := f.ready(t) // sleeping target has never registered
		p := f.step(t, 1, wire.TypeWakeRedeem, q, wire.TypeWakePermit)
		f.step(t, 1, wire.TypeWakeRedeem, q, 0)
		check := f.begin()
		check.Ticket, check.Nonce, check.Permit = q.Ticket, [16]byte{3}, p.Permit
		f.step(t, 0, wire.TypeWakeCheck, check, 0)
		late := f.registerWake(t, 2, 10)
		f.step(t, 1, wire.TypeWakeSent, q, 0)
		f.step(t, 0, wire.TypeWakeSent, p, 0)
		f.step(t, 2, wire.TypeWakeSent, p, 0)
		if f.wake.rules[f.party].phase != wire.TypeWakePermit {
			t.Fatal("wrong sender consumed permit")
		}
		f.step(t, 1, wire.TypeWakeSent, p, 0)
		time.Sleep(time.Second)
		f.handle(&f.recorder, evil, late)
		f.step(t, 0, wire.TypeWakeCheck, check, 0)
		time.Sleep(33 * time.Second)
		f.bind(t, 0, 2)
		f.bind(t, 1, 2)
		// The cooldown has passed and both observers have new bindings.
		// A new Begin must still leave the live observation untouched.
		f.step(t, 0, wire.TypeWakeBegin, f.begin(), 0)
		check.Binding = f.digest[0]
		check.Nonce[0]++
		report := f.registerWake(t, 2, 11)
		f.step(t, 0, wire.TypeWakeCheck, check, 0)
		f.handle(&f.recorder, evil, report)
		time.Sleep(time.Second)
		f.step(t, 0, wire.TypeWakeCheck, check, 0) // consumed before receipt
		check.Nonce[0]++
		wrong := check
		wrong.Ticket[1] ^= 1
		f.step(t, 0, wire.TypeWakeCheck, wrong, 0)
		f.step(t, 1, wire.TypeWakeCheck, check, 0)
		f.step(t, 0, wire.TypeWakeCheck, check, wire.TypeWakeObserved)
		f.step(t, 0, wire.TypeWakeCheck, check, 0)
	})
}

func TestWakeExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newWake(t)
		q := f.ready(t)
		time.Sleep(wakeWindow)
		f.step(t, 1, wire.TypeWakeRedeem, q, 0)
		time.Sleep(6 * time.Second)
		f.step(t, 0, wire.TypeWakeBegin, f.begin(), 0)
		f.bind(t, 0, 2)
		ch := f.step(t, 0, wire.TypeWakeBegin, f.begin(), wire.TypeWakeChallenge)
		f.bind(t, 1, 2)
		f.step(t, 0, wire.TypeWakeConfirm, ch, 0)
		time.Sleep(32 * time.Second)
		f.bind(t, 0, 3)
		f.step(t, 0, wire.TypeWakeBegin, f.begin(), 0)

		f = newWake(t)
		q = f.ready(t)
		p := f.step(t, 1, wire.TypeWakeRedeem, q, wire.TypeWakePermit)
		f.step(t, 1, wire.TypeWakeSent, p, 0)
		time.Sleep(wakeWatch)
		f.bind(t, 0, 2)
		f.bind(t, 1, 2)
		f.bind(t, 2, 1)
		q.Binding, q.Permit = f.digest[0], p.Permit
		f.step(t, 0, wire.TypeWakeCheck, q, 0)
	})
}

func TestWakeAuthority(t *testing.T) {
	f := newWake(t)
	f.bind(t, 0, 1)
	f.step(t, 0, wire.TypeWakeBegin, f.begin(), 0)
	f.handle(&f.recorder, addrB, receiptRegister(t, f.ch[1], 1))
	d := sha256.Sum256(f.sent[0].packet)
	f.handle(&f.recorder, addrB, f.ch[1].Seal(wire.TypeMembershipReceipt, d[:]))
	f.step(t, 0, wire.TypeWakeBegin, f.begin(), 0)
	report := f.registerWake(t, 1, 2)
	f.step(t, 0, wire.TypeWakeBegin, f.begin(), 0)
	f.handle(&f.recorder, addrB, report)
	begin := f.begin()
	for _, edit := range []func(*wire.Wake){
		func(w *wire.Wake) { w.Requester[31] ^= 1 },
		func(w *wire.Wake) { w.Helper[31] ^= 1 },
		func(w *wire.Wake) { w.Target[31] ^= 1 },
		func(w *wire.Wake) { w.Binding[0] ^= 1 },
		func(w *wire.Wake) { w.Request = [16]byte{} },
		func(w *wire.Wake) { w.Permit[0] = 1 },
	} {
		bad := begin
		edit(&bad)
		f.step(t, 0, wire.TypeWakeBegin, bad, 0)
	}
	f.step(t, 0, wire.TypeGatewayQuery, begin, 0)
	f.step(t, 0, wire.TypeWakePermit, begin, 0)
	f.step(t, 1, wire.TypeWakeBegin, begin, 0)
	f.step(t, 2, wire.TypeWakeBegin, begin, 0)
	forged := f.ch[1].Seal(wire.TypeWakeBegin, begin.Body())
	copy(forged[4:36], f.party.Requester[:])
	f.handle(&f.recorder, addrA, forged)
	f.handle(&f.recorder, addrB, f.ch[0].Seal(wire.TypeWakeBegin, begin.Body()))
	f.handle(&f.recorder, addrA, f.ch[0].Seal(wire.TypeRelayed, wire.RelayBody(f.party.Helper, begin.Body())))
	if len(f.sent) != 0 {
		t.Fatal("accepted wrong identity or source")
	}
	ch := f.step(t, 0, wire.TypeWakeBegin, begin, wire.TypeWakeChallenge)
	bad := ch
	bad.Ticket[0] ^= 1
	f.step(t, 0, wire.TypeWakeConfirm, bad, 0)
	f.step(t, 0, wire.TypeWakeConfirm, ch, wire.TypeWakeReady)
	ch.Binding, ch.Nonce = f.digest[1], [16]byte{1}
	f.bind(t, 0, 2)
	f.step(t, 1, wire.TypeWakeRedeem, ch, 0)
}

func TestWakeRestartAndRevocation(t *testing.T) {
	f := newWake(t)
	q := f.ready(t)
	old := f.begin()
	f.restart(t)
	f.bind(t, 0, 1)
	f.bind(t, 1, 1)
	f.step(t, 0, wire.TypeWakeBegin, old, 0)
	q.Binding = f.digest[1]
	f.step(t, 1, wire.TypeWakeRedeem, q, 0)
	ch := f.step(t, 0, wire.TypeWakeBegin, f.begin(), wire.TypeWakeChallenge)
	if ch.Ticket == q.Ticket {
		t.Fatal("ticket reused")
	}
	stale := ch
	stale.Ticket = q.Ticket
	f.step(t, 0, wire.TypeWakeConfirm, stale, 0)
	f.step(t, 0, wire.TypeWakeConfirm, ch, wire.TypeWakeReady)
	f.step(t, 1, wire.TypeWakeRedeem, q, 0)
	q.Ticket = ch.Ticket
	var short shortWrite
	f.handle(&short, addrB, f.ch[1].Seal(wire.TypeWakeRedeem, q.Body()))
	if len(short.sent) != 1 {
		t.Fatal("missing permit attempt")
	}
	f.step(t, 1, wire.TypeWakeRedeem, q, 0)
	f.cfg.WakeRules = nil
	f.restart(t)
	if f.wake != nil {
		t.Fatal("allocated disabled policy")
	}
	f.bind(t, 0, 2)
	f.bind(t, 1, 2)
	f.step(t, 0, wire.TypeWakeBegin, f.begin(), 0)
	f.step(t, 1, wire.TypeWakeRedeem, q, 0)

	f.cfg.WakeRules = []wire.WakeParties{f.party}
	f.cfg.Nodes[2].PublicKey = newID(t).Public()
	if _, err := New(f.id, f.cfg, f.log); err == nil {
		t.Fatal("accepted rotated key")
	}
	f.cfg.Nodes = f.cfg.Nodes[:2]
	if _, err := New(f.id, f.cfg, f.log); err == nil {
		t.Fatal("accepted removed target")
	}
}

func TestWakeLimits(t *testing.T) {
	f := newWake(t)
	r := f.party
	bad := r
	bad.Helper = r.Requester
	for _, rules := range [][]wire.WakeParties{{bad}, {r, r}, make([]wire.WakeParties, maxWakeRules+1)} {
		f.cfg.WakeRules = rules
		if _, err := New(f.id, f.cfg, f.log); err == nil {
			t.Fatal("accepted invalid rules")
		}
	}
	// Even with the same sequence, the other family's receipt must
	// never satisfy a pending binding.
	f.bind(t, 0, 1)
	first := f.registerWake(t, 1, 1)
	f.addr[1] = netip.MustParseAddrPort("[2001:db8::2]:2")
	f.registerWake(t, 1, 1)
	f.handle(&f.recorder, addrB, first)
	f.step(t, 0, wire.TypeWakeBegin, f.begin(), 0)
	f.bind(t, 1, 2)
	f.step(t, 0, wire.TypeWakeBegin, f.begin(), wire.TypeWakeChallenge)
	f.bind(t, 0, 2)
	f.step(t, 0, wire.TypeWakeBegin, f.begin(), 0)
}
