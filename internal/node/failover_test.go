package node_test

import (
	"encoding/binary"
	"math/rand/v2"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const echoEvery = 50 * time.Millisecond

var (
	hostA = netip.MustParseAddr("198.51.100.1")
	hostB = netip.MustParseAddr("198.51.100.2")
)

// trio is a network of n0 and n1, which exchange data, and n2, which can relay.
type trio struct {
	t       *testing.T
	network simnet.Network
	nodes   []*node.Node
	packets atomic.Int64 // sent by anyone

	mu       sync.Mutex
	answered map[uint32]bool
	next     uint32
}

func newTrio(t *testing.T) *trio {
	n := &trio{t: t, answered: map[uint32]bool{}}
	ready := make(chan struct{})
	n.nodes = startWith(t, options{onTunnel: func(i int, message []byte, from node.Source) {
		<-ready
		seq := binary.BigEndian.Uint32(message[4:])
		if i == 1 {
			n.nodes[1].AnswerTunnel(from, [][]byte{append([]byte(nil), message...)})
			return
		}
		n.mu.Lock()
		n.answered[seq] = true
		n.mu.Unlock()
	}}, n.network.Host("203.0.113.1", simnet.Open), serverAddr,
		n.network.Host(hostA.String(), simnet.PortRestricted), n.network.Host(hostB.String(), simnet.PortRestricted),
		n.network.Host("198.51.100.3", simnet.PortRestricted))
	close(ready)
	n.network.SetLatency(func(_, _ netip.Addr) time.Duration { return 10 * time.Millisecond })
	n.network.SetTap(func([]byte) { n.packets.Add(1) })
	time.Sleep(70 * time.Second)
	n.want(node.PathDirect)
	return n
}

func (n *trio) want(kind node.PathKind) {
	n.t.Helper()
	if p := path(n.t, n.nodes[0], "n1"); p.Path != kind {
		n.t.Fatalf("got %+v, want %v", p, kind)
	}
}

// echo sends data from n0 to n1 for a while, which n1 returns. It returns the longest
// time without an answer and the share of lost messages.
func (n *trio) echo(during time.Duration) (gap time.Duration, loss float64) {
	n.t.Helper()
	to := path(n.t, n.nodes[0], "n1").Key
	first := n.next
	for range during / echoEvery {
		message := make([]byte, 64)
		message[0] = 4 // WireGuard data
		binary.BigEndian.PutUint32(message[4:], n.next)
		n.next++
		n.nodes[0].SendTunnel(to, [][]byte{message})
		time.Sleep(echoEvery)
	}
	time.Sleep(time.Second)
	n.mu.Lock()
	defer n.mu.Unlock()
	run, lost := time.Duration(0), 0
	for seq := first; seq < n.next; seq++ {
		if n.answered[seq] {
			run = 0
			continue
		}
		lost++
		run += echoEvery
		gap = max(gap, run)
	}
	return gap, float64(lost) / float64(n.next-first)
}

// switches watches the path from n0 to n1 and counts how often its kind changes.
func (n *trio) switches(during time.Duration) int {
	last, count := path(n.t, n.nodes[0], "n1").Path, 0
	for range during / (100 * time.Millisecond) {
		time.Sleep(100 * time.Millisecond)
		if now := path(n.t, n.nodes[0], "n1").Path; now != last {
			last = now
			count++
		}
	}
	return count
}

func between(from, to netip.AddrPort) bool {
	return from.Addr() == hostA && to.Addr() == hostB || from.Addr() == hostB && to.Addr() == hostA
}

func TestFailoverIsFast(t *testing.T) {
	for name, drop := range map[string]func(from, to netip.AddrPort) bool{
		"both directions": between,
		"one direction":   func(from, to netip.AddrPort) bool { return between(from, to) && to.Addr() == hostB },
		"way back":        func(from, to netip.AddrPort) bool { return between(from, to) && to.Addr() == hostA },
	} {
		t.Run(name, func(t *testing.T) {
			// The moment of the failure relative to the regular probes matters.
			for offset := time.Duration(0); offset < 2*time.Second; offset += 330 * time.Millisecond {
				synctest.Test(t, func(t *testing.T) {
					n := newTrio(t)
					n.echo(3*time.Second + offset)
					n.network.SetDrop(drop)
					gap, _ := n.echo(10 * time.Second)
					n.want(node.PathRelay)
					t.Logf("offset %v: interrupted for %v", offset, gap)
					if gap > 2500*time.Millisecond {
						t.Errorf("offset %v: interrupted for %v", offset, gap)
					}

					// The way back must not lose anything, and wait until punching works.
					n.network.SetDrop(nil)
					if gap, _ := n.echo(80 * time.Second); gap > 0 {
						t.Errorf("returning to the direct path interrupted for %v", gap)
					}
					n.want(node.PathDirect)
				})
			}
		})
	}
}

func TestIdleFailover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newTrio(t)
		n.network.SetDrop(between)
		time.Sleep(3500 * time.Millisecond)
		n.want(node.PathRelay)
	})
}

