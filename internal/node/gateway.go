package node

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

const (
	gatewayReply   = 3 * time.Second
	gatewayRefresh = 5 * time.Second
	gatewayBinding = 32 * time.Second
)

// GatewayGrant is an immutable assignment. Done closes on revocation.
// A consumer must also check Valid at admission and before injection.
type GatewayGrant struct {
	Key       wire.Key
	IP, Local netip.Addr
	Network   netip.Prefix
	Done      <-chan struct{}
	life      *grantLife
}

// Use both local clocks. A suspended monotonic clock must not extend a
// lease, and moving the wall clock backwards cannot buy more time.
func grantRemaining(start time.Time, limit time.Duration, now time.Time) time.Duration {
	wall := now.Round(0).Sub(start.Round(0))
	elapsed := now.Sub(start)
	if wall < 0 || elapsed < 0 {
		return 0
	}
	return limit - max(wall, elapsed)
}

// The expiry timer and ingress checks never acquire the network lock.
// No consumer callbacks run under either lock.
type grantLife struct {
	mu      sync.Mutex
	done    chan struct{}
	stopped <-chan struct{}
	changed chan struct{}
	start   time.Time
	ttl     time.Duration
	timer   *time.Timer
}

func (l *grantLife) revoke() {
	if l.timer == nil {
		return
	}
	l.timer.Stop()
	l.timer = nil
	close(l.done)
	signalGrant(l.changed)
}

