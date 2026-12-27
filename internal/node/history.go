package node

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

// The history explains what happened to the connections in the last minutes. It is only
// in memory and holds no keys, addresses or traffic.
const (
	historyFor  = 10 * time.Minute
	sampleEvery = 5 * time.Second
	sampleOften = time.Second // while something is wrong with the path
	maxSamples  = int(historyFor / sampleOften)
	// maxChanges limits what a path that keeps changing can use up.
	maxChanges = 100
)

// Reason says why the path to a peer changed.
type Reason string

const (
	ReasonNew       Reason = "new"        // this node heard of the peer
	ReasonFound     Reason = "found"      // there was no path before
	ReasonSilent    Reason = "silent"     // the path before did not answer any more
	ReasonLoss      Reason = "loss"       // the direct path lost too much
	ReasonLatency   Reason = "latency"    // the direct path was much slower
	ReasonDirect    Reason = "direct"     // the direct path is good enough again
	ReasonBetter    Reason = "better"     // another relay is better
	ReasonRelayGone Reason = "relay-gone" // the relay left the network
)

// Change is the moment from which packets took a certain path. The quality is that of the
// path before, as far as it was known.
type Change struct {
	Time time.Time `json:"time"`
	Path PathKind  `json:"path"`
	Via  string    `json:"via,omitempty"` // relay name, only for PathRelay
	// RelayKind distinguishes the coordinator from a peer named server.
	RelayKind string        `json:"relay_kind,omitempty"` // "server" or "peer", only for PathRelay
	Reason    Reason        `json:"reason"`
	RTT       time.Duration `json:"rtt_before_ns"`
	Loss      float64       `json:"loss_before"`
}

// Sample is the quality of the path in use at some time. A sample at a
// loss-induced switch describes the path that was just left.
type Sample struct {
	Time time.Time     `json:"time"`
	RTT  time.Duration `json:"rtt_ns"`
	Loss float64       `json:"loss"`
}

// PeerHistory is what happened to the path to one peer, the oldest first. The first
// change may be older than the time that the history covers.
type PeerHistory struct {
	Name    string   `json:"name"`
	Changes []Change `json:"changes"`
	Samples []Sample `json:"samples"`
}

// Recheck records a node-wide check, independent of any peer changing paths.
type Recheck struct {
	Time   time.Time `json:"time"`
	Reason string    `json:"reason"`
}

func knownRecheck(reason string) bool {
	switch reason {
	case "route", "link", "wake":
		return true
	}
	return false
}

// The monotonic clock can pause during sleep. Also enforce the wall
// window shown by the timeline, including after a backward clock step.
func (r Recheck) outsideWallWindow(to time.Time) bool {
	age := to.Round(0).Sub(r.Time)
	return age < 0 || age > historyFor
}

func (n *Node) trimRechecks(from, to time.Time) {
	n.rechecks = slices.DeleteFunc(n.rechecks, func(r Recheck) bool {
		return r.Time.Before(from) || r.outsideWallWindow(to)
	})
	if len(n.rechecks) > maxChanges {
		n.rechecks = slices.Delete(n.rechecks, 0, len(n.rechecks)-maxChanges)
	}
}

// History covers the time from From to To.
type History struct {
	From     time.Time     `json:"from"`
	To       time.Time     `json:"to"`
	Peers    []PeerHistory `json:"peers"` // sorted by name
	Rechecks []Recheck     `json:"rechecks,omitempty"`
}

// Redacted returns a copy without the names of the devices, to show to others.
func (h History) Redacted() History {
	// The UI may be exporting history from a different version.
	h.Rechecks = slices.DeleteFunc(slices.Clone(h.Rechecks), func(r Recheck) bool {
		return !knownRecheck(r.Reason) || r.outsideWallWindow(h.To)
	})
	names := map[string]string{}
	for i, p := range h.Peers {
		names[p.Name] = fmt.Sprint("device-", i+1)
	}
	hide := func(name string) string {
		if name == "" {
			return ""
		}
		if names[name] == "" { // a relay that has left the network
			names[name] = fmt.Sprint("device-", len(names)+1)
		}
		return names[name]
	}
	h.Peers = slices.Clone(h.Peers)
	for i, p := range h.Peers {
		p.Name = hide(p.Name)
		p.Changes = slices.Clone(p.Changes)
		for j := range p.Changes {
			c := &p.Changes[j]
			// Older nodes supplied only the name.
			if c.RelayKind == "server" || (c.RelayKind == "" && c.Via == "server") {
				continue
			}
			c.Via = hide(c.Via)
		}
		h.Peers[i] = p
	}
	return h
}

// History returns what happened to the connections in the last minutes.
func (n *Node) History() History {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	h := History{From: now.Add(-historyFor), To: now, Peers: []PeerHistory{}}
	if h.From.Before(n.started) {
		h.From = n.started
	}
	n.trimRechecks(h.From, now)
	h.Rechecks = slices.Clone(n.rechecks)
	for _, p := range n.peers {
		n.choose(p, now) // the path may have expired since the last tick
		p.forget(now)
		h.Peers = append(h.Peers, PeerHistory{
			Name: p.info.Name, Changes: slices.Clone(p.changes), Samples: append([]Sample{}, p.samples...),
		})
	}
	slices.SortFunc(h.Peers, func(a, b PeerHistory) int { return cmp.Compare(a.Name, b.Name) })
	return h
}

// forget drops what is too old. It keeps the change that was in effect at the beginning.
func (p *peer) forget(now time.Time) {
	from := now.Add(-historyFor)
	for len(p.changes) > 1 && (!p.changes[1].Time.After(from) || len(p.changes) > maxChanges) {
		p.changes = slices.Delete(p.changes, 0, 1)
	}
	for len(p.samples) > 0 && (p.samples[0].Time.Before(from) || len(p.samples) > maxSamples) {
		p.samples = slices.Delete(p.samples, 0, 1)
	}
}

// sample notes the quality of the path in use when that is due.
func (p *peer) sample(now time.Time) {
	used := p.path(p.active)
	if used == nil {
		return
	}
	wait := sampleEvery
	if p.examined(now) || used.loss >= lossy {
		wait = sampleOften
	}
	if now.Sub(p.sampledAt) < wait {
		return
	}
	p.recordSample(used, now)
}

func (p *peer) recordSample(used *path, now time.Time) {
	p.sampledAt = now
	p.samples = append(p.samples, Sample{Time: now, RTT: used.rtt, Loss: used.loss})
	p.forget(now)
}

// changeReason says why a peer moves to another route. It has to be asked before anything
// about the old one is forgotten.
func (n *Node) changeReason(p *peer, next route, now time.Time) Reason {
	used := p.path(p.active)
	switch {
	case p.active == route{}:
		return ReasonFound
	case used == nil:
		return ReasonRelayGone
	case next == route{}, !used.alive(now), used.down(now):
		return ReasonSilent
	case next.kind() == PathDirect:
		return ReasonDirect
	case p.active.kind() == PathRelay:
		return ReasonBetter
	case used.loss >= lossy:
		return ReasonLoss
	}
	return ReasonLatency
}
