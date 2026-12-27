package node

import (
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// The gain from avoiding loss should not shrink when both paths get longer.
func TestLossAcrossRegions(t *testing.T) {
	now := time.Now()
	server := wire.Key{1}
	n := Node{cfg: Config{ServerKey: server, Log: slog.New(slog.DiscardHandler)}}
	for _, tc := range []struct {
		name              string
		direct, relay     time.Duration
		loss, relayedLoss float64
		want              PathKind
	}{
		{"150 ms", 150, 160, 0.05, 0, PathRelay},
		{"200 ms", 200, 210, 0.10, 0, PathRelay},
		{"250 ms", 250, 260, 0.15, 0.01, PathRelay},
		{"one lost probe", 200, 210, lossSmoothing, 0, PathDirect},
		{"shared loss", 200, 210, 0.10, 0.09, PathDirect},
		{"small saving", 200, 215, 0.05, 0, PathDirect},
		{"double latency", 20, 40, 0.07, 0, PathDirect},
		{"long detour", 200, 360, 0.10, 0, PathDirect},
		{"latency only", 200, 160, 0, 0, PathDirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := netip.MustParseAddrPort("192.0.2.1:1234")
			r := &path{rtt: tc.relay * time.Millisecond, loss: tc.relayedLoss, lastPong: now, steady: now.Add(-time.Minute)}
			p := peer{
				directAddr: addr, active: route{addr: addr},
				direct: path{rtt: tc.direct * time.Millisecond, loss: tc.loss, longLoss: tc.loss, lastPong: now, lastLost: now.Add(-time.Second)},
				relays: map[wire.Key]*path{server: r},
			}
			if tc.want == PathRelay {
				// The loss must be sustained and the relay must have worked
				// both before and after the most recent loss.
				r.steady = now
				n.choose(&p, now)
				if p.active.kind() != PathDirect {
					t.Fatal("relied on loss before the relay came up")
				}
				r.steady, r.lastPong = now.Add(-time.Minute), now.Add(-2*time.Second)
				n.choose(&p, now)
				if p.active.kind() != PathDirect {
					t.Fatal("switched without a recent reply from the relay")
				}
				r.lastPong, p.direct.longLoss = now, longSmoothing
				n.choose(&p, now)
				if p.active.kind() != PathDirect {
					t.Fatal("switched on a short burst")
				}
				p.direct.longLoss = tc.loss
			}
			for range 3 {
				n.choose(&p, now)
				if got := p.active.kind(); got != tc.want {
					t.Fatalf("got %s, want %s", got, tc.want)
				}
			}
			if tc.want == PathRelay {
				p.direct.loss = 0.02 // a few replies should not bring it back
				n.choose(&p, now)
				if p.active.kind() != PathRelay {
					t.Error("switched back before sustained recovery")
				}
				p.direct.loss, p.direct.longLoss = 0, 0
				n.choose(&p, now)
				if p.active.kind() != PathDirect {
					t.Error("did not return after recovery")
				}
			}
		})
	}
}
