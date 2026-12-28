// Package node implements the client side: it registers with the server, punches
// direct paths to peers, and relays for others. See docs/design.md, sections 6
// to 8.
package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/zephyr-zdz/vlan/internal/allowance"
	"github.com/zephyr-zdz/vlan/internal/mailbox"
	"github.com/zephyr-zdz/vlan/internal/stun"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const (
	tickInterval     = 500 * time.Millisecond
	fastTick         = 100 * time.Millisecond // while an answer is outstanding
	registerInterval = 25 * time.Second
	registerRetry    = 2 * time.Second
	serverTimeout    = 40 * time.Second // one missed registration and its retries
	resolveAfter     = time.Minute      // without an answer from the server
	serverRestart    = 500 * time.Millisecond
	serverAnswer     = time.Second // to wait for one address when another has answered
	maxUnanswered    = 64

	punchFor      = 10 * time.Second
	punchPing     = 500 * time.Millisecond
	punchInterval = time.Minute // start to start, while there is no direct path

	pathPing    = 2 * time.Second // for the direct path and the relay in use
	pathTimeout = 12 * time.Second
	probeExpiry = 3 * time.Second // later answers are ignored

	// A path is suspect when an answer is overdue, and down when all probes since
	// then stay unanswered. A route that is down is left only for one that has
	// answered in the meantime. These times are in addition to twice the usual
	// round-trip time.
	suspectAfter = 200 * time.Millisecond
	downAfter    = 800 * time.Millisecond
	lateAfter    = time.Second // later answers count as lost
	// The other route also has to have worked without a break for this long.
	proofTime = 300 * time.Millisecond

	urgentPing = 200 * time.Millisecond // while the path in use is suspect
	usePing    = 500 * time.Millisecond // while sending without hearing anything

	// After a lost probe the path is examined closely, to measure the loss soon.
	examineFor   = 10 * time.Second
	examineEvery = time.Minute // start to start

	// While a relay replaces a lossy direct path, that is examined closely once it has
	// lost nothing for a while. Only enough answers in a row make it count as good again.
	// If it then has to be left soon, the next time takes twice as long.
	recoverAfter    = 10 * time.Second
	maxRecoverAfter = 5 * time.Minute
	recoverPings    = 100
	recoverLoss     = 0.01 // below this, regular probes are enough
	// Until then its average loss over a longer time counts, starting with the loss
	// that made it be left. The usual estimate varies so much that with a few percent
	// of loss, the path would change all the time.
	longSmoothing = 0.005

	// After a direct path went down, it has to last this long before it replaces a
	// working relay. The time doubles with each failure that soon follows another.
	minHold    = 5 * time.Second
	maxHold    = time.Minute
	forgetHold = 5 * time.Minute

	// Normal refresh intervals for the coordinator and one measured backup.
	// Exploration has a separate per-destination schedule in probeMembers.
	serverScan = 5 * time.Second
	relayScan  = 8 * time.Second // refresh before pathTimeout
	lossy      = 0.02

	// lossSmoothing is the weight of one probe in the loss estimate.
	lossSmoothing = 1.0 / 32
	forgetLoss    = time.Minute

	// After so many probes in a row without an answer, the path was interrupted, for
	// example because the device restarted. That says nothing about its loss: when
	// packets are lost at random, it hardly ever happens. The time without an answer
	// would be misleading, because some paths are seldom probed.
	interruption = 10

	peerExpiry    = 80 * time.Second // without news from the server
	maxCandidates = 16
	maxReflexive  = 4

	// For latency alone a relay must halve the cost and save this much.
	relayGain = 50 * time.Millisecond
	// A loss advantage is useful even if both routes have a high baseline RTT.
	relayLossGain = 0.05
	relaySaving   = 30 * time.Millisecond

	// An address in the local network is used unless another one takes less than half the
	// time, and this much less. Through a public address of the own router, packets would
	// depend on its NAT without need. Wi-Fi varies more than the two paths differ.
	localGain = 10 * time.Millisecond

	// relayPenalty is added to the round-trip time of relayed paths, because
	// they cost another machine's bandwidth.
	relayPenalty = 10 * time.Millisecond
	// lossPenalty is the cost of losing every packet; 1% loss costs as much as
	// 10 ms of delay.
	lossPenalty = time.Second
)

const never = time.Duration(1<<63 - 1)

// Conn is the part of *net.UDPConn that a node needs.
type Conn interface {
	ReadFromUDPAddrPort([]byte) (int, netip.AddrPort, error)
	WriteToUDPAddrPort([]byte, netip.AddrPort) (int, error)
	Close() error
}

// Config configures a Node.
type Config struct {
	Identity  *wire.Identity
	ServerKey wire.Key
	Wake      *WakeConfig `json:"-"`
	// GatewayKeys opts in to querying these exact member keys. Internal only.
	GatewayKeys []wire.Key `json:"-"`
	// Resolve returns the server's addresses: at most one per address family.
	Resolve func(context.Context) ([]netip.AddrPort, error)
	// LocalEndpoints returns the endpoints on which the local network can reach
	// this node. The overlay prefix is passed so that it can be excluded.
	LocalEndpoints func(overlay netip.Prefix) []netip.AddrPort
	// NoRelay stops this node from relaying for others.
	NoRelay bool
	// Allowance optionally gates peer transit. Supply an exclusively owned
	// open policy and close it only after Run returns. Nil is unlimited.
	Allowance *allowance.Policy
	// Services returns the ports of the services to tell other nodes about, if set. It
	// must not block.
	Services func() []uint16
	// Offers are services that the owner of this node wants the other nodes to list. New
	// checks them.
	Offers []wire.Offer
	// Version is the version of this program, for people to read.
	Version string
	// Locate returns the two letters of the country that this device seems to be in, as
	// seen by the host of the mailbox with the given URL. It is optional, and used only
	// if the server named a mailbox.
	Locate func(ctx context.Context, url string) (string, error)
	// OnTunnel receives the WireGuard messages for this node, if set. It must not
	// block or keep the message.
	OnTunnel func(message []byte, from Source)
	// Exchange sends a request to the mailbox with the given URL, and ResolveSTUN returns
	// the addresses of a STUN server, at most one per address family. Both are used only
	// while the server is down and only if it named a mailbox. They are optional.
	Exchange    func(ctx context.Context, url string, r mailbox.Request) (mailbox.Reply, error)
	ResolveSTUN func(context.Context) ([]netip.AddrPort, error)
	// Saved is what an earlier run passed to Save, if anything. It is used only while
	// the server does not answer.
	Saved *State
	// Save stores the state for the next run and reports success, if set.
	Save func(State) bool
	Log  *slog.Logger
}

// Source is where a tunnel message came from, so that it can be answered.
type Source struct {
	Addr   netip.AddrPort // of a message that arrived directly
	Origin wire.Key       // of a relayed message
}

// PathKind says how packets reach a peer.
type PathKind string

const (
	PathNone   PathKind = "none"
	PathRelay  PathKind = "relay"
	PathDirect PathKind = "direct"
)

// RouterMapping describes a candidate, never verified reachability.
type RouterMapping struct {
	State    string    `json:"state"`
	Protocol string    `json:"protocol,omitempty"`
	Order    string    `json:"order,omitempty"`
	Expires  time.Time `json:"expires,omitzero"`
	Reason   string    `json:"reason,omitempty"`
}

