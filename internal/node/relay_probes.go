package node

import (
	"bytes"
	"slices"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Includes active, measured and ordinary pending paths. The coordinator
// has its own slot and schedule.
const maxMemberPaths = 8

// During an outage or a demand burst send up to eight first probes per half
// second. Their transactions live for probeExpiry even without a slot.
const coldBatch = 8

func compareKeys(a, b wire.Key) int { return bytes.Compare(a[:], b[:]) }

// Build one ordered pool per tick to avoid walking all members for
// every destination. A key cursor survives changes in the pool's indices.
func (n *Node) refreshRelayPool(now time.Time) {
	if n.relayPool == nil {
		n.relayPool = make([]wire.Key, 0, len(n.peers))
	}
	n.relayPool = n.relayPool[:0]
	for via, relay := range n.peers {
		if relay.canRelay(now) {
			n.relayPool = append(n.relayPool, via)
		}
	}
	slices.SortFunc(n.relayPool, compareKeys)
}

func (n *Node) relayBackup(p *peer, now time.Time) (wire.Key, *path, time.Time) {
	var warm wire.Key
	var best *path
	var latest time.Time
	for via, r := range p.relays {
		if via == n.cfg.ServerKey || via == p.active.via || !r.alive(now) || r.down(now) || !n.peers[via].canRelay(now) {
			continue
		}
		if r.lastPong.After(latest) {
			latest = r.lastPong
		}
		if best == nil || r.cost() < best.cost() || r.cost() == best.cost() && compareKeys(via, warm) < 0 {
			warm, best = via, r
		}
	}
	return warm, best, latest
}

// probeMembers keeps one measured backup warm independently of the active
// route. Exploration never changes the selected path. Only choose can do so.
func (n *Node) probeMembers(p *peer, wait time.Duration, now time.Time) {
	warm, best, latest := n.relayBackup(p, now)
	if n.relayPool == nil { // before the first tick
		n.refreshRelayPool(now)
	}
	choices := len(n.relayPool)
	if p.canRelay(now) {
		choices--
	}
	// When one trip around the pool per minute suffices, rotate a
	// single probe. A successful exploration also refreshes the backup.
	// Leave two seconds before expiry for a missed or slow reply.
	interval, batch := relayScan, 1
	rotate := wait == relayScan && p.active.kind() == PathDirect && best != nil &&
		best.rtt < usePing && choices <= int(time.Minute/relayScan)
	used := p.path(p.active)
	demand := p.active.kind() == PathNone && now.Sub(p.demandStart) < punchFor
	cold := best == nil && (demand || used.alive(now) && used.down(now))
	switch {
	case cold:
		interval, batch = usePing, coldBatch
	case wait < relayScan:
		interval, batch = usePing, 2
	case best == nil:
		interval = pathPing
	case rotate:
		interval = min(pathTimeout-2*time.Second, time.Minute/time.Duration(max(1, choices)))
	default:
		interval = max(relayScan, time.Minute/time.Duration(max(1, choices-1)))
	}
	if best != nil {
		switch {
		case best.suspect(now) && best.waiting == best.lastPing:
			n.pingRelay(p, warm, urgentPing, now) // one overdue refresh retry
		case !rotate:
			n.pingRelay(p, warm, wait, now)
		case latest.Before(p.lastExplore) && now.Sub(p.lastExplore) >= usePing && best.waiting.IsZero():
			// The alternative hasn't answered. Keep the proven path alive.
			n.pingRelay(p, warm, relayScan, now)
		}
	}
	if now.Sub(p.lastExplore) < interval {
		return
	}
	// Start just after the destination to spread the first probes. A lap
	// can skip the destination and at most maxMemberPaths tracked routes.
	cursor := p.relayCursor
	if cursor == (wire.Key{}) {
		cursor = p.info.Key
	}
	i, found := slices.BinarySearchFunc(n.relayPool, cursor, compareKeys)
	if found {
		i++
	}
	// Reserve one slot for a cold answer. If all spares still have
	// outstanding transactions, keep exploring outside the table but
	// let those spares expire. A short lap must not pin them forever.
	room := !cold || n.makeRelayRoom(p, warm, now)
	left := batch
next:
	for range min(len(n.relayPool), maxMemberPaths+1) {
		if i == len(n.relayPool) {
			i = 0
		}
		via := n.relayPool[i]
		i++
		previous := p.relayCursor
		p.relayCursor = via
		// A withdrawal or removal may have invalidated the snapshot.
		if via == p.info.Key || via == p.active.via || (!rotate && via == warm) || !n.peers[via].canRelay(now) {
			continue
		}
		if r := p.relays[via]; r != nil {
			if !room || now.Sub(r.lastPing) < wait {
				continue
			}
			n.pingRelay(p, via, wait, now)
		} else {
			for _, sent := range p.probes {
				if sent.cold && sent.route.via == via {
					continue next
				}
			}
			if cold {
				n.ping(p, route{via: via}, now)
			} else if !n.makeRelayRoom(p, warm, now) {
				p.relayCursor = previous // retry this member when a slot clears
				break
			} else {
				n.pingRelay(p, via, wait, now)
			}
		}
		left--
		if left == 0 {
			break
		}
	}
	// An empty snapshot must not postpone the first viable probe.
	if left < batch {
		p.lastExplore = now
	}
}

func (p *peer) memberPaths(server wire.Key) int {
	count := len(p.relays)
	if p.relays[server] != nil {
		count--
	}
	return count
}

// Keep recent loss history even after a probe expires. Under pressure only
// consider spares whose transaction lifetimes have elapsed. Prefer replacing
// unavailable or unanswered paths, then the least recently probed.
func (n *Node) makeRelayRoom(p *peer, warm wire.Key, now time.Time) bool {
	server := n.cfg.ServerKey
	if p.memberPaths(server) < maxMemberPaths {
		return true
	}
	var oldest *path
	var victim wire.Key
	var unavailable bool
	for via, r := range p.relays {
		if via == server || via == p.active.via || via == warm || now.Sub(r.lastPing) <= probeExpiry {
			continue
		}
		dead := !r.alive(now) || r.down(now) || !n.peers[via].canRelay(now)
		if oldest == nil || dead && !unavailable || dead == unavailable && r.lastPing.Before(oldest.lastPing) {
			oldest, victim, unavailable = r, via, dead
		}
	}
	if oldest == nil {
		return false
	}
	delete(p.relays, victim)
	return true
}
