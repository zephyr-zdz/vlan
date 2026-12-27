package node

import (
	"bytes"
	"slices"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Includes the active member and probes awaiting a reply. The coordinator
// has its own slot and schedule.
const maxMemberPaths = 8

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

// probeMembers keeps one measured backup warm independently of the active
// route. Exploration never changes the selected path. Only choose can do so.
func (n *Node) probeMembers(p *peer, wait time.Duration, now time.Time) {
	var warm wire.Key
	var best *path
	for via, r := range p.relays {
		if via == n.cfg.ServerKey || via == p.active.via || !r.alive(now) || r.down(now) || !n.peers[via].canRelay(now) {
			continue
		}
		if best == nil || r.cost() < best.cost() || r.cost() == best.cost() && compareKeys(via, warm) < 0 {
			warm, best = via, r
		}
	}
	if best != nil {
		n.pingRelay(p, warm, wait, now)
	}

	// On a small healthy mesh, spread the remaining first hops across
	// a minute. A missing backup or a troubled route needs faster search.
	spares := max(1, len(n.relayPool)-2) // discount destination and backup
	interval, batch := max(relayScan, time.Minute/time.Duration(spares)), 1
	if wait < relayScan {
		interval, batch = usePing, 2
	} else if best == nil {
		interval = pathPing
	}
	if now.Sub(p.lastExplore) < interval {
		return
	}
	if n.relayPool == nil { // before the first tick
		n.refreshRelayPool(now)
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
	left := batch
	for range min(len(n.relayPool), maxMemberPaths+1) {
		if i == len(n.relayPool) {
			i = 0
		}
		via := n.relayPool[i]
		i++
		previous := p.relayCursor
		p.relayCursor = via
		// A withdrawal or removal may have invalidated the snapshot.
		if via == p.info.Key || via == p.active.via || via == warm || !n.peers[via].canRelay(now) {
			continue
		}
		if r := p.relays[via]; r != nil {
			if now.Sub(r.lastPing) < wait {
				continue
			}
		} else if !p.makeRelayRoom(n.cfg.ServerKey, warm, now) {
			p.relayCursor = previous // retry this member when a slot clears
			break
		}
		n.pingRelay(p, via, wait, now)
		left--
		if left == 0 {
			break
		}
	}
	p.lastExplore = now
}

// Keep recent loss history even after a probe expires. Under pressure only
// replace the oldest spare whose transactions maintain has already expired.
func (p *peer) makeRelayRoom(server, warm wire.Key, now time.Time) bool {
	count := len(p.relays)
	if p.relays[server] != nil {
		count--
	}
	if count < maxMemberPaths {
		return true
	}
	var oldest *path
	var victim wire.Key
	for via, r := range p.relays {
		if via == server || via == p.active.via || via == warm || now.Sub(r.lastPing) <= probeExpiry {
			continue
		}
		if oldest == nil || r.lastPing.Before(oldest.lastPing) {
			oldest, victim = r, via
		}
	}
	if oldest == nil {
		return false
	}
	delete(p.relays, victim)
	return true
}
