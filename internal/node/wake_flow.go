package node

import (
	"bytes"
	"context"
	"crypto/rand"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// WakeProgress is the furthest confirmed stage. No stage proves a boot.
type WakeProgress byte

const (
	WakeUnconfirmed WakeProgress = iota
	WakeAccepted
	WakeWritten
	WakeObserved
)

// RequestWake runs one direct operation, returning no sensitive details.
// Cancellation cannot retract a request already delivered to the helper.
func (n *Node) RequestWake(ctx context.Context, alias string) WakeProgress {
	w := n.wol
	if w == nil || w.deliver != nil || len(alias) > 32 || ctx.Err() != nil || !n.wakeLock(ctx) {
		return WakeUnconfirmed
	}
	c := n.startWake(alias, n.peers[w.aliases[alias].Helper])
	if c != nil {
		rand.Read(c.ask.Request[:])
	}
	n.mu.Unlock()
	if c == nil {
		return WakeUnconfirmed
	}
	defer c.done.Store(true)
	limit, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	stop := context.AfterFunc(c.run, cancel)
	defer stop()
	stage, proof := c.request(limit)
	if stage != WakeWritten {
		return stage
	}
	// Check only after the authenticated helper reports a successful write.
	// Each poll uses the latest checked registration and a higher nonce.
	for i := byte(1); i <= 45; i++ {
		select {
		case <-limit.Done():
			return stage
		case <-time.After(1200 * time.Millisecond):
		}
		if grantRemaining(c.start, 90*time.Second, time.Now()) <= 0 || !n.wakeLock(limit) {
			return stage
		}
		b := w.binding
		valid := c.valid(time.Now())
		n.mu.Unlock()
		if !valid {
			return stage
		}
		proof.Binding, proof.Nonce = b.digest, [16]byte{i}
		if _, packet := c.exchange(limit, b, wire.TypeWakeCheck, wire.TypeWakeObserved, proof); packet != nil &&
			grantRemaining(c.start, 90*time.Second, time.Now()) > 0 {
			return WakeObserved
		}
	}
	return stage
}

func (c *wakeCall) request(ctx context.Context) (WakeProgress, wire.Wake) {
	setup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q := c.ask
	q.Binding = c.b.digest
	q, _ = c.exchange(setup, c.b, wire.TypeWakeBegin, wire.TypeWakeChallenge, q)
	if q.Ticket == [16]byte{} {
		return WakeUnconfirmed, wire.Wake{}
	}
	q, _ = c.exchange(setup, c.b, wire.TypeWakeConfirm, wire.TypeWakeReady, q)
	if q.Ticket == [16]byte{} || grantRemaining(c.start, 5*time.Second, time.Now()) <= 0 {
		return WakeUnconfirmed, wire.Wake{}
	}
	body := append(append(q.Request[:], q.Ticket[:]...), c.alias...)
	stage := WakeUnconfirmed
	if c.send(setup, c.b, wire.TypeWakeAsk, body, true) {
		for {
			select {
			case <-setup.Done():
				return stage, wire.Wake{}
			case r := <-c.replies:
				if !c.current(c.b) || setup.Err() != nil || grantRemaining(c.start, 5*time.Second, time.Now()) <= 0 {
					return stage, wire.Wake{}
				}
				switch {
				case stage == WakeUnconfirmed && r.kind == wire.TypeWakeAccepted && len(r.body) == 32:
					stage = WakeAccepted
					if !c.send(setup, c.b, wire.TypeWakeAck, r.body, true) {
						return stage, wire.Wake{}
					}
				case stage == WakeAccepted && r.kind == wire.TypeWakeWritten && len(r.body) == 32 && [16]byte(r.body[16:]) != [16]byte{}:
					q.Permit = [16]byte(r.body[16:])
					return WakeWritten, q
				default:
					return stage, wire.Wake{}
				}
			}
		}
	}
	return stage, wire.Wake{}
}

// WakeDelivery belongs to one synchronous policy invocation. The policy
// independently verifies the sealed permit and commits before Accept.
type WakeDelivery struct {
	c        *wakeCall
	ctx      context.Context
	permit   wire.Wake
	accepted bool
}

func (d *WakeDelivery) Request() (string, wire.Wake) { return d.c.alias, d.c.ask }

func (d *WakeDelivery) Current(p wire.WakeParties) [32]byte {
	c := d.c
	if p == c.ask.WakeParties && c.current(c.b) && d.ctx.Err() == nil && grantRemaining(c.start, 2*time.Second, time.Now()) > 0 {
		return c.b.digest
	}
	return [32]byte{}
}

func (d *WakeDelivery) Redeem(q wire.Wake) []byte {
	want := d.c.ask
	want.Binding, want.Nonce = d.c.b.digest, q.Nonce
	if q != want || q.Nonce == [16]byte{} || d.permit.Permit != [16]byte{} {
		return nil
	}
	var packet []byte
	d.permit, packet = d.c.exchange(d.ctx, d.c.b, wire.TypeWakeRedeem, wire.TypeWakePermit, q)
	return packet
}

func (d *WakeDelivery) Accept() bool {
	c := d.c
	if d.accepted || d.permit.Permit == [16]byte{} || d.Current(c.ask.WakeParties) != c.b.digest {
		return false
	}
	// Require the live requester's acknowledgement before the write.
	// This also orders Accepted before Written on an unordered transport.
	step, cancel := context.WithTimeout(d.ctx, 500*time.Millisecond)
	defer cancel()
	challenge := make([]byte, 32)
	copy(challenge, c.ask.Request[:])
	rand.Read(challenge[16:])
	if !c.send(step, c.b, wire.TypeWakeAccepted, challenge, true) {
		return false
	}
	select {
	case <-step.Done():
		return false
	case r := <-c.replies:
		d.accepted = r.kind == wire.TypeWakeAck && bytes.Equal(challenge, r.body) && d.Current(c.ask.WakeParties) == c.b.digest && step.Err() == nil
		return d.accepted
	}
}

func (n *Node) serveWake(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-n.wol.in:
			c.deliver(ctx)
		}
	}
}

func (c *wakeCall) deliver(ctx context.Context) {
	defer c.done.Store(true)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	d := &WakeDelivery{c: c, ctx: ctx}
	if !c.n.wol.deliver(d) || !d.accepted || d.Current(c.ask.WakeParties) != c.b.digest {
		return
	}
	c.send(ctx, c.b, wire.TypeWakeSent, d.permit.Body(), false)
	c.send(ctx, c.b, wire.TypeWakeWritten, append(c.ask.Request[:], d.permit.Permit[:]...), true)
}
