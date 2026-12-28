package node_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const (
	dupTick     = 20 * time.Millisecond
	dupCount    = 400    // even IDs A -> B, odd IDs B -> A
	dupBudget   = 30_000 // both hops, both directions, UDP payload bytes
	dupWindow   = time.Second
	dupDeadline = 40 * time.Millisecond
)

type dupModel struct {
	name        string
	loss        int
	hop         time.Duration
	shared, cut bool
}

// A fresh draw indexed by message and path. A shared ingress erases both
// copies together. Control traffic never advances a data stream.
func (m dupModel) lost(seed uint64, id int, relay bool) bool {
	stream := 2 * id
	if relay && !m.shared {
		stream++
	}
	return rand.New(rand.NewPCG(seed, uint64(stream))).IntN(100) < m.loss
}

// Tagged stand-ins for 160-byte encrypted DATA. The separate tunnel test
// exercises actual WireGuard replay rejection outside the virtual clock.
func dupMessage(id int) []byte {
	p := bytes.Repeat([]byte{0x52}, 160)
	binary.LittleEndian.PutUint32(p, 4)
	binary.BigEndian.PutUint32(p[4:], uint32(id))
	return p
}

type dupArrival struct {
	id    int
	at    time.Time
	relay bool
}

type dupResult struct {
	sent, forwarded, total, peak  int
	copies, reserved, extra       int
	switches, miss, late, repeats int
	first                         [dupCount]time.Duration
}

// One real selector per endpoint. C is a willing member with no allowance
// limit. All copy decisions live here, outside Node and its relay policy.
func dupSession(t *testing.T, m dupModel, seed uint64, enabled bool) dupResult {
	var net simnet.Network
	net.SetLatency(func(a, b netip.Addr) time.Duration {
		if a == hostC || b == hostC {
			return m.hop
		}
		return 8 * time.Millisecond
	})
	a, b, c := net.Host(hostA.String(), simnet.Open), net.Host(hostB.String(), simnet.Open), net.Host(hostC.String(), simnet.Open)
	endpoints := []*simnet.Host{a, b}
	via := netip.AddrPortFrom(hostC, 1000)
	var channels [2]*wire.Channel
	var keys [2]wire.Key
	arrivals := make(chan dupArrival, 2*dupCount+4)
	o := options{
		inspect: func(t *testing.T, _ *wire.Identity, ids []*wire.Identity) {
			for i := range endpoints {
				ch, err := ids[i].Channel(ids[2].Public())
				if err != nil {
					t.Fatal(err)
				}
				channels[i], keys[i] = ch, ids[i].Public()
			}
		},
		onTunnel: func(i int, p []byte, from node.Source) {
			id := int(binary.BigEndian.Uint32(p[4:]))
			relay := !from.Addr.IsValid()
			if id >= dupCount+2 || i != 1-id%2 || !bytes.Equal(p, dupMessage(id)) || relay && from.Origin != keys[id%2] {
				t.Error("wrong destination, origin or message")
				return
			}
			arrivals <- dupArrival{id, time.Now(), relay}
		},
	}
	nodes := startWith(t, o, net.Host(serverAddr.Addr().String(), simnet.Open), serverAddr, a, b, c)
	time.Sleep(30 * time.Second)
	sendVia := func(i int, frame []byte) {
		if n, err := endpoints[i].WriteToUDPAddrPort(frame, via); err != nil || n != len(frame) {
			t.Fatalf("relay write %d: %v", n, err)
		}
	}
	// Prove the complete secondary route with tagged data in each direction.
	// Both arms do this before measurement. No status-only inference.
	for i := range endpoints {
		if path(t, nodes[i], fmt.Sprint("n", 1-i)).Path != node.PathDirect {
			t.Fatal("direct not ready")
		}
		sendVia(i, channels[i].SealTunnel(wire.TypeRelay, keys[1-i], dupMessage(dupCount+i)))
	}
	time.Sleep(100 * time.Millisecond)
	var proof [2]time.Time
	for len(arrivals) > 0 {
		got := <-arrivals
		if !got.relay || got.id < dupCount {
			t.Fatal("bad relay proof")
		}
		proof[got.id%2] = got.at
	}
	if proof[0].IsZero() || proof[1].IsZero() {
		t.Fatal("unconfirmed relay")
	}

	var r dupResult
	start := time.Now()
	var packet []byte
	var bins [dupCount/2*dupTick/(100*time.Millisecond) + 2]int // aligned 100 ms intervals including drain
	var routes [dupCount][]bool
	// simnet calls tap and drop consecutively under the same lock.
	net.SetTap(func(p []byte) { packet = p })
	net.SetDrop(func(from, to netip.AddrPort) bool {
		elapsed := time.Since(start)
		outage := m.cut && between(from, to) && elapsed >= 200*time.Millisecond && elapsed < 2600*time.Millisecond
		_, relay := wire.TunnelSender(packet)
		if !relay && !wire.IsTunnel(packet) {
			return outage
		}
		r.total += len(packet)
		bins[elapsed/(100*time.Millisecond)] += len(packet)
		if len(packet) < 160 {
			t.Error("short DATA")
			return true
		}
		id := int(binary.BigEndian.Uint32(packet[len(packet)-160+4:]))
		if id >= dupCount {
			t.Error("unknown DATA")
			return true
		}
		if from.Addr() == hostC {
			if len(routes[id]) == 2 {
				r.extra += len(packet)
			}
			r.forwarded += len(packet)
			return false
		}
		if len(routes[id]) > 0 {
			if elapsed >= dupWindow {
				t.Error("copy outside window")
			}
			r.extra += len(packet)
		}
		routes[id] = append(routes[id], relay)
		r.sent += len(packet)
		return outage || m.lost(seed, id, relay)
	})
	for tick := range dupCount / 2 {
		for i := range endpoints {
			id := tick*2 + i
			msg := dupMessage(id)
			nodes[i].SendTunnel(keys[1-i], [][]byte{msg})
			if !enabled || time.Since(start) >= dupWindow || time.Since(proof[i]) >= dupWindow {
				continue
			}
			// Observe the actual synchronous first send. Never duplicate a relay
			// primary or a packet for which the selector found no path.
			if len(routes[id]) != 1 || routes[id][0] {
				continue
			}
			frame := channels[i].SealTunnel(wire.TypeRelay, keys[1-i], msg)
			if r.reserved+2*len(frame) > dupBudget {
				continue
			}
			r.reserved += 2 * len(frame)
			r.copies++
			sendVia(i, frame)
		}
		time.Sleep(dupTick)
	}
	time.Sleep(100 * time.Millisecond)
	net.SetDrop(nil)
	net.SetTap(nil)
	r.peak = slices.Max(bins[:])
	for id, hops := range routes {
		if len(hops) == 0 || len(hops) > 2 || len(hops) == 2 && (!enabled || hops[0] || !hops[1]) {
			t.Fatalf("id %d unexpected sends %v", id, hops)
		}
		if id >= 2 && hops[0] != routes[id-2][0] {
			r.switches++
		}
	}
	for len(arrivals) > 0 {
		got := <-arrivals
		delay := got.at.Sub(start) - time.Duration(got.id/2)*dupTick
		if r.first[got.id] != 0 {
			r.repeats++
			continue
		}
		r.first[got.id] = delay
	}
	var delays, early []time.Duration
	for id, d := range r.first {
		if d == 0 {
			r.miss++
			continue
		}
		if d > dupDeadline {
			r.late++
		}
		delays = append(delays, d)
		if time.Duration(id/2)*dupTick < dupWindow {
			early = append(early, d)
		}
	}
	slices.Sort(delays)
	slices.Sort(early)
	if r.total != r.sent+r.forwarded || r.extra > r.reserved || r.reserved > dupBudget || !enabled && (r.copies != 0 || r.repeats != 0) || len(early) == 0 {
		t.Fatal("invalid accounting")
	}
	t.Logf("seed=%d enabled=%t unique=%d missing=%d late=%d duplicates=%d p50=%v p95=%v early95=%v "+
		"switches=%d copies=%d reserved=%d extra=%d sender=%d forward=%d total=%d peak=%d",
		seed, enabled, len(delays), r.miss, r.late, r.repeats, delays[(len(delays)-1)/2],
		delays[(95*len(delays)-1)/100], early[(95*len(early)-1)/100], r.switches, r.copies, r.reserved, r.extra, r.sent, r.forwarded, r.total, r.peak)
	return r
}

