package coord

import (
	"crypto/sha256"
	"encoding/json"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestMembershipRevision(t *testing.T) {
	f := newGateway(t)
	want := f.revision
	nodes := f.cfg.Nodes
	slices.Reverse(nodes)
	nodes[0].Name = "renamed"
	f.cfg.Relay = true
	f.cfg.GatewayTargets = nil
	f.restart(t)
	if f.revision != want || !f.keys.Contains(nodes[0].PublicKey) {
		t.Fatal("revision changed with order, display name or transport policy")
	}
	if membershipRevision(netip.MustParsePrefix("10.77.0.0/25"), nodes) == want ||
		membershipRevision(network, nodes[:2]) == want {
		t.Fatal("missed prefix or membership change")
	}
	nodes[0].IP, nodes[1].IP = nodes[1].IP, nodes[0].IP
	if membershipRevision(network, nodes) == want {
		t.Fatal("missed address swap")
	}
	nodes[0].IP, nodes[1].IP = nodes[1].IP, nodes[0].IP
	nodes[0].PublicKey[12] ^= 1
	if !f.keys.Contains(nodes[0].PublicKey) || membershipRevision(network, nodes) == want {
		t.Fatal("revision must distinguish keys sharing a compact prefix")
	}
}

func receiptRegister(t *testing.T, c *wire.Channel, seq int64) []byte {
	t.Helper()
	p, err := c.SealJSON(wire.TypeRegister, wire.Register{Time: seq, Receipt: true})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Simulate the report of a trusted member. Actual node application is separate.
func (f *gatewayFixture) receipt(t *testing.T, src netip.AddrPort, seq int64) []byte {
	t.Helper()
	f.sent = nil
	f.handle(&f.recorder, src, receiptRegister(t, f.a, seq))
	if len(f.sent) != 1 {
		t.Fatal("expected only Registered")
	}
	packet := f.sent[0].packet
	typ, body, err := f.a.Open(packet)
	var r wire.Registered
	if err != nil || typ != wire.TypeRegistered || json.Unmarshal(body, &r) != nil ||
		r.Time != seq || !slices.Equal(r.Members, f.keys) {
		t.Fatal("wrong registration response")
	}
	d := sha256.Sum256(packet)
	return f.a.Seal(wire.TypeMembershipReceipt, d[:])
}

func TestReceiptBinding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newGateway(t)
		m := f.members[f.cfg.Nodes[0].PublicKey]
		v6 := netip.MustParseAddrPort("[2001:db8::1]:1")
		old := f.receipt(t, addrA, 1)
		p := f.receipt(t, addrA, 2)
		d := sha256.Sum256(f.sent[0].packet)
		f.silent(t, addrA, old)
		f.silent(t, addrB, p)
		f.silent(t, addrA, f.b.Seal(wire.TypeMembershipReceipt, d[:]))
		f.silent(t, addrA, f.a.Seal(wire.TypeMembershipReceipt, d[:31]))
		f.silent(t, addrA, f.a.Seal(wire.TypeMembershipReceipt, append(d[:], 0)))
		f.silent(t, addrA, f.a.Seal(wire.TypeGatewayGrant, d[:]))
		bad := slices.Clone(p)
		bad[len(bad)-1] ^= 1
		f.silent(t, addrA, bad)
		q := f.receipt(t, v6, 4)
		f.silent(t, addrA, q)
		if !m.receipt.confirmed.IsZero() || m.receiptStatus(time.Now()) != "pending" {
			t.Fatal("accepted invalid receipt")
		}
		time.Sleep(time.Second)
		f.silent(t, v6, q)
		at := time.Now()
		time.Sleep(time.Second)
		f.silent(t, v6, q)
		f.silent(t, addrA, p)
		f.silent(t, addrA, f.receipt(t, addrA, 3))
		if m.receipt.confirmed != at || m.receiptStatus(time.Now()) != "applied" {
			t.Fatal("missing confirmation or refreshed by replay or reordered response")
		}
		p = f.receipt(t, addrA, 5)
		f.receipt(t, v6, 6) // lost on the return path
		f.silent(t, addrA, p)
		if m.receipt.confirmed != time.Now() {
			t.Fatal("lost the working return path")
		}
	})
}

