package node

import (
	"context"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// What a node does while the server does not answer. See docs/design.md, section 6.
const (
	// serverGrace is how long a starting node waits for the server before it falls
	// back to what it remembers.
	serverGrace = 3 * time.Second
	// keepFor limits the use of a remembered list of members, because a device may
	// have been removed since.
	keepFor = 7 * 24 * time.Hour

	saveCheck   = 10 * time.Second
	saveRefresh = time.Hour // of the time alone

	// askInterval is short because the helper may at first still count on the address that
	// a device had before it restarted.
	askInterval = 10 * time.Second
)

// State is what a node remembers across restarts, so that it can reach the others
// while the server is down.
type State struct {
	Node   wire.Key        `json:"node"`
	Server wire.Key        `json:"server"`
	Time   time.Time       `json:"time"` // when the server last confirmed the rest
	Self   wire.Registered `json:"self"`
	Peers  []wire.Peer     `json:"peers"`
}

// state returns what to remember now, and false if there is nothing. The caller holds
// the lock.
func (n *Node) state() (State, bool) {
	if n.self.Time == 0 {
		return State{}, false
	}
	s := State{Node: n.cfg.Identity.Public(), Server: n.cfg.ServerKey, Time: n.confirmed, Self: n.self}
	s.Self.Time, s.Self.Observed = 0, netip.AddrPort{}
	for _, p := range n.peers {
		info := p.info
		info.Time = 0
		info.Endpoints = slices.Clone(info.Endpoints)
		if p.directAddr.IsValid() && !slices.Contains(info.Endpoints, p.directAddr) {
			info.Endpoints = slices.Insert(info.Endpoints, 0, p.directAddr)
		}
		s.Peers = append(s.Peers, info)
	}
	slices.SortFunc(s.Peers, func(a, b wire.Peer) int { return strings.Compare(string(a.Key[:]), string(b.Key[:])) })
	return s, true
}

// save passes the state on if it changed. It returns false if a retry is needed.
// It must not run concurrently.
func (n *Node) save() bool {
	if n.cfg.Save == nil {
		return true
	}
	n.mu.Lock()
	s, ok := n.state()
	n.mu.Unlock()
	if !ok {
		return true
	}
	last := n.saved
	last.Time = s.Time
	if s.Time.Sub(n.saved.Time) < saveRefresh && reflect.DeepEqual(s, last) {
		return true
	}
	if !n.cfg.Save(s) {
		return false
	}
	n.saved = s
	return true
}

// restore puts the remembered state to use, unless it is unusable or too old.
func (n *Node) restore(now time.Time) {
	s := n.cfg.Saved
	n.cfg.Saved = nil // one attempt is enough
	if s.Node != n.cfg.Identity.Public() || s.Server != n.cfg.ServerKey ||
		wire.CheckNetwork(s.Self.Network) != nil || !s.Self.Network.Contains(s.Self.IP) {
		return
	}
	if now.Sub(s.Time) > keepFor {
		n.cfg.Log.Warn("the server does not answer, and what this device remembers is too old to use", "from", s.Time)
		return
	}
	n.cfg.Log.Warn("the server does not answer, using what this device remembers", "from", s.Time, "ip", s.Self.IP, "peers", len(s.Peers))
	n.self, n.confirmed, n.restored = s.Self, s.Time, true
	n.self.Time = max(1, s.Time.UnixNano())
	for _, info := range s.Peers {
		info.Time = 0 // anything from the server is newer
		n.handlePeerInfo(info)
	}
	n.notify()
}

// expire stops using a remembered list that has become too old.
func (n *Node) expire() {
	n.cfg.Log.Error("the server has not answered for too long, no longer trusting the remembered devices", "since", n.confirmed)
	n.restored, n.self.Time = false, 0
	for key := range n.peers {
		n.remove(key)
	}
}

// cutOff reports whether the node has to do without the server.
func (n *Node) cutOff(now time.Time) bool {
	return !n.connected(now) && now.Sub(n.started) >= serverGrace
}

// endpoints returns the addresses at which others may reach this node.
func (n *Node) endpoints() []netip.AddrPort {
	var endpoints []netip.AddrPort
	if n.mapped.IsValid() {
		endpoints = append(endpoints, n.mapped) // first, as the server limits the number
	}
	endpoints = append(endpoints, n.cfg.LocalEndpoints(n.self.Network)...)
	for i, public := range n.mail.public {
		if time.Since(n.mail.publicAt[i]) < stunExpiry && !slices.Contains(endpoints, public) {
			endpoints = append(endpoints, public)
		}
	}
	return endpoints
}

// candidates returns all addresses at which the peer may be reached.
func (p *peer) candidates() []netip.AddrPort {
	var all []netip.AddrPort
	for _, e := range slices.Concat(p.info.Endpoints, p.told, p.reflexive) {
		if !slices.Contains(all, e) {
			all = append(all, e)
		}
	}
	return all
}

// learn notes addresses of the peer that did not come from the server.
func (p *peer) learn(endpoints []netip.AddrPort) {
	var told []netip.AddrPort
	for _, e := range slices.Concat(endpoints, p.told) { // the latest ones first
		if e = wire.Normalize(e); wire.UsableEndpoint(e) && !slices.Contains(told, e) {
			told = append(told, e)
		}
	}
	p.told = told[:min(len(told), maxCandidates)]
}

// punch looks for a direct path for a while, unless there is one.
func (n *Node) punch(p *peer, now time.Time) {
	if !p.direct.alive(now) {
		p.punchStart = now
		n.maintain(p, now)
	}
}

// ask asks the peers that are connected directly for an introduction to another one.
func (n *Node) ask(p *peer, now time.Time) {
	for via, other := range n.peers {
		if other == p || !other.direct.alive(now) || now.Sub(p.asked[via]) < askInterval {
			continue
		}
		if p.asked == nil {
			p.asked = map[wire.Key]time.Time{}
		}
		p.asked[via] = now
		n.sendPeer(other, route{addr: other.directAddr}, wire.TypeIntroduce, wire.Introduce{Key: p.info.Key, Endpoints: n.endpoints()})
	}
}

// introduce tells two peers that are connected to this node about each other, so that
// both start punching at the same time.
// The request came from src, which is newer than what this node may know.
func (n *Node) introduce(from *peer, src netip.AddrPort, r wire.Introduce, now time.Time) {
	from.learn(append([]netip.AddrPort{src}, r.Endpoints...))
	to := n.peers[r.Key]
	if to == nil || to == from || !to.direct.alive(now) {
		return
	}
	n.present(from, src, to, to.directAddr)
	n.present(to, to.directAddr, from, src)
}

// present tells the peer at to about another one, which is at addr right now.
func (n *Node) present(p *peer, to netip.AddrPort, other *peer, addr netip.AddrPort) {
	endpoints := []netip.AddrPort{addr}
	for _, e := range slices.Concat(other.told, other.info.Endpoints) {
		if !slices.Contains(endpoints, e) && len(endpoints) < maxCandidates {
			endpoints = append(endpoints, e)
		}
	}
	n.sendPeer(p, route{addr: to}, wire.TypeIntroduced, wire.Introduced{Key: other.info.Key, Endpoints: endpoints})
}

// handleIntroduced uses an introduction. It only adds addresses of known members: who
// they are and which virtual IP they have is up to the server.
func (n *Node) handleIntroduced(r wire.Introduced, now time.Time) {
	if p := n.peers[r.Key]; p != nil {
		p.learn(r.Endpoints)
		n.punch(p, now)
	}
}

// resolveLoop keeps the address of the server current. Looking it up can take long.
func (n *Node) resolveLoop(ctx context.Context) {
	resolvedAt := time.Time{}
	for ctx.Err() == nil {
		if n.needsResolve(resolvedAt) {
			resolvedAt = time.Now()
			n.resolve(ctx)
			n.wakeUp()
		}
		select {
		case <-ctx.Done():
		case <-time.After(tickInterval):
		}
	}
}

func (n *Node) wakeUp() {
	select {
	case n.wake <- struct{}{}:
	default:
	}
}
