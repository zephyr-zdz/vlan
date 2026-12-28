package wire

import "testing"

func TestWakeEncoding(t *testing.T) {
	if TypeMembershipReceipt != 14 || TypeWakeBegin != 15 || TypeWakeObserved != 23 {
		t.Fatal("control IDs changed")
	}
	w := Wake{WakeParties: WakeParties{Key{1}, Key{2}, Key{3}}, Binding: [32]byte{4}, Request: [16]byte{5}, Ticket: [16]byte{6}, Nonce: [16]byte{7}, Permit: [16]byte{8}}
	b := w.Body()
	if len(b) != 192 {
		t.Fatal(len(b))
	}
	if got, ok := ParseWake(b); !ok || got != w {
		t.Fatal("round trip")
	}
	for _, bad := range [][]byte{nil, b[:191], append(b, 0)} {
		if _, ok := ParseWake(bad); ok {
			t.Fatal("wrong size")
		}
	}
}
