package upnp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

func testLAN() LAN {
	n := pmpLAN()
	return LAN{n.device, n.local, n.routes}
}

func TestLeaseConsent(t *testing.T) {
	for _, order := range [][]string{nil, {}, {"pcp", "pcp"}, {"PCP"}, {"nat-pmp "}, {"upnp", "pcp"}, {"other"}} {
		if k, err := NewLeaseKeeper(1, false, order, testLAN, func(netip.AddrPort) {}, slog.Default()); err == nil || k != nil {
			t.Fatal(order)
		}
	}
	for _, order := range [][]string{{"pcp"}, {"nat-pmp"}, {"nat-pmp", "pcp"}} {
		if k, err := NewLeaseKeeper(1, true, order, testLAN, func(netip.AddrPort) {}, slog.Default()); err == nil || k != nil {
			t.Fatal("opt-out ignored")
		}
	}
}

type ownerFixture struct {
	*Keeper
	lan     LAN
	changes []netip.AddrPort
	pcp     *pcpFixture
	pmp     *pmpFixture
}

func newOwner(t *testing.T, order ...string) *ownerFixture {
	l, f := newPCP(t)
	x := &ownerFixture{lan: testLAN(), pcp: f, pmp: newPMP()}
	k, err := NewLeaseKeeper(4660, false, order, func() LAN { x.mu.Lock(); defer x.mu.Unlock(); return x.lan }, func(a netip.AddrPort) { x.changes = append(x.changes, a) }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	x.Keeper = k
	k.owner.pcp.exchange = l.exchange
	k.owner.pmp.exchange = x.pmp.owner(t).exchange
	return x
}

func (x *ownerFixture) start(t *testing.T) context.CancelFunc {
	ctx, cancel := context.WithCancel(t.Context())
	go x.Run(ctx)
	synctest.Wait()
	return cancel
}

// Wait synchronizes observations after a tick. Publish changes to the
// next snapshot and expiry callback before letting fake time advance.
func (x *ownerFixture) tick(d time.Duration) {
	x.mu.Lock()
	x.mu.Unlock()
	time.Sleep(d)
	synctest.Wait()
}

func TestLeaseOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		order := []string{"pcp", "nat-pmp"}
		x := newOwner(t, order...)
		order[0] = "nat-pmp"
		x.pcp.change = func(b []byte) ([]byte, error) { b[3] = 4; return b[:24], nil }
		stop := x.start(t)
		defer stop()
		s := x.LeaseStatus()
		if s.Protocol != "nat-pmp" || s.Reason != "protocol unavailable" || time.Until(s.Expires) != 8*time.Second || x.pcp.calls != 1 || len(x.changes) != 1 {
			t.Fatal(s, x.changes)
		}
		x.pmp.address[7], x.pmp.mapping[7] = 54, 54
		x.pmp.mapping[11]++
		x.tick(4 * time.Second)
		if x.pcp.calls != 1 || len(x.pmp.suggestions) != 2 || x.pmp.suggestions[1] != 43981 || len(x.changes) != 2 || x.changes[1].Port() != 43982 {
			t.Fatal(x.changes, x.pmp.suggestions)
		}
		stop()
		synctest.Wait()
		if len(x.changes) != 3 || x.changes[2].IsValid() || x.LeaseStatus().Reason != "stopped" {
			t.Fatal(x.changes)
		}
	})
}

func TestLeaseExclusion(t *testing.T) {
	for _, mode := range []string{"lost", "malformed", "private", "long", "restart"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := newOwner(t, "pcp", "nat-pmp")
				wait := lease
				x.pcp.change = func(b []byte) ([]byte, error) {
					switch mode {
					case "lost":
						return nil, errors.New("sensitive transport detail")
					case "malformed":
						b[24]++
					case "private":
						b[56] = 10
						wait = 8 * time.Second
					case "long":
						binary.BigEndian.PutUint32(b[4:], 3605)
						wait = lease + 5*time.Second
					case "restart":
						if x.pcp.calls == 2 {
							binary.BigEndian.PutUint32(b[8:], 1)
							wait = 8 * time.Second
						}
					}
					return b, nil
				}
				defer x.start(t)()
				if mode == "restart" {
					x.tick(4 * time.Second)
				}
				s := x.LeaseStatus()
				if !s.Expires.IsZero() || s.Protocol != "" || (s.Reason != "protocol unavailable" && s.Reason != "no public address" && s.Reason != "gateway restarted") {
					t.Fatal(s)
				}
				x.tick(wait - time.Millisecond)
				if x.pmp.queries != 0 || x.public.IsValid() {
					t.Fatal("overlapping allocation")
				}
				x.tick(time.Millisecond)
				if x.LeaseStatus().Protocol != "nat-pmp" || len(x.pmp.suggestions) != 1 {
					t.Fatal(x.LeaseStatus())
				}
			})
		})
	}
}