// Status is a snapshot of the node.
type Status struct {
	Name      string           `json:"name"` // empty until the server answers
	Key       wire.Key         `json:"key"`
	IP        netip.Addr       `json:"ip"`
	Network   netip.Prefix     `json:"network"`
	Interface string           `json:"interface"`           // empty if there is none
	Userspace bool             `json:"userspace,omitempty"` // connections go through the control socket instead
	Offers    []wire.Offer     `json:"offers,omitempty"`    // of this node
	Observed  []netip.AddrPort `json:"observed"`            // as seen by the server
	Connected bool             `json:"connected"`
	BehindNAT bool             `json:"behind_nat"` // for IPv4
	Mapping   RouterMapping    `json:"mapping,omitzero"`
	Mapped    netip.AddrPort   `json:"mapped,omitzero"`   // the port that the router opened
	Country   string           `json:"country,omitempty"` // two letters
	Version   string           `json:"version,omitempty"`
	Relay     *RelayStatus     `json:"relay,omitempty"` // absent on older nodes
	// Proxy is the interface of a VPN or proxy that takes all traffic of this machine, and
	// Bypass the physical one that the node uses instead. The node itself leaves both empty.
	Proxy  string `json:"proxy,omitempty"`
	Bypass string `json:"bypass,omitempty"`
	// Older nodes may report Bypass without explicit consent.
	BypassAllowed bool `json:"bypass_allowed,omitempty"`
	// Remembered is when the server last confirmed the names and addresses, if that was
	// before this node started.
	Remembered time.Time    `json:"remembered,omitzero"`
	Peers      []PeerStatus `json:"peers"` // sorted by name
}

// PeerStatus is a snapshot of one peer.
type PeerStatus struct {
	Name     string         `json:"name"`
	Key      wire.Key       `json:"key"`
	IP       netip.Addr     `json:"ip"`
	Path     PathKind       `json:"path"`
	Endpoint netip.AddrPort `json:"endpoint"` // valid only for PathDirect
	Local    bool           `json:"local"`    // the endpoint is in the same local network
	Via      string         `json:"via"`      // relay name, only for PathRelay
	// RelayKind distinguishes the coordinator from a peer named server.
	RelayKind string        `json:"relay_kind,omitempty"` // "server" or "peer", only for PathRelay
	RTT       time.Duration `json:"rtt_ns"`
	Loss      float64       `json:"loss"`               // 0 to 1, measured over the round trip
	Services  []uint16      `json:"services,omitempty"` // ports, as told by the peer
	Offers    []wire.Offer  `json:"offers,omitempty"`   // as told by a peer that is reachable
	OS        string        `json:"os,omitempty"`       // as told by a peer with services
	Public    []netip.Addr  `json:"public,omitempty"`   // its addresses on the internet
	Country   string        `json:"country,omitempty"`  // two letters, as told by the peer
	// Version is as told by the peer. Those before v0.7.0 do not tell it.
	Version string `json:"version,omitempty"`
	// NameState reports local hosts reconciliation. Older nodes omit it.
	NameState string `json:"name_state,omitempty"`
	// NameProblem says why the name does not lead to the peer, as in package hosts. The
	// node itself leaves it empty.
	NameProblem string `json:"name_problem,omitempty"`
}

// route is a way to reach a peer: an address or a relay. The zero route means
// that there is none.
type route struct {
	addr netip.AddrPort
	via  wire.Key // the server or another peer
}

func (r route) kind() PathKind {
	switch {
	case r.addr.IsValid():
		return PathDirect
	case r != route{}:
		return PathRelay
	}
	return PathNone
}

// path holds the measurements of one route. It must be used only while alive.
type path struct {
	rtt      time.Duration
	loss     float64
	since    time.Time // when it last came to life
	waiting  time.Time // when the first probe after the last answer was sent, or zero
	steady   time.Time // when it last started to answer without a break
	lastLost time.Time // when the latest probe that was lost was sent
	inRow    int       // answers since then
	longLoss float64   // like loss, but varies less
	before   losses    // what was known at the time of waiting
	missing  int       // probes since then
	resumed  time.Time // probes sent earlier do not count as lost
	lastPong time.Time
	lastPing time.Time
}

// losses is what is known about the loss of a path.
type losses struct {
	loss, longLoss float64
	last           time.Time
}

func (p *path) alive(now time.Time) bool {
	return p != nil && !p.lastPong.IsZero() && now.Sub(p.lastPong) < pathTimeout
}

func (p *path) suspect(now time.Time) bool { return p.silent(now, suspectAfter) }
func (p *path) down(now time.Time) bool    { return p.silent(now, downAfter) }

func (p *path) silent(now time.Time, limit time.Duration) bool {
	return p != nil && !p.waiting.IsZero() && now.Sub(p.waiting) > limit+2*p.rtt
}

// probed records that a probe was sent.
func (p *path) probed(now time.Time) {
	if p.waiting.IsZero() {
		p.before, p.missing = losses{p.loss, p.longLoss, p.lastLost}, 0
	}
	p.missing++
	if p.waiting.IsZero() || !p.alive(now) {
		p.waiting = now
	}
	p.lastPing = now
}

// resume forgets the probes that were lost while the path was interrupted. It has to be
// called for an answer before anything else.
func (p *path) resume(now time.Time) {
	if !p.waiting.IsZero() && p.missing > interruption {
		p.loss, p.longLoss, p.lastLost = p.before.loss, p.before.longLoss, p.before.last
		p.resumed = now
	}
}

func (p *path) answered(sent probe, now time.Time) {
	rtt := now.Sub(sent.sent)
	if !p.alive(now) || p.suspect(now) {
		p.steady = now
	}
	if p.alive(now) {
		p.rtt = (7*p.rtt + rtt) / 8
		if !sent.lost {
			p.loss -= p.loss * lossSmoothing
			p.longLoss -= p.longLoss * longSmoothing
			p.inRow++
		}
	} else {
		p.rtt, p.loss, p.since = rtt, p.recentLoss(now), now
		p.longLoss, p.resumed = p.loss, now
	}
	p.lastPong, p.waiting = now, time.Time{}
}

// recentLoss is the loss to assume for a path that comes back to life. A very lossy
// one can be silent for so long that it seems dead, and is no better afterwards.
func (p *path) recentLoss(now time.Time) float64 {
	if now.Sub(p.lastLost) < forgetLoss {
		return p.loss
	}
	return 0
}

// lost records an unanswered probe. Probes sent before the path came to life or was
// resumed do not count: while punching, the first ones are expected to be dropped.
func (p *path) lost(sent, now time.Time) {
	if p.alive(now) && !sent.Before(p.resumed) {
		p.loss += (1 - p.loss) * lossSmoothing
		p.longLoss += (1 - p.longLoss) * longSmoothing
		p.inRow = 0
		if sent.After(p.lastLost) {
			p.lastLost = sent
		}
	}
}

func (p *path) cost() time.Duration {
	return p.rtt + time.Duration(p.loss*float64(lossPenalty))
}

type probe struct {
	route route
	sent  time.Time
	cold  bool // first probe during an outage, without a path slot yet
	lost  bool // counted as lost, but may still be answered
}

type peer struct {
	info       wire.Peer
	infoAt     time.Time
	channel    *wire.Channel
	reflexive  []netip.AddrPort
	told       []netip.AddrPort // by others than the server
	asked      map[wire.Key]time.Time
	mailAt     time.Time // when its message was last seen in the mailbox
	mailTime   int64     // of the latest message, by its own clock
	services   []uint16
	os         string
	version    string
	country    string
	probes     map[uint64]probe
	directAddr netip.AddrPort
	direct     path
	relays     map[wire.Key]*path
	relayOffer *bool
	relayProbe time.Time
	active     route
	punchStart time.Time
	lastPunch  time.Time

	relayCursor wire.Key
	lastExplore time.Time
	demandStart time.Time // first discovery or renewed demand without a route

	lastReflexive time.Time

	heard          time.Time // when the latest WireGuard message arrived
	examineStart   time.Time
	hold           time.Duration // see minHold
	lastDirectFail time.Time
	recoverWait    time.Duration // see recoverAfter
	recoveredAt    time.Time

	changes   []Change // see History
	samples   []Sample
	sampledAt time.Time

	offers    []wire.Offer // see Config.Offers
	offersRev uint32       // which ones these are
	askOffers bool         // there are newer ones
}

