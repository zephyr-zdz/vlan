package node

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"time"

	"github.com/zephyr-zdz/vlan/internal/mailbox"
	"github.com/zephyr-zdz/vlan/internal/stun"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// While the server is down, nodes tell each other their addresses through a mailbox, if
// the server named one. They find their public address with a STUN server.
const (
	mailCheck = time.Second // whether the server is down
	mailFast  = 2 * time.Second
	mailSlow  = 10 * time.Second
	mailIdle  = time.Minute // while every peer is connected directly
	// mailShare is the least interval per device. It keeps the whole network below half
	// of the 100,000 requests per day that are free.
	mailShare = 2 * time.Second
	// mailHurry is how long to use mailFast after something new.
	mailHurry = time.Minute
	// mailRefresh has to be shorter than the time that the mailbox keeps messages.
	mailRefresh = 4 * time.Minute

	// Both sides do not learn about each other at the same time. So a peer that left a
	// message recently is probed all the time, which also keeps the NAT open for it.
	steadyFor   = 3 * time.Minute // longer than any interval between two looks
	steadyPunch = 5 * time.Second

	stunRefresh  = 25 * time.Second // keeps the mapping of the NAT
	stunRetry    = 2 * time.Second
	stunPatience = 3 * time.Second // before mailing without the public address
	stunExpiry   = 2 * time.Minute
)

// mail is the state for the use of the mailbox.
type mail struct {
	since     time.Time // of the outage; zero while there is none
	hurryTill time.Time
	triedAt   time.Time
	posted    []netip.AddrPort
	postedAt  time.Time // zero if the mailbox may not have the latest message
	lastTime  int64
	failing   bool

	stunAddrs []netip.AddrPort
	stunAt    time.Time // latest requests
	stunIDs   [2]stun.ID
	public    [2]netip.AddrPort // as seen by the STUN server, by address family
	publicAt  [2]time.Time
}

// mailLoop uses the mailbox during outages.
func (n *Node) mailLoop(ctx context.Context) {
	if n.cfg.Exchange == nil || n.cfg.ResolveSTUN == nil {
		return
	}
	for ctx.Err() == nil {
		if url := n.outage(time.Now()); url != "" {
			n.findSTUN(ctx)
			n.exchange(ctx, url)
		}
		select {
		case <-ctx.Done():
		case <-time.After(mailCheck):
		}
	}
}

// outage returns the mailbox if it should be used now.
func (n *Node) outage(now time.Time) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.cutOff(now) || n.self.Time == 0 || mailbox.Check(n.self.Mailbox) != nil {
		n.mail = mail{lastTime: n.mail.lastTime}
		return ""
	}
	if n.mail.since.IsZero() {
		n.mail.since, n.mail.hurryTill = now, now.Add(mailHurry)
	}
	if now.Sub(n.mail.triedAt) < n.mailInterval(now) {
		return ""
	}
	n.mail.triedAt = now
	return n.self.Mailbox
}

func (n *Node) findSTUN(ctx context.Context) {
	n.mu.Lock()
	generation := n.generation
	known := len(n.mail.stunAddrs) > 0
	n.mu.Unlock()
	if known {
		return
	}
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := n.cfg.ResolveSTUN(lookup)
	if err != nil {
		n.cfg.Log.Debug("cannot resolve the STUN server", "err", err)
		return
	}
	n.mu.Lock()
	if n.generation != generation {
		n.mu.Unlock()
		return
	}
	n.mail.stunAddrs = addrs
	n.mu.Unlock()
	n.wakeUp()
	select { // the first message should have the public address
	case <-ctx.Done():
	case <-time.After(stunPatience / 3):
	}
}

// askSTUN sends the requests that are due. They have to come from the socket that the
// peers will send to.
func (n *Node) askSTUN(now time.Time) {
	m := &n.mail
	wait := stunRefresh
	for _, addr := range m.stunAddrs {
		if now.Sub(m.publicAt[family(addr)]) > stunRefresh+stunRetry && now.Sub(m.since) < mailHurry {
			wait = stunRetry
		}
	}
	if now.Sub(m.stunAt) < wait {
		return
	}
	m.stunAt = now
	for _, addr := range m.stunAddrs {
		id, packet := stun.Request()
		m.stunIDs[family(addr)] = id
		n.write(addr, packet)
	}
}

