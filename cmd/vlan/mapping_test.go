package main

import (
	"net/netip"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/hosts"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/underlay"
)

func TestDescribeMappings(t *testing.T) {
	ip := netip.MustParseAddr("10.77.0.2")
	names := map[string]netip.Addr{"nas": ip}
	for _, tc := range []struct {
		enabled bool
		result  *hosts.Result
		state   string
	}{
		{false, nil, "disabled"},
		{true, nil, "pending"},
		{true, &hosts.Result{}, "failed"},
		{true, &hosts.Result{Names: map[string]netip.Addr{"nas": ip.Next()}}, "pending"},
		{true, &hosts.Result{Names: names}, "confirmed"},
		{true, &hosts.Result{Names: names, Problems: map[string]hosts.Problem{"nas": hosts.ShortUsed}}, "confirmed"},
		{true, &hosts.Result{Names: names, Problems: map[string]hosts.Problem{"nas": hosts.InUse}}, "unavailable"},
	} {
		peers := []node.PeerStatus{{Name: "nas", IP: ip}}
		describeMappings(peers, tc.enabled, tc.result)
		if got := peers[0].NameState; got != tc.state {
			t.Errorf("got %q, want %q", got, tc.state)
		}
	}
}

func TestRecheckPaths(t *testing.T) {
	var n node.Node
	withdrawn := false
	recheckPaths(&n, func() {
		if len(n.History().Rechecks) != 0 {
			t.Fatal("node rechecked before mapping withdrawal")
		}
		withdrawn = true
	}, underlay.RouteChanged)
	recheckPaths(&n, nil, underlay.LinkChanged)
	recheckPaths(&n, nil, underlay.Woke)
	got := n.History().Rechecks
	if !withdrawn || len(got) != 3 || got[0].Reason != "route" || got[1].Reason != "link" || got[2].Reason != "wake" {
		t.Fatalf("withdrawn=%v, rechecks=%+v", withdrawn, got)
	}
}
