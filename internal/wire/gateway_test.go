package wire

import (
	"bytes"
	"net/netip"
	"slices"
	"testing"
)

func TestGatewayPackets(t *testing.T) {
	for i, typ := range []Type{TypeRegister, TypeRegistered, TypePeer, TypeRelay, TypeRelayed, TypePing, TypePong, TypeGoodbye, TypeIntroduce, TypeIntroduced, TypeWhereabouts, TypeGatewayQuery, TypeGatewayGrant} {
		if int(typ) != i+1 {
			t.Fatalf("unexpected operation %d at index %d", typ, i)
		}
	}
	a, b, _, _ := pair(t)
	net := netip.MustParsePrefix("10.0.0.0/24")
	self := netip.MustParseAddr("10.0.0.1")
	q := GatewayQuery{Challenge: [16]byte{1}, Binding: [32]byte{2}}
	var access []GatewayAccess
	for i := range byte(16) {
		q.Keys = append(q.Keys, Key{31: i + 1})
		access = append(access, GatewayAccess{netip.AddrFrom4([4]byte{10, 0, 0, i + 2}), 15})
	}
	req := a.Seal(TypeGatewayQuery, q.Body(nil))
	typ, body, err := b.Open(req)
	got, ok := ParseGatewayQuery(body)
	if err != nil || typ != TypeGatewayQuery || !ok || !bytes.Equal(got.Body(nil), q.Body(nil)) {
		t.Fatal("query round trip")
	}
	reply := b.Seal(TypeGatewayGrant, got.Body(access))
	if len(req) != 706 || len(reply) != len(req) || len(reply)+48 > 1280 {
		t.Fatalf("encrypted sizes %d/%d", len(req), len(reply))
	}
	typ, body, err = a.Open(reply)
	grants, ok := q.ParseGrant(body, self, net)
	if err != nil || typ != TypeGatewayGrant || !ok || !slices.Equal(grants, access) {
		t.Fatal("grant round trip")
	}
	q.Keys = append(q.Keys, Key{17})
	if q.Body(nil) != nil {
		t.Fatal("oversize query")
	}
}

func TestGatewayRejectsMalformed(t *testing.T) {
	q := GatewayQuery{[16]byte{1}, [32]byte{2}, []Key{{1}, {2}}}
	self := netip.MustParseAddr("10.0.0.1")
	net := netip.MustParsePrefix("10.0.0.0/24")
	req := q.Body(nil)
	reply := q.Body([]GatewayAccess{{netip.MustParseAddr("10.0.0.2"), 1}, {}})
	reject := func(b []byte) {
		t.Helper()
		if _, ok := ParseGatewayQuery(b); ok {
			t.Fatal("accepted malformed query")
		}
		if _, ok := q.ParseGrant(b, self, net); ok {
			t.Fatal("accepted malformed grant")
		}
	}
	for i := range req {
		reject(req[:i])
		reject(reply[:i])
	}
	reject(append(req, 0))
	reject(append(reply, 0))
	reject(append([]byte{48: 17}, make([]byte, 17*37)...))
	// Empty challenge, binding, count or key, duplicate key and nonzero query padding.
	for i, v := range map[int]byte{0: 0, 16: 0, 48: 0, 49: 0, 86: 1, 85: 1} {
		b := bytes.Clone(req)
		b[i] = v
		reject(b)
	}
	// Wrong challenge, binding, count or key suffix, invalid addresses,
	// zero/overlong TTL, or a denial with nonzero TTL.
	for i, v := range map[int]byte{0: 3, 16: 3, 48: 1, 80: 9, 81: 11, 84: 1, 122: 1} {
		b := bytes.Clone(reply)
		b[i] = v
		reject(b)
	}
	for _, v := range []byte{0, 16} {
		b := bytes.Clone(reply)
		b[85] = v
		reject(b)
	}
	copy(reply[118:], reply[81:86])
	reject(reply)
}
