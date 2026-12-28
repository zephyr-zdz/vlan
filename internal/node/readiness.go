package node

import (
	"bytes"
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/zephyr-zdz/vlan/internal/mailbox"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Readiness contains no raw State, peer names, addresses or credentials.
type Readiness struct {
	Memory   Evidence `json:"memory"`
	Snapshot Evidence `json:"snapshot"`
}

type Evidence struct {
	Selected  string           `json:"selected_peer,omitempty"`
	State     string           `json:"state"`
	Confirmed time.Time        `json:"confirmed_at,omitzero"`
	Age       int64            `json:"age_seconds"`
	Remaining int64            `json:"remaining_seconds"`
	Mailbox   string           `json:"mailbox"`
	Peers     []RememberedPeer `json:"peers,omitempty"`
}

type RememberedPeer struct {
	Alias    string `json:"alias"`
	Endpoint bool   `json:"remembered_endpoint"`
}

// Readiness takes a copy under the node lock. It neither saves nor selects paths.
// The caller reads the actual file, not the last attempted save.
func (n *Node) Readiness(saved *State, name string) Readiness {
	n.mu.Lock()
	current, ok := n.state()
	restored := n.restored
	n.mu.Unlock()
	now := time.Now()
	r := Readiness{Memory: Evidence{State: "unconfirmed", Mailbox: "unknown"}}
	if ok {
		r.Memory = describe(current, now, name)
		r.Memory.State = "confirmed"
		if restored {
			r.Memory.State = "restored"
		}
	}
	r.Snapshot = inspect(saved, n.cfg.ServerKey, n.cfg.Identity, current, now, name)
	if restored && r.Snapshot.State == "compatible" {
		r.Snapshot.State = "unverified_roster"
	}
	return r
}

// InspectSnapshot cannot establish the local identity from a node configuration
// alone. In particular the node key in the snapshot cannot attest to itself.
func InspectSnapshot(s *State, server wire.Key, now time.Time, name string) Evidence {
	return inspect(s, server, nil, State{}, now, name)
}

func describe(s State, now time.Time, name string) Evidence {
	e := Evidence{Confirmed: s.Time.UTC(), Mailbox: "missing"}
	if s.Self.Mailbox != "" {
		e.Mailbox = "configured"
	}
	if !s.Time.IsZero() {
		age := now.Sub(s.Time)
		e.Age = int64(age / time.Second)
		if age >= 0 && age < keepFor {
			e.Remaining = int64((keepFor - age) / time.Second)
		}
	}
	// Match each roster independently, before removing its names. A
	// stale snapshot can have a different ordering or fewer peers.
	if name != "" {
		e.Selected = "not_listed"
		for _, p := range s.Peers {
			if p.Name != name {
				continue
			}
			if e.Selected != "not_listed" {
				e.Selected = "unknown"
				break
			}
			e.Selected = "no_endpoint"
			if slices.ContainsFunc(p.Endpoints, wire.UsableEndpoint) {
				e.Selected = "remembered"
			}
		}
		return e
	}
	peers := slices.Clone(s.Peers)
	slices.SortFunc(peers, func(a, b wire.Peer) int { return cmp.Compare(a.Name, b.Name) })
	for i, p := range peers {
		e.Peers = append(e.Peers, RememberedPeer{fmt.Sprintf("device-%d", i+1), slices.ContainsFunc(p.Endpoints, wire.UsableEndpoint)})
	}
	return e
}

func inspect(s *State, server wire.Key, id *wire.Identity, current State, now time.Time, name string) Evidence {
	reject := func(reason string) Evidence { return Evidence{State: reason, Mailbox: "unknown"} }
	if s == nil {
		return reject("missing")
	}
	if s.Time.IsZero() || s.Time.UTC().Year() < 1 || s.Time.UTC().Year() > 9999 {
		return reject("invalid")
	}
	if s.Server != server || id != nil && s.Node != id.Public() {
		return reject("key_mismatch")
	}
	self := s.Self
	if s.Node == (wire.Key{}) || server == (wire.Key{}) || s.Node == server ||
		wire.CheckNetwork(self.Network) != nil || self.Mailbox != "" && mailbox.Check(self.Mailbox) != nil ||
		len(s.Peers) >= wire.MaxMembers || self.Time != 0 || self.Observed.IsValid() {
		return reject("invalid")
	}
	// Registered.Members contains fixed-length key prefixes, including self.
	width := len(wire.Members(nil).With(s.Node))
	m := self.Members
	if m != nil {
		if len(m)%width != 0 || len(m) > width*wire.MaxMembers {
			return reject("invalid")
		}
		for i := 0; i < len(m); i += width {
			for j := 0; j < i; j += width {
				if bytes.Equal(m[i:i+width], m[j:j+width]) {
					return reject("invalid")
				}
			}
		}
		if !m.Contains(s.Node) {
			return reject("revoked")
		}
	}
	ips := map[netip.Addr]bool{}
	names := map[string]bool{}
	var keys wire.Members
	check := func(k wire.Key, ip netip.Addr, name string) bool {
		if k == (wire.Key{}) || k == server || keys.Contains(k) || !self.Network.Contains(ip) ||
			ip == self.Network.Addr() || ip == wire.Broadcast(self.Network) || ips[ip] || name == "" || len(name) > 63 || names[name] {
			return false
		}
		keys = keys.With(k)
		ips[ip] = true
		names[name] = true
		return true
	}
	if !check(s.Node, self.IP, self.Name) {
		return reject("invalid")
	}
	for _, p := range s.Peers {
		if !check(p.Key, p.IP, p.Name) || p.Time != 0 || len(p.Endpoints) > maxCandidates+1 {
			return reject("invalid")
		}
		if m != nil && !m.Contains(p.Key) {
			return reject("revoked")
		}
		if id != nil {
			if _, err := id.Channel(p.Key); err != nil {
				return reject("invalid")
			}
		}
		for _, a := range p.Endpoints {
			if !wire.UsableEndpoint(a) {
				return reject("invalid")
			}
		}
	}
	live := current.Self
	if !current.Time.IsZero() {
		if live.Network != self.Network || live.IP != self.IP {
			return reject("network_mismatch")
		}
		if self.Name != live.Name {
			return reject("roster_mismatch")
		}
		if live.Members != nil && m != nil {
			for prefix := range slices.Chunk(m, width) {
				var key wire.Key
				copy(key[:], prefix)
				if !live.Members.Contains(key) {
					return reject("revoked")
				}
			}
			if len(m) != len(live.Members) {
				return reject("roster_mismatch")
			}
		}
		for _, p := range s.Peers {
			if live.Members != nil && !live.Members.Contains(p.Key) {
				return reject("revoked")
			}
			for _, q := range current.Peers {
				if p.Key == q.Key && (p.IP != q.IP || p.Name != q.Name) || p.Key != q.Key && (p.IP == q.IP || p.Name == q.Name) {
					return reject("roster_mismatch")
				}
			}
		}
	}
	e := describe(*s, now, name)
	switch {
	case s.Time.After(now):
		e.State = "clock_skew"
	case now.Sub(s.Time) == keepFor:
		e.State = "boundary"
	case now.Sub(s.Time) > keepFor:
		e.State = "expired"
	case m == nil:
		e.State = "legacy"
	case id == nil:
		e.State = "unverified_node"
	case current.Time.IsZero() || live.Members == nil:
		e.State = "unverified_roster"
	default:
		e.State = "compatible"
	}
	return e
}
