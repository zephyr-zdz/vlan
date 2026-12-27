package node

import (
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Fixed ordering and a recording socket for scheduler tests. The channels
// only seal outbound packets here. TestRelayDiscovery uses real responders.
func probeMesh(t *testing.T) (*Node, *peer) {
	n, p, hop, _ := relayFixture(t)
	p.info.Key = wire.Key{2}
	n.peers = map[wire.Key]*peer{p.info.Key: p}
	for i := 3; i <= 70; i++ {
		key := wire.Key{byte(i)}
		n.peers[key] = &peer{info: wire.Peer{Key: key}, directAddr: scaleAddr(i), channel: hop.channel}
	}
	n.server, n.serverUsed = hop.channel, scaleAddr(0)
	return n, p
}

func refreshHops(n *Node, now time.Time) {
	for _, p := range n.peers {
		p.direct.lastPong = now
	}
	n.refreshRelayPool(now)
}

func TestRelayProbeRotation(t *testing.T) {
	n, p := probeMesh(t)
	now := time.Now()
	warm := wire.Key{3}
	p.relays[warm] = &path{lastPong: now, rtt: time.Millisecond}
	seen := map[wire.Key]int{}
	for round := range 67 {
		refreshHops(n, now)
		p.direct.lastPing = now
		n.maintain(p, now)
		n.maintain(p, now) // a duplicate registration cannot buy another probe
		if len(p.probes) != 2 || len(p.relays) > maxMemberPaths {
			t.Fatalf("round %d: %d probes, %d paths", round, len(p.probes), len(p.relays))
		}
		for tx, sent := range p.probes {
			via := sent.route.via
			seen[via]++
			rtt := 20 * time.Millisecond
			if via == warm {
				rtt = time.Millisecond
			}
			n.confirm(p, sent, now.Add(rtt))
			delete(p.probes, tx)
		}
		now = now.Add(relayScan)
	}
	if seen[warm] != 67 || len(seen) != 68 {
		t.Fatalf("warm probes %d, distinct relays %d", seen[warm], len(seen))
	}
	for i := 4; i <= 70; i++ {
		if seen[wire.Key{byte(i)}] != 1 {
			t.Fatalf("relay %d missed its turn", i)
		}
	}
}

func TestRelayProbePressure(t *testing.T) {
	n, p := probeMesh(t)
	n.self.Relay = true
	p.active = route{}
	start := time.Now()
	seen := map[wire.Key]bool{}
	for step := range 70 {
		now := start.Add(time.Duration(step) * usePing)
		refreshHops(n, now)
		p.direct = path{}
		p.infoAt, n.lastAck = now, now
		n.maintain(p, now)
		n.choose(p, now)
		sentNow := 0
		for _, sent := range p.probes {
			via := sent.route.via
			if p.relays[via] == nil {
				t.Fatal("evicted a path with an outstanding transaction")
			}
			if via != n.cfg.ServerKey && sent.sent == now {
				seen[via] = true
				sentNow++
			}
		}
		if sentNow > 2 || step == 0 && sentNow != 2 || len(p.relays) > maxMemberPaths+1 || p.relays[n.cfg.ServerKey] == nil {
			t.Fatalf("step %d: sent %d, retained %d", step, sentNow, len(p.relays))
		}
		if p.active.kind() != PathNone {
			t.Fatal("unanswered probe selected")
		}
	}
	if len(seen) != 68 {
		t.Fatalf("only tried %d of 68 even after a full rotation", len(seen))
	}
}

func TestRelayProbeRetry(t *testing.T) {
	n, p, hop, _ := relayFixture(t)
	now := time.Now()
	p.direct.lastPing = now
	warm := &path{lastPing: now.Add(-relayScan), lastPong: now.Add(-relayScan), rtt: 10 * time.Millisecond}
	p.relays[hop.info.Key] = warm
	n.maintain(p, now) // lose the scheduled refresh
	retry := now.Add(usePing)
	n.maintain(p, retry)
	if len(p.probes) != 2 || warm.lastPing != retry {
		t.Fatal("overdue backup was not retried")
	}
	for tx, sent := range p.probes {
		if sent.sent == retry {
			n.confirm(p, sent, retry.Add(warm.rtt))
			delete(p.probes, tx)
		}
	}
	after := now.Add(pathTimeout - relayScan + time.Second)
	n.maintain(p, after)
	if !warm.alive(after) || p.relays[hop.info.Key] != warm {
		t.Fatal("one lost refresh expired the backup")
	}
}

func TestRelayProbeProtection(t *testing.T) {
	n, p := probeMesh(t)
	now := time.Now()
	refreshHops(n, now)
	active, warm := wire.Key{3}, wire.Key{4}
	p.active = route{via: active}
	p.direct = path{}
	for i := 3; i < 3+maxMemberPaths; i++ {
		p.relays[wire.Key{byte(i)}] = &path{lastPing: now.Add(-time.Minute), lastPong: now, rtt: time.Duration(i) * time.Millisecond}
	}
	// A newer unanswered attempt should go before older live spares.
	unanswered := wire.Key{9}
	p.relays[unanswered] = &path{lastPing: now.Add(-4 * time.Second)}
	p.relays[warm].loss = 0.001
	p.relayCursor = wire.Key{10}
	n.peers[wire.Key{11}].relayOffer, n.peers[wire.Key{11}].relayProbe = new(false), now
	n.remove(wire.Key{12}) // both snapshot entries are now invalid
	n.started = now
	n.maintain(p, now)
	n.choose(p, now)
	if p.active.via != active || p.relays[warm] == nil || p.relays[wire.Key{13}] == nil || len(p.relays) != maxMemberPaths {
		t.Fatal("lost active path or backup, or trusted a stale snapshot")
	}
	if p.relays[unanswered] != nil {
		t.Fatal("kept an unanswered attempt over a live spare")
	}
	if p.relays[warm].loss != 0.001 {
		t.Fatal("unscheduled time counted as loss")
	}
	n.Recheck("wake")
	if len(p.probes) != 0 || !p.lastExplore.IsZero() || p.active.via != active {
		t.Fatal("wake lost the selection or retained pending work")
	}
	n.maintain(p, now)
	if p.relays[active].lastPing != now || p.relays[wire.Key{14}] == nil {
		t.Fatal("wake did not recheck active path and continue rotation")
	}
}

func TestRelayProbeEviction(t *testing.T) {
	n, p, old, sender := relayFixture(t)
	now := time.Now()
	via := old.info.Key
	p.relays[via] = &path{lastPing: now}
	p.probes[1] = probe{route: route{via: via}, sent: now}
	n.handlePeer(p.info.Key, route{via: via}, sender.Seal(wire.TypePong, []byte("{")))
	if len(p.probes) != 1 || !p.relays[via].lastPong.IsZero() {
		t.Fatal("malformed pong used")
	}

	// The only slot becoming free holds the old transaction. Fill the
	// other slots with recent attempts, and add a new eligible member.
	for i := range maxMemberPaths - 1 {
		p.relays[wire.Key{byte(i + 3)}] = &path{lastPing: now.Add(time.Second)}
	}
	later := now.Add(probeExpiry + time.Millisecond)
	key := wire.Key{20}
	n.peers[key] = &peer{info: wire.Peer{Key: key}, directAddr: scaleAddr(20), channel: old.channel, direct: path{lastPong: later}}
	p.direct.lastPing = later
	p.relayCursor = wire.Key{19}
	n.refreshRelayPool(later)
	n.maintain(p, later)
	if p.relays[via] != nil || p.relays[key] == nil {
		t.Fatal("expired path did not yield to a new member")
	}
	late, err := sender.SealJSON(wire.TypePong, wire.Pong{Tx: 1, Relay: new(false)})
	if err != nil {
		t.Fatal(err)
	}
	n.handlePeer(p.info.Key, route{via: via}, late)
	if p.relayOffer != nil || p.relays[via] != nil {
		t.Fatal("late answer revived an evicted path")
	}
}

func TestRelayDiscovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newScaleMesh(t, 12)
		SetNoRelay(m.nodes[10], true)
		m.net.SetLatency(func(a, b netip.Addr) time.Duration {
			if a == scaleAddr(10).Addr() || b == scaleAddr(10).Addr() {
				return 5 * time.Millisecond
			}
			return 100 * time.Millisecond
		})
		time.Sleep(100 * time.Second)
		m.direct(t)
		if offer, tracked := RelayCandidate(m.nodes[0], m.key(1), m.key(10)); offer == nil || *offer || tracked {
			t.Fatal("refusal ignored")
		}
		SetNoRelay(m.nodes[10], false)
		time.Sleep(120 * time.Second)
		n := m.nodes[0]
		n.mu.Lock()
		defer n.mu.Unlock()
		p := n.peers[m.key(1)]
		if !p.direct.alive(time.Now()) || p.active.via != m.key(10) || !p.relays[m.key(10)].alive(time.Now()) {
			t.Fatal("failed to discover a faster measured relay alongside live direct UDP")
		}
	})
}