func TestMoveWithoutServer(t *testing.T) {
	for _, tc := range []struct{ rebind, signal bool }{
		{true, false}, {true, true}, {false, true},
	} {
		synctest.Test(t, func(t *testing.T) {
			var network simnet.Network
			network.SetLatency(func(_, _ netip.Addr) time.Duration { return 10 * time.Millisecond })
			a := network.Host(hostA.String(), simnet.Open)
			b := network.Host(hostB.String(), simnet.FullCone)
			var received atomic.Bool
			nodes := startWith(t, options{onTunnel: func(i int, _ []byte, _ node.Source) {
				if i == 1 {
					received.Store(true)
				}
			}}, network.Host(serverAddr.Addr().String(), simnet.Open), serverAddr, a, b)
			time.Sleep(time.Minute)
			var sent atomic.Int32
			network.SetDrop(func(from, to netip.AddrPort) bool {
				if from.Addr() == hostB && to.Addr() == hostA {
					sent.Add(1)
				}
				return from == serverAddr || to == serverAddr
			})
			time.Sleep(time.Minute + 800*time.Millisecond)
			first := path(t, nodes[0], "n1")
			wantPath(t, nodes[1], node.PathDirect)
			if tc.rebind {
				b.Rebind()
			}
			sent.Store(0)
			start := time.Now()
			if tc.signal {
				nodes[1].Moved()
			}
			data := make([]byte, 64)
			data[0] = 4
			for !received.Load() && time.Since(start) < 4*time.Second {
				nodes[0].SendTunnel(first.Key, [][]byte{data})
				time.Sleep(20 * time.Millisecond)
			}
			elapsed := time.Since(start)
			if !received.Load() || tc.signal && elapsed > 500*time.Millisecond {
				t.Errorf("%+v: did not recover in time, waited %v", tc, elapsed)
			}
			time.Sleep(10*time.Second - elapsed)
			t.Logf("%+v: first data within %v, returning control packets in 10s: %d", tc, elapsed, sent.Load())
			if !tc.rebind && sent.Load() > 12 {
				t.Error("rechecking a working path triggered a probe burst")
			}
			wantPath(t, nodes[1], node.PathDirect)
		})
	}
}

