// Package coord implements the server that runs on the VPS: it introduces nodes
// to each other so that they can connect directly. It can also relay packets, but
// does so only if configured to.
package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zephyr-zdz/vlan/internal/mailbox"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const (
	// onlineFor covers three missed registrations.
	onlineFor = 80 * time.Second
	// Allow five seconds of jitter on the 25-second registration interval.
	relayFreshFor = 30 * time.Second
	// maxLocalEndpoints bounds what one node can make the others probe.
	maxLocalEndpoints = 12
	unknownInterval   = 30 * time.Second
	// goodbyes are sent several times, because packets can get lost.
	goodbyes     = 3
	goodbyeWait  = 20 * time.Millisecond
	goodbyeLimit = time.Second
)

// Conn is the part of *net.UDPConn that the server needs.
type Conn interface {
	ReadFromUDPAddrPort([]byte) (int, netip.AddrPort, error)
	WriteToUDPAddrPort([]byte, netip.AddrPort) (int, error)
	SetReadDeadline(time.Time) error
	Close() error
}

// NodeConfig admits one node to the network.
type NodeConfig struct {
	Name      string     `json:"name"`
	PublicKey wire.Key   `json:"public_key"`
	IP        netip.Addr `json:"ip"`
}

// Config describes the network.
type Config struct {
	Network netip.Prefix
	Nodes   []NodeConfig
	// Relay lets nodes exchange packets through the server.
	Relay bool
	// Mailbox is the URL of the mailbox that nodes use while this server is down.
	Mailbox string
	// WakeRules is internal opt-in for this managed network only.
	WakeRules []wire.WakeParties `json:"-"`
	// GatewayTargets pins the only keys each gateway may query. Internal opt-in.
	GatewayTargets map[wire.Key][]wire.Key `json:"-"`
}

type observation struct {
	addr netip.AddrPort
	seen time.Time
}

type member struct {
	NodeConfig
	channel   *wire.Channel
	lastSeen  time.Time
	addr      netip.AddrPort // source of the latest registration
	relayAddr netip.AddrPort // source selected for relaying
	relaySeen time.Time      // latest registration on that family
	relayTime int64          // newest explicit preference across both families
	local     []netip.AddrPort
	// Track observations independently for IPv4 (0) and IPv6 (1). A slower
	// registration on one family still tells us its own observed endpoint.
	observed [2][2]observation // two public addresses per family, plus up to 12 local
	lastTime [2]int64
	arrived  [2]arrival // of the latest registration for each family
	receipt  membershipReceipt
	report   atomic.Pointer[receiptReport]
}

// Server is used by a single goroutine, the one that calls Serve.
type Server struct {
	network  netip.Prefix
	relay    bool
	mailbox  string
	members  map[wire.Key]*member
	order    []*member
	keys     wire.Members      // of all members
	roster   []wire.Assignment // same order as keys, for checked receipts
	revision [32]byte          // immutable for this server instance
	log      *slog.Logger

	wake        *wakePolicy
	gateways    map[wire.Key]*gateway
	lastUnknown time.Time // when an unknown node was last reported
}