// path returns the path of a route in use, or nil.
func (p *peer) path(r route) *path {
	switch r.kind() {
	case PathDirect:
		return &p.direct
	case PathRelay:
		return p.relays[r.via]
	}
	return nil
}

// registration is a Register that was sent.
type registration struct {
	time    int64
	to      netip.AddrPort
	at      time.Time // the same for all addresses
	checked bool
	tag     [11]byte
}

// Node is one member of the network.
type Node struct {
	cfg     Config
	server  *wire.Channel
	gateway *gateway
	wol     *wakeTransport

	mu           sync.Mutex
	conn         Conn
	serverAddrs  []netip.AddrPort
	answeredBy   map[netip.AddrPort]time.Time // when an address last answered
	serverUsed   netip.AddrPort               // the one for relaying, once one has answered
	unresolved   bool                         // the latest attempt failed
	moved        bool                         // the addresses may not suit the way out any more
	generation   uint64                       // changes on every move, even during a lookup
	rechecks     []Recheck
	stopLookup   context.CancelFunc
	lastRegister time.Time
	lastAck      time.Time
	lastTime     int64
	receiptFloor int64          // disregard flights before the latest path reset
	unanswered   []registration // the latest ones
	registerAt   time.Time      // earlier than usual, unless zero
	self         wire.Registered
	observed     [2]netip.AddrPort // IPv4, IPv6
	peers        map[wire.Key]*peer
	relayPool    []wire.Key // eligible first hops shared by all destinations
	changed      chan struct{}
	wake         chan struct{} // makes Run look after the paths at once

	started   time.Time
	confirmed time.Time      // when the server last answered, by the wall clock
	restored  bool           // from the saved state, and not confirmed by the server since
	saved     State          // used only by Run
	country   string         // see Config.Locate
	mapped    netip.AddrPort // see SetMapped
	mail      mail
	relay     relayStats
	running   bool
	runDone   <-chan struct{}
}

// New returns a node that is not running yet.
func New(cfg Config) (*Node, error) {
	if err := wire.CheckOffers(cfg.Offers); err != nil {
		return nil, err
	}
	server, err := cfg.Identity.Channel(cfg.ServerKey)
	if err != nil {
		return nil, fmt.Errorf("server public key: %w", err)
	}
	g, err := newGateway(cfg)
	if err != nil {
		return nil, err
	}
	wol, err := newWakeTransport(cfg)
	if err != nil {
		return nil, err
	}
	return &Node{cfg: cfg, wol: wol, server: server, gateway: g, peers: map[wire.Key]*peer{}, answeredBy: map[netip.AddrPort]time.Time{}, changed: make(chan struct{}, 1), wake: make(chan struct{}, 1)}, nil
}

// Run operates the node on conn until ctx is cancelled. It closes conn.
func (n *Node) Run(ctx context.Context, conn Conn) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	n.mu.Lock()
	n.runDone = ctx.Done()
	if n.wol != nil {
		n.wol.run = ctx
	}
	n.receiptFloor = n.lastTime
	n.conn, n.started, n.running = conn, time.Now(), true
	for _, p := range n.peers {
		p.demandStart = n.started
	}
	n.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		cancel(n.readLoop(ctx, conn))
	}()

	var background sync.WaitGroup
	if n.wol != nil && n.wol.deliver != nil {
		background.Go(func() { n.serveWake(ctx) })
	}
	if n.cfg.Allowance != nil && !n.cfg.NoRelay {
		background.Go(func() { n.refreshAllowance(ctx) })
	}
	background.Go(func() { n.resolveLoop(ctx) })
	background.Go(func() { n.mailLoop(ctx) })
	background.Go(func() { n.locateLoop(ctx) })

	timer := time.NewTimer(0)
	defer timer.Stop()
	nextSave := time.Now().Add(saveCheck)
	retry := saveCheck
	for ctx.Err() == nil {
		now := time.Now()
		timer.Reset(n.tick(now))
		if !now.Before(nextSave) {
			if n.save() {
				retry = saveCheck
			} else {
				retry = min(2*retry, time.Minute)
			}
			nextSave = now.Add(retry)
		}
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-n.wake:
		}
	}
	conn.Close()
	n.mu.Lock()
	n.running = false
	n.resetRegistrationBindings()
	n.mu.Unlock()
	<-done
	background.Wait()
	n.save()
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// SetMapped tells the node the public endpoint that the router forwards to it. It is
// invalid if there is none.
func (n *Node) SetMapped(public netip.AddrPort) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.mapped != public {
		n.resetRegistrationBindings()
	}
	n.mapped = public
	n.registerSoon(0) // so that the others learn about it
	n.wakeUp()
}

// Moved tells the node that its packets take another way out of this machine. The server
// and the others then soon see its new address. The address of the server is looked up
// again, because one that a proxy made up works only through that proxy.
func (n *Node) Moved() {
	n.Recheck("")
}

// Recheck acts like Moved and records a recognized network monitor reason.
func (n *Node) Recheck(reason string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.generation++
	n.resetRegistrationBindings()
	if n.stopLookup != nil {
		n.stopLookup()
	}
	n.moved = true
	n.unanswered = nil
	n.observed = [2]netip.AddrPort{}
	n.self.Observed = netip.AddrPort{}
	n.mail = mail{lastTime: n.mail.lastTime}
	// Keep membership and proven paths. A late reply or timeout for an
	// old probe says nothing about the new network. Make the next tick
	// check each live direct path and the relay in use right away.
	now := time.Now()
	if knownRecheck(reason) {
		n.rechecks = append(n.rechecks, Recheck{Time: now, Reason: reason})
		n.trimRechecks(now.Add(-historyFor), now)
	}
	for _, p := range n.peers {
		clear(p.probes)
		p.lastExplore = time.Time{}
		p.direct.waiting, p.direct.lastPing = time.Time{}, time.Time{}
		for via, r := range p.relays {
			r.waiting = time.Time{}
			if via == p.active.via {
				r.lastPing = time.Time{}
			}
		}
		if !p.direct.alive(now) {
			p.punchStart, p.lastPunch = now, time.Time{}
		}
	}
	n.registerSoon(0)
	n.wakeUp()
}

// Changed receives a value after the result of Members may have changed.
func (n *Node) Changed() <-chan struct{} { return n.changed }

func (n *Node) notify() {
	select {
	case n.changed <- struct{}{}:
	default:
	}
}

// Members returns this node's virtual IP, which is invalid until the server has
// answered, the virtual network, and the virtual IPs of all known peers.
func (n *Node) Members() (netip.Addr, netip.Prefix, map[wire.Key]netip.Addr) {
	n.mu.Lock()
	defer n.mu.Unlock()
	peers := map[wire.Key]netip.Addr{}
	for key, p := range n.peers {
		if p.info.IP != n.self.IP && n.self.Network.Contains(p.info.IP) {
			peers[key] = p.info.IP
		}
	}
	return n.self.IP, n.self.Network, peers
}

// Network returns the current overlay without rebuilding peer status
// or enumerating local endpoints during a gateway snapshot.
func (n *Node) Network() netip.Prefix {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.self.Network
}

// Names returns the names and virtual IPs of this node and all known peers, or nil
// until the server has answered.
func (n *Node) Names() map[string]netip.Addr {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.self.IP.IsValid() {
		return nil
	}
	names := map[string]netip.Addr{}
	for _, p := range n.peers {
		if p.info.IP != n.self.IP && n.self.Network.Contains(p.info.IP) {
			names[p.info.Name] = p.info.IP
		}
	}
	names[n.self.Name] = n.self.IP
	return names
}

// Reachable returns the virtual IPs of the peers that have a working path.
func (n *Node) Reachable() []netip.Addr {
	n.mu.Lock()
	defer n.mu.Unlock()
	var ips []netip.Addr
	for _, p := range n.peers {
		if p.active.kind() != PathNone {
			ips = append(ips, p.info.IP)
		}
	}
	return ips
}

