package underlay

import (
	"slices"
	"strings"
	"testing"
)

func TestLinuxDefaultRoutes(t *testing.T) {
	const v4 = `Iface Destination Gateway Flags RefCnt Use Metric Mask
eth0 00000000 0101A8C0 0003 0 99 100 00000000
eth0 0001A8C0 00000000 0001 0 23 100 00FFFFFF
`
	const v6 = `00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000400 00000001 00000022 00000003 eth0
00000000000000000000000000000000 00 00000000000000000000000000000000 00 00000000000000000000000000000000 ffffffff 00000001 00000000 00200200 lo
`
	want := parseRoutes(v4, v6)
	if len(want) != 2 || !slices.Equal(want, parseRoutes(strings.ReplaceAll(v4, "99", "100"), strings.ReplaceAll(v6, "22", "33"))) {
		t.Fatal("expected both default routes, ignoring counters")
	}
	if slices.Equal(want, parseRoutes(strings.ReplaceAll(v4, "0101A8C0", "0201A8C0"), v6)) ||
		slices.Equal(want, parseRoutes(v4, strings.ReplaceAll(v6, "fe80", "fe81"))) {
		t.Fatal("missed a gateway change")
	}
}