// New validates the membership list and returns a server.
func New(id *wire.Identity, config Config, log *slog.Logger) (*Server, error) {
	network := config.Network
	if err := wire.CheckNetwork(network); err != nil {
		return nil, err
	}
	if config.Mailbox != "" {
		if err := mailbox.Check(config.Mailbox); err != nil {
			return nil, err
		}
	}
	s := &Server{network: network, relay: config.Relay, mailbox: config.Mailbox, members: map[wire.Key]*member{}, log: log}
	if len(config.Nodes) > wire.MaxMembers {
		log.Warn("too many devices: some networks will drop the long packets", "devices", len(config.Nodes), "limit", wire.MaxMembers)
	}
	names, ips := map[string]bool{}, map[netip.Addr]bool{}
	folded := map[string]string{}
	for _, n := range config.Nodes {
		switch {
		case n.Name == "" || len(n.Name) > 63:
			return nil, fmt.Errorf("node name %q must have 1 to 63 bytes", n.Name)
		case names[n.Name]:
			return nil, fmt.Errorf("duplicate node name %q", n.Name)
		case !network.Contains(n.IP) || n.IP == network.Addr() || n.IP == wire.Broadcast(network):
			return nil, fmt.Errorf("node %q: IP %v is not a host address in %v", n.Name, n.IP, network)
		case ips[n.IP]:
			return nil, fmt.Errorf("node %q: duplicate IP %v", n.Name, n.IP)
		case s.keys.Contains(n.PublicKey): // or one that a node could not tell apart
			return nil, fmt.Errorf("node %q: duplicate public key", n.Name)
		case n.PublicKey == id.Public():
			return nil, fmt.Errorf("node %q uses the server's public key", n.Name)
		}
		channel, err := id.Channel(n.PublicKey)
		if err != nil {
			if len(config.GatewayTargets) > 0 {
				return nil, errors.New("unusable member key")
			}
			return nil, fmt.Errorf("node %q: %w", n.Name, err)
		}
		// Refusing these would keep a server from starting that worked until now.
		lower := strings.ToLower(n.Name)
		if other, ok := folded[lower]; ok {
			log.Warn("two names differ only in case, so just one of the devices can be reached by name", "name", n.Name, "other", other)
		}
		folded[lower] = n.Name
		names[n.Name], ips[n.IP] = true, true
		s.members[n.PublicKey] = &member{NodeConfig: n, channel: channel}
		s.order = append(s.order, s.members[n.PublicKey])
		s.keys = s.keys.With(n.PublicKey)
		if len(config.Nodes) <= wire.MaxMembers {
			s.roster = append(s.roster, wire.Assignment{Key: n.PublicKey, IP: n.IP})
		}
	}
	for _, targets := range config.GatewayTargets {
		for _, k := range targets {
			if k == id.Public() {
				return nil, errors.New("gateway client cannot be the server")
			}
		}
	}
	if err := s.configureGateways(config.GatewayTargets); err != nil {
		return nil, err
	}
	if err := s.configureWake(config.WakeRules); err != nil {
		return nil, err
	}
	s.revision = membershipRevision(network, config.Nodes)
	return s, nil
}

// Serve handles packets until ctx is cancelled. Then it asks the nodes to register
// again soon: after a restart, for example to remove a member, they learn about it
// within seconds. It closes conn.
func (s *Server) Serve(ctx context.Context, conn Conn) error {
	if c, ok := conn.(*net.UDPConn); ok {
		conn = withArrival(c)
	}
	defer context.AfterFunc(ctx, func() { conn.SetReadDeadline(time.Now()) })()
	defer conn.Close()
	buf := make([]byte, wire.MaxPacket)
	for {
		n, src, err := conn.ReadFromUDPAddrPort(buf)
		if ctx.Err() != nil {
			s.sayGoodbye(conn)
			return nil
		}
		if errors.Is(err, net.ErrClosed) {
			return err
		}
		if err != nil {
			// Windows reports ICMP errors for earlier sends here.
			s.log.Debug("read failed", "err", err)
			time.Sleep(10 * time.Millisecond)
			continue
		}
		s.handle(conn, wire.Normalize(src), buf[:n])
	}
}

func (s *Server) sayGoodbye(conn Conn) {
	// Writing must not hold up the end.
	defer time.AfterFunc(goodbyeLimit, func() { conn.Close() }).Stop()
	for i := range goodbyes {
		if i > 0 {
			time.Sleep(goodbyeWait)
		}
		for _, m := range s.members {
			if m.online() {
				s.send(conn, m, wire.TypeGoodbye, wire.Goodbye{Time: max(m.lastTime[0], m.lastTime[1])})
			}
		}
	}
}