// SendTunnel sends WireGuard messages to a peer over its active path. Messages
// to unreachable peers are lost, as on any network.
func (n *Node) SendTunnel(to wire.Key, messages [][]byte) {
	n.mu.Lock()
	conn := n.conn
	var addr netip.AddrPort
	var relay *wire.Channel
	if p := n.peers[to]; p != nil {
		now := time.Now()
		if len(messages) > 0 && p.active.kind() == PathNone && now.Sub(p.demandStart) >= punchInterval {
			p.demandStart = now
		}
		if now.Sub(p.heard) >= usePing {
			n.check(p, now)
		}
		switch {
		case p.active.addr.IsValid():
			addr = p.active.addr
		case p.active.via == n.cfg.ServerKey:
			addr, relay = n.serverAddr(), n.server
		case n.peers[p.active.via] != nil:
			via := n.peers[p.active.via]
			addr, relay = via.directAddr, via.channel
		}
	}
	n.mu.Unlock()
	if conn == nil || !addr.IsValid() {
		return
	}
	for _, m := range messages {
		if relay != nil {
			m = relay.SealTunnel(wire.TypeRelay, to, m)
		}
		n.writeTo(conn, addr, m)
	}
}

// check probes the path in use soon, because something hints at a problem.
func (n *Node) check(p *peer, now time.Time) {
	if used := p.path(p.active); used != nil && now.Sub(used.lastPong) >= usePing && now.Sub(used.lastPing) >= usePing {
		n.ping(p, p.active, now)
		n.wakeUp()
	}
}

// AnswerTunnel sends WireGuard messages back to where one came from.
func (n *Node) AnswerTunnel(to Source, messages [][]byte) {
	if !to.Addr.IsValid() {
		n.SendTunnel(to.Origin, messages)
		return
	}
	n.mu.Lock()
	conn := n.conn
	n.mu.Unlock()
	for _, m := range messages {
		n.writeTo(conn, to.Addr, m)
	}
}

// Status returns a snapshot of the node and all peers it has heard of.
func (n *Node) Status() Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	for _, p := range n.peers {
		n.choose(p, now) // paths may have expired since the last tick
	}
	s := Status{
		Name: n.self.Name, Key: n.cfg.Identity.Public(), IP: n.self.IP, Network: n.self.Network,
		Offers:    n.cfg.Offers,
		Observed:  []netip.AddrPort{},
		Connected: n.connected(now),
		Mapped:    n.mapped,
		Country:   n.country,
		Version:   n.cfg.Version,
		Relay:     n.relayStatus(now),
		Peers:     []PeerStatus{},
	}
	local := n.cfg.LocalEndpoints(n.self.Network)
	if public := n.observed[0].Addr(); public.IsValid() {
		s.BehindNAT = !slices.ContainsFunc(local, func(a netip.AddrPort) bool { return a.Addr() == public })
	}
	if n.restored {
		s.Remembered = n.confirmed
	}
	for _, addr := range n.observed {
		if addr.IsValid() {
			s.Observed = append(s.Observed, addr)
		}
	}
	for _, p := range n.peers {
		peer := n.peerStatus(p)
		peer.Local = p.isLocal(peer.Endpoint, local)
		s.Peers = append(s.Peers, peer)
	}
	slices.SortFunc(s.Peers, func(a, b PeerStatus) int { return cmp.Compare(a.Name, b.Name) })
	return s
}

func (n *Node) peerStatus(p *peer) PeerStatus {
	s := PeerStatus{
		Name: p.info.Name, Key: p.info.Key, IP: p.info.IP, Path: p.active.kind(), Services: p.services, OS: p.os,
		Public: publicAddrs(p.info.Endpoints), Country: p.country, Version: p.version,
	}
	if s.Path != PathNone {
		s.Offers = p.offers // otherwise they may be out of date
	}
	switch s.Path {
	case PathDirect:
		s.Endpoint, s.RTT, s.Loss = p.directAddr, p.direct.rtt, p.direct.loss
	case PathRelay:
		r := p.relays[p.active.via]
		s.RTT, s.Loss = r.rtt, r.loss
		if p.active.via == n.cfg.ServerKey {
			s.RelayKind, s.Via = "server", "server"
		} else {
			s.RelayKind = "peer"
			s.Via = n.peers[p.active.via].info.Name
		}
	}
	return s
}

func (n *Node) connected(now time.Time) bool {
	return !n.lastAck.IsZero() && now.Sub(n.lastAck) < serverTimeout
}

func (n *Node) needsResolve(resolvedAt time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	if len(n.serverAddrs) == 0 || n.moved {
		return now.Sub(resolvedAt) >= registerRetry
	}
	return now.Sub(n.lastAck) >= resolveAfter && now.Sub(resolvedAt) >= resolveAfter
}

func (n *Node) resolve(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	n.mu.Lock()
	generation := n.generation
	n.stopLookup = cancel
	n.mu.Unlock()
	addrs, err := n.cfg.Resolve(ctx)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stopLookup = nil
	if n.generation != generation {
		return
	}
	if err != nil {
		if !n.unresolved { // once per outage, which can last for days
			n.cfg.Log.Warn("cannot resolve the server address, will keep trying", "err", err)
		}
		n.unresolved = true
		return
	}
	if !slices.Equal(addrs, n.serverAddrs) {
		n.resetRegistrationBindings()
		n.registerSoon(0)
	}
	n.serverAddrs, n.unresolved, n.moved = addrs, false, false
	maps.DeleteFunc(n.answeredBy, func(a netip.AddrPort, _ time.Time) bool { return !slices.Contains(addrs, a) })
	if !slices.Contains(addrs, n.serverUsed) {
		n.serverUsed = netip.AddrPort{}
	}
}

// serverAddr returns the address of the server for relaying. The server can have one
// for IPv4 and one for IPv6, and one of the two may not work from here.
func (n *Node) serverAddr() netip.AddrPort {
	if n.serverUsed.IsValid() || len(n.serverAddrs) == 0 {
		return n.serverUsed
	}
	return n.serverAddrs[0]
}

// chooseServerAddr moves to another address of the server when that has answered the
// latest registration and the one in use has not.
func (n *Node) chooseServerAddr(now time.Time) {
	if now.Sub(n.lastRegister) < serverAnswer || !n.answeredBy[n.serverUsed].Before(n.lastRegister) {
		return
	}
	for _, addr := range n.serverAddrs {
		if !n.answeredBy[addr].Before(n.lastRegister) {
			n.cfg.Log.Info("using another address of the server", "address", addr)
			n.serverUsed = addr
			if n.self.Relay {
				n.registerSoon(registerRetry) // tell the server which return path works
			}
			return
		}
	}
}

func (n *Node) readLoop(ctx context.Context, conn Conn) error {
	buf := make([]byte, wire.MaxPacket)
	for {
		size, src, err := conn.ReadFromUDPAddrPort(buf)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, net.ErrClosed) {
			return err
		}
		if err != nil {
			// Windows reports ICMP errors for earlier sends here.
			n.cfg.Log.Debug("read failed", "err", err)
			time.Sleep(10 * time.Millisecond)
			continue
		}
		n.handle(wire.Normalize(src), buf[:size])
	}
}