func TestLeaseMove(t *testing.T) {
	for _, mode := range []string{"same", "in flight", "path", "ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := newOwner(t, "nat-pmp", "pcp")
				wait := 8 * time.Second
				if mode == "in flight" {
					x.pmp.onMap = func() error { x.Moved(); return nil }
					wait = lease
				}
				defer x.start(t)()
				x.pmp.onMap = nil
				switch mode {
				case "same":
					x.Moved()
				case "path":
					x.lan.Local = netip.MustParsePrefix("192.168.1.3/24")
					x.tick(4 * time.Second)
					wait -= 4 * time.Second
				case "ambiguous":
					x.lan.Routes += x.lan.Routes
					x.tick(4 * time.Second)
					wait -= 4 * time.Second
				}
				synctest.Wait()
				if x.public.IsValid() || !x.LeaseStatus().Expires.IsZero() || (mode == "in flight" && len(x.changes) != 0) {
					t.Fatal(x.changes)
				}
				x.lan = testLAN()
				x.Moved()
				synctest.Wait()
				x.tick(wait - time.Millisecond)
				if len(x.pmp.suggestions) != 1 || x.pcp.calls != 0 {
					t.Fatal("move lost exclusion")
				}
				x.tick(time.Millisecond)
				if len(x.pmp.suggestions) != 2 || x.pmp.suggestions[1] != 0 || x.LeaseStatus().Protocol != "nat-pmp" {
					t.Fatal(x.pmp.suggestions)
				}
			})
		})
	}
}

func TestLeaseLostRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newOwner(t, "pcp", "nat-pmp")
		defer x.start(t)()
		initial := x.LeaseStatus()
		x.pcp.change = func([]byte) ([]byte, error) {
			if x.pcp.calls == 3 {
				time.Sleep(4 * time.Second)
			}
			return nil, context.DeadlineExceeded
		}
		x.tick(4 * time.Second)
		if s := x.LeaseStatus(); s.Expires != initial.Expires || s.Reason != "renewal delayed" || !x.public.IsValid() {
			t.Fatal(s)
		}
		x.tick(4 * time.Second)
		if x.public.IsValid() || x.LeaseStatus().Reason != "expired" || x.pcp.calls != 3 {
			t.Fatal(x.LeaseStatus())
		}
		x.tick(2 * time.Second)
		if x.pmp.queries != 0 || x.public.IsValid() {
			t.Fatal("unsafe fallback")
		}
		x.tick(lease)
		if x.LeaseStatus().Protocol != "nat-pmp" {
			t.Fatal(x.LeaseStatus())
		}
	})
}

func TestLeaseBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newOwner(t, "nat-pmp", "pcp")
		x.pmp.address[8] = 10
		x.pcp.change = func(b []byte) ([]byte, error) { b[3] = 10; return b, nil }
		defer x.start(t)()
		x.tick(retry - time.Millisecond)
		if x.pmp.queries != 1 || len(x.pmp.suggestions) != 0 || x.pcp.calls != 1 || len(x.changes) != 0 {
			t.Fatal("unbounded retries")
		}
		x.tick(time.Millisecond)
		if x.pmp.queries != 2 || x.pcp.calls != 2 {
			t.Fatal("missing retry")
		}
		x.pmp.address[8] = 8
		x.tick(retry)
		if s := x.LeaseStatus(); s.Protocol != "nat-pmp" || s.Reason != "" {
			t.Fatal("stale primary failure", s)
		}
	})
}

