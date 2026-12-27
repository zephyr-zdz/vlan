//go:build darwin || linux

package node

import (
	"fmt"
	"os"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

// synctest virtualizes time.Now. Query the kernel for both real clocks.
func scaleClocks(t *testing.T) (cpu, wall time.Duration) {
	var r unix.Rusage
	var ts unix.Timespec
	if err := unix.Getrusage(unix.RUSAGE_SELF, &r); err != nil {
		t.Fatal(err)
	}
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		t.Fatal(err)
	}
	return time.Duration(r.Utime.Nano() + r.Stime.Nano()), time.Duration(ts.Nano())
}

func TestRelayScaleBaseline(t *testing.T) {
	if os.Getenv("VLAN_RELAY_SCALE") != "1" {
		t.Skip("opt in with VLAN_RELAY_SCALE=1")
	}
	t.Logf("%s %s/%s GOMAXPROCS=%d", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.GOMAXPROCS(0))
	for _, size := range []int{5, 20, 70} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newScaleMesh(t, size)
				time.Sleep(65*time.Second + 250*time.Millisecond)
				synctest.Wait()
				m.direct(t)
				tx, rx, all := &m.socket.tx, &m.socket.rx, &m.all
				for _, c := range []*traffic{tx, rx, all} {
					c.packets.Store(0)
					c.bytes.Store(0)
				}
				cpu, wall := scaleClocks(t)
				time.Sleep(time.Minute)
				synctest.Wait()
				end, stop := scaleClocks(t)
				entries := m.direct(t)
				t.Logf("idle 60s: tx=%d/%d rx=%d/%d all=%d/%d (packets/bytes) CPU=%v wall=%v relay entries=%d",
					tx.packets.Load(), tx.bytes.Load(), rx.packets.Load(), rx.bytes.Load(), all.packets.Load(), all.bytes.Load(), end-cpu, stop-wall, entries)
				if tx.packets.Load() == 0 || tx.packets.Load() != rx.packets.Load() {
					t.Fatal("unbalanced idle probes and replies")
				}
				t.Logf("delivery p95=%v", m.failures(t))

				// A separate fixed-time diagnostic of maintenance cost without
				// sending packets. Never mix these calls into the natural run.
				synctest.Wait()
				now := time.Now()
				n := m.nodes[0]
				n.tick(now)
				sent := all.packets.Load()
				cpu, _ = scaleClocks(t)
				for range 200 {
					n.tick(now)
				}
				end, _ = scaleClocks(t)
				if all.packets.Load() != sent {
					t.Fatal("unexpected traffic during fixed-time ticks")
				}
				t.Logf("200 fixed-time ticks CPU=%v", end-cpu)
			})
		})
	}
}
