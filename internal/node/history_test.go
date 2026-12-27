package node_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
)

func history(t *testing.T, n *node.Node, name string) node.PeerHistory {
	t.Helper()
	for _, p := range n.History().Peers {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no history of %s", name)
	return node.PeerHistory{}
}

// after returns the changes since a time.
func after(h node.PeerHistory, since time.Time) []node.Change {
	return slices.DeleteFunc(slices.Clone(h.Changes), func(c node.Change) bool { return c.Time.Before(since) })
}

func TestHistoryOfLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newTrio(t)
		first := history(t, n.nodes[0], "n1").Changes
		if len(first) != 2 || first[0].Path != node.PathNone || first[0].Reason != node.ReasonNew || first[1].Path != node.PathDirect || first[1].Reason != node.ReasonFound {
			t.Fatalf("at the start: %+v", first)
		}

		// A burst of loss, then the relay, and then the direct path again.
		began := time.Now()
		n.drop(30, 1)
		for path(t, n.nodes[0], "n1").Path != node.PathRelay {
			time.Sleep(50 * time.Millisecond)
		}
		relayed := time.Now()
		time.Sleep(20 * time.Second)
		n.network.SetDrop(nil)
		for path(t, n.nodes[0], "n1").Path != node.PathDirect {
			time.Sleep(50 * time.Millisecond)
		}
		returned := time.Now()
		time.Sleep(10 * time.Second)

		h := history(t, n.nodes[0], "n1")
		changes := after(h, began)
		if len(changes) != 2 {
			t.Fatalf("changes: %+v", changes)
		}
		for i, want := range []struct {
			at     time.Time
			path   node.PathKind
			via    string
			reason node.Reason
		}{{relayed, node.PathRelay, "n2", node.ReasonLoss}, {returned, node.PathDirect, "", node.ReasonDirect}} {
			c := changes[i]
			if early := want.at.Sub(c.Time); early < 0 || early > 100*time.Millisecond || c.Path != want.path || c.Via != want.via || c.Reason != want.reason {
				t.Errorf("change %d is %+v, want %+v", i, c, want)
			}
		}
		if changes[0].Loss < 0.02 {
			t.Errorf("the loss before the change was %v", changes[0].Loss)
		}
		want := node.Sample{Time: changes[0].Time, RTT: changes[0].RTT, Loss: changes[0].Loss}
		if !slices.Contains(h.Samples, want) {
			t.Errorf("missing the final direct sample %+v", want)
		}
		if !slices.ContainsFunc(h.Samples, func(s node.Sample) bool { return s.Loss > 0 && s.Time.After(began) && s.Time.Before(returned) }) {
			t.Errorf("no sample shows loss: %+v", h.Samples)
		}
	})
}

func TestHistoryOfOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network simnet.Network
		nodes := start(t, network.Host("203.0.113.1", simnet.Open), serverAddr,
			network.Host("198.51.100.1", simnet.PortRestricted), network.Host("198.51.100.2", simnet.PortRestricted))
		time.Sleep(time.Minute)
		began := time.Now()
		network.SetDrop(between)
		time.Sleep(30 * time.Second)
		network.SetDrop(nil)
		time.Sleep(time.Minute)
		changes := after(history(t, nodes[0], "n1"), began)
		if len(changes) != 2 || changes[0].Path != node.PathNone || changes[0].Reason != node.ReasonSilent ||
			changes[1].Path != node.PathDirect || changes[1].Reason != node.ReasonFound {
			t.Errorf("changes: %+v", changes)
		}
		// Between the two there was no path whose quality could be measured.
		for _, s := range history(t, nodes[0], "n1").Samples {
			if s.Time.After(changes[0].Time) && s.Time.Before(changes[1].Time) {
				t.Errorf("a sample without a path: %+v", s)
			}
		}
	})
}

func TestHistoryIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newTrio(t)
		time.Sleep(time.Hour)
		h := n.nodes[0].History()
		if covers := h.To.Sub(h.From); covers != 10*time.Minute || len(h.Peers) != 2 {
			t.Errorf("covers %v of %d peers", covers, len(h.Peers))
		}
		p := history(t, n.nodes[0], "n1")
		if len(p.Samples) < 100 || len(p.Samples) > 600 || p.Samples[0].Time.Before(h.From) {
			t.Errorf("%d samples from %v on", len(p.Samples), p.Samples[0].Time)
		}
		// What began long ago is still in effect.
		if len(p.Changes) != 1 || p.Changes[0].Path != node.PathDirect {
			t.Errorf("changes: %+v", p.Changes)
		}
		for range 200 {
			n.network.SetDrop(between)
			time.Sleep(4 * time.Second)
			n.network.SetDrop(nil)
			time.Sleep(20 * time.Second)
		}
		if p := history(t, n.nodes[0], "n1"); len(p.Changes) < 2 || len(p.Changes) > 100 {
			t.Errorf("%d changes", len(p.Changes))
		}
	})
}