func TestReceiptExpiryAndLegacy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newGateway(t)
		m := f.members[f.cfg.Nodes[0].PublicKey]
		check := func(want string) {
			t.Helper()
			if got := m.receiptStatus(time.Now()); got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		}
		check("offline")
		f.handle(&f.recorder, addrA, register(t, f.a, 1))
		check("unsupported")
		if f.Membership().Members[0].Reason != "no_capability" {
			t.Fatal("missing legacy reason")
		}
		p := f.receipt(t, addrA, 2)
		time.Sleep(32 * time.Second)
		f.silent(t, addrA, p)
		check("pending")
		p = f.receipt(t, addrA, 3)
		time.Sleep(31 * time.Second)
		f.silent(t, addrA, p)
		check("applied")
		row := f.Membership().Members[0]
		if row.LastReport != "compact" || !row.LastConfirmed.Equal(time.Now()) {
			t.Fatal(row)
		}
		time.Sleep(49 * time.Second)
		check("offline") // receipt did not extend registration
		p = f.receipt(t, addrA, 4)
		check("pending")
		if f.Membership().Members[0].LastConfirmed != row.LastConfirmed {
			t.Fatal("lost historical timestamp")
		}
		f.silent(t, addrA, p)
		time.Sleep(60 * time.Second)
		f.receipt(t, addrA, 5)
		check("applied")
		time.Sleep(20 * time.Second)
		check("pending")
		p = f.receipt(t, addrA, 6)
		f.handle(&f.recorder, addrA, register(t, f.a, 7))
		f.silent(t, addrA, p)
		check("unsupported")
	})
}

func TestReceiptRestartAndRemoval(t *testing.T) {
	f := newGateway(t)
	key := f.cfg.Nodes[0].PublicKey
	first := f.receipt(t, addrA, 1)
	f.silent(t, addrA, first)
	rev := f.revision
	f.restart(t)
	if f.revision != rev || f.members[key].receiptStatus(time.Now()) != "offline" {
		t.Fatal("restart must preserve revision but lose confirmations")
	}
	second := f.receipt(t, addrA, 1)
	f.silent(t, addrA, first)
	if f.members[key].receiptStatus(time.Now()) != "pending" {
		t.Fatal("old receipt accepted after identical registration")
	}
	f.cfg.Nodes = f.cfg.Nodes[:1]
	f.restart(t)
	f.silent(t, addrB, register(t, f.b, 2))
	latest := f.receipt(t, addrA, 2)
	f.silent(t, addrA, second)
	if f.revision == rev || len(f.members) != 1 || f.members[key].receiptStatus(time.Now()) != "pending" {
		t.Fatal("receipt survived removal during outage")
	}
	f.silent(t, addrA, latest)
	if f.members[key].receiptStatus(time.Now()) != "applied" {
		t.Fatal("missing confirmation after reconnect")
	}
}

func TestReceiptIncomplete(t *testing.T) {
	f := newGateway(t)
	m := f.members[f.cfg.Nodes[0].PublicKey]
	old := f.receipt(t, addrA, 1)
	var w shortWrite
	f.handle(&w, addrA, receiptRegister(t, f.a, 2))
	d := sha256.Sum256(w.sent[0].packet)
	f.silent(t, addrA, old)
	f.silent(t, addrA, f.a.Seal(wire.TypeMembershipReceipt, d[:]))
	if m.receiptStatus(time.Now()) != "pending" {
		t.Fatal("short write left an eligible response")
	}
	for i, keys := range []wire.Members{f.keys[:8], f.keys[:9], nil} {
		f.keys = keys
		f.silent(t, addrA, f.receipt(t, addrA, int64(3+i)))
		if m.receiptStatus(time.Now()) != "unsupported" {
			t.Fatal("accepted incomplete roster")
		}
	}
}

func (m *member) receiptStatus(now time.Time) string {
	return m.report.Load().status(1, now).State
}

func TestReceiptDelayedFallbackAfterExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newGateway(t)
		f.keys = nil // no complete roster fits
		f.receipt(t, addrA, 3)
		time.Sleep(onlineFor)
		v6 := netip.MustParseAddrPort("[2001:db8::1]:1")
		f.silent(t, v6, f.receipt(t, v6, 2))
		row := f.Membership().Members[0]
		if row.State != "unsupported" || row.Reason != "packet_limit" || !row.LastConfirmed.IsZero() {
			t.Fatal(row)
		}
	})
}
