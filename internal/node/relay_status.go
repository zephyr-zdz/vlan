package node

import (
	"bytes"
	"container/list"
	"sync"
	"time"

	"github.com/zephyr-zdz/vlan/internal/allowance"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const (
	relayIdle        = time.Minute
	maxRelaySessions = 1024
)

// RelayStatus byte counters are local to this run. Bytes include the outgoing relay frame
// but not UDP or IP headers. A successful write does not guarantee delivery.
type RelayStatus struct {
	PausedUntil    time.Time         `json:"paused_until,omitzero"`
	Allowance      *allowance.Status `json:"allowance,omitempty"`
	Ready          bool              `json:"ready"`
	Reason         string            `json:"reason"`
	ControlBytes   uint64            `json:"control_bytes"`
	TunnelBytes    uint64            `json:"tunnel_bytes"`
	ActiveSessions int               `json:"active_sessions"`
}

type relayPair [2]wire.Key

type relaySession struct {
	pair relayPair
	last time.Time
}

type relayStats struct {
	// Control forwarding already holds Node.mu. Tunnel writes run outside
	// it, so use a separate lock for tunnel bytes and the session index.
	control  uint64
	mu       sync.Mutex
	tunnel   uint64
	sessions map[relayPair]*list.Element
	recent   list.List // oldest first
	// Read under either lock, changed under both. A write completing
	// after a membership removal must not resurrect a session.
	epoch uint64
}

func (r *relayStats) discard(e *list.Element) {
	delete(r.sessions, r.recent.Remove(e).(*relaySession).pair)
}

// remove runs with Node.mu held.
func (r *relayStats) remove(key wire.Key) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.epoch++
	for pair, e := range r.sessions {
		if pair[0] == key || pair[1] == key {
			r.discard(e)
		}
	}
}

func (r *relayStats) snapshot(now time.Time) (uint64, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for e := r.recent.Front(); e != nil && now.Sub(e.Value.(*relaySession).last) >= relayIdle; e = r.recent.Front() {
		r.discard(e)
	}
	return r.tunnel, len(r.sessions)
}

// forwarded runs only after a complete outgoing tunnel write. Only
// WireGuard transport data, excluding empty keepalives, refreshes a pair.
func (r *relayStats) forwarded(epoch uint64, a, b wire.Key, size int, message []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tunnel += uint64(size)
	if epoch != r.epoch || len(message) <= 32 || message[0] != 4 {
		return
	}
	if bytes.Compare(a[:], b[:]) > 0 {
		a, b = b, a
	}
	pair := relayPair{a, b}
	now := time.Now()
	if e := r.sessions[pair]; e != nil {
		e.Value.(*relaySession).last = now
		r.recent.MoveToBack(e)
		return
	}
	if r.sessions == nil {
		r.sessions = make(map[relayPair]*list.Element)
	}
	if len(r.sessions) == maxRelaySessions {
		r.discard(r.recent.Front())
	}
	r.sessions[pair] = r.recent.PushBack(&relaySession{pair, now})
}

// relayStatus runs with Node.mu held. Registration is a conservative
// readiness signal, not a promise that any particular path works.
func (n *Node) relayStatus(now time.Time) *RelayStatus {
	tunnel, active := n.relay.snapshot(now)
	s := &RelayStatus{ControlBytes: n.relay.control, TunnelBytes: tunnel, ActiveSessions: active}
	if n.cfg.Allowance != nil {
		a := n.allowanceStatus(now)
		s.Allowance = &a
		s.PausedUntil = a.Until
	}
	switch {
	case n.cfg.NoRelay:
		s.Reason = "disabled"
	case !n.serving():
		s.Reason = "not_running"
	case n.self.Time == 0 || n.restored && now.Sub(n.confirmed) > keepFor:
		s.Reason = "no_membership"
	case s.Allowance != nil && s.Allowance.Reason != "ready":
		s.Reason = s.Allowance.Reason
	case n.restored:
		s.Reason = "cached_membership"
	case !n.connected(now):
		s.Reason = "unconfirmed"
	default:
		s.Ready, s.Reason = true, "registered"
	}
	return s
}
