package node

import (
	"fmt"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Use #89's real selector and responders, but isolate the destination from
// every second hop. Open only the last relay in the actual cyclic order.
func TestRelayLastHop(t *testing.T) {
	for _, size := range []int{20, 70} {
		for _, rtt := range []time.Duration{40 * time.Millisecond, 2800 * time.Millisecond} {
			t.Run(fmt.Sprintf("%d/%s", size, rtt), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { lastHop(t, size, rtt) })
			})
		}
	}
}

func lastHop(t *testing.T, size int, rtt time.Duration) {
	m := newScaleMesh(t, size)
	src, dst := scaleAddr(0), scaleAddr(1)
	m.net.SetDrop(func(a, b netip.AddrPort) bool { return (a == dst || b == dst) && a != src && b != src })
	time.Sleep(15250 * time.Millisecond)
	m.direct(t)
	n := m.nodes[0]
	target := m.key(1)
	n.mu.Lock()
	p := n.peers[target]
	if size == 20 {
		// Force the last hop outside the full table. The short rotation
		// can otherwise refresh every occupied slot before one expires.
		for _, via := range n.relayPool {
			if via != target && p.relays[via] == nil {
				p.relayCursor = via
				break
			}
		}
		if len(p.relays) != maxMemberPaths || p.relays[p.relayCursor] != nil {
			n.mu.Unlock()
			t.Fatal("expected a full table and untracked winner")
		}
	}
	last := p.relayCursor
	n.mu.Unlock()
	var winner netip.AddrPort
	channels := map[netip.AddrPort]*wire.Channel{}
	for i := 2; i < size; i++ {
		channels[scaleAddr(i)] = m.nodes[i].peers[m.key(0)].channel
		if m.key(i) == last {
			winner = scaleAddr(i)
		}
	}
	if !winner.IsValid() {
		t.Fatal("missing last candidate")
	}
	m.net.SetLatency(func(a, b netip.Addr) time.Duration {
		if a == dst.Addr() && b == winner.Addr() || a == winner.Addr() && b == dst.Addr() {
			return rtt/2 - 10*time.Millisecond
		}
		return 10 * time.Millisecond
	})

	// Tap and drop run under the same simnet lock. Count only control
	// requests via a member for this destination, excluding tunnel data.
	var packet []byte
	m.net.SetTap(func(data []byte) { packet = data })
	receiver := m.nodes[1].peers[m.key(0)].channel
	seen := map[netip.AddrPort]bool{}
	attempts, first := 0, 0
	m.net.SetDrop(func(a, b netip.AddrPort) bool {
		if a == src && channels[b] != nil {
			if typ, body, err := channels[b].Open(packet); err == nil && typ == wire.TypeRelay {
				if key, inner, ok := wire.ParseRelayBody(body); ok && key == target {
					if kind, _, err := receiver.Open(inner); err != nil || kind != wire.TypePing {
						return false
					}
					attempts++
					seen[b] = true
					if b == winner && first == 0 {
						first = len(seen)
					}
				}
			}
		}
		return (a == dst || b == dst) && a != winner && b != winner
	})
	start := time.Now()
	msg := make([]byte, 64)
	msg[0], msg[4] = 4, 37
	for time.Since(start) < 6*time.Second+rtt*3/2 {
		n.SendTunnel(target, [][]byte{msg})
		select {
		case tag := <-m.delivered:
			if tag != 37 {
				t.Fatal("wrong delivery")
			}
			m.net.SetDrop(nil)
			n.mu.Lock()
			r := p.relays[last]
			proved := p.active.via == last && r.alive(time.Now()) && r.rtt == rtt
			n.mu.Unlock()
			if first != size-2 || !proved {
				t.Fatalf("winner rank=%d proved=%t", first, proved)
			}
			t.Logf("delivery=%v distinct=%d probes=%d", time.Since(start), first, attempts)
			// A fresh authenticated direct Ping must get an independent
			// return probe even when all relay slots were in use.
			back := time.Now()
			m.nodes[1].mu.Lock()
			m.nodes[1].ping(m.nodes[1].peers[m.key(0)], route{addr: src}, back)
			m.nodes[1].mu.Unlock()
			time.Sleep(50 * time.Millisecond)
			n.mu.Lock()
			fresh := p.direct.lastPong.After(back)
			n.mu.Unlock()
			if !fresh {
				t.Fatal("new direct proof delayed")
			}
			// Drain any high-latency frames already on the second hop.
			for time.Since(back) < rtt/2+time.Second {
				select {
				case <-m.delivered:
				case <-time.After(50 * time.Millisecond):
				}
			}
			return
		case <-time.After(50 * time.Millisecond):
		}
		n.mu.Lock()
		ok := len(p.relays) <= maxMemberPaths
		pending := map[wire.Key]bool{}
		for _, sent := range p.probes {
			if sent.cold {
				if pending[sent.route.via] || p.relays[sent.route.via] != nil {
					ok = false
				}
				pending[sent.route.via] = true
			} else if sent.route.kind() == PathRelay && p.relays[sent.route.via] == nil {
				ok = false
			}
		}
		if len(pending) > coldBatch*(1+int(probeExpiry/usePing)) {
			ok = false
		}
		n.mu.Unlock()
		if !ok {
			t.Fatal("relay cap exceeded or live transaction lost its path")
		}
	}
	t.Fatal("no matching relay delivery")
}

