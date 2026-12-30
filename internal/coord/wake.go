package coord

import (
	"bytes"
	"crypto/rand"
	"errors"
	"net/netip"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

const (
	maxWakeRules = 32
	wakeWindow   = 5 * time.Second
	wakeWatch    = 90 * time.Second
)

// Owned by the coordinator loop. No state survives a configuration change.
type wakePolicy struct {
	rules    map[wire.WakeParties]*wakeOperation
	bindings map[wire.Key]receiptBinding
}

type wakeOperation struct {
	begin       wire.Wake
	helper      [32]byte
	phase       wire.Type
	start, sent time.Time
	permit      wire.Wake
	floor       int64
	lastCheck   time.Time
	checkNonce  [16]byte
}

func (s *Server) configureWake(rules []wire.WakeParties) error {
	if len(rules) == 0 {
		return nil
	}
	if len(rules) > maxWakeRules || !s.keys.HasCount(len(s.members)) {
		return errors.New("wake requires a bounded complete roster and rule list")
	}
	p := &wakePolicy{make(map[wire.WakeParties]*wakeOperation), make(map[wire.Key]receiptBinding)}
	for _, r := range rules {
		if r.Requester == r.Helper || r.Requester == r.Target || r.Helper == r.Target || p.rules[r] != nil {
			return errors.New("invalid or duplicate wake rule")
		}
		for _, k := range []wire.Key{r.Requester, r.Helper, r.Target} {
			if s.members[k] == nil {
				return errors.New("unknown wake member")
			}
			p.bindings[k] = receiptBinding{}
		}
		p.rules[r] = &wakeOperation{}
	}
	s.wake = p
	return nil
}

// Keep the latest negotiated checked binding before #12 consumes it.
// A failed write, downgrade or out-of-order family invalidates the old one.
func (p *wakePolicy) register(m *member, family int) {
	if _, ok := p.bindings[m.PublicKey]; !ok {
		return
	}
	b := m.receipt.bindings[family]
	if !b.checked || b.seq <= m.lastTime[1-family] {
		b = receiptBinding{}
	}
	p.bindings[m.PublicKey] = b
}

func (s *Server) wakeBinding(key wire.Key, now time.Time) (receiptBinding, bool) {
	m := s.members[key]
	b := s.wake.bindings[key]
	return b, m != nil && b.checked && b.at == m.lastSeen && b.src == m.addr &&
		wire.UsableEndpoint(b.src) && recentReceipt(now, b.at, 32*time.Second) &&
		m.receipt.floor == b.seq && recentReceipt(now, m.receipt.confirmed, 32*time.Second)
}

func wakeID() (id [16]byte) {
	rand.Read(id[:])
	return id
}

func (s *Server) handleWake(c Conn, from *member, src netip.AddrPort, typ wire.Type, body []byte) {
	w, ok := wire.ParseWake(body)
	op := s.wake.rules[w.WakeParties]
	var zero [16]byte
	if !ok || op == nil || w.Request == zero || s.members[w.Target] == nil {
		return
	}
	now := time.Now()
	r, rok := s.wakeBinding(w.Requester, now)
	h, hok := s.wakeBinding(w.Helper, now)
	sender, binding := w.Requester, r
	if typ == wire.TypeWakeRedeem || typ == wire.TypeWakeSent {
		sender, binding = w.Helper, h
	}
	if !rok || !hok || from.PublicKey != sender || src != binding.src || w.Binding != binding.digest {
		return
	}

	var reply wire.Type
	switch typ {
	case wire.TypeWakeBegin:
		// One attempt per requester registration and rule. Never overwrite
		// a live observation or let a new registration bypass the cooldown.
		if w.Ticket != zero || w.Nonce != zero || w.Permit != zero || op.begin.Binding == r.digest ||
			!op.start.IsZero() && (now.Round(0).Before(op.start.Round(0)) || now.Sub(op.start) < 10*time.Second) ||
			op.phase == wire.TypeWakeSent && recentReceipt(now, op.sent, wakeWatch) {
			return
		}
		w.Ticket = wakeID()
		*op = wakeOperation{begin: w, helper: h.digest, start: now}
		reply = wire.TypeWakeChallenge

	case wire.TypeWakeCheck:
		// A later registration can renew the observers but never the permit.
		if op.phase != wire.TypeWakeSent || !recentReceipt(now, op.sent, wakeWatch) ||
			w.Request != op.begin.Request || w.Ticket != op.begin.Ticket || w.Permit != op.permit.Permit ||
			bytes.Compare(w.Nonce[:], op.checkNonce[:]) <= 0 ||
			!op.lastCheck.IsZero() && now.Sub(op.lastCheck) < time.Second {
			return
		}
		op.lastCheck, op.checkNonce = now, w.Nonce
		target, valid := s.wakeBinding(w.Target, now)
		if !valid || target.seq <= op.floor || !target.at.After(op.sent) || !target.at.Round(0).After(op.sent.Round(0)) {
			return
		}
		reply = wire.TypeWakeObserved

	default:
		if !recentReceipt(now, op.start, wakeWindow) || r.digest != op.begin.Binding || h.digest != op.helper {
			return
		}
		switch typ {
		case wire.TypeWakeConfirm:
			if op.phase != wire.TypeWakeChallenge || w != op.begin {
				return
			}
			reply = wire.TypeWakeReady
		case wire.TypeWakeRedeem:
			if op.phase != wire.TypeWakeReady || w.Request != op.begin.Request || w.Ticket != op.begin.Ticket ||
				w.Nonce == zero || w.Permit != zero {
				return
			}
			w.Permit = wakeID()
			op.permit = w
			reply = wire.TypeWakePermit
		case wire.TypeWakeSent:
			if op.phase == wire.TypeWakePermit && w == op.permit {
				target := s.members[w.Target]
				op.floor = max(target.lastTime[0], target.lastTime[1])
				op.phase, op.sent = typ, now
			}
			return
		default:
			return
		}
	}
	// Consume even on a failed write. Never retry a permit.
	op.phase = reply
	if !s.write(c, from, src, from.channel.Seal(reply, w.Body())) {
		op.phase = 0
	}
}