func (n *Node) handleSTUN(src netip.AddrPort, packet []byte) {
	id, public, ok := stun.Answer(packet)
	n.mu.Lock()
	defer n.mu.Unlock()
	m, f := &n.mail, family(src)
	if !ok || !slices.Contains(m.stunAddrs, src) || id != m.stunIDs[f] || !wire.UsableEndpoint(public) {
		return
	}
	m.stunIDs[f] = stun.ID{}
	m.public[f], m.publicAt[f] = public, time.Now()
}

func family(a netip.AddrPort) int {
	if a.Addr().Is6() {
		return 1
	}
	return 0
}

// exchange leaves messages for all peers, if there is something new, and reads theirs.
func (n *Node) exchange(ctx context.Context, url string) {
	n.mu.Lock()
	generation := n.generation
	now := time.Now()
	m := &n.mail
	request := mailbox.Request{Token: mailbox.Token(url, n.cfg.Identity), For: mailbox.ID(url, n.cfg.Identity.Public())}
	endpoints := n.endpoints()
	if m.postedAt.IsZero() || now.Sub(m.postedAt) >= mailRefresh || !slices.Equal(endpoints, m.posted) {
		m.lastTime = max(m.lastTime+1, now.UnixNano())
		request.Messages = map[string][]byte{}
		for key, p := range n.peers {
			packet, err := p.channel.SealJSON(wire.TypeWhereabouts, wire.Whereabouts{Time: m.lastTime, Endpoints: endpoints})
			if err != nil {
				n.cfg.Log.Error("encode failed", "err", err)
				continue
			}
			request.Messages[mailbox.ID(url, key)] = packet
		}
	}
	n.mu.Unlock()

	reply, err := n.cfg.Exchange(ctx, url, request)

	n.mu.Lock()
	defer n.mu.Unlock()
	if n.generation != generation {
		return
	}
	now = time.Now()
	if err != nil {
		if !m.failing && ctx.Err() == nil { // once per outage
			n.cfg.Log.Warn("cannot use the mailbox, will keep trying", "err", err)
		}
		m.failing = true
		return
	}
	if m.failing || request.Messages != nil && m.posted == nil {
		n.cfg.Log.Info("the server is down, using the mailbox to find the other devices")
	}
	m.failing = false
	if request.Messages != nil {
		m.posted, m.postedAt = endpoints, now
	}
	if !reply.Stored {
		m.postedAt = time.Time{}
	}
	for _, packet := range reply.Messages {
		n.handleMail(packet, now)
	}
}

// mailInterval is short when a peer has just appeared, because it probably looks for
// this node, too.
func (n *Node) mailInterval(now time.Time) time.Duration {
	slow := max(mailSlow, time.Duration(len(n.peers)+1)*mailShare)
	for _, p := range n.peers {
		if !p.direct.alive(now) {
			if !n.mail.failing && now.Before(n.mail.hurryTill) {
				return mailFast
			}
			return slow
		}
	}
	return max(slow, mailIdle)
}

func (n *Node) handleMail(packet []byte, now time.Time) {
	key, ok := wire.Sender(packet)
	p := n.peers[key]
	if !ok || p == nil {
		return
	}
	typ, body, err := p.channel.Open(packet)
	var w wire.Whereabouts
	if err != nil || typ != wire.TypeWhereabouts || json.Unmarshal(body, &w) != nil || w.Time < p.mailTime {
		return
	}
	appeared, before := now.Sub(p.mailAt) >= steadyFor, p.told
	p.mailAt = now // still in the mailbox, so the peer was there not long ago
	if w.Time == p.mailTime {
		return
	}
	p.mailTime = w.Time
	if p.learn(w.Endpoints); appeared || !slices.Equal(before, p.told) {
		n.mail.hurryTill = now.Add(mailHurry)
		n.punch(p, now)
	}
}
