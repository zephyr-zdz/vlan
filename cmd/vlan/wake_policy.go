package main

import (
	"crypto/rand"
	"crypto/sha256"
	"regexp"
	"sync"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// These types have no configuration or command surface. Only a trusted local
// adapter may supply an Ethernet port, never the requesting member.
type wakeMAC [6]byte

func (m wakeMAC) individual() bool { return m != wakeMAC{} && m[0]&1 == 0 }

type wakePort struct {
	index int
	local wakeMAC
}

type wakeRule struct {
	name        string
	parties     wire.WakeParties
	port        wakePort
	destination wakeMAC
}

// The writer must verify the same physical Ethernet device at emission,
// use destination as the unicast link address and never fall back to IP.
type wakeFrame struct {
	port        wakePort
	destination wakeMAC
	payload     [102]byte
}

func (r wakeRule) frame() wakeFrame {
	f := wakeFrame{port: r.port, destination: r.destination}
	for i := range 6 {
		f.payload[i] = 0xff
	}
	for i := 6; i < len(f.payload); i += 6 {
		copy(f.payload[i:], r.destination[:])
	}
	return f
}

type wakeBoundary struct {
	// Return the current checked registration digest, or zero on any loss
	// of eligibility, revocation, network change or uncertainty.
	current func(wire.WakeParties) [32]byte
	// One bounded direct exchange with the pinned coordinator.
	exchange func([]byte) []byte
	ethernet func(wakePort) bool
	write    func(wakeFrame) bool
}

type wakeOutcome byte

const (
	wakeDenied wakeOutcome = iota + 1
	wakeFailed
	wakeSent
)

type wakeEvent struct {
	at      int64
	outcome wakeOutcome
}

type wakeHelper struct {
	mu         sync.Mutex
	rules      map[string]wakeRule
	server     *wire.Channel
	io         wakeBoundary
	store      *wakeStore
	now        func() time.Time
	last, next time.Time
	events     [32]wakeEvent
	cursor     int
}

var wakeName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func openWake(dir string, self *wire.Identity, server wire.Key, rules []wakeRule, io wakeBoundary) (*wakeHelper, error) {
	if self == nil || server == self.Public() || len(rules) == 0 || len(rules) > 32 ||
		(io.current == nil) != (io.exchange == nil) || io.ethernet == nil || io.write == nil {
		return nil, errWake
	}
	c, err := self.Channel(server)
	if err != nil {
		return nil, errWake
	}
	h := &wakeHelper{rules: make(map[string]wakeRule), server: c, io: io, now: time.Now}
	for _, r := range rules {
		p := r.parties
		if !wakeName.MatchString(r.name) || p.Helper != self.Public() || p.Requester == p.Target ||
			!r.destination.individual() || !r.port.local.individual() || r.destination == r.port.local ||
			r.port.index <= 0 || !io.ethernet(r.port) {
			return nil, errWake
		}
		for _, k := range []wire.Key{p.Requester, p.Target} {
			if k == server || k == p.Helper {
				return nil, errWake
			}
			if _, err := self.Channel(k); err != nil {
				return nil, errWake
			}
		}
		for _, other := range h.rules {
			if r.name == other.name || p.Target == other.parties.Target || r.destination == other.destination {
				return nil, errWake
			}
		}
		h.rules[r.name] = r
	}
	h.store, err = lockWake(dir, wakeScope(self.Public(), server), false)
	if err != nil {
		return nil, errWake
	}
	return h, nil
}

func (h *wakeHelper) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.store != nil {
		h.store.close()
		h.store = nil
	}
}

func (h *wakeHelper) sample() (time.Time, bool) {
	now := h.now()
	if now.UnixNano() <= 0 || !time.Unix(0, now.UnixNano()).Equal(now.Round(0)) ||
		now.Before(h.last) || now.Round(0).Before(h.last.Round(0)) {
		return time.Time{}, false
	}
	h.last = now
	return now, true
}

// attempt takes an authenticated peer identity from the future peer Channel
// receiver. Never derive peer from the body or a relay header. Drop overload
// before parsing, audit, disk access or coordinator work.
func (h *wakeHelper) attempt(peer wire.Key, name string, ask wire.Wake) wakeOutcome {
	return h.process(peer, name, ask, nil)
}

func (h *wakeHelper) deliver(d *node.WakeDelivery) bool {
	name, ask := d.Request()
	return h.process(ask.Requester, name, ask, d) == wakeSent
}

func (h *wakeHelper) process(peer wire.Key, name string, ask wire.Wake, d *node.WakeDelivery) (result wakeOutcome) {
	if !h.mu.TryLock() {
		return wakeDenied
	}
	defer h.mu.Unlock()
	start, ok := h.sample()
	if !ok || h.store == nil || h.store.failed || start.Before(h.next) {
		return wakeDenied
	}
	h.next = start.Add(250 * time.Millisecond)
	defer func() {
		h.events[h.cursor] = wakeEvent{start.Unix(), result}
		h.cursor = (h.cursor + 1) % len(h.events)
	}()
	if len(name) > 32 {
		return wakeDenied
	}
	r, ok := h.rules[name]
	want := wire.Wake{WakeParties: r.parties, Request: ask.Request, Ticket: ask.Ticket}
	if !ok || peer != r.parties.Requester || ask != want || ask.Request == [16]byte{} || ask.Ticket == [16]byte{} {
		return wakeDenied
	}
	event := wakeCharge{At: start.UnixNano(), Actor: sha256.Sum256(peer[:]), Target: sha256.Sum256(r.parties.Target[:]), Ticket: sha256.Sum256(ask.Ticket[:])}
	if !h.store.state.allows(event) {
		return wakeDenied
	}
	current := func(p wire.WakeParties) [32]byte {
		if d != nil {
			return d.Current(p)
		}
		if h.io.current == nil {
			return [32]byte{}
		}
		return h.io.current(p)
	}
	want.Binding = current(r.parties)
	if want.Binding == [32]byte{} {
		return wakeDenied
	}
	rand.Read(want.Nonce[:])
	var packet []byte
	if d != nil {
		packet = d.Redeem(want)
	} else {
		packet = h.io.exchange(h.server.Seal(wire.TypeWakeRedeem, want.Body()))
	}
	if len(packet) > 512 {
		return wakeDenied
	}
	typ, body, err := h.server.Open(packet)
	reply, valid := wire.ParseWake(body)
	want.Permit = reply.Permit
	if err != nil || typ != wire.TypeWakePermit || !valid || reply != want || reply.Permit == [16]byte{} {
		return wakeDenied
	}
	live := func() bool {
		if !h.io.ethernet(r.port) || current(r.parties) != want.Binding {
			return false
		}
		now, ok := h.sample()
		return ok && now.Sub(start) < 2*time.Second && now.Round(0).Sub(start.Round(0)) < 2*time.Second
	}
	if !live() || !h.store.consume(event) || !live() {
		return wakeDenied
	}
	if d != nil && (!d.Accept() || !live()) {
		return wakeDenied
	}
	if !h.io.write(r.frame()) {
		return wakeFailed
	}
	return wakeSent
}