func TestRedactedHistory(t *testing.T) {
	h := node.History{Peers: []node.PeerHistory{
		{Name: "laptop", Changes: []node.Change{{Via: "nas"}, {Via: "server"}, {Via: "gone"}, {}}},
		{Name: "nas", Changes: []node.Change{{Via: "laptop"}}},
	}}
	data, err := json.Marshal(h.Redacted())
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, name := range []string{"laptop", "nas", "gone"} {
		if strings.Contains(text, name) {
			t.Errorf("%s is in %s", name, text)
		}
	}
	for _, want := range []string{`"name":"device-1"`, `"via":"device-2"`, `"via":"server"`, `"via":"device-3"`} {
		if !strings.Contains(text, want) {
			t.Errorf("%s is not in %s", want, text)
		}
	}
	if h.Peers[0].Name != "laptop" || h.Peers[0].Changes[0].Via != "nas" {
		t.Error("the original changed")
	}
}

func TestRecheckHistory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n node.Node
		n.Moved()
		n.Recheck("private-ssid")
		if data, err := json.Marshal(n.History()); err != nil || strings.Contains(string(data), "rechecks") {
			t.Fatalf("unexpected history %s, %v", data, err)
		}
		n.Recheck("link")
		start := time.Now()
		for range 100 {
			time.Sleep(time.Second)
			n.Recheck("route")
		}
		h := n.History()
		if len(h.Rechecks) != 100 || h.Rechecks[0].Time != start.Add(time.Second) || h.Rechecks[99].Time != time.Now() {
			t.Fatalf("wrong retention: %+v", h.Rechecks)
		}
		h.Rechecks[0].Reason = "private-ssid"
		export := h.Redacted()
		if len(export.Rechecks) != 99 || export.Rechecks[0].Reason != "route" || h.Rechecks[0].Reason != "private-ssid" ||
			n.History().Rechecks[0].Reason != "route" {
			t.Fatal("redaction leaked a label or modified the original history")
		}
		time.Sleep(10 * time.Minute)
		if len(n.History().Rechecks) != 1 {
			t.Fatal("expected only the event at the window boundary")
		}
		time.Sleep(time.Second)
		if len(n.History().Rechecks) != 0 {
			t.Fatal("expired event retained")
		}
	})
}

func TestRecheckActiveRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		trio := newTrio(t)
		trio.network.SetDrop(between)
		time.Sleep(3500 * time.Millisecond)
		trio.want(node.PathRelay)
		n := trio.nodes[0]
		before := history(t, n, "n1")
		n.Recheck("wake")
		if gap, loss := trio.echo(time.Second); gap != 0 || loss != 0 {
			t.Fatalf("relay interrupted for %v, loss %v", gap, loss)
		}
		trio.want(node.PathRelay)
		if !slices.Equal(before.Changes, history(t, n, "n1").Changes) {
			t.Error("recheck added a path change")
		}
		if got := n.History().Redacted().Rechecks; len(got) != 1 || got[0].Reason != "wake" {
			t.Errorf("rechecks across two peers: %+v", got)
		}
	})
}

func TestRecheckExportClockSteps(t *testing.T) {
	// The node has run for only a second of monotonic time, but the wall
	// clock advanced an hour during sleep. From can still be the start time.
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	now := start.Add(time.Hour + time.Second)
	first := node.Recheck{Time: now.Add(-10 * time.Minute), Reason: "route"}
	last := node.Recheck{Time: now, Reason: "wake"}
	h := node.History{From: start, To: now, Rechecks: []node.Recheck{
		{Time: start, Reason: "link"},
		{Time: first.Time.Add(-time.Nanosecond), Reason: "route"},
		first,
		{Time: now.Add(time.Hour), Reason: "link"}, // before a backward step
		{Time: now.Add(time.Nanosecond), Reason: "route"},
		last,
	}}
	if got := h.Redacted().Rechecks; !slices.Equal(got, []node.Recheck{first, last}) {
		t.Fatalf("exported markers outside the wall window or lost a boundary: %+v", got)
	}
}