func TestPeerRebindWithoutServer(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var network simnet.Network
			a := network.Host(hostA.String(), simnet.Open)
			b := network.Host(hostB.String(), simnet.FullCone)
			var received atomic.Bool
			nodes := startWith(t, options{onTunnel: func(i int, _ []byte, _ node.Source) {
				if i == 1 {
					received.Store(true)
				}
			}}, network.Host(serverAddr.Addr().String(), simnet.Open), serverAddr, a, b)
			time.Sleep(time.Minute)
			offline := func(from, to netip.AddrPort) bool { return from == serverAddr || to == serverAddr }
			network.SetDrop(offline)
			time.Sleep(time.Minute)
			before := path(t, nodes[0], "n1")
			if before.Path != node.PathDirect || nodes[0].Status().Connected {
				t.Fatal("expected a direct path without a server")
			}
			if blocked {
				network.SetDrop(func(from, to netip.AddrPort) bool {
					return offline(from, to) || from.Addr() == hostA && to.Addr() == hostB
				})
			}
			b.Rebind()
			time.Sleep(3500 * time.Millisecond)
			if blocked {
				if path(t, nodes[0], "n1").Endpoint != before.Endpoint {
					t.Fatal("an incoming ping alone moved the direct path")
				}
				network.SetDrop(offline)
				time.Sleep(time.Second)
			}
			after := path(t, nodes[0], "n1")
			if after.Path != node.PathDirect || after.Endpoint == before.Endpoint {
				t.Fatalf("blocked=%v: did not follow the new port, path %s via %s", blocked, after.Path, after.Endpoint)
			}
			message := make([]byte, 64)
			message[0] = 4
			nodes[0].SendTunnel(before.Key, [][]byte{message})
			time.Sleep(100 * time.Millisecond)
			if !received.Load() {
				t.Fatal("no data arrived at the new port")
			}
		})
	}
}

// A burst of loss can look like a complete outage. The first reply afterwards
// does not mean that the direct path has stopped losing packets.
func TestLossAfterOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newTrio(t)
		n.network.SetDrop(between)
		time.Sleep(3500 * time.Millisecond)
		n.want(node.PathRelay)

		n.network.SetDrop(nil)
		time.Sleep(3 * time.Second)
		n.network.SetDrop(func(from, to netip.AddrPort) bool {
			return from.Addr() == hostA && to.Addr() == hostB
		})
		time.Sleep(350 * time.Millisecond)
		n.network.SetDrop(nil)
		time.Sleep(3 * time.Second)
		n.want(node.PathRelay)
		time.Sleep(15 * time.Second)
		n.want(node.PathDirect)
	})
}

func TestLossIsNoticedSoon(t *testing.T) {
	var times []time.Duration
	for seed := range uint64(100) { // the times vary a lot
		synctest.Test(t, func(t *testing.T) {
			n := newTrio(t)
			random := rand.New(rand.NewPCG(seed, 1)) // called with the network locked
			n.network.SetDrop(func(from, to netip.AddrPort) bool {
				return between(from, to) && to.Addr() == hostB && random.IntN(100) < 30
			})
			began := time.Now()
			for path(t, n.nodes[0], "n1").Path != node.PathRelay {
				n.echo(500 * time.Millisecond)
				if time.Since(began) > time.Minute {
					t.Fatalf("seed %d: still on the lossy path after a minute", seed)
				}
			}
			times = append(times, time.Since(began))
			if _, loss := n.echo(20 * time.Second); loss > 0.01 {
				t.Errorf("seed %d: lost %.0f%% after the switch", seed, 100*loss)
			}
		})
	}
	slices.Sort(times)
	t.Logf("switched after %v in the middle, %v at most", times[len(times)/2], times[len(times)-1])
	if times[len(times)/2] > 9*time.Second {
		t.Error("too slow")
	}
}

// drop loses a share of the packets that go directly from n0 to n1.
func (n *trio) drop(percent int, seed uint64) {
	random := rand.New(rand.NewPCG(seed, 1)) // called with the network locked
	n.network.SetDrop(func(from, to netip.AddrPort) bool {
		return between(from, to) && to.Addr() == hostB && random.IntN(100) < percent
	})
}