func (n *Node) handle(src netip.AddrPort, packet []byte) {
	if wire.IsTunnel(packet) {
		n.hear(src)
		if n.cfg.OnTunnel != nil {
			n.cfg.OnTunnel(packet, Source{Addr: src})
		}
		return
	}
	if sender, ok := wire.TunnelSender(packet); ok {
		n.handleTunnelFrame(sender, packet)
		return
	}
	if stun.Is(packet) {
		n.handleSTUN(src, packet)
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	key, ok := wire.Sender(packet)
	if !ok {
		return
	}
	if key != n.cfg.ServerKey {
		n.handlePeer(key, route{addr: src}, packet)
		return
	}
	typ, body, err := n.server.Open(packet)
	if err != nil {
		return
	}
	switch typ {
	case wire.TypeRegistered:
		var r wire.Registered
		if json.Unmarshal(body, &r) == nil {
			if answered, applied := n.handleRegistered(r); applied {
				if n.gateway != nil {
					n.bindGateway(answered, src, packet)
				}
				n.reportMembership(answered, src, packet, body)
			}
		}
	case wire.TypeWakeChallenge, wire.TypeWakeReady, wire.TypeWakePermit, wire.TypeWakeObserved:
		if n.wol != nil {
			n.wakeResponse(typ, src, nil, body, packet)
		}
	case wire.TypeGatewayGrant:
		if n.gateway != nil {
			n.applyGrant(src, body)
		}
	case wire.TypeGoodbye:
		// It probably restarts, so register again as soon as it is back. An old
		// goodbye is a replay.
		var g wire.Goodbye
		if json.Unmarshal(body, &g) == nil && g.Time >= n.self.Time {
			n.resetRegistrationBindings()
			n.registerSoon(serverRestart)
		}
	case wire.TypePeer:
		var p wire.Peer
		if json.Unmarshal(body, &p) == nil {
			n.handlePeerInfo(p)
		}
	case wire.TypeRelayed:
		n.handleRelayed(n.cfg.ServerKey, body)
	}
}

// hear notes that a WireGuard message arrived directly. The address may be forged,
// which at worst delays noticing a problem until the next regular probe.
func (n *Node) hear(src netip.AddrPort) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, p := range n.peers {
		if p.directAddr == src {
			p.heard = time.Now()
			return
		}
	}
}

// handleRelayed unwraps a packet that a relay delivered to this node.
func (n *Node) handleRelayed(via wire.Key, body []byte) {
	origin, inner, ok := wire.ParseRelayBody(body)
	sender, sealed := wire.Sender(inner)
	if ok && sealed && sender == origin && origin != via {
		n.handlePeer(origin, route{via: via}, inner)
	}
}

// forward relays a packet from one peer to another. Both must be connected to
// this node directly, so a packet crosses at most one peer and cannot loop.
func (n *Node) forward(from *peer, body []byte, now time.Time) {
	key, inner, ok := wire.ParseRelayBody(body)
	sender, sealed := wire.Sender(inner)
	to := n.peers[key]
	if n.cfg.NoRelay || !ok || !sealed || sender != from.info.Key || to == nil || to == from || !to.direct.alive(now) {
		return
	}
	packet := to.channel.Seal(wire.TypeRelayed, wire.RelayBody(sender, inner))
	if finish := n.admitTransit(len(packet)); finish != nil && n.writeTransit(n.conn, to.directAddr, packet, finish) {
		n.relay.control += uint64(len(packet))
	}
}

// handleTunnelFrame delivers a relayed WireGuard message or passes it on.
func (n *Node) handleTunnelFrame(sender wire.Key, frame []byte) {
	n.mu.Lock()
	// Bind accounting to the membership used to authenticate the sender,
	// including removals during OpenTunnel or the outgoing write.
	channel, epoch := n.server, n.relay.epoch
	if sender != n.cfg.ServerKey {
		p := n.peers[sender]
		if p == nil {
			n.mu.Unlock()
			return
		}
		channel = p.channel
	}
	n.mu.Unlock()
	typ, key, message, ok := channel.OpenTunnel(frame)
	if !ok || key == sender {
		return
	}
	n.mu.Lock()
	now := time.Now()
	conn, other := n.conn, n.peers[key]
	var next netip.AddrPort
	var finish func(bool)
	if typ == wire.TypeRelay && sender != n.cfg.ServerKey && other != nil && other.direct.alive(now) {
		next = other.directAddr
		if next.IsValid() && (n.cfg.Allowance == nil || epoch == n.relay.epoch) {
			// Reframing changes the hop keys and MAC but preserves length.
			finish = n.admitTransit(len(frame))
		}
	}
	if other != nil && typ == wire.TypeRelayed {
		if other.active.kind() == PathDirect {
			n.check(other, now) // the peer may have noticed a problem first
		}
		other.heard = now
	}
	n.mu.Unlock()
	switch {
	case other == nil:
	case typ == wire.TypeRelayed:
		if n.cfg.OnTunnel != nil {
			n.cfg.OnTunnel(message, Source{Origin: key})
		}
	case finish != nil:
		packet := other.channel.SealTunnel(wire.TypeRelayed, sender, message)
		if n.writeTransit(conn, next, packet, finish) {
			n.relay.forwarded(epoch, sender, key, len(packet), message)
		}
	}
}

func (n *Node) handleRegistered(r wire.Registered) (registration, bool) {
	i := slices.IndexFunc(n.unanswered, func(u registration) bool { return u.time == r.Time })
	if i < 0 {
		return registration{}, false // for example a replayed answer to an earlier run of this node
	}
	answered := n.unanswered[i]
	if err := wire.CheckNetwork(r.Network); err != nil || !r.Network.Contains(r.IP) {
		n.cfg.Log.Error("the server assigned an unusable address", "ip", r.IP, "network", r.Network, "err", err)
		return registration{}, false
	}
	if r.IP != n.self.IP || r.Network != n.self.Network {
		n.notify()
	}
	family := 0
	if r.Observed.Addr().Is6() {
		family = 1
	}
	if r.Observed != n.observed[family] || r.IP != n.self.IP {
		n.cfg.Log.Info("registered", "name", r.Name, "ip", r.IP, "observed", r.Observed)
	}
	n.observed[family] = r.Observed
	n.lastAck = time.Now()
	if slices.Contains(n.serverAddrs, answered.to) {
		n.answeredBy[answered.to] = n.lastAck
		if !n.serverUsed.IsValid() {
			n.serverUsed = answered.to
			if r.Relay && len(n.serverAddrs) > 1 {
				n.registerSoon(registerRetry) // the first request may have taken a one-way path
			}
		}
	}
	// The answer over the other address family may still come.
	n.unanswered = slices.DeleteFunc(n.unanswered, func(u registration) bool {
		return u.time <= r.Time && (u.to == answered.to || u.at != answered.at)
	})
	if !n.restored && r.Time < n.self.Time {
		return registration{}, false // the list of members in a newer answer counts
	}
	n.self = r
	n.confirmed, n.restored = n.lastAck.Round(0), false
	for key := range n.peers {
		if !n.belongs(key) {
			n.remove(key)
		}
	}
	return answered, true
}

// belongs reports whether the server counts a device among the members. Until the
// server has answered, nobody does: an old packet could name a removed member.
func (n *Node) belongs(key wire.Key) bool {
	return n.self.Time != 0 && (n.self.Members == nil || n.self.Members.Contains(key))
}

// remove forgets a peer that is no longer a member.
func (n *Node) remove(key wire.Key) {
	p := n.peers[key]
	delete(n.peers, key)
	n.relay.remove(key)
	n.cfg.Log.Warn("peer removed from the network", "peer", p.info.Name, "ip", p.info.IP)
	n.forgetRelay(key, time.Now())
	n.notify()
}

// forgetRelay also cancels probes so late answers cannot revive a withdrawn path.
func (n *Node) forgetRelay(key wire.Key, now time.Time) {
	for _, other := range n.peers {
		delete(other.relays, key)
		maps.DeleteFunc(other.probes, func(_ uint64, sent probe) bool { return sent.route.via == key })
		if other.active.via == key {
			n.choose(other, now)
		}
	}
}

