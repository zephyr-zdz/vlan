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
	return n.RequestWakeProgress(ctx, alias, nil)
}

// RequestWakeProgress also offers intermediate confirmations without
// waiting for a reader. The caller must leave updates open until return.
func (n *Node) RequestWakeProgress(ctx context.Context, alias string, updates chan<- WakeProgress) WakeProgress {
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
	stage, proof := c.request(limit, updates)
	if stage != WakeWritten {
		return stage
	}
	select {
	case updates <- WakeWritten:
	default:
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
		// Only observation may span a periodic registration. Never
		// send while unbound or renew after a reset of the epoch.
		renewing := b == (wakeBinding{}) && w.epoch == c.epoch && n.running && !n.restored
		valid := c.valid(time.Now())
		n.mu.Unlock()
		if renewing {
			continue
		}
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

func (c *wakeCall) request(ctx context.Context, updates chan<- WakeProgress) (WakeProgress, wire.Wake) {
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
	if !c.send(setup, c.b, wire.TypeWakeAsk, body, true) {
		return WakeUnconfirmed, wire.Wake{}
	}
	peerReply := func(kind wire.Type) (wakeReply, bool) {
		r, ok := c.receive(setup, kind, func(b []byte) bool { return len(b) == 32 })
		return r, ok && c.current(c.b) && setup.Err() == nil && grantRemaining(c.start, 5*time.Second, time.Now()) > 0
	}
	accepted, ok := peerReply(wire.TypeWakeAccepted)
	if !ok {
		return WakeUnconfirmed, wire.Wake{}
	}
	select {
	case updates <- WakeAccepted:
	default:
	}
	if !c.send(setup, c.b, wire.TypeWakeAck, accepted.body, true) {
		return WakeAccepted, wire.Wake{}
	}
	written, ok := peerReply(wire.TypeWakeWritten)
	if !ok || [16]byte(written.body[16:]) == [16]byte{} {
		return WakeAccepted, wire.Wake{}
	}
	q.Permit = [16]byte(written.body[16:])
	return WakeWritten, q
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
	_, ok := c.receive(step, wire.TypeWakeAck, func(b []byte) bool { return bytes.Equal(challenge, b) })
	d.accepted = ok && d.Current(c.ask.WakeParties) == c.b.digest && step.Err() == nil
	return d.accepted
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