func TestPathDuplication(t *testing.T) {
	for _, m := range []dupModel{
		{"control", 1, 13 * time.Millisecond, false, false},
		{"independent", 20, 13 * time.Millisecond, false, false},
		{"shared", 20, 13 * time.Millisecond, true, false},
		{"slow", 20, 28 * time.Millisecond, false, false},
		{"cut", 5, 13 * time.Millisecond, false, true},
	} {
		t.Run(m.name, func(t *testing.T) {
			for _, seed := range []uint64{40, 41, 42} {
				var base, copyRun dupResult
				synctest.Test(t, func(t *testing.T) { base = dupSession(t, m, seed, false) })
				synctest.Test(t, func(t *testing.T) { copyRun = dupSession(t, m, seed, true) })
				if copyRun.copies != dupBudget/(2*244) || copyRun.repeats == 0 || m.shared && base.first != copyRun.first {
					t.Fatal("missing copies or unexpected shared gain")
				}
				if !m.cut {
					for id, d := range base.first {
						if (d == 0) != m.lost(seed, id, false) || d != 0 && copyRun.first[id] != d {
							t.Fatalf("unpaired direct outcome %d", id)
						}
					}
					if copyRun.total-base.total != copyRun.extra {
						t.Fatal("unexpected extra traffic")
					}
				}
				if m.cut && (base.switches == 0 || copyRun.switches == 0) {
					t.Fatal("selector did not switch")
				}
			}
		})
	}
}