func (n *Node) handlePeerInfo(info wire.Peer) {
	if info.Key == n.cfg.Identity.Public() || info.Key == n.cfg.ServerKey {
		return
	}
	if !n.belongs(info.Key) {
		n.registerSoon(registerRetry) // the list with a new member may be late or lost
		return
	}
	now := time.Now()
	p := n.peers[info.Key]
	if p == nil {
		channel, err := n.cfg.Identity.Channel(info.Key)
		if err != nil {
			n.cfg.Log.Warn("ignored peer", "name", info.Name, "err", err)
			return
		}
		p = &peer{channel: channel, demandStart: now, probes: map[uint64]probe{}, relays: map[wire.Key]*path{},
			changes: []Change{{Time: now, Path: PathNone, Reason: ReasonNew}}}
		n.peers[info.Key] = p
	} else if info.Time <= p.info.Time {
		return
	}
	info.Endpoints = slices.DeleteFunc(info.Endpoints, func(e netip.AddrPort) bool {
		return !wire.UsableEndpoint(e)
	})
	info.Endpoints = info.Endpoints[:min(len(info.Endpoints), maxCandidates)]
	if p.infoAt.IsZero() || !slices.Equal(info.Endpoints, p.info.Endpoints) {
		if !p.direct.alive(now) || p.direct.suspect(now) {
			p.punchStart, p.lastPunch = now, time.Time{}
		} else {
			// A healthy path needs no new punching round. Try each new
			// alternative once, even if the old and new lists overlap.
			p.punchStart = time.Time{}
			for i, addr := range info.Endpoints {
				if addr != p.directAddr && !slices.Contains(p.info.Endpoints, addr) && !slices.Contains(info.Endpoints[:i], addr) {
					n.ping(p, route{addr: addr}, now)
				}
			}
		}
	}
	if p.infoAt.IsZero() || info.IP != p.info.IP {
		n.notify()
	}
	p.info, p.infoAt, p.told = info, now, nil
	if n.gateway != nil {
		n.gateway.checkPeer(info)
	}
	n.maintain(p, now)
}

// relayWillingness returns nil for legacy peers and expired announcements.
func (p *peer) relayWillingness(now time.Time) *bool {
	if now.Sub(p.relayProbe) >= pathTimeout {
		return nil
	}
	return p.relayOffer
}

func (p *peer) canRelay(now time.Time) bool {
	if p == nil || !p.direct.alive(now) {
		return false
	}
	offer := p.relayWillingness(now)
	return offer == nil || *offer
}

// handlePeer processes a packet that a peer sealed and that arrived over from.
func (n *Node) handlePeer(key wire.Key, from route, packet []byte) {
	p := n.peers[key]
	if p == nil {
		return
	}
	typ, body, err := p.channel.Open(packet)
	if err != nil {
		return
	}
	now := time.Now()
	switch typ {
	case wire.TypeWakeAsk, wire.TypeWakeAccepted, wire.TypeWakeWritten, wire.TypeWakeAck:
		if n.wol != nil && from.addr.IsValid() && from.addr == p.directAddr {
			n.wakeResponse(typ, from.addr, p, body, nil)
		}
	case wire.TypePing:
		var ping wire.Ping
		if json.Unmarshal(body, &ping) != nil {
			return
		}
		pong := wire.Pong{Tx: ping.Tx, Relay: new(n.willingToRelay()), Version: n.cfg.Version, Country: n.country, OffersRev: wire.OffersRev(n.cfg.Offers)}
		if ping.Offers {
			pong.Offers = n.cfg.Offers
		}
		if n.cfg.Services != nil {
			if pong.Services = n.cfg.Services(); len(pong.Services) > 0 {
				pong.OS = runtime.GOOS
			}
		}
		n.sendPeer(p, from, wire.TypePong, pong)
		if p.probeReflexive(from.addr, now) {
			n.ping(p, from, now)
		}
	case wire.TypePong:
		var pong wire.Pong
		if json.Unmarshal(body, &pong) != nil {
			return
		}
		sent, ok := p.probes[pong.Tx]
		if !ok {
			return
		}
		delete(p.probes, pong.Tx)
		if now.Sub(sent.sent) > probeExpiry {
			return
		}
		// Order announcements by our probe clock, even across different paths.
		if sent.sent.After(p.relayProbe) {
			old := p.relayWillingness(now)
			p.relayProbe, p.relayOffer = sent.sent, pong.Relay
			if pong.Relay != nil && !*pong.Relay && (old == nil || *old) {
				n.forgetRelay(key, now)
			}
		}
		p.services, p.os = pong.Services, harmless(pong.OS)
		p.version, p.country = harmless(pong.Version), harmless(pong.Country)
		p.handleOffers(pong)
		if sent.cold && p.relays[sent.route.via] == nil {
			// Recheck room at reply time, protecting the current backup.
			warm, _, _ := n.relayBackup(p, now)
			if !n.makeRelayRoom(p, warm, now) {
				return
			}
			r := &path{}
			r.probed(sent.sent)
			p.relays[sent.route.via] = r
		}
		n.confirm(p, sent, now)
		// Peer information can trigger maintenance between ticks. Make
		// the first available hop visible immediately during startup.
		if len(n.relayPool) == 0 && p.canRelay(now) {
			n.relayPool = append(n.relayPool, key)
		}
		n.choose(p, now)
	case wire.TypeRelay:
		if from.addr.IsValid() {
			n.forward(p, body, now)
		}
	case wire.TypeRelayed:
		if from.addr.IsValid() {
			n.handleRelayed(key, body)
		}
	case wire.TypeIntroduce:
		var r wire.Introduce
		if from.addr.IsValid() && json.Unmarshal(body, &r) == nil {
			n.introduce(p, from.addr, r, now)
		}
	case wire.TypeIntroduced:
		var r wire.Introduced
		if json.Unmarshal(body, &r) == nil {
			n.handleIntroduced(r, now)
		}
	}
}

// handleOffers keeps the services that a peer offers up to date. Most answers only say
// which ones they are, and the next probe asks for them if they are not known yet.
func (p *peer) handleOffers(pong wire.Pong) {
	switch {
	case pong.OffersRev == p.offersRev:
		p.askOffers = false
	case pong.OffersRev == 0:
		p.offers, p.offersRev, p.askOffers = nil, 0, false
	case len(pong.Offers) == 0:
		p.askOffers = true
	default:
		p.offers, p.offersRev, p.askOffers = nil, pong.OffersRev, false
		if wire.CheckOffers(pong.Offers) == nil {
			p.offers = pong.Offers
		}
	}
}

// probeReflexive learns the source of an authenticated direct ping, even
// while the previous NAT mapping still appears alive. Limit return probes
// across all sources of one peer, including when both ends are punching.
func (p *peer) probeReflexive(src netip.AddrPort, now time.Time) bool {
	alive := p.direct.alive(now)
	if !wire.UsableEndpoint(src) || alive && src == p.directAddr {
		return false
	}
	if !slices.Contains(p.info.Endpoints, src) && !slices.Contains(p.reflexive, src) {
		if len(p.reflexive) == maxReflexive {
			p.reflexive = slices.Delete(p.reflexive, 0, 1)
		}
		p.reflexive = append(p.reflexive, src)
	} else if alive && !p.direct.suspect(now) {
		return false
	}
	if now.Sub(p.lastReflexive) < punchPing {
		return false
	}
	p.lastReflexive = now
	return true
}

// confirm records an answered probe. The path is the route that was probed, not
// the one the answer came from.
func (n *Node) confirm(p *peer, sent probe, now time.Time) {
	if sent.route.kind() == PathRelay {
		p.relays[sent.route.via].resume(now)
		p.relays[sent.route.via].answered(sent, now)
		return
	}
	p.direct.resume(now)
	rtt := now.Sub(sent.sent)
	switch alive := p.direct.alive(now); {
	case sent.route.addr == p.directAddr:
		p.direct.answered(sent, now)
	case !alive:
		p.directAddr = sent.route.addr
		p.direct = path{rtt: rtt, loss: p.direct.recentLoss(now), lastLost: p.direct.lastLost, since: now, resumed: now, lastPong: now, lastPing: now, steady: now}
	case p.direct.down(now) || n.better(p, sent.route.addr, rtt),
		p.direct.suspect(now) && !sent.sent.Before(p.direct.waiting) && slices.Contains(p.reflexive, sent.route.addr):
		// The addresses often share a link, so the loss stays until measured otherwise.
		p.directAddr = sent.route.addr
		p.direct = path{rtt: rtt, loss: p.direct.loss, lastLost: p.direct.lastLost, since: p.direct.since, resumed: p.direct.resumed, lastPong: now, lastPing: now, steady: now}
	}
}

