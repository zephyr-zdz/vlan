package node

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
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

// An address in the local network is used unless it is much slower.
func TestPreferLocalAddress(t *testing.T) {
	public, lan, lan6 := netip.MustParseAddrPort("203.0.113.1:5"), netip.MustParseAddrPort("192.168.1.9:5"), netip.MustParseAddrPort("[2001:db8:1:2::9]:5")
	router := netip.MustParseAddrPort("192.168.1.1:5") // not announced by the peer
	n := &Node{cfg: Config{LocalEndpoints: func(netip.Prefix) []netip.AddrPort {
		return []netip.AddrPort{netip.MustParseAddrPort("192.168.1.2:5"), netip.MustParseAddrPort("[2001:db8:1:2::3]:5")}
	}}}
	now := time.Now()
	const ms = time.Millisecond
	for _, test := range []struct {
		used, other     netip.AddrPort
		usedRTT, answer time.Duration
		want            netip.AddrPort
	}{
		{public, lan, 5 * ms, 15 * ms, lan},
		{public, lan6, 5 * ms, 5 * ms, lan6},
		{public, lan, 5 * ms, 50 * ms, public}, // probably through another tunnel
		{lan, public, 15 * ms, 5 * ms, lan},
		{lan, public, 50 * ms, 5 * ms, public},
		{lan, lan6, 5 * ms, 4500 * time.Microsecond, lan},
		{lan, lan6, 5 * ms, 3 * ms, lan6},
		{router, lan, 5 * ms, 6 * ms, lan},
		{public, router, 5 * ms, 5 * ms, public},
	} {
		p := &peer{info: wire.Peer{Endpoints: []netip.AddrPort{public, lan}}, told: []netip.AddrPort{lan6}, directAddr: test.used}
		p.direct = path{rtt: test.usedRTT, lastPong: now, since: now}
		n.confirm(p, probe{route: route{addr: test.other}, sent: now.Add(-test.answer)}, now)
		if p.directAddr != test.want {
			t.Errorf("%v with %v, then %v after %v: got %v, want %v", test.used, test.usedRTT, test.other, test.answer, p.directAddr, test.want)
		}
	}
}