func signalGrant(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// check can shorten a lease while a query is pending or renew it on an
// authenticated reply. Never reopen an expired generation.
func (l *grantLife) check(start time.Time, ttl time.Duration, renew bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	left := grantRemaining(l.start, l.ttl, now)
	select {
	case <-l.stopped:
		left = 0
	default:
	}
	if left <= 0 || l.timer == nil {
		l.revoke()
		return false
	}
	if !start.IsZero() {
		if d := grantRemaining(start, ttl, now); renew || d < left {
			if d <= 0 {
				l.revoke()
				return false
			}
			l.start, l.ttl = start, ttl
			l.timer.Reset(d)
		}
	}
	return true
}

func (a GatewayGrant) Valid() bool {
	return a.life != nil && a.life.check(time.Time{}, 0, false)
}

// GatewayFor checks the entire ordered allowlist without exposing an
// identity or accepting a caller-supplied grant.
func (n *Node) GatewayFor(self wire.Key, allowed ...wire.Key) bool {
	return n.gateway != nil && self == n.cfg.Identity.Public() && slices.Equal(n.gateway.query.Keys, allowed)
}

// GatewayChanged wakes a single consumer to take another snapshot. Done
// on each old grant is authoritative even if notifications coalesce.
func (n *Node) GatewayChanged() <-chan struct{} {
	if n.gateway == nil {
		return nil
	}
	return n.gateway.changed
}

// GatewayGrants returns current assignments, never cached membership.
func (n *Node) GatewayGrants() []GatewayGrant {
	if n.gateway == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []GatewayGrant
	for _, a := range n.gateway.active {
		if a.Valid() {
			out = append(out, a)
		}
	}
	return out
}

type gatewayPath struct {
	server, observed netip.AddrPort
}

// All gateway state except grantLife is serialized by Node.mu.
type gateway struct {
	changed                      chan struct{}
	active                       map[wire.Key]GatewayGrant
	query                        wire.GatewayQuery
	renewOnly                    bool // a peer correction invalidated part of the pending query
	server                       netip.AddrPort
	paths                        [2]gatewayPath
	floor                        int64 // only registrations sent after the last reset
	registered, sent, last, next time.Time
}

func newGateway(cfg Config) (*gateway, error) {
	keys := cfg.GatewayKeys
	if len(keys) == 0 {
		return nil, nil
	}
	if len(keys) > wire.MaxGatewayKeys {
		return nil, errors.New("too many gateway keys")
	}
	for i, k := range keys {
		if k == (wire.Key{}) || k == cfg.Identity.Public() || k == cfg.ServerKey || slices.Contains(keys[:i], k) {
			return nil, errors.New("invalid gateway key")
		}
	}
	return &gateway{
		changed: make(chan struct{}, 1),
		active:  make(map[wire.Key]GatewayGrant),
		query:   wire.GatewayQuery{Keys: slices.Clone(keys)},
	}, nil
}

func (g *gateway) drop(k wire.Key) {
	l := g.active[k].life
	l.mu.Lock()
	l.revoke()
	l.mu.Unlock()
	delete(g.active, k)
}

func (g *gateway) clear() {
	for k := range g.active {
		g.drop(k)
	}
	g.server = netip.AddrPort{}
	g.paths = [2]gatewayPath{}
	g.sent = time.Time{}
}

func (n *Node) resetGateway() {
	if g := n.gateway; g != nil {
		g.clear()
		g.floor = n.lastTime
	}
}

// The legacy list can veto a grant but never identify a member. Reject
// impossible snapshots, including repeated short IDs, before querying.
func gatewayMembers(m wire.Members, self wire.Key) bool {
	const size = 8
	if len(m)%size != 0 || len(m) > size*wire.MaxMembers || !m.Contains(self) {
		return false
	}
	seen := make(map[[size]byte]bool, len(m)/size)
	for id := range slices.Chunk(m, size) {
		if seen[[size]byte(id)] {
			return false
		}
		seen[[size]byte(id)] = true
	}
	return true
}

func (n *Node) bindGateway(r registration, src netip.AddrPort, packet []byte) {
	g, s := n.gateway, n.self
	now := time.Now()
	if !n.running || !wire.UsableEndpoint(src) || r.at != n.lastRegister || r.time <= g.floor || r.to != src || !slices.Contains(n.serverAddrs, src) ||
		!wire.UsableEndpoint(s.Observed) || src.Addr().Is4() != s.Observed.Addr().Is4() ||
		grantRemaining(r.at, gatewayReply, now) <= 0 || !gatewayMembers(s.Members, n.cfg.Identity.Public()) ||
		s.IP == s.Network.Addr() || s.IP == wire.Broadcast(s.Network) {
		// Keep the current round eligible if this was a delayed older reply.
		g.clear()
		return
	}
	// Both families can legitimately apply in a single registration round.
	// Replace the pending query every time, but compare endpoint changes
	// only within a family. A different resolved address set resets both.
	family := 0
	if src.Addr().Is6() {
		family = 1
	}
	path := gatewayPath{src, s.Observed}
	old := g.paths[family]
	rebound := old.server.IsValid() && old != path
	g.paths[family] = path
	for k, a := range g.active {
		if rebound || a.Local != s.IP || a.Network != s.Network || !s.Members.Contains(k) {
			g.drop(k)
		}
	}
	g.server, g.registered = src, r.at
	g.query.Binding = sha256.Sum256(packet)
	g.sent = time.Time{}
	// The coordinator spaces arrivals by one second across both families.
	// Leave half a second for a faster path, and briefly coalesce replies
	// when the higher sequence number can still supersede this binding.
	g.next = g.last.Add(1500 * time.Millisecond)
	if wait := r.at.Add(serverAnswer); r.time < n.lastTime && wait.After(g.next) {
		g.next = wait
	}
	n.wakeUp()
}

// A conflicting peer report can only revoke. A short-ID replacement
// also invalidates the old key even if its virtual IP changed.
func grantConflict(k wire.Key, ip netip.Addr, p wire.Peer) bool {
	if k == p.Key {
		return ip != p.IP
	}
	return ip == p.IP || [8]byte(k[:]) == [8]byte(p.Key[:])
}

func (g *gateway) checkPeer(p wire.Peer) {
	for k, a := range g.active {
		if grantConflict(k, a.IP, p) {
			g.drop(k)
			// The pending reply still has to confirm other live grants
			// before their three-second deadline. It may not admit anyone.
			g.renewOnly = true
		}
	}
}

func (n *Node) queryGateway(now time.Time) {
	g := n.gateway
	if !g.server.IsValid() {
		return
	}
	select {
	case <-n.runDone:
		n.resetGateway()
		return
	default:
	}
	if n.restored || grantRemaining(g.registered, gatewayBinding, now) <= 0 {
		// A newer registration may already be in flight at expiry.
		g.clear()
		return
	}
	for k, a := range g.active {
		if !a.Valid() {
			g.drop(k)
		}
	}
	if g.registered != n.lastRegister || now.Before(g.next) {
		return
	}
	rand.Read(g.query.Challenge[:])
	g.sent, g.last = now, now
	g.renewOnly = false
	g.next = now.Add(gatewayRefresh)
	for _, a := range g.active {
		a.life.check(now, gatewayReply, false)
	}
	if !n.writeTo(n.conn, g.server, n.server.Seal(wire.TypeGatewayQuery, g.query.Body(nil))) {
		g.sent = time.Time{}
	}
}

func (n *Node) applyGrant(src netip.AddrPort, body []byte) {
	g := n.gateway
	now := time.Now()
	select {
	case <-n.runDone:
		return
	default:
	}
	if !n.running || n.restored || src != g.server || g.sent.IsZero() {
		return
	}
	if grantRemaining(g.sent, gatewayReply, now) <= 0 || grantRemaining(g.registered, gatewayBinding, now) <= 0 {
		g.sent = time.Time{}
		return
	}
	access, ok := g.query.ParseGrant(body, n.self.IP, n.self.Network)
	if !ok {
		return
	}
	sent := g.sent
	renewOnly := g.renewOnly
	g.sent = time.Time{}
	for i, a := range access {
		if a.Seconds == 0 {
			continue
		}
		k := g.query.Keys[i]
		if !n.self.Members.Contains(k) {
			n.resetGateway()
			return
		}
		for _, p := range n.peers {
			if grantConflict(k, a.IP, p.info) {
				// A conflicting report vetoes this assignment even on
				// subsequent refreshes. Keep only independent renewals.
				access[i] = wire.GatewayAccess{}
				renewOnly = true
				break
			}
		}
	}
	// Close every replaced generation before publishing any new one.
	for i, k := range g.query.Keys {
		if old, ok := g.active[k]; ok && old.IP != access[i].IP {
			g.drop(k)
		}
	}
	for i, k := range g.query.Keys {
		a := access[i]
		ttl := min(time.Duration(a.Seconds)*time.Second, grantRemaining(g.registered, gatewayBinding, sent))
		if a.Seconds == 0 || grantRemaining(sent, ttl, now) <= 0 {
			if _, ok := g.active[k]; ok {
				g.drop(k)
			}
			continue
		}
		if old, ok := g.active[k]; ok && old.life.check(sent, ttl, true) {
			continue
		}
		if renewOnly {
			delete(g.active, k) // absent or already expired
			continue
		}
		// A previous generation may have expired while we were waiting
		// for its timer lock. Check again before publishing a replacement.
		if grantRemaining(sent, ttl, time.Now()) <= 0 {
			delete(g.active, k)
			continue
		}
		select {
		case <-n.runDone:
			n.resetGateway()
			return
		default:
		}
		l := &grantLife{done: make(chan struct{}), stopped: n.runDone, changed: g.changed, start: sent, ttl: ttl}
		grant := GatewayGrant{k, a.IP, n.self.IP, n.self.Network, l.done, l}
		l.mu.Lock()
		l.timer = time.AfterFunc(grantRemaining(sent, ttl, time.Now()), func() { grant.Valid() })
		l.mu.Unlock()
		g.active[k] = grant
		signalGrant(g.changed)
	}
}