// better reports whether another address of a peer that answered after rtt should replace
// the one in use.
func (n *Node) better(p *peer, addr netip.AddrPort, rtt time.Duration) bool {
	local := n.cfg.LocalEndpoints(n.self.Network)
	switch was, is := p.isLocal(p.directAddr, local), p.isLocal(addr, local); {
	case is && !was:
		return rtt <= 2*p.direct.rtt+localGain
	case was && !is:
		return p.direct.rtt > 2*rtt+localGain
	}
	return rtt < p.direct.rtt*4/5 // a clear gain, so that similar addresses do not flap
}

// preferRelay compares one usable relay with a working direct path, before
// comparing the eligible relays to one another.
func (p *peer) preferRelay(r *path, direct, relayed time.Duration, now time.Time) bool {
	// An idle relay did not take part in earlier trouble, such as a Wi-Fi
	// stall. Only count loss that continued while this relay worked.
	present := direct
	if !p.direct.lastLost.After(r.steady) {
		present = p.direct.rtt
	} else if r.lastPong.After(p.direct.lastLost) && !r.suspect(now) &&
		r.rtt <= p.direct.rtt*5/4 && r.loss <= lossy && direct-relayed >= relaySaving &&
		p.direct.loss-r.loss >= relayLossGain && p.direct.longLoss-r.loss >= relayLossGain/2 {
		// With comparable RTTs a clear loss advantage is enough, provided
		// the slower average also shows it. Five missed probes from a clean
		// start are still below that second threshold.
		return true
	}
	if relayed < present/2 && present-relayed > relayGain {
		return true
	}
	if p.active.kind() != PathRelay {
		return false
	}
	// Use a smaller loss margin to stay on a working relay. Discounting
	// the entire RTT here would undo a long-distance switch.
	rtt := p.direct.rtt * 3 / 4
	if p.direct.longLoss-r.loss >= lossy {
		rtt = p.direct.rtt
	}
	lasting := rtt + time.Duration(p.direct.longLoss*float64(lossPenalty))
	return relayed < max(direct*3/4, lasting) || p.provingDirect(now)
}

// choose selects the active route to a peer. The direct path wins unless it is
// dead or clearly worse than the best relay. The cost of a path combines
// round-trip time, loss and a penalty for relays.
func (n *Node) choose(p *peer, now time.Time) {
	used := p.path(p.active)
	failing := used.alive(now) && used.down(now)
	usable := func(r *path) bool {
		if r == used {
			return r.alive(now) && !failing
		}
		// If everything stalls, for example the Wi-Fi, changing the route is useless.
		// So another one has to prove that it works while the one in use does not.
		return r.alive(now) && !r.down(now) &&
			(!failing || r.lastPong.After(used.waiting) && now.Sub(r.steady) >= proofTime)
	}
	direct, relayed := never, never
	var relay wire.Key
	if usable(&p.direct) {
		direct = p.direct.cost()
	}
	for via, r := range p.relays {
		if !usable(r) || via != n.cfg.ServerKey && !n.peers[via].canRelay(now) {
			continue
		}
		cost := r.cost() + relayPenalty
		if direct != never && !p.preferRelay(r, direct, cost, now) {
			continue
		}
		if via == p.active.via {
			cost = cost * 4 / 5 // stay with the current relay
		}
		if cost < relayed {
			relay, relayed = via, cost
		}
	}
	next := route{}
	switch {
	case relayed != never:
		next.via = relay
	case direct != never:
		next.addr = p.directAddr
	case failing:
		// Wait for proof of a better route, unless the first hop is gone.
		if p.active.kind() != PathRelay || p.active.via == n.cfg.ServerKey || n.peers[p.active.via].canRelay(now) {
			return
		}
	}
	reason := n.changeReason(p, next, now)
	before := Change{Time: now, Reason: reason}
	if used != nil {
		before.RTT, before.Loss = used.rtt, used.loss
	}
	if failing && p.active.kind() == PathDirect && next.kind() == PathRelay {
		p.hold = min(2*p.hold, maxHold)
		if p.hold == 0 || now.Sub(p.lastDirectFail) > forgetHold {
			p.hold = minHold
		}
		p.lastDirectFail = now
		p.direct = path{} // has to be confirmed anew
		p.punchStart, p.lastPunch = now, time.Time{}
	}
	if next == p.active {
		return
	}
	if reason == ReasonLoss {
		// A switch can happen between regular samples, hiding the entire
		// loss episode from the history graph.
		p.recordSample(used, now)
	}
	if !failing && p.active.kind() == PathDirect && next.kind() == PathRelay {
		p.direct.longLoss = p.direct.loss
		p.recoverWait = min(2*p.recoverWait, maxRecoverAfter)
		if p.recoverWait == 0 || now.Sub(p.recoveredAt) > forgetHold {
			p.recoverWait = recoverAfter
		}
	}
	// Moving between addresses of a direct path is common and changes little.
	moved := next.kind() == PathDirect && p.active.kind() == PathDirect
	level := slog.LevelInfo
	if moved {
		level = slog.LevelDebug
	}
	p.active = next
	s := n.peerStatus(p)
	if !moved {
		before.Path, before.Via, before.RelayKind = s.Path, s.Via, s.RelayKind
		p.changes = append(p.changes, before)
		p.forget(now)
	}
	attrs := []slog.Attr{slog.String("peer", s.Name), slog.Any("ip", s.IP), slog.String("reason", string(reason))}
	message := "peer unreachable"
	switch s.Path {
	case PathDirect:
		message = "peer connected directly"
		attrs = append(attrs, slog.Any("endpoint", s.Endpoint))
	case PathRelay:
		message = "peer connected through a relay"
		attrs = append(attrs, slog.String("via", s.Via), slog.String("relay_kind", s.RelayKind))
	}
	if s.Path != PathNone {
		attrs = append(attrs, slog.Duration("rtt", s.RTT.Round(100*time.Microsecond)))
	}
	n.cfg.Log.LogAttrs(context.Background(), level, message, attrs...)
}

// tick does what is due and returns when to call it again.
func (n *Node) tick(now time.Time) time.Duration {
	n.mu.Lock()
	defer n.mu.Unlock()
	// The tick time predates the lock and may precede a new marker.
	if len(n.rechecks) > 0 {
		n.trimRechecks(now.Add(-historyFor), time.Now())
	}
	wait := registerInterval
	if n.lastAck.Before(n.lastRegister) {
		wait = registerRetry
	}
	if now.Sub(n.lastRegister) >= wait || !n.registerAt.IsZero() && !now.Before(n.registerAt) {
		n.register(now)
	}
	if n.cfg.Saved != nil && n.self.Time == 0 && n.cutOff(now) {
		n.restore(now)
	}
	if n.restored && now.Sub(n.confirmed) > keepFor {
		n.expire()
	}
	if n.cfg.Allowance != nil {
		n.allowanceStatus(time.Now()) // recheck after registration, pause or rollover
	}
	if n.gateway != nil {
		n.queryGateway(time.Now())
	}
	n.relay.snapshot(now) // expire idle pairs even without a status reader
	n.chooseServerAddr(now)
	n.askSTUN(now)
	n.refreshRelayPool(now)
	next := tickInterval
	for _, p := range n.peers {
		n.maintain(p, now)
		n.choose(p, now)
		p.sample(now)
		if used := p.path(p.active); used != nil && (!used.waiting.IsZero() || p.examined(now) || p.recovering(now) || p.provingDirect(now)) {
			next = fastTick
		}
	}
	return next
}