func (s *Server) handle(conn Conn, src netip.AddrPort, packet []byte) {
	if key, ok := wire.TunnelSender(packet); ok {
		if from := s.members[key]; from != nil && s.relay {
			s.relayTunnel(conn, from, packet)
		}
		return
	}
	key, ok := wire.Sender(packet)
	if !ok {
		return
	}
	from := s.members[key]
	if from == nil {
		s.reportUnknown(key, src)
		return
	}
	typ, body, err := from.channel.Open(packet)
	if err != nil {
		return
	}
	switch typ {
	case wire.TypeRegister:
		var r wire.Register
		if json.Unmarshal(body, &r) == nil {
			s.register(conn, from, src, r, packet)
		}
	case wire.TypeMembershipReceipt:
		from.acceptReceipt(src, body, time.Now(), s.roster)
	case wire.TypeWakeBegin, wire.TypeWakeConfirm, wire.TypeWakeRedeem, wire.TypeWakeSent, wire.TypeWakeCheck:
		if s.wake != nil {
			s.handleWake(conn, from, src, typ, body)
		}
	case wire.TypeGatewayQuery:
		s.gatewayQuery(conn, from, src, body)
	case wire.TypeRelay:
		if !s.relay {
			return
		}
		key, inner, ok := wire.ParseRelayBody(body)
		to := s.members[key]
		origin, sealed := wire.Sender(inner)
		if ok && sealed && origin == from.PublicKey && to != nil && to != from && to.online() {
			s.write(conn, to, to.relayTarget(), to.channel.Seal(wire.TypeRelayed, wire.RelayBody(origin, inner)))
		}
	}
}

// reportUnknown helps to notice a node that is not a member yet. Anyone can send such
// packets, so it reports only one per interval.
func (s *Server) reportUnknown(key wire.Key, src netip.AddrPort) {
	if now := time.Now(); now.Sub(s.lastUnknown) >= unknownInterval {
		s.lastUnknown = now
		if len(s.gateways) > 0 {
			s.log.Warn("ignored a device that is not a member")
			return
		}
		s.log.Warn("ignored a device that is not a member", "public_key", key, "from", src)
	}
}

func (s *Server) relayTunnel(conn Conn, from *member, frame []byte) {
	typ, key, message, ok := from.channel.OpenTunnel(frame)
	to := s.members[key]
	if ok && typ == wire.TypeRelay && to != nil && to != from && to.online() {
		s.write(conn, to, to.relayTarget(), to.channel.SealTunnel(wire.TypeRelayed, from.PublicKey, message))
	}
}

// Until a node tells us which family works, keep the old return path. A
// registration alone proves nothing about traffic in the opposite direction.
func (m *member) relayTarget() netip.AddrPort {
	if !m.relayAddr.IsValid() {
		return m.addr
	}
	now := time.Now()
	if now.Sub(m.relaySeen) > relayFreshFor && now.Sub(m.lastSeen) <= relayFreshFor {
		m.relayAddr, m.relaySeen = m.addr, m.lastSeen
	}
	return m.relayAddr
}

