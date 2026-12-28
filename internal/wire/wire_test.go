package wire

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"testing"
)

func pair(t *testing.T) (a, b *Channel, ida, idb *Identity) {
	t.Helper()
	var err error
	if ida, err = NewIdentity(); err != nil {
		t.Fatal(err)
	}
	if idb, err = NewIdentity(); err != nil {
		t.Fatal(err)
	}
	if a, err = ida.Channel(idb.Public()); err != nil {
		t.Fatal(err)
	}
	if b, err = idb.Channel(ida.Public()); err != nil {
		t.Fatal(err)
	}
	return a, b, ida, idb
}

func TestSealOpen(t *testing.T) {
	a, b, _, _ := pair(t)
	typ, body, err := b.Open(a.Seal(TypePing, []byte("hello")))
	if err != nil || typ != TypePing || !bytes.Equal(body, []byte("hello")) {
		t.Fatalf("got %v %q %v", typ, body, err)
	}
}

func TestOpenRejectsAnyModifiedByte(t *testing.T) {
	a, b, _, _ := pair(t)
	packet := a.Seal(TypePing, []byte("hello"))
	for i := range packet {
		bad := bytes.Clone(packet)
		bad[i] ^= 1
		if _, _, err := b.Open(bad); err == nil {
			t.Fatalf("accepted a packet with byte %d modified", i)
		}
	}
	for n := range packet {
		if _, _, err := b.Open(packet[:n]); err == nil {
			t.Fatalf("accepted a packet truncated to %d bytes", n)
		}
	}
}

func TestOpenRejectsReflectionAndWrongRecipient(t *testing.T) {
	a, _, ida, _ := pair(t)
	packet := a.Seal(TypePing, nil)

	// Rewrite the sender so that only the direction-specific key can catch it.
	reflected := bytes.Clone(packet)
	copy(reflected[len(magic):], a.peer[:])
	if _, _, err := a.Open(reflected); err == nil {
		t.Fatal("accepted a reflected packet")
	}

	other, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	c, err := other.Channel(ida.Public())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Open(packet); err == nil {
		t.Fatal("a third party opened the packet")
	}
}

func TestIdentityRoundTrip(t *testing.T) {
	_, _, id, _ := pair(t)
	got, err := ParseIdentity(id.EncodePrivate() + "\n")
	if err != nil || got.Public() != id.Public() {
		t.Fatalf("got %v, %v", got, err)
	}
	var key Key
	text, _ := id.Public().MarshalText()
	if err := key.UnmarshalText(text); err != nil || key != id.Public() {
		t.Fatalf("got %v, %v", key, err)
	}
	if err := key.UnmarshalText([]byte("c2hvcnQ=")); err == nil {
		t.Fatal("accepted a short key")
	}
}

func TestChannelRejectsLowOrderKey(t *testing.T) {
	_, _, id, _ := pair(t)
	if _, err := id.Channel(Key{}); err == nil {
		t.Fatal("accepted the all-zero public key")
	}
}

func TestTunnelFrame(t *testing.T) {
	a, b, ida, _ := pair(t)
	message := append([]byte{4, 0, 0, 0}, make([]byte, 60)...)
	other := Key{7}
	for _, want := range []Type{TypeRelay, TypeRelayed} {
		frame := a.SealTunnel(want, other, message)
		if sender, ok := TunnelSender(frame); !ok || sender != ida.Public() {
			t.Fatalf("got sender %v %v", sender, ok)
		}
		typ, gotOther, got, ok := b.OpenTunnel(frame)
		if !ok || typ != want || gotOther != other || !bytes.Equal(got, message) {
			t.Fatalf("got %v %v %x %v", typ, gotOther, got, ok)
		}
		if _, _, _, ok := a.OpenTunnel(frame); ok {
			t.Fatal("accepted a reflected frame")
		}
		for i := range frame {
			bad := bytes.Clone(frame)
			bad[i] ^= 1
			if _, _, _, ok := b.OpenTunnel(bad); ok {
				t.Fatalf("accepted a frame with byte %d modified", i)
			}
			if _, _, _, ok := b.OpenTunnel(frame[:i]); ok {
				t.Fatalf("accepted a frame truncated to %d bytes", i)
			}
		}
	}
	if _, _, _, ok := b.OpenTunnel(a.SealTunnel(TypeRelay, other, make([]byte, 64))); ok {
		t.Fatal("accepted a message that is not WireGuard")
	}
	if IsTunnel(a.Seal(TypePing, nil)) {
		t.Fatal("a control packet looks like WireGuard")
	}
}

