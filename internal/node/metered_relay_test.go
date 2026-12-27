package node

import (
	"context"
	"io"
	"net/netip"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/allowance"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestMeteredTransit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, a, b, c := relayFixture(t)
		n.running, n.self.Time, n.lastAck = true, 1, time.Now()
		path := filepath.Join(t.TempDir(), "ledger")
		scope := allowance.Scope{Node: wire.Key{2}, Server: n.cfg.ServerKey, Network: netip.MustParsePrefix("10.0.0.0/24"), Profile: "relay"}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(allowance.Create(path, scope))
		start := func() func() {
			ctx, cancel := context.WithCancel(t.Context())
			n.runDone = ctx.Done()
			p, err := allowance.Open(path, scope, new(uint64(MinRelayBudget+100)))
			must(err)
			n.cfg.Allowance = p
			go n.refreshAllowance(ctx)
			return func() {
				cancel()
				synctest.Wait()
				must(p.Close())
			}
		}
		stop := start()
		check := func(reason string) {
			t.Helper()
			s := n.relayStatus(time.Now())
			if s.Reason != reason || s.Ready != (reason == "registered") || reason != "reserving" && n.willingToRelay() != s.Ready {
				t.Fatalf("want %s, got %+v %+v", reason, s, s.Allowance)
			}
		}
		n.self.Network = netip.MustParsePrefix("10.1.0.0/24")
		check("network_mismatch")
		if n.admitTransit(200) != nil {
			t.Fatal("wrong network admitted")
		}
		n.self.Network = scope.Network
		check("reserving")
		synctest.Wait()
		check("registered")
		msg := make([]byte, 64)
		msg[0] = 4
		frame := c.SealTunnel(wire.TypeRelay, b.info.Key, msg)
		send := func() {
			n.forward(a, wire.RelayBody(b.info.Key, c.Seal(wire.TypePing, nil)), time.Now())
			n.handleTunnelFrame(a.info.Key, frame)
		}
		writes := 0
		release := make(chan struct{})
		n.conn = relayWriter{write: func(p []byte) (int, error) {
			writes++
			switch writes {
			case 1:
				return len(p), io.ErrClosedPipe
			case 2:
				return len(p) - 1, nil
			case 3:
				<-release
			}
			return len(p), nil
		}}
		must(n.cfg.Allowance.Pause(time.Minute))
		n.cfg.NoRelay = true
		must(n.cfg.Allowance.Resume())
		check("disabled")
		send()
		n.cfg.NoRelay = false
		n.restored, n.confirmed = true, time.Now().Add(-keepFor-time.Second)
		must(n.cfg.Allowance.Pause(time.Minute))
		must(n.cfg.Allowance.Resume())
		check("no_membership")
		send()
		n.restored = false
		if writes != 0 {
			t.Fatal(writes)
		}
		send()
		if s := n.relayStatus(time.Now()); writes != 2 || s.ControlBytes+s.TunnelBytes+s.Allowance.Pending+s.Allowance.Charged != 0 {
			t.Fatal(writes, s, s.Allowance)
		}
		go n.handleTunnelFrame(a.info.Key, frame)
		synctest.Wait()
		check("limit")
		if s := n.relayStatus(time.Now()); s.Allowance.Pending != uint64(len(frame)) || s.Allowance.Charged != 0 {
			t.Fatal(s.Allowance)
		}
		send()
		must(n.cfg.Allowance.Pause(time.Minute))
		check("paused")
		close(release)
		synctest.Wait()
		if s := n.relayStatus(time.Now()); writes != 3 || s.TunnelBytes != uint64(len(frame)) || s.Allowance.Charged != s.TunnelBytes || s.Allowance.Pending != 0 {
			t.Fatal(writes, s, s.Allowance)
		}
		stop()
		stop = start()
		check("paused")
		send()
		if writes != 3 {
			t.Fatal(writes)
		}
		time.Sleep(time.Minute)
		n.lastAck = time.Now()
		check("limit")
		time.Sleep(time.Hour)
		n.lastAck = time.Now()
		check("reserving")
		synctest.Wait()
		check("registered")
		b.direct.lastPong = time.Now()
		send()
		if s := n.relayStatus(time.Now()); writes != 4 || s.ControlBytes == 0 || s.Allowance.Charged != s.ControlBytes {
			t.Fatal(writes, s, s.Allowance)
		}
		stop()
		check("not_running")
		send()
		if writes != 4 {
			t.Fatal(writes)
		}
	})
}
