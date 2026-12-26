package stun

import (
	"bytes"
	"encoding/hex"
	"net/netip"
	"strings"
	"testing"
)

func unhex(t *testing.T, text string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(strings.ReplaceAll(text, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The answers are the test vectors of RFC 5769, sections 2.2 and 2.3.
const (
	answer4 = "0101003c 2112a442 b7e7a701bc34d686fa87dfae 8022000b 7465737420766563746f7220 00200008 0001a147e112a643 " +
		"00080014 2b91f599fd9e90c38c7489f92af9ba53f06be7d7 80280004 c07d4c96"
	answer6 = "01010048 2112a442 b7e7a701bc34d686fa87dfae 8022000b 7465737420766563746f7220 00200014 0002a1470113a9faa5d3f179bc25f4b5bed2b9d9 " +
		"00080014 a382954e4be67bf11784c97c8292c275bfe3ed41 80280004 c8fb0b4c"
)

func TestAnswer(t *testing.T) {
	for text, want := range map[string]string{answer4: "192.0.2.1:32853", answer6: "[2001:db8:1234:5678:11:2233:4455:6677]:32853"} {
		packet := unhex(t, text)
		id, got, ok := Answer(packet)
		if !ok || got != netip.MustParseAddrPort(want) || !bytes.Equal(id[:], packet[8:20]) {
			t.Errorf("got %v %v, want %s", got, ok, want)
		}
		for i := range packet {
			Answer(packet[:i]) // must not panic
			for _, b := range []byte{0, 1, 0xff} {
				bad := bytes.Clone(packet)
				bad[i] = b
				Answer(bad)
			}
		}
	}
	old := unhex(t, "0101000c 2112a442 b7e7a701bc34d686fa87dfae 00010008 00018055c0000201")
	if _, got, ok := Answer(old); !ok || got.String() != "192.0.2.1:32853" {
		t.Errorf("without XOR: got %v %v", got, ok)
	}
}

func TestRequest(t *testing.T) {
	id, packet := Request()
	other, _ := Request()
	if len(packet) != 20 || !Is(packet) || !bytes.Equal(packet[8:], id[:]) || id == other {
		t.Errorf("got %x", packet)
	}
	if _, _, ok := Answer(packet); ok {
		t.Error("took a request for an answer")
	}
	if Is([]byte("VLN1 and a sender key")) {
		t.Error("took a control packet for STUN")
	}
}