func (s *Server) register(conn Conn, m *member, src netip.AddrPort, r wire.Register, request []byte) {
	family := 0
	if src.Addr().Is6() {
		family = 1
	}
	if r.Time <= m.lastTime[family] {
		s.log.Debug("dropped stale registration", "node", m.Name, "from", src)
		return
	}
	// Compare with what peers heard at the last registration, so expiration
	// of an old observation is announced exactly once.
	wasOnline, before := m.online(), m.endpoints(m.lastSeen)
	if !wasOnline {
		m.observed = [2][2]observation{}
		m.relayAddr = netip.AddrPort{}
		before = nil
	}
	m.lastTime[family] = r.Time
	previous := m.lastSeen
	m.lastSeen = time.Now()
	m.addr = src
	m.arrive(conn, family, src)
	// A node numbers its registrations across both families. Only an
	// explicit preference can supersede one from the other family.
	if r.Preferred && r.Time > m.relayTime {
		m.relayTime, m.relayAddr, m.relaySeen = r.Time, src, m.lastSeen
	} else if m.relayAddr.IsValid() && m.relayAddr.Addr().Is6() == src.Addr().Is6() {
		m.relayAddr, m.relaySeen = src, m.lastSeen
	}
	m.observe(family, src)
	m.local = m.local[:0]
	for _, e := range r.Endpoints {
		if e = wire.Normalize(e); wire.UsableEndpoint(e) && len(m.local) < maxLocalEndpoints {
			m.local = append(m.local, e)
		}
	}

	reply := wire.Registered{
		Time: r.Time, Observed: src, Name: m.Name, IP: m.IP, Network: s.network, Relay: s.relay, Members: s.keys, Mailbox: s.mailbox,
	}
	complete := s.keys.HasCount(len(s.members))
	var packet []byte
	if r.Checked && complete {
		tag := wire.RequestTag(request)
		checked := wire.RegisteredCheck{Registered: reply, Check: append(tag[:], byte(len(s.members)))}
		p, err := m.channel.SealJSON(wire.TypeRegistered, checked)
		if err == nil && len(p) <= 1280-48 {
			if s.write(conn, m, src, p) {
				packet = p
			}
		} else {
			// Never let the optional extension cause fragmentation.
			complete = false
			packet = s.send(conn, m, wire.TypeRegistered, reply)
		}
	} else {
		packet = s.send(conn, m, wire.TypeRegistered, reply)
	}
	m.trackReceipt(family, src, r, packet, complete, previous)
	if s.wake != nil {
		s.wake.register(m, family)
	}
	if g := s.gateways[m.PublicKey]; g != nil {
		g.register(family, src, m.lastSeen, packet)
	}
	after := m.endpoints(m.lastSeen)
	changed := !wasOnline || !slices.Equal(before, after)
	if changed {
		s.log.Info("node endpoints", "node", m.Name, "observed", src, "all", after)
	}
	for _, other := range s.members {
		if other == m || !other.online() {
			continue
		}
		s.send(conn, m, wire.TypePeer, other.record())
		if changed {
			s.send(conn, other, wire.TypePeer, m.record())
		}
	}
}

func (m *member) online() bool {
	return !m.lastSeen.IsZero() && time.Since(m.lastSeen) < onlineFor
}

// Keep the order stable when a NAT alternates between public addresses.
// A new port on the same IP replaces its previous mapping in place.
func (m *member) observe(family int, src netip.AddrPort) {
	slots := &m.observed[family]
	replace := &slots[0]
	for i := range slots {
		if slots[i].addr.Addr() == src.Addr() {
			replace = &slots[i]
			break
		}
		if slots[i].seen.Before(replace.seen) {
			replace = &slots[i]
		}
	}
	*replace = observation{src, m.lastSeen}
}

func (m *member) endpoints(at time.Time) []netip.AddrPort {
	all := slices.Clone(m.local)
	for _, family := range m.observed {
		for _, e := range family {
			if e.addr.IsValid() && at.Sub(e.seen) < onlineFor && !slices.Contains(all, e.addr) {
				all = append(all, e.addr)
			}
		}
	}
	return all
}

func (m *member) record() wire.Peer {
	now := time.Now()
	return wire.Peer{
		Time: now.UnixNano(), Key: m.PublicKey, Name: m.Name, IP: m.IP, Endpoints: m.endpoints(now),
	}
}

func (s *Server) send(conn Conn, to *member, t wire.Type, message any) []byte {
	packet, err := to.channel.SealJSON(t, message)
	if err != nil {
		s.log.Error("encode failed", "err", err)
		return nil
	}
	if !s.write(conn, to, to.addr, packet) {
		return nil
	}
	return packet
}

// write sends a packet to an address of the member, if possible from the address of this
// machine at which the member registered from there.
func (s *Server) write(conn Conn, m *member, to netip.AddrPort, packet []byte) bool {
	var n int
	var err error
	if c, ok := conn.(arrivalConn); ok && m.askedAt(to).IsValid() {
		n, err = c.writeFrom(packet, to, m.askedAt(to))
	} else {
		n, err = conn.WriteToUDPAddrPort(packet, to)
	}
	if err != nil {
		s.log.Debug("write failed", "to", to, "err", err)
	}
	return err == nil && n == len(packet)
}
