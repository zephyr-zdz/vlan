package node

import (
	"bytes"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// This diagnostic also builds on BASE. There is never a direct route, and
// the only working relay is the predecessor of the target in cyclic order.
func TestRelayOnlyStartup(t *testing.T) {
	t.Run("sending", func(t *testing.T) { synctest.Test(t, func(t *testing.T) { relayOnly(t, true) }) })
	t.Run("idle", func(t *testing.T) { synctest.Test(t, func(t *testing.T) { relayOnly(t, false) }) })
}

func relayOnly(t *testing.T, sending bool) {
	m := newScaleMesh(t, 70)
	src, dst := scaleAddr(0), scaleAddr(1)
	order := []wire.Key{m.key(1)}
	hosts := map[wire.Key]netip.AddrPort{}
	for i := 2; i < 70; i++ {
		order = append(order, m.key(i))
		hosts[m.key(i)] = scaleAddr(i)
	}
	slices.SortFunc(order, func(a, b wire.Key) int { return bytes.Compare(a[:], b[:]) })
	last := order[(slices.Index(order, m.key(1))+len(order)-1)%len(order)]
	winner := hosts[last]
	m.net.SetLatency(func(a, b netip.Addr) time.Duration {
		if a == dst.Addr() || b == dst.Addr() || a == winner.Addr() && b == src.Addr() || b == winner.Addr() && a == src.Addr() {
			return 10 * time.Millisecond
		}
		return 5*time.Millisecond + time.Duration(70*int(a.As4()[3])+int(b.As4()[3]))*time.Microsecond
	})
	m.net.SetDrop(func(a, b netip.AddrPort) bool {
		return (a == dst || b == dst) && a != winner && b != winner
	})
	start := time.Now()
	n := m.nodes[0]
	msg := make([]byte, 64)
	msg[0], msg[4] = 4, 37
	limit := 35 * time.Second
	if sending {
		limit = 6 * time.Second
	}
	for time.Since(start) < limit {
		n.mu.Lock()
		found := n.peers[m.key(1)].active.via == last
		n.mu.Unlock()
		if sending || found {
			n.SendTunnel(m.key(1), [][]byte{msg})
		}
		select {
		case tag := <-m.delivered:
			n.mu.Lock()
			defer n.mu.Unlock()
			p := n.peers[m.key(1)]
			if tag != 37 || !p.direct.lastPong.IsZero() || p.active.via != last {
				t.Fatal("expected relay-only delivery without any direct proof")
			}
			t.Logf("relay-only delivery=%v", time.Since(start))
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatal("no relay-only delivery")
}
