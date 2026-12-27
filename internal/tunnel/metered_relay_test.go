package tunnel

import (
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/allowance"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
)

func TestMeteredRelayFailover(t *testing.T) {
	for _, reason := range []string{"paused", "limit"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			testMeteredRelay(t, reason)
		})
	}
}

func testMeteredRelay(t *testing.T, reason string) {
	var sim simnet.Network
	a, b, spare := addr("198.51.100.1"), addr("198.51.100.2"), addr("198.51.100.4")
	blockDirect := func(from, to netip.AddrPort) bool {
		return from.Addr() == a && to.Addr() == b || from.Addr() == b && to.Addr() == a
	}
	// Register the backup second so both directions start on the same relay.
	sim.SetDrop(func(from, to netip.AddrPort) bool {
		return blockDirect(from, to) || from.Addr() == spare && to == serverAddr
	})
	sim.SetLatency(func(from, to netip.Addr) time.Duration {
		if from == spare || to == spare {
			return 25 * time.Millisecond
		}
		return time.Millisecond
	})
	var policy *allowance.Policy
	configure := func(i int, cfg *node.Config) {
		if i != 2 {
			return
		}
		scope := allowance.Scope{Node: cfg.Identity.Public(), Server: cfg.ServerKey, Network: network, Profile: "primary"}
		path := filepath.Join(t.TempDir(), "ledger")
		if err := allowance.Create(path, scope); err != nil {
			t.Fatal(err)
		}
		// Both scenarios compare hourly charges with counters for the entire run.
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		p, err := allowance.OpenAtForTest(path, scope, new(uint64(64<<10)), start)
		if err != nil {
			t.Fatal(err)
		}
		policy, cfg.Allowance = p, p
		t.Cleanup(func() {
			if err := p.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	m := startConfigured(t, configure, sim.Host("203.0.113.1", simnet.Open), serverAddr,
		sim.Host(a.String(), simnet.Open), sim.Host(b.String(), simnet.Open),
		sim.Host("198.51.100.3", simnet.Open), sim.Host(spare.String(), simnet.Open))
	via := func(i int, peer string) string {
		for _, p := range m[i].node.Status().Peers {
			if p.Name == peer && p.Path == node.PathRelay {
				return p.Via
			}
		}
		return ""
	}
	wait := func(name, why string) {
		t.Helper()
		for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if via(0, "n1") == name && via(1, "n0") == name && m[2].node.Status().Relay.Reason == why {
				return
			}
		}
		t.Fatalf("want %s/%s, got %s/%s, primary %+v", name, why, via(0, "n1"), via(1, "n0"), m[2].node.Status().Relay)
	}
	send := func(src, dst int) {
		t.Helper()
		p := udp(m[src].ip, m[dst].ip, strings.Repeat("x", 1200))
		m[src].fromOS <- p
		m[dst].expect(t, p)
	}
	wait("n2", "registered")
	sim.SetDrop(blockDirect)
	m[0].waitForPath(t, "n3", node.PathDirect)
	m[1].waitForPath(t, "n3", node.PathDirect)
	wait("n2", "registered")
	send(0, 1)
	if s := m[2].node.Status().Relay; s.TunnelBytes < 1200 || s.Allowance.Charged < 1200 {
		t.Fatal(s, s.Allowance)
	}
	if reason == "paused" {
		if err := policy.Pause(time.Minute); err != nil {
			t.Fatal(err)
		}
	} else {
		for range 64 {
			m[0].fromOS <- udp(m[0].ip, m[1].ip, strings.Repeat("y", 1200))
		}
	}
	wait("n3", reason)
	s := m[2].node.Status().Relay
	q := s.Allowance
	if s.Ready || q.Pending != 0 || q.Charged != s.TunnelBytes+s.ControlBytes || q.Charged > q.Limit || reason == "limit" && q.Limit-q.Charged >= 2132 {
		t.Fatal(s, q)
	}
	before := m[3].node.Status().Relay.TunnelBytes
	send(1, 0)
	if m[3].node.Status().Relay.TunnelBytes < before+1200 {
		t.Fatal("backup did not forward data")
	}
	m[0].waitForPath(t, "n2", node.PathDirect)
	send(0, 2)
	send(2, 0)
	if after := m[2].node.Status().Relay; after.TunnelBytes != s.TunnelBytes || after.ControlBytes != s.ControlBytes || after.Allowance.Charged != q.Charged {
		t.Fatal(after, after.Allowance)
	}
	t.Logf("%s: primary forwarded %d tunnel + %d control bytes, backup added %d tunnel bytes", reason, s.TunnelBytes, s.ControlBytes, m[3].node.Status().Relay.TunnelBytes-before)
	if reason == "limit" {
		if err := policy.Pause(time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if err := policy.Resume(); err != nil {
		t.Fatal(err)
	}
	if reason == "limit" {
		if got := m[2].node.Status().Relay; got.Ready || got.Reason != "limit" || got.Allowance.Charged != q.Charged {
			t.Fatal(got)
		}
		return
	}
	// Withdraw the spare. Both clients must discover the primary's
	// renewed willingness and actually use it again.
	sim.SetDrop(func(from, to netip.AddrPort) bool {
		return blockDirect(from, to) || from.Addr() == spare || to.Addr() == spare
	})
	wait("n2", "registered")
	before = m[2].node.Status().Relay.TunnelBytes
	send(1, 0)
	added := m[2].node.Status().Relay.TunnelBytes - before
	if added < 1200 {
		t.Fatal("resumed primary did not forward data")
	}
	t.Logf("resumed primary added %d tunnel bytes", added)
	// Let another pause expire on its own with the spare still offline.
	if err := policy.Pause(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	if got := m[2].node.Status().Relay; got.Ready || got.Reason != "paused" {
		t.Fatal(got)
	}
	wait("n2", "registered")
	before = m[2].node.Status().Relay.TunnelBytes
	send(1, 0)
	if m[2].node.Status().Relay.TunnelBytes < before+1200 {
		t.Fatal("no forwarding after expiry")
	}
}
