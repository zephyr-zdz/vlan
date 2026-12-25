package tunnel

import (
	"encoding/binary"
	"net/netip"
	"runtime"
	"sync/atomic"
	"time"

	"golang.zx2c4.com/wireguard/tun"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

const (
	headerLen   = 20 // IPv4 without options
	protocolIP  = 4  // IP in IP, RFC 2003
	protocolUDP = 17

	// Limits on the broadcasts this node sends; each one goes to every peer.
	broadcastRate  = 100 // per second
	broadcastBurst = 200
)

var limitedBroadcast = netip.AddrFrom4([4]byte{255, 255, 255, 255})

// address is this node's place in the virtual network.
type address struct {
	ip        netip.Addr
	broadcast netip.Addr
}

// lan makes a point-to-point TUN device behave like a port on a LAN. WireGuard
// sends a packet to the one peer that owns its destination address, so lan wraps
// each broadcast or multicast in one packet per peer and unwraps it on arrival.
type lan struct {
	tun.Device
	reachable func() []netip.Addr
	address   atomic.Pointer[address] // nil until the server assigned one

	// limitedOnly rewrites the destination of incoming broadcasts to
	// 255.255.255.255. macOS accepts the subnet's broadcast address only on
	// interfaces with the broadcast flag, which utun devices lack.
	limitedOnly bool

	// Used only by Read, which WireGuard calls from a single goroutine.
	pending [][]byte
	tokens  float64
	refill  time.Time
}

func newLAN(device tun.Device, reachable func() []netip.Addr) *lan {
	return &lan{Device: device, reachable: reachable, limitedOnly: runtime.GOOS == "darwin", tokens: broadcastBurst}
}

// Read returns the packets that WireGuard has to send. A size of zero marks a
// packet that is handled here already; WireGuard skips it.
func (l *lan) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	var n int
	var err error
	if len(l.pending) == 0 {
		n, err = l.Device.Read(bufs, sizes, offset)
		for i := range n {
			if l.divert(bufs[i][:offset+sizes[i]], offset) {
				sizes[i] = 0
			}
		}
	}
	// Use the free slots for the copies of broadcasts.
	for i := 0; i < len(bufs) && len(l.pending) > 0; i++ {
		if i < n && sizes[i] > 0 {
			continue
		}
		sizes[i] = copy(bufs[i][offset:], l.pending[0])
		l.pending = l.pending[1:]
		n = max(n, i+1)
	}
	return n, err
}

// divert handles a packet from the operating system that must not go to a single
// peer. It reports whether it did so.
func (l *lan) divert(buf []byte, offset int) bool {
	packet := buf[offset:]
	self := l.address.Load()
	if self == nil || !validIPv4(packet) {
		return true
	}
	dst := destination(packet)
	switch {
	case dst == self.ip:
		// macOS routes packets to the interface's own address into the tunnel.
		_, _ = l.Device.Write([][]byte{buf}, offset)
		return true
	case !self.isBroadcast(dst):
		return false
	}
	// Only UDP: it covers discovery and games, while broadcast pings and IGMP
	// would be a nuisance.
	if source(packet) == self.ip && packet[9] == protocolUDP && l.allow(time.Now()) {
		for _, peer := range l.reachable() {
			l.pending = append(l.pending, wrap(packet, self.ip, peer))
		}
	}
	return true
}

func (l *lan) allow(now time.Time) bool {
	if !l.refill.IsZero() {
		l.tokens = min(broadcastBurst, l.tokens+broadcastRate*now.Sub(l.refill).Seconds())
	}
	l.refill = now
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}

// Write passes packets from peers to the operating system. WireGuard has checked
// that the outer source address belongs to the peer.
func (l *lan) Write(bufs [][]byte, offset int) (int, error) {
	self := l.address.Load()
	accepted := bufs[:0]
	for _, buf := range bufs {
		packet := buf[offset:]
		// This node is not a router: accept only what is addressed to it.
		if self == nil || !validIPv4(packet) || destination(packet) != self.ip {
			continue
		}
		if packet[9] == protocolIP {
			inner := packet[headerLen:]
			if packet[0] != 0x45 || !validIPv4(inner) || inner[9] != protocolUDP ||
				source(inner) != source(packet) || !self.isBroadcast(destination(inner)) {
				continue
			}
			if l.limitedOnly && destination(inner) == self.broadcast {
				setDestination(inner, limitedBroadcast)
			}
			// The space before the inner packet still has offset bytes.
			buf = buf[headerLen:]
		}
		accepted = append(accepted, buf)
	}
	if len(accepted) == 0 {
		return len(bufs), nil
	}
	if _, err := l.Device.Write(accepted, offset); err != nil {
		return 0, err
	}
	return len(bufs), nil
}

func (a *address) isBroadcast(dst netip.Addr) bool {
	return dst == a.broadcast || dst == limitedBroadcast || dst.IsMulticast()
}

func newAddress(ip netip.Addr, network netip.Prefix) *address {
	return &address{ip: ip, broadcast: wire.Broadcast(network)}
}

func validIPv4(p []byte) bool {
	return len(p) >= headerLen && p[0]>>4 == 4 && p[0]&15 >= 5 &&
		int(binary.BigEndian.Uint16(p[2:])) == len(p) && int(p[0]&15)*4 <= len(p)
}

func source(p []byte) netip.Addr      { return netip.AddrFrom4([4]byte(p[12:16])) }
func destination(p []byte) netip.Addr { return netip.AddrFrom4([4]byte(p[16:20])) }

// wrap puts a packet into another one that is addressed to a single peer.
func wrap(packet []byte, src, dst netip.Addr) []byte {
	outer := make([]byte, headerLen, headerLen+len(packet))
	outer[0] = 0x45
	binary.BigEndian.PutUint16(outer[2:], uint16(headerLen+len(packet)))
	outer[8] = 64 // time to live
	outer[9] = protocolIP
	s, d := src.As4(), dst.As4()
	copy(outer[12:], s[:])
	copy(outer[16:], d[:])
	binary.BigEndian.PutUint16(outer[10:], ^sum(0, outer))
	return append(outer, packet...)
}

// setDestination changes the destination address of a UDP packet and updates both
// checksums as in RFC 1624.
func setDestination(p []byte, dst netip.Addr) {
	var old [4]byte
	copy(old[:], p[16:20])
	d := dst.As4()
	copy(p[16:20], d[:])
	update := func(checksum []byte) {
		s := sum(^binary.BigEndian.Uint16(checksum), []byte{^old[0], ^old[1], ^old[2], ^old[3]}, d[:])
		binary.BigEndian.PutUint16(checksum, ^s)
	}
	update(p[10:12])
	udp := p[int(p[0]&15)*4:]
	firstFragment := binary.BigEndian.Uint16(p[6:])&0x1fff == 0
	if firstFragment && len(udp) >= 8 && binary.BigEndian.Uint16(udp[6:]) != 0 {
		update(udp[6:8])
		if binary.BigEndian.Uint16(udp[6:]) == 0 {
			binary.BigEndian.PutUint16(udp[6:], 0xffff) // zero means no checksum
		}
	}
}

// sum adds 16-bit words in ones' complement. All parts must have even length.
func sum(initial uint16, parts ...[]byte) uint16 {
	total := uint32(initial)
	for _, part := range parts {
		for i := 0; i+1 < len(part); i += 2 {
			total += uint32(binary.BigEndian.Uint16(part[i:]))
		}
	}
	for total > 0xffff {
		total = total>>16 + total&0xffff
	}
	return uint16(total)
}
