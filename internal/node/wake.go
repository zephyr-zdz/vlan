package node

import (
	"context"
	"errors"
	"maps"
	"net/netip"
	"regexp"
	"sync/atomic"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// WakeConfig selects one role. Deliver is synchronous, must be bounded,
// must not retain its argument and returns true only on a successful write.
type WakeConfig struct {
	Aliases map[string]wire.WakeParties
	Deliver func(*WakeDelivery) bool
}

// Require cancellable datagrams on the registered socket. Never fall back
// to a potentially blocking WriteToUDPAddrPort or change shared deadlines.
type wakeWriter interface {
	WriteWake(context.Context, []byte, netip.AddrPort) bool
}

const wakeWriteLimit = 250 * time.Millisecond

type wakeBinding struct {
	digest [32]byte
	server netip.AddrPort
	at     time.Time
}

type wakeTransport struct {
	aliases map[string]wire.WakeParties
	deliver func(*WakeDelivery) bool
	in      chan *wakeCall
	run     context.Context
	binding wakeBinding
	epoch   uint64
	active  *wakeCall
	last    time.Time
}

func newWakeTransport(cfg Config) (*wakeTransport, error) {
	c := cfg.Wake
	if c == nil {
		return nil, nil
	}
	invalid := errors.New("invalid wake rules")
	if len(c.Aliases) == 0 || len(c.Aliases) > 32 {
		return nil, invalid
	}
	name := regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	for alias, p := range c.Aliases {
		local := p.Requester
		if c.Deliver != nil {
			local = p.Helper
		}
		if len(alias) > 32 || !name.MatchString(alias) || local != cfg.Identity.Public() || p.Requester == p.Helper || p.Target == p.Requester || p.Target == p.Helper {
			return nil, invalid
		}
		for _, k := range []wire.Key{p.Requester, p.Helper, p.Target} {
			if k == cfg.ServerKey || k == (wire.Key{}) {
				return nil, invalid
			}
		}
	}
	return &wakeTransport{aliases: maps.Clone(c.Aliases), deliver: c.Deliver, in: make(chan *wakeCall)}, nil
}

type wakeReply struct {
	kind         wire.Type
	body, packet []byte
}

type wakeCall struct {
	n       *Node
	run     context.Context
	epoch   uint64
	b       wakeBinding
	writer  wakeWriter
	peer    *peer
	addr    netip.AddrPort
	ip      netip.Addr
	local   netip.Addr
	network netip.Prefix
	alias   string
	ask     wire.Wake
	start   time.Time
	replies chan wakeReply
	done    atomic.Bool
}

// Called under the network lock. Only one transaction can be active.
func (n *Node) startWake(alias string, p *peer) *wakeCall {
	w := n.wol
	r, ok := w.aliases[alias]
	now := time.Now()
	if !ok || !n.running || w.run == nil || w.run.Err() != nil ||
		w.active != nil && !w.active.done.Load() || now.Sub(w.last) < 250*time.Millisecond {
		return nil
	}
	key := r.Helper
	if w.deliver != nil {
		key = r.Requester
	}
	if p == nil || p != n.peers[key] || p.info.Key != key {
		return nil
	}
	w.last = now
	c := &wakeCall{n: n, run: w.run, epoch: w.epoch, b: w.binding, peer: p, addr: p.directAddr, ip: p.info.IP,
		local: n.self.IP, network: n.self.Network, alias: alias, ask: wire.Wake{WakeParties: r}, start: now, replies: make(chan wakeReply, 4)}
	if !c.valid(now) {
		return nil
	}
	// Synthetic connections implement the bounded write themselves.
	c.writer, _ = n.conn.(wakeWriter)
	if c.writer == nil {
		c.writer = registeredWakeWriter(n.conn, c.run, n.cfg.Identity.Public())
		if c.writer == nil {
			return nil
		}
	}
	w.active = c
	return c
}

func (c *wakeCall) valid(now time.Time) bool {
	n, p := c.n, c.peer
	b := n.wol.binding
	if c.done.Load() || c.run.Err() != nil || n.wol.epoch != c.epoch || n.restored || !n.running ||
		n.self.IP != c.local || n.self.Network != c.network ||
		b.server != c.b.server || !b.server.IsValid() || grantRemaining(b.at, 32*time.Second, now) <= 0 ||
		n.peers[p.info.Key] != p || p.info.IP != c.ip || p.directAddr != c.addr || !wire.UsableEndpoint(c.addr) ||
		!p.direct.alive(now) || !n.self.Network.Contains(c.ip) || c.ip == n.self.IP ||
		!n.self.Members.Contains(p.info.Key) || !n.self.Members.Contains(c.ask.Target) {
		return false
	}
	// A compact prefix can veto but never authorize. The coordinator
	// checks the exact three keys even for targets with no peer record.
	for k, other := range n.peers {
		if (k != p.info.Key && grantConflict(p.info.Key, c.ip, other.info)) ||
			k != c.ask.Target && [8]byte(k[:]) == [8]byte(c.ask.Target[:]) {
			return false
		}
	}
	return true
}

// Avoid waiting on other control traffic holding the node lock.
func (n *Node) wakeLock(ctx context.Context) bool {
	for range 10 {
		if ctx.Err() != nil {
			return false
		}
		if n.mu.TryLock() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Millisecond):
		}
	}
	return false
}