// Losses of n0's probes and of its replies to n1 must not depend on which
// goroutine happens to send first. They cross the same one-way link, but
// feed two different estimators. Give each stream its own seeded draw.
func (n *trio) dropByType(percent int, seed uint64) func() {
	classify := node.Classifier(n.nodes[1], path(n.t, n.nodes[1], "n0").Key)
	probes := rand.New(rand.NewPCG(seed, 1))
	replies := rand.New(rand.NewPCG(seed, 2))
	other := rand.New(rand.NewPCG(seed, 3))
	var kind wire.Type
	var sawProbe, sawReply bool
	// The simulator taps a packet and applies its filter under one lock.
	n.network.SetTap(func(packet []byte) {
		n.packets.Add(1)
		kind = classify(packet)
	})
	n.network.SetDrop(func(from, to netip.AddrPort) bool {
		if !between(from, to) || to.Addr() != hostB {
			return false
		}
		switch kind {
		case wire.TypePing:
			sawProbe = true
			return probes.IntN(100) < percent
		case wire.TypePong:
			sawReply = true
			return replies.IntN(100) < percent
		}
		return other.IntN(100) < percent
	})
	return func() {
		n.network.SetDrop(nil)
		n.network.SetTap(func([]byte) { n.packets.Add(1) })
		if !sawProbe || !sawReply {
			n.t.Error("expected both direct probes and replies on the lossy link")
		}
	}
}

// The 200 ms direct path and the 210 ms relay cross the same distance.
// Only the direct path starts losing packets.
func TestLossAcrossRegionsAndBack(t *testing.T) {
	for seed := range uint64(6) {
		synctest.Test(t, func(t *testing.T) {
			n := newTrio(t)
			n.network.SetLatency(func(from, to netip.Addr) time.Duration {
				if from == hostA && to == hostB || from == hostB && to == hostA {
					return 100 * time.Millisecond
				}
				return 52500 * time.Microsecond
			})
			time.Sleep(2 * time.Minute)
			n.want(node.PathDirect)
			began := time.Now()
			restore := n.dropByType(10, seed)
			time.Sleep(3 * time.Minute)
			n.want(node.PathRelay)
			if _, loss := n.echo(10 * time.Second); loss > 0 {
				t.Errorf("lost %.1f%% through the relay", 100*loss)
			}
			restore()
			time.Sleep(time.Minute)
			n.want(node.PathDirect)
			changes := after(history(t, n.nodes[0], "n1"), began)
			if len(changes) != 2 || changes[0].Reason != node.ReasonLoss || changes[1].Reason != node.ReasonDirect {
				t.Errorf("seed %d: unexpected switches: %+v", seed, changes)
			}
		})
	}
}

func TestReturnsSoonAfterLoss(t *testing.T) {
	var times []time.Duration
	for seed := range uint64(30) {
		synctest.Test(t, func(t *testing.T) {
			n := newTrio(t)
			n.drop(30, seed)
			time.Sleep(90 * time.Second)
			n.want(node.PathRelay)
			n.network.SetDrop(nil)
			began := time.Now()
			for path(t, n.nodes[0], "n1").Path != node.PathDirect {
				if time.Since(began) > 5*time.Minute {
					t.Fatalf("seed %d: still relayed", seed)
				}
				time.Sleep(100 * time.Millisecond)
			}
			times = append(times, time.Since(began))
		})
	}
	slices.Sort(times)
	t.Logf("returned after %v in the middle, %v at most", times[len(times)/2], times[len(times)-1])
	if times[len(times)-1] > 45*time.Second {
		t.Error("too slow")
	}
}

// The silence of a device that restarts says nothing about the path to it. A shorter
// one than here can look like loss, because it is hardly longer than an interruption.
func TestRestartedPeerIsNotLossy(t *testing.T) {
	for off := 4 * time.Second; off < 100*time.Second; off += 7300 * time.Millisecond {
		t.Run(off.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newClub(t, simnet.PortRestricted, simnet.PortRestricted, simnet.PortRestricted)
				c.serve(0, 1, 2)
				time.Sleep(70 * time.Second)
				c.want(0, paths{"n1": node.PathDirect, "n2": node.PathDirect})
				c.halt[1]()
				time.Sleep(off)
				c.start(1, simnet.PortRestricted)
				time.Sleep(5 * time.Second)
				for _, i := range []int{0, 2} {
					if p := path(t, c.nodes[i], "n1"); p.Path != node.PathDirect || p.Loss > 0.05 {
						t.Errorf("n%d has path %q with %.0f%% loss", i, p.Path, 100*p.Loss)
					}
				}
			})
		})
	}
}