func TestRelayProbeSharedBudget(t *testing.T) {
	n, p := probeMesh(t)
	now := time.Now()
	warm, silent := wire.Key{3}, wire.Key{4}
	for k, hop := range n.peers {
		if k != warm && k != silent {
			hop.relayOffer, hop.relayProbe = new(false), now
		}
	}
	refreshHops(n, now)
	p.direct.lastPing = now
	p.relayCursor = warm
	p.lastExplore = now.Add(-10 * time.Second)
	p.relays[warm] = &path{lastPing: p.lastExplore, lastPong: p.lastExplore.Add(time.Millisecond)}
	n.maintain(p, now)
	if len(p.probes) != 1 || p.relays[silent] == nil {
		t.Fatal("expected only the next alternative")
	}
	n.maintain(p, now.Add(usePing))
	if len(p.probes) != 2 || p.relays[warm].lastPing != now.Add(usePing) {
		t.Fatal("silent alternative prevented refreshing the backup")
	}
}

func TestRelayProbeDemand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, p := probeMesh(t)
		p.active = route{}
		start := time.Now()
		for _, elapsed := range []time.Duration{0, punchFor, punchInterval} {
			time.Sleep(elapsed - time.Since(start))
			now := time.Now()
			n.SendTunnel(p.info.Key, [][]byte{{4}})
			refreshHops(n, now)
			p.direct = path{}
			p.infoAt, n.lastAck = now, now
			n.maintain(p, now)
			count := 0
			for _, sent := range p.probes {
				if sent.cold {
					count++
				}
			}
			want := coldBatch
			if elapsed == punchFor {
				want = 0 // repeated sends cannot extend the burst
			}
			if count != want {
				t.Fatalf("after %v: %d cold transactions, want %d", elapsed, count, want)
			}
		}
	})
}