func TestLeaseSnapshotFence(t *testing.T) {
	for _, stage := range []string{"address", "mapping"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := newOwner(t, "nat-pmp")
				exchange := x.owner.pmp.exchange
				x.owner.pmp.exchange = func(ctx context.Context, local netip.Addr, to netip.AddrPort, b []byte) ([]byte, error) {
					reply, err := exchange(ctx, local, to, b)
					if (stage == "address" && len(b) == 2) || (stage == "mapping" && len(b) == 12) {
						x.lan = LAN{}
					}
					return reply, err
				}
				defer x.start(t)()
				if x.LeaseStatus().Reason != "no eligible gateway" || len(x.changes) != 0 || x.pcp.calls != 0 || (stage == "address" && len(x.pmp.suggestions) != 0) {
					t.Fatal("stale path used")
				}
			})
		})
	}
}

func TestLeaseOversized(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newOwner(t, "nat-pmp", "pcp")
		x.pmp.mapping[7] = 1 // gateway restarted after the address query
		binary.BigEndian.PutUint32(x.pmp.mapping[12:], 3602)
		defer x.start(t)()
		x.tick(lease)
		if x.pcp.calls != 0 || len(x.changes) != 0 {
			t.Fatal("oversized grant ignored")
		}
		x.tick(2 * time.Second)
		if x.LeaseStatus().Protocol != "pcp" {
			t.Fatal(x.LeaseStatus())
		}
	})
}

func TestLeaseSingleRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newOwner(t, "pcp")
		stop := x.start(t)
		other := x.start(t)
		other()
		synctest.Wait()
		if x.pcp.calls != 1 || !x.public.IsValid() {
			t.Fatal("second run disturbed owner")
		}
		stop()
		synctest.Wait()
		if x.public.IsValid() || x.pcp.calls != 1 {
			t.Fatal("owner restarted")
		}
	})
}

func TestLeaseLongMove(t *testing.T) {
	for _, protocol := range []string{"nat-pmp", "pcp"} {
		t.Run(protocol, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := newOwner(t, protocol)
				x.pcp.seconds = 0xffffffff
				binary.BigEndian.PutUint32(x.pmp.mapping[12:], 0xffffffff)
				defer x.start(t)()
				if x.public.IsValid() {
					t.Fatal("published oversized lease")
				}
				x.lan.Routes = fmt.Sprintf("eth0 00000000 %08X 0003 0 0 100 00000000\n", binary.NativeEndian.Uint32([]byte{192, 168, 1, 3}))
				calls := 0
				other := func(_ context.Context, _ netip.Addr, to netip.AddrPort, b []byte) ([]byte, error) {
					if to.String() != "192.168.1.3:5351" {
						t.Error("contacted excluded gateway")
					}
					if b[0] == 2 {
						calls++
						return mapAnswer(b, x.pcp.external, 50, 8), nil
					}
					if len(b) == 2 {
						return newPMP().address, nil
					}
					calls++
					return newPMP().mapping, nil
				}
				x.owner.pmp.exchange, x.owner.pcp.exchange = other, other
				x.Moved()
				synctest.Wait()
				x.tick(lease - time.Millisecond)
				if calls != 0 {
					t.Fatal("skipped global hold")
				}
				x.tick(time.Millisecond)
				if calls != 1 || !x.public.IsValid() {
					t.Fatal("stranded other network")
				}
				x.lan = testLAN()
				x.Moved()
				synctest.Wait()
				x.tick(lease)
				if calls != 1 || x.public.IsValid() {
					t.Fatal("forgot original exclusion")
				}
			})
		})
	}
}

func TestLeaseSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newOwner(t, "pcp")
		defer x.start(t)()
		first, endpoint := x.LeaseSnapshot()
		if first.Protocol != "pcp" || endpoint != x.pcp.external || time.Until(first.Expires) != 8*time.Second {
			t.Fatal(first)
		}
		x.pcp.epoch += 4
		x.tick(4 * time.Second)
		renewed, endpoint := x.LeaseSnapshot()
		if renewed.Expires.Sub(first.Expires) != 4*time.Second || endpoint != x.pcp.external || x.pcp.calls != 2 {
			t.Fatal(renewed)
		}
		x.Moved()
		s, a := x.LeaseSnapshot()
		if a.IsValid() || s.Protocol != "" || !s.Expires.IsZero() {
			t.Fatal("stale lease after move")
		}
	})
}
