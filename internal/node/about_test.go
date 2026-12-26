package node

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func TestSameNetwork(t *testing.T) {
	local := []netip.AddrPort{netip.MustParseAddrPort("192.168.1.2:5"), netip.MustParseAddrPort("[2001:db8:1:2::3]:5")}
	for addr, want := range map[string]bool{
		"192.168.1.9": true, "fd00::1": true, "2001:db8:1:2:ffff::1": true, "2001:db8:1:3::3": false, "203.0.113.1": false,
	} {
		if got := sameNetwork(netip.MustParseAddr(addr), local); got != want {
			t.Errorf("%s: got %v", addr, got)
		}
	}
	if sameNetwork(netip.Addr{}, local) {
		t.Error("no address counts as local")
	}
}

func TestPublicAddrs(t *testing.T) {
	var endpoints []netip.AddrPort
	for _, a := range []string{"192.168.1.2", "100.64.1.1", "203.0.113.1", "fd00::1", "2001:db8::1", "203.0.113.1"} {
		endpoints = append(endpoints, netip.AddrPortFrom(netip.MustParseAddr(a), 5))
	}
	want := []netip.Addr{netip.MustParseAddr("203.0.113.1"), netip.MustParseAddr("2001:db8::1")}
	if got := publicAddrs(endpoints); !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestHarmless(t *testing.T) {
	for text, want := range map[string]string{
		"v0.7.0": "v0.7.0", "dev-2cbd5d7+changes": "dev-2cbd5d7+changes", "\x1b[2J": "", "a b": "", "é": "", strings.Repeat("a", 41): "",
	} {
		if got := harmless(text); got != want {
			t.Errorf("%q: got %q", text, got)
		}
	}
}
