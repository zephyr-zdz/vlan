package wire

import (
	"bytes"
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
