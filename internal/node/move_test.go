package node

import (
	"context"
	"log/slog"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/mailbox"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestMoveDuringDiscovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		old := netip.MustParseAddrPort("192.0.2.1:4000")
		good := netip.MustParseAddrPort("192.0.2.2:4000")
		n := &Node{serverAddrs: []netip.AddrPort{good}, lastTime: 10}
		n.cfg.Log = slog.New(slog.DiscardHandler)
		n.self.Time = 9
		n.unanswered = []registration{{time: 10, to: old}}
		n.observed[0], n.self.Observed = old, old
		n.mail = mail{lastTime: 7, postedAt: time.Now(), posted: []netip.AddrPort{old}}
		n.mail.public[0], n.mail.publicAt[0] = old, time.Now()
		n.cfg.LocalEndpoints = func(netip.Prefix) []netip.AddrPort { return nil }
		late := func(context.Context) ([]netip.AddrPort, error) {
			n.Moved()
			return []netip.AddrPort{old}, nil
		}
		n.cfg.Resolve = late
		n.resolve(ctx)
		if n.serverAddr() != good || !n.moved {
			t.Error("accepted a DNS result from the old network or lost the retry")
		}
		if len(n.unanswered) != 0 || n.observed[0].IsValid() || n.self.Observed.IsValid() ||
			len(n.endpoints()) != 0 || !n.mail.postedAt.IsZero() {
			t.Error("still using observations from the old network")
		}
		if n.self.Time != 9 || n.lastTime != 10 || n.mail.lastTime != 7 {
			t.Error("lost membership or message ordering")
		}
		n.handleRegistered(wire.Registered{Time: 10, Observed: old, Network: netip.MustParsePrefix("10.77.0.0/24"), IP: netip.MustParseAddr("10.77.0.2")})
		if n.self.Time != 9 || !n.lastAck.IsZero() {
			t.Error("accepted the previous network's registration")
		}
		n.cfg.ResolveSTUN = late
		n.findSTUN(ctx)
		if len(n.mail.stunAddrs) != 0 {
			t.Error("accepted stale STUN lookup")
		}
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		n.cfg.Identity = id
		n.cfg.Exchange = func(context.Context, string, mailbox.Request) (mailbox.Reply, error) {
			n.Moved()
			return mailbox.Reply{Stored: true}, nil
		}
		n.exchange(ctx, "https://mailbox.example")
		if !n.mail.postedAt.IsZero() || n.mail.lastTime <= 7 {
			t.Error("counted an old post as a success on the new network or reused its timestamp")
		}
	})
}

func TestMoveDuringLocationLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &Node{lastAck: time.Now()}
		n.self.Mailbox = "https://mailbox.example/0123456789abcdefghijklmn"
		n.observed[0] = netip.MustParseAddrPort("192.0.2.1:4000")
		called := false
		n.cfg.Locate = func(context.Context, string) (string, error) {
			called = true
			n.Moved()
			return "JP", nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		go n.locateLoop(ctx)
		time.Sleep(2 * locateCheck)
		cancel()
		synctest.Wait()
		if !called || n.country != "" {
			t.Error("expected a late location result to be ignored")
		}
	})
}

func TestRecheckRetentionAcrossSleep(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	// Only one second elapsed on the monotonic clock during an hour of sleep.
	from := start.Add(time.Second - historyFor)
	wall := start.Add(time.Hour + time.Second)
	first := Recheck{Time: wall.Add(-historyFor), Reason: "link"}
	last := Recheck{Time: wall, Reason: "wake"}
	n := Node{rechecks: []Recheck{
		{Time: start, Reason: "route"}, first,
		{Time: wall.Add(time.Hour), Reason: "route"}, last,
	}}
	n.trimRechecks(from, wall)
	if len(n.rechecks) != 2 || n.rechecks[0] != first || n.rechecks[1] != last {
		t.Fatalf("wrong retention or order at %v: %+v", wall, n.rechecks)
	}
}