func (c *wakeCall) current(b wakeBinding) bool {
	if !c.n.wakeLock(c.run) {
		return false
	}
	defer c.n.mu.Unlock()
	return b == c.n.wol.binding && c.valid(time.Now())
}

// Received only after Channel.Open. Never wait or run policy on the reader.
func (n *Node) wakeResponse(typ wire.Type, src netip.AddrPort, p *peer, body, packet []byte) {
	w := n.wol
	if len(body) > 192 || len(packet) > 512 {
		return
	}
	if typ == wire.TypeWakeAsk {
		if w.deliver == nil || len(body) < 33 || len(body) > 64 || [16]byte(body) == [16]byte{} || [16]byte(body[16:]) == [16]byte{} {
			return
		}
		c := n.startWake(string(body[32:]), p)
		if c == nil {
			return
		}
		c.ask.Request, c.ask.Ticket = [16]byte(body), [16]byte(body[16:])
		select {
		case w.in <- c:
		default:
			c.done.Store(true)
		}
		return
	}
	c := w.active
	if c == nil || c.done.Load() {
		return
	}
	if p != nil {
		if p != c.peer || src != c.addr || len(body) < 16 || [16]byte(body) != c.ask.Request {
			return
		}
	} else if src != c.b.server {
		return
	}
	select {
	case c.replies <- wakeReply{typ, body, append([]byte(nil), packet...)}:
	default:
	}
}

func (c *wakeCall) send(ctx context.Context, b wakeBinding, typ wire.Type, body []byte, peer bool) bool {
	// No reply to this step can precede its request. Drain only the
	// queued snapshot, even under a continuous stream of duplicates.
	for range len(c.replies) {
		<-c.replies
	}
	if !c.current(b) || ctx.Err() != nil {
		return false
	}
	ch, to := c.n.server, b.server
	if peer {
		ch, to = c.peer.channel, c.addr
	}
	write, cancel := context.WithTimeout(ctx, wakeWriteLimit)
	defer cancel()
	return c.writer.WriteWake(write, ch.Seal(typ, body), to) && write.Err() == nil && c.run.Err() == nil
}

// Ignore delayed or duplicated replies within the original deadline.
// Bound work even if an authenticated sender floods this operation.
func (c *wakeCall) receive(ctx context.Context, kind wire.Type, match func([]byte) bool) (wakeReply, bool) {
	for range 8 {
		select {
		case <-ctx.Done():
			return wakeReply{}, false
		case <-c.run.Done():
			return wakeReply{}, false
		case r := <-c.replies:
			if r.kind == kind && match(r.body) && ctx.Err() == nil {
				return r, true
			}
		}
	}
	return wakeReply{}, false
}

func (c *wakeCall) exchange(ctx context.Context, b wakeBinding, kind, expect wire.Type, q wire.Wake) (wire.Wake, []byte) {
	step, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if c.send(step, b, kind, q.Body(), false) {
		r, ok := c.receive(step, expect, func(body []byte) bool {
			got, valid := wire.ParseWake(body)
			if expect == wire.TypeWakeChallenge {
				q.Ticket = got.Ticket
			}
			if expect == wire.TypeWakePermit {
				q.Permit = got.Permit
			}
			return valid && got == q && got.Ticket != [16]byte{}
		})
		if ok && c.current(b) && step.Err() == nil {
			return q, r.packet
		}
	}
	return wire.Wake{}, nil
}