func TestCheckNetwork(t *testing.T) {
	for network, valid := range map[string]bool{
		"10.77.0.0/24": true, "10.0.0.0/8": true, "172.20.0.0/16": true, "192.168.7.0/24": true, "100.64.0.0/10": true,
		"0.0.0.0/0": false, "10.0.0.0/7": false, "8.8.8.0/24": false, "10.77.0.1/24": false, "10.77.0.0/31": false,
		"fd00::/64": false, "172.0.0.0/8": false,
	} {
		if err := CheckNetwork(netip.MustParsePrefix(network)); (err == nil) != valid {
			t.Errorf("%s: %v", network, err)
		}
	}
	if CheckNetwork(netip.Prefix{}) == nil {
		t.Error("accepted no network")
	}
	if got := Broadcast(netip.MustParsePrefix("10.77.4.0/22")); got != netip.MustParseAddr("10.77.7.255") {
		t.Errorf("got broadcast address %v", got)
	}
}

func TestReceiptCompatibility(t *testing.T) {
	a, b, _, _ := pair(t)
	r := Register{Time: 1234567890123456789, Preferred: true}
	for i := range 12 {
		addr := netip.MustParseAddr("2001:db8:1111:2222:3333:4444:5555:6666")
		r.Endpoints = append(r.Endpoints, netip.AddrPortFrom(addr, uint16(65535-i)))
	}
	legacy, err := a.SealJSON(TypeRegister, r)
	if err != nil {
		t.Fatal(err)
	}
	_, body, err := b.Open(legacy)
	if err != nil || bytes.Contains(body, []byte("receipt")) {
		t.Fatal("legacy registration changed")
	}
	r.Receipt = true
	p, err := a.SealJSON(TypeRegister, r)
	if err != nil || len(p) > 1280-48 {
		t.Fatal("registration did not fit")
	}
	var old struct {
		Time      int64
		Endpoints []netip.AddrPort
		Preferred bool
	}
	typ, body, err := b.Open(p)
	if err != nil || typ != TypeRegister || json.Unmarshal(body, &old) != nil ||
		old.Time != r.Time || !old.Preferred || len(old.Endpoints) != len(r.Endpoints) {
		t.Fatal("old server cannot read registration")
	}
	size := len(a.Seal(TypeMembershipReceipt, make([]byte, 32)))
	if size != 97 {
		t.Fatalf("sealed receipt: %d bytes", size)
	}
	t.Logf("sealed Register with 12 IPv6 endpoints: legacy %d, capable %d, sealed receipt %d bytes", len(legacy), len(p), size)
}

func TestCheckedReceipt(t *testing.T) {
	var roster [MaxMembers]Assignment
	for i := range roster {
		roster[i] = Assignment{Key: Key{byte(i + 1)}, IP: netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 1)})}
	}
	self := roster[69].Key
	var digest [32]byte
	known := roster
	known[0] = Assignment{}
	body := CheckedReceipt(digest, known[:])
	if !MatchesReceipt(body, digest, roster[:], self) || MatchesReceipt(body, digest, roster[:], roster[0].Key) {
		t.Fatal("incorrect subset or missing self")
	}
	for _, i := range []int{0, 32, 40, 72} {
		b := bytes.Clone(body)
		b[i] ^= 0x80
		if MatchesReceipt(b, digest, roster[:], self) {
			t.Fatal("accepted changed receipt")
		}
	}
	if MatchesReceipt(body[:32], digest, roster[:], self) || MatchesReceipt(append(body, 0), digest, roster[:], self) {
		t.Fatal("accepted truncated or overlong receipt")
	}
}
