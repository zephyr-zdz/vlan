package coord

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"slices"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// membershipRevision identifies the validated authorization view. All fields
// after the version tag are fixed width. Never reorder the actual wire list.
func membershipRevision(network netip.Prefix, nodes []NodeConfig) [32]byte {
	ordered := slices.Clone(nodes)
	slices.SortFunc(ordered, func(a, b NodeConfig) int {
		return bytes.Compare(a.PublicKey[:], b.PublicKey[:])
	})
	h := sha256.New()
	h.Write([]byte("vlan/membership/v1"))
	h.Write(network.Addr().AsSlice())
	h.Write([]byte{byte(network.Bits())})
	for _, n := range ordered {
		h.Write(n.PublicKey[:])
		h.Write(n.IP.AsSlice())
	}
	return [32]byte(h.Sum(nil))
}

type receiptBinding struct {
	src     netip.AddrPort
	at      time.Time
	seq     int64
	digest  [32]byte
	checked bool
}

// Owned by the server loop. A new configuration always gets new members,
// so confirmed can only refer to this server's immutable revision.
type membershipReceipt struct {
	supported bool
	limited   bool
	bindings  [2]receiptBinding
	confirmed time.Time
	floor     int64 // highest registration already confirmed or superseded by a downgrade
}

func (m *member) trackReceipt(family int, src netip.AddrPort, r wire.Register, packet []byte, complete bool, previous time.Time) {
	defer m.publishReceipt(false, false)
	a := &m.receipt
	if !recentReceipt(m.lastSeen, previous, onlineFor) {
		// Even a delayed first packet after expiry can hit the response
		// limit, independently of whether it may establish capability.
		*a = membershipReceipt{floor: a.floor, limited: !complete}
	}
	// A delayed registration on the other family cannot change capability.
	// The latest registration on this family always replaces its slot,
	// even on a short write.
	a.bindings[family] = receiptBinding{}
	if r.Time >= m.lastTime[1-family] {
		if (!r.Receipt && !r.Checked) || !complete {
			*a = membershipReceipt{floor: r.Time, limited: !complete}
			return
		}
		a.supported, a.limited = true, false
	}
	if a.supported && complete && (r.Receipt || r.Checked) && r.Time > a.floor && len(packet) > 0 && len(packet) <= 1280-48 {
		a.bindings[family] = receiptBinding{src, m.lastSeen, r.Time, sha256.Sum256(packet), r.Checked}
	}
}

// Expire on either elapsed clock, including sleep and backward wall steps.
func recentReceipt(now, then time.Time, limit time.Duration) bool {
	elapsed, wall := now.Sub(then), now.Round(0).Sub(then.Round(0))
	return !then.IsZero() && wall >= 0 && wall < limit && elapsed >= 0 && elapsed < limit
}

func (m *member) acceptReceipt(src netip.AddrPort, body []byte, now time.Time, roster []wire.Assignment) {
	a := &m.receipt
	if len(body) < sha256.Size {
		return
	}
	for _, b := range a.bindings {
		if b.src != src || !recentReceipt(now, b.at, 32*time.Second) || b.digest != [32]byte(body) {
			continue
		}
		if !b.checked && len(body) != sha256.Size {
			return
		}
		a.confirmed, a.floor = now, b.seq
		if b.checked && !wire.MatchesReceipt(body, b.digest, roster, m.PublicKey) {
			// Consume even a conflicting report. Older evidence can no
			// longer establish that the retained assignments agree.
			a.confirmed = time.Time{}
		}
		m.publishReceipt(!a.confirmed.IsZero(), b.checked)
		for i, other := range a.bindings {
			if other.seq <= b.seq {
				a.bindings[i] = receiptBinding{}
			}
		}
		return
	}
}

// Publish immutable per-member values. The UDP loop never waits for a reader.
// Keep historical confirmation separate from eligibility after a downgrade,
// conflicting report or reconnect. Only a new server starts with no history.
type receiptReport struct {
	seen, confirmed, last       time.Time
	supported, limited, checked bool
}

func (m *member) publishReceipt(accepted, checked bool) {
	a := m.receipt
	r := &receiptReport{seen: m.lastSeen, confirmed: a.confirmed, supported: a.supported, limited: a.limited}
	if prev := m.report.Load(); prev != nil {
		r.last, r.checked = prev.last, prev.checked
	}
	if accepted {
		r.last, r.checked = a.confirmed, checked
	}
	m.report.Store(r)
}

// Membership describes only the running revision, in loaded configuration order.
type Membership struct {
	Revision string         `json:"revision"`
	Members  []MemberStatus `json:"members"`
}

type MemberStatus struct {
	Slot          int       `json:"slot"`
	State         string    `json:"state"`
	Reason        string    `json:"reason,omitempty"`
	LastConfirmed time.Time `json:"last_confirmed,omitzero"`
	LastReport    string    `json:"last_report,omitempty"`
}

func (s *Server) Membership() Membership {
	out := Membership{Revision: hex.EncodeToString(s.revision[:]), Members: make([]MemberStatus, len(s.order))}
	for i, m := range s.order {
		r := m.report.Load()
		out.Members[i] = r.status(i+1, time.Now())
	}
	return out
}

func (r *receiptReport) status(slot int, now time.Time) MemberStatus {
	out := MemberStatus{Slot: slot, State: "offline"}
	if r == nil {
		return out
	}
	if !r.last.IsZero() {
		out.LastConfirmed = r.last.UTC()
		out.LastReport = "compact"
		if r.checked {
			out.LastReport = "checked"
		}
	}
	if recentReceipt(now, r.seen, onlineFor) {
		switch {
		case !r.supported:
			out.State, out.Reason = "unsupported", "no_capability"
			if r.limited {
				out.Reason = "packet_limit"
			}
		case recentReceipt(now, r.confirmed, onlineFor):
			out.State = "applied"
		default:
			out.State = "pending"
		}
	}
	return out
}