func TestSmallRelayBudget(t *testing.T) {
	for _, size := range []int{3, 4, 5} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newScaleMesh(t, size)
				time.Sleep(65250 * time.Millisecond)
				m.direct(t)
				since := time.Now()
				start := m.socket.tx.packets.Load()
				n := m.nodes[0]
				for range 120 {
					time.Sleep(tickInterval)
					n.mu.Lock()
					for _, p := range n.peers {
						live := false
						for _, r := range p.relays {
							live = live || r.alive(time.Now()) && !r.down(time.Now())
						}
						if !live {
							n.mu.Unlock()
							t.Fatal("gap in measured backups")
						}
					}
					n.mu.Unlock()
				}
				m.direct(t)
				n.mu.Lock()
				defer n.mu.Unlock()
				for _, p := range n.peers {
					if len(p.relays) != size-2 {
						t.Fatal("missing alternative")
					}
					for _, r := range p.relays {
						if r.lastPong.Before(since) {
							t.Fatal("alternative skipped for a minute")
						}
					}
				}
				tx := m.socket.tx.packets.Load() - start
				t.Logf("idle TX=%d", tx)
				if tx != int64((size-1)*(30+6)) {
					t.Fatal("exceeded combined healthy budget")
				}
			})
		})
	}
}

// A fresh outage probe can wait outside the path table until the destination
// answers. Its transaction must survive later batches and expire normally.
func TestRelayColdAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, p, hop, sender := relayFixture(t)
		for i := 3; i < 70; i++ {
			key := wire.Key{byte(i)}
			n.peers[key] = &peer{info: wire.Peer{Key: key}, directAddr: scaleAddr(i), channel: hop.channel}
		}
		start := time.Now()
		refreshHops(n, start)
		p.direct.waiting = start.Add(-time.Second)
		p.direct.lastPing = start
		n.probeMembers(p, urgentPing, start)
		if len(p.probes) != coldBatch || len(p.relays) != 0 {
			t.Fatal("expected an outage batch without path allocations")
		}
		var tx uint64
		var over route
		for tx = range p.probes {
			over = p.probes[tx].route
			break
		}
		for range 5 {
			time.Sleep(usePing)
			n.maintain(p, time.Now())
		}
		time.Sleep(300 * time.Millisecond)
		packet, err := sender.SealJSON(wire.TypePong, wire.Pong{Tx: tx})
		if err != nil {
			t.Fatal(err)
		}
		n.handlePeer(p.info.Key, over, packet)
		if r := p.relays[over.via]; r == nil || r.rtt != 2800*time.Millisecond || p.active.kind() != PathDirect {
			t.Fatal("lost late measurement or skipped sustained proof")
		}
		time.Sleep(250 * time.Millisecond)
		n.maintain(p, time.Now())
		for _, sent := range p.probes {
			if sent.sent == start {
				t.Fatal("expired cold transaction retained")
			}
		}
	})
}

func TestRelayColdFullTable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, p, hop, sender := relayFixture(t)
		now := time.Now()
		p.active, p.demandStart = route{}, now
		p.relayCursor = wire.Key{2}
		for i := 3; i < 3+maxMemberPaths; i++ {
			key := wire.Key{byte(i)}
			n.peers[key] = &peer{info: wire.Peer{Key: key}, directAddr: scaleAddr(i), channel: hop.channel}
			p.relays[wire.Key{byte(i + 20)}] = &path{lastPing: now.Add(-probeExpiry + time.Millisecond)}
		}
		refreshHops(n, now)
		n.probeMembers(p, pathPing, now)
		if len(p.probes) != coldBatch || len(p.relays) != maxMemberPaths {
			t.Fatal("protected slots blocked first attempts")
		}
		time.Sleep(20 * time.Millisecond)
		for tx, sent := range p.probes {
			packet, err := sender.SealJSON(wire.TypePong, wire.Pong{Tx: tx})
			if err != nil {
				t.Fatal(err)
			}
			n.handlePeer(p.info.Key, sent.route, packet)
			if !p.relays[sent.route.via].alive(time.Now()) || len(p.relays) != maxMemberPaths {
				t.Fatal("reply did not reclaim an expired slot")
			}
		}
	})
}
