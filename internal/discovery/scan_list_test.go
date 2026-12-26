//go:build !darwin

package discovery

import (
	"net"
	"slices"
	"testing"
)

// TestListeners asks the system that the test runs on.
func TestListeners(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	open, err := listeners()
	if err != nil {
		t.Fatal(err)
	}
	if want := l.Addr().(*net.TCPAddr).AddrPort(); !slices.Contains(open, want) {
		t.Errorf("%v is missing: %v", want, open)
	}
}