// Moderate loss must not make the path change all the time.
func TestModerateLossSeldomSwitches(t *testing.T) {
	for _, percent := range []int{3, 5, 8, 12} {
		count := 0
		for seed := range uint64(6) {
			synctest.Test(t, func(t *testing.T) {
				n := newTrio(t)
				n.drop(percent, seed)
				time.Sleep(time.Minute)
				count += n.switches(20 * time.Minute)
			})
		}
		t.Logf("%d%% loss: switched %d times in 2 hours", percent, count)
		if count > 36 {
			t.Errorf("%d%% loss: switched %d times in 2 hours", percent, count)
		}
	}
}

// A lossy direct path is still better than an even worse relay.
func TestLeavesWorseRelay(t *testing.T) {
	for seed := range uint64(10) {
		synctest.Test(t, func(t *testing.T) {
			n := newTrio(t)
			n.drop(30, seed)
			time.Sleep(time.Minute)
			n.want(node.PathRelay)
			n.drop(4, seed)
			time.Sleep(10 * time.Minute)
			random := rand.New(rand.NewPCG(seed, 2))
			n.network.SetDrop(func(from, to netip.AddrPort) bool {
				share := 15
				if between(from, to) {
					share = 4
				}
				return (from.Addr() == hostA || to.Addr() == hostA) && random.IntN(100) < share
			})
			time.Sleep(time.Minute)
			direct := 0
			for range 100 {
				time.Sleep(time.Second)
				if path(t, n.nodes[0], "n1").Path == node.PathDirect {
					direct++
				}
			}
			if direct < 90 {
				t.Errorf("seed %d: direct for %d%% of the time", seed, direct)
			}
		})
	}
}

// When everything stalls, for example the Wi-Fi, a relay does not help.
func TestStallDoesNotSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newTrio(t)
		for stall := 300 * time.Millisecond; stall < 8*time.Second; stall += 170 * time.Millisecond {
			n.network.SetDrop(func(from, to netip.AddrPort) bool { return from.Addr() == hostA || to.Addr() == hostA })
			go func() {
				time.Sleep(stall)
				n.network.SetDrop(nil)
			}()
			if count := n.switches(30 * time.Second); count > 0 {
				t.Errorf("a stall of %v switched the path %d times", stall, count)
			}
		}
	})
}

// Loss on the common link of all routes is no reason to switch either.
func TestSharedLossSeldomSwitches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newTrio(t)
		random := rand.New(rand.NewPCG(3, 4))
		n.network.SetDrop(func(from, to netip.AddrPort) bool {
			return (from.Addr() == hostA || to.Addr() == hostA) && random.IntN(100) < 10
		})
		count := n.switches(10 * time.Minute)
		t.Logf("switched %d times in 10 minutes", count)
		if count > 10 {
			t.Errorf("switched %d times", count)
		}
	})
}

// A direct path that fails again and again has to prove itself for longer.
func TestUnstableDirectPathDoesNotFlap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newTrio(t)
		began := time.Now()
		n.network.SetDrop(func(from, to netip.AddrPort) bool {
			return between(from, to) && time.Since(began)%(10*time.Second) < 3*time.Second
		})
		count := n.switches(5 * time.Minute)
		t.Logf("switched %d times in 30 outages", count)
		if count > 12 {
			t.Errorf("switched %d times", count)
		}
	})
}

func TestHealthyPathsNeedLittleTraffic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newTrio(t)
		n.packets.Store(0)
		time.Sleep(10 * time.Minute)
		idle := float64(n.packets.Load()) / 600
		n.packets.Store(0)
		n.echo(time.Minute)
		busy := float64(n.packets.Load()-2*int64(time.Minute/echoEvery)) / 61
		t.Logf("control packets per second in the whole network: %.2f idle, %.2f busy", idle, busy)
		if busy > idle*1.2 {
			t.Error("traffic in both directions causes extra probes")
		}
	})
}
