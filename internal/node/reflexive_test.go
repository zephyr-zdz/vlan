package node

import (
	"net/netip"
	"slices"
	"testing"
	"time"
)

func TestReflexiveProbeLimit(t *testing.T) {
	now := time.Now()
	ip := netip.MustParseAddr("192.0.2.1")
	old := netip.AddrPortFrom(ip, 1234)
	p := peer{directAddr: old, direct: path{lastPong: now}}
	for _, src := range []netip.AddrPort{{}, old, netip.AddrPortFrom(ip, 0)} {
		if p.probeReflexive(src, now) || len(p.reflexive) != 0 {
			t.Fatalf("learned %s", src)
		}
	}
	// A peer changing its source repeatedly has one shared probe budget.
	var last netip.AddrPort
	for i := range 100 {
		last = netip.AddrPortFrom(ip, uint16(2000+i))
		if p.probeReflexive(last, now) != (i == 0) {
			t.Fatalf("unexpected return probe decision at %d", i)
		}
	}
	if len(p.reflexive) != maxReflexive || !slices.Contains(p.reflexive, last) {
		t.Fatal("did not retain the most recent candidates within the limit")
	}
	now = now.Add(punchPing)
	if p.probeReflexive(last, now) {
		t.Fatal("kept probing a known alternative while healthy")
	}
	p.direct.waiting = now.Add(-time.Second)
	if !p.probeReflexive(last, now) || p.probeReflexive(last, now) {
		t.Fatal("expected one probe when the old path became suspect")
	}
}