// examined reports whether the path in use gets a closer look after a loss.
func (p *peer) examined(now time.Time) bool { return now.Sub(p.examineStart) < examineFor }

// registerSoon makes the next registration come earlier, but never later.
func (n *Node) registerSoon(wait time.Duration) {
	if at := time.Now().Add(wait); n.registerAt.IsZero() || at.Before(n.registerAt) {
		n.registerAt = at
	}
}

// recovering reports whether a direct path that was left because of its loss seems to
// have become good again.
func (p *peer) recovering(now time.Time) bool {
	return p.active.kind() == PathRelay && p.direct.alive(now) && p.direct.longLoss > recoverLoss &&
		now.Sub(p.direct.lastLost) >= max(p.recoverWait, recoverAfter)
}

// After an outage, measure the direct path before trusting it again. A burst of
// loss can end with a single lucky reply. Allow one more interval if replies
// are still missing, then let the ordinary costs decide.
func (p *peer) provingDirect(now time.Time) bool {
	if p.active.kind() != PathRelay || p.hold == 0 || !p.direct.alive(now) {
		return false
	}
	age := now.Sub(p.direct.since)
	return age < 2*p.hold && (p.direct.suspect(now) ||
		now.Sub(p.direct.steady) < p.hold || now.Sub(p.direct.lastLost) < p.hold)
}

func (n *Node) register(now time.Time) {
	if len(n.serverAddrs) == 0 {
		return
	}
	n.lastRegister, n.registerAt = now, time.Time{}
	if n.wol != nil {
		n.wol.binding = wakeBinding{}
	}
	n.receiptFloor = n.lastTime
	if n.gateway != nil {
		// Do not race a new registration with a query on its old binding.
		n.gateway.sent = time.Time{}
		n.gateway.floor = n.lastTime
	}
	endpoints := n.endpoints()
	for _, addr := range n.serverAddrs {
		// Strictly increasing even if the clock is coarse or steps back.
		n.lastTime = max(n.lastTime+1, now.UnixNano())
		req := wire.Register{Time: n.lastTime, Endpoints: endpoints, Preferred: n.self.Relay && addr == n.serverUsed, Checked: true}
		packet, err := n.server.SealJSON(wire.TypeRegister, req)
		if len(packet) > 1280-48 {
			req.Checked = false
			packet, err = n.server.SealJSON(wire.TypeRegister, req)
		}
		if err != nil {
			n.cfg.Log.Error("encode failed", "err", err)
			return
		}
		r := registration{time: n.lastTime, to: addr, at: now}
		if n.writeTo(n.conn, addr, packet) && req.Checked {
			r.checked, r.tag = true, wire.RequestTag(packet)
		}
		n.unanswered = append(n.unanswered, r)
		n.unanswered = n.unanswered[max(0, len(n.unanswered)-maxUnanswered):]
	}
}

// maintain sends the probes that are due for a peer.
func (n *Node) maintain(p *peer, now time.Time) {
	used := p.path(p.active)
	for tx, sent := range p.probes {
		age := now.Sub(sent.sent)
		if age > probeExpiry {
			delete(p.probes, tx)
			continue
		}
		var over *path
		if sent.route.kind() == PathRelay || sent.route.addr == p.directAddr {
			over = p.path(sent.route)
		}
		if over != nil && !sent.lost && age > lateAfter+2*over.rtt {
			sent.lost = true
			p.probes[tx] = sent
			over.lost(sent.sent, now)
		}
	}
	suspect := used.alive(now) && used.suspect(now)
	if suspect && p.active.via == n.cfg.ServerKey && now.Sub(n.lastRegister) >= registerRetry {
		n.registerSoon(0) // tells whether another address of the server works
	}
	if suspect && now.Sub(p.examineStart) >= examineEvery {
		p.examineStart = now
	}
	pingWait := pathPing
	if suspect || p.examined(now) {
		pingWait = urgentPing
	}
	if p.recovering(now) && p.direct.inRow >= recoverPings {
		p.direct.loss, p.direct.longLoss, p.recoveredAt = 0, 0, now
	}
	// Paths in use are kept up even if the server is gone.
	directAlive := p.direct.alive(now)
	directWait := pingWait
	if p.recovering(now) || p.provingDirect(now) {
		directWait = urgentPing
	}
	if directAlive && now.Sub(p.direct.lastPing) >= directWait {
		n.ping(p, route{addr: p.directAddr}, now)
	}
	if p.active.kind() == PathRelay {
		n.pingRelay(p, p.active.via, pingWait, now)
	}
	if n.connected(now) && now.Sub(p.infoAt) > peerExpiry {
		return // the server no longer lists the peer
	}
	serverWait, scanWait := serverScan, relayScan
	switch {
	case suspect:
		serverWait, scanWait = urgentPing, urgentPing
	case p.examined(now):
		serverWait, scanWait = usePing, usePing
	case p.active.kind() == PathNone || n.peerStatus(p).Loss > lossy:
		serverWait, scanWait = pathPing, pathPing
	}
	if n.self.Relay {
		n.pingRelay(p, n.cfg.ServerKey, serverWait, now)
	}
	n.probeMembers(p, scanWait, now)
	if !directAlive && now.Sub(p.punchStart) >= punchInterval {
		p.punchStart = now
	}
	if !directAlive && n.cutOff(now) {
		n.ask(p, now)
	}
	// Another address of the peer may still work when the present one does not.
	punchWait := punchPing
	if now.Sub(p.punchStart) >= punchFor && !(suspect && used == &p.direct) {
		punchWait = never
		if !directAlive && now.Sub(p.mailAt) < steadyFor && n.cutOff(now) {
			punchWait = steadyPunch
		}
	}
	if punchWait != never && now.Sub(p.lastPunch) >= punchWait {
		p.lastPunch = now
		for _, addr := range p.candidates() {
			n.ping(p, route{addr: addr}, now)
		}
	}
}

// pingRelay probes the route through a relay unless it did so within wait.
func (n *Node) pingRelay(p *peer, via wire.Key, wait time.Duration, now time.Time) {
	r := p.relays[via]
	if r == nil {
		r = &path{}
		p.relays[via] = r
	}
	if now.Sub(r.lastPing) >= wait {
		n.ping(p, route{via: via}, now)
	}
}

func (n *Node) ping(p *peer, over route, now time.Time) {
	tx := rand.Uint64()
	r := p.path(over)
	p.probes[tx] = probe{route: over, sent: now, cold: over.kind() == PathRelay && r == nil}
	if r != nil && (over.kind() == PathRelay || over.addr == p.directAddr) {
		r.probed(now)
	}
	n.sendPeer(p, over, wire.TypePing, wire.Ping{Tx: tx, Offers: p.askOffers})
}

func (n *Node) sendPeer(p *peer, over route, t wire.Type, message any) {
	packet, err := p.channel.SealJSON(t, message)
	if err != nil {
		n.cfg.Log.Error("encode failed", "err", err)
		return
	}
	if over.addr.IsValid() {
		n.write(over.addr, packet)
		return
	}
	body := wire.RelayBody(p.info.Key, packet)
	if over.via == n.cfg.ServerKey {
		if addr := n.serverAddr(); addr.IsValid() {
			n.write(addr, n.server.Seal(wire.TypeRelay, body))
		}
	} else if relay := n.peers[over.via]; relay != nil && relay.directAddr.IsValid() {
		n.write(relay.directAddr, relay.channel.Seal(wire.TypeRelay, body))
	}
}

func (n *Node) write(to netip.AddrPort, packet []byte) {
	n.writeTo(n.conn, to, packet)
}

func (n *Node) writeTo(conn Conn, to netip.AddrPort, packet []byte) bool {
	size, err := conn.WriteToUDPAddrPort(packet, to)
	if err != nil {
		n.cfg.Log.Debug("write failed", "to", to, "err", err)
		return false
	}
	return size == len(packet)
}
