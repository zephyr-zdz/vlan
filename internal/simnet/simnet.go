// Package simnet simulates UDP hosts behind NATs, for tests. Run it inside a
// testing/synctest bubble so that latency costs no real time.
package simnet

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"
)

// NAT selects the behaviour of the NAT in front of a host.
type NAT int

const (
	Open           NAT = iota // public address, no filtering
	FullCone                  // one mapping, anyone may send to it
	PortRestricted            // one mapping, only contacted endpoints may reply
	Symmetric                 // one mapping per destination, filtered likewise
)

const defaultLatency = 10 * time.Millisecond

// Network connects hosts. The zero value is ready to use.
type Network struct {
	mu      sync.Mutex
	hosts   map[netip.Addr]*Host
	drop    func(from, to netip.AddrPort) bool
	latency func(from, to netip.Addr) time.Duration
	tap     func(data []byte)
}

// Host is a UDP socket with its own public IP address.
type Host struct {
	network  *Network
	nat      NAT
	ip       netip.Addr
	inbox    chan datagram
	closed   chan struct{}
	once     sync.Once
	expired  chan struct{} // the read deadline has passed
	expire   sync.Once
	nextPort uint16
	mappings map[netip.AddrPort]uint16 // destination (zero for cones) to port
	allowed  map[uint16]map[netip.AddrPort]bool

	forwarded uint16
	until     time.Time
	replies   map[netip.AddrPort]bool
}

type datagram struct {
	from netip.AddrPort
	data []byte
}

// Host adds a host with the given public IP. An Open host uses port 1000.
func (n *Network) Host(ip string, nat NAT) *Host {
	h := &Host{
		network: n, nat: nat, ip: netip.MustParseAddr(ip), nextPort: 1000,
		inbox: make(chan datagram, 256), closed: make(chan struct{}), expired: make(chan struct{}),
		mappings: map[netip.AddrPort]uint16{}, allowed: map[uint16]map[netip.AddrPort]bool{},
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.hosts == nil {
		n.hosts = map[netip.Addr]*Host{}
	}
	n.hosts[h.ip] = h
	if nat == Open {
		h.mapPort(netip.AddrPort{})
	}
	return h
}

// SetDrop installs a filter on public addresses; nil removes it.
func (n *Network) SetDrop(drop func(from, to netip.AddrPort) bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.drop = drop
}

// SetTap sees the content of every datagram that is sent.
func (n *Network) SetTap(tap func(data []byte)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.tap = tap
}

// SetLatency sets the one-way delay between public addresses.
func (n *Network) SetLatency(latency func(from, to netip.Addr) time.Duration) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.latency = latency
}

func (h *Host) mapPort(to netip.AddrPort) uint16 {
	if h.nat != Symmetric {
		to = netip.AddrPort{}
	}
	port, ok := h.mappings[to]
	if !ok {
		port = h.nextPort
		h.nextPort++
		h.mappings[to] = port
		h.allowed[port] = map[netip.AddrPort]bool{}
	}
	return port
}

// Forward models a finite static UDP mapping to this socket. Only a
// remote endpoint that used it gets replies from the forwarded port.
// Unsolicited outbound traffic (including registration) retains normal NAT.
func (h *Host) Forward(port uint16, until time.Time) {
	h.network.mu.Lock()
	defer h.network.mu.Unlock()
	if port != h.forwarded || !time.Now().Before(h.until) {
		h.replies = make(map[netip.AddrPort]bool)
	}
	h.forwarded, h.until = port, until
}

func (h *Host) accepts(port uint16, from netip.AddrPort) bool {
	if port != 0 && port == h.forwarded && time.Now().Before(h.until) {
		h.replies[from] = true
		return true
	}
	allowed, mapped := h.allowed[port]
	return mapped && (h.nat == Open || h.nat == FullCone || allowed[from])
}

// Rebind discards the NAT mappings. Subsequent traffic uses fresh ports,
// without restarting the node or changing its local socket.
func (h *Host) Rebind() {
	h.network.mu.Lock()
	defer h.network.mu.Unlock()
	h.forwarded = 0
	clear(h.replies)
	clear(h.mappings)
	clear(h.allowed)
	if h.nat == Open {
		h.mapPort(netip.AddrPort{})
	}
}

// WriteToUDPAddrPort sends a datagram through the host's NAT.
func (h *Host) WriteToUDPAddrPort(data []byte, to netip.AddrPort) (int, error) {
	n := h.network
	n.mu.Lock()
	defer n.mu.Unlock()
	port := h.forwarded
	if !h.replies[to] || !time.Now().Before(h.until) {
		port = h.mapPort(to)
		h.allowed[port][to] = true
	}
	from := netip.AddrPortFrom(h.ip, port)
	if n.tap != nil {
		n.tap(data)
	}
	if n.drop != nil && n.drop(from, to) {
		return len(data), nil
	}
	packet := datagram{from: from, data: append([]byte(nil), data...)}
	delay := defaultLatency
	if n.latency != nil {
		delay = n.latency(h.ip, to.Addr())
	}
	time.AfterFunc(delay, func() { n.deliver(to, packet) })
	return len(data), nil
}

// Inject delivers a datagram with a forged sender.
func (n *Network) Inject(from, to netip.AddrPort, data []byte) {
	n.deliver(to, datagram{from: from, data: append([]byte(nil), data...)})
}

func (n *Network) deliver(to netip.AddrPort, packet datagram) {
	n.mu.Lock()
	defer n.mu.Unlock()
	h := n.hosts[to.Addr()]
	if h == nil || !h.accepts(to.Port(), packet.from) {
		return
	}
	select {
	case h.inbox <- packet:
	default: // a full socket buffer loses packets
	}
}

// ReadFromUDPAddrPort blocks until a datagram arrives or the host is closed.
func (h *Host) ReadFromUDPAddrPort(buf []byte) (int, netip.AddrPort, error) {
	select {
	case packet := <-h.inbox:
		return copy(buf, packet.data), packet.from, nil
	case <-h.closed:
		return 0, netip.AddrPort{}, net.ErrClosed
	case <-h.expired:
		return 0, netip.AddrPort{}, os.ErrDeadlineExceeded
	}
}

// SetReadDeadline unblocks readers for good. It supports only times that have passed.
func (h *Host) SetReadDeadline(t time.Time) error {
	if t.After(time.Now()) {
		return errors.ErrUnsupported
	}
	h.expire.Do(func() { close(h.expired) })
	return nil
}

// Close unblocks readers.
func (h *Host) Close() error {
	h.once.Do(func() { close(h.closed) })
	return nil
}
