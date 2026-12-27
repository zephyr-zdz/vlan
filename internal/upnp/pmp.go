package upnp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// pmpNetwork is a snapshot supplied by the lease owner. The prefix must
// belong to the node's selected LAN interface, not a tunnel or a peer.
type pmpNetwork struct {
	generation uint64
	device     string
	local      netip.Prefix
	routes     string // /proc/net/route
}

type pmpPath struct {
	device  string
	local   netip.Prefix
	gateway netip.Addr
}

// Unlike SSDP discovery, a mapping request must have just one destination.
// Require a single up default route via a private gateway on the same LAN.
func (n pmpNetwork) path() (pmpPath, bool) {
	local := n.local.Addr()
	if !local.Is4() || !local.IsPrivate() || n.local.Bits() < 1 || n.local.Bits() > 30 || n.device == "lo" {
		return pmpPath{}, false
	}
	var gateway netip.Addr
	for line := range strings.Lines(n.routes) {
		f := strings.Fields(line)
		if len(f) < 2 || f[1] != "00000000" {
			continue
		}
		if len(f) < 8 || f[7] != "00000000" || f[0] != n.device || gateway.IsValid() {
			return pmpPath{}, false
		}
		flags, err := strconv.ParseUint(f[3], 16, 32)
		if err != nil || flags != 3 || len(f[2]) != 8 { // UP | GATEWAY
			return pmpPath{}, false
		}
		found := gateways(line)
		if len(found) != 1 {
			return pmpPath{}, false
		}
		gateway = found[0]
	}
	if !n.local.Contains(gateway) || gateway == local {
		return pmpPath{}, false
	}
	// Neither end may be the subnet or broadcast address.
	mask := ^uint32(0) >> n.local.Bits()
	for _, ip := range []netip.Addr{local, gateway} {
		b := ip.As4()
		if host := binary.BigEndian.Uint32(b[:]) & mask; host == 0 || host == mask {
			return pmpPath{}, false
		}
	}
	return pmpPath{n.device, n.local, gateway}, true
}

// pmpLease belongs to one bound UDP port. Like Keeper.router, it is used
// serially by the owner, never by the network-change callback. Keep the
// same owner across moves and failures, including a lost mapping reply.
type pmpLease struct {
	valid    func(pmpNetwork) bool // owner rechecks the path after the address query
	port     uint16
	exchange func(context.Context, netip.Addr, netip.AddrPort, []byte) ([]byte, error)

	generation uint64
	path       pmpPath
	grant      pmpGrant
	suggest    netip.AddrPort // last confirmed port hint, independent of candidate validity
	epoch      uint32
	observed   time.Time
	// Do not try another mapping (including another protocol) before
	// this time. NAT-PMP has no ownership nonce, so never send deletes.
	holdUntil  time.Time
	longGrants map[pmpPath]time.Time
}

func (l *pmpLease) blockedUntil(path pmpPath) time.Time {
	if end := l.longGrants[path]; end.After(l.holdUntil) {
		return end
	}
	return l.holdUntil
}

type pmpGrant struct {
	endpoint         netip.AddrPort
	renewAt, expires time.Time
}

var (
	errPMPPath      = errors.New("no unique local NAT-PMP gateway")
	errPMPHeld      = errors.New("previous NAT-PMP mapping may still exist")
	errPMPReply     = errors.New("invalid NAT-PMP reply")
	errRetryRefused = errors.New("ambiguous gateway refusal after retransmission")
)

func newGrant(endpoint netip.AddrPort, start time.Time, lifetime time.Duration) pmpGrant {
	return pmpGrant{endpoint, start.Add(min(renew, lifetime/2)), start.Add(lifetime)}
}

// A lost packet cannot extend the confirmed lifetime. Allow another
// renewal of the same mapping while it is still valid, even when a lost
// mapping reply requires a longer hold against switching protocols.
func (g *pmpGrant) lost(ctx context.Context, previous pmpGrant, err error) (pmpGrant, error) {
	if ctx.Err() != nil {
		return pmpGrant{}, ctx.Err()
	}
	if errors.Is(err, errRetryRefused) {
		return pmpGrant{}, err
	}
	now := time.Now()
	left := previous.expires.Sub(now)
	if left <= 0 || !previous.endpoint.IsValid() {
		return pmpGrant{}, err
	}
	previous.renewAt = previous.expires
	if left > 500*time.Millisecond {
		previous.renewAt = now.Add(min(time.Minute, left/2))
	}
	*g = previous
	return previous, err
}

// refresh may return a still-valid grant alongside a transport error.
// The candidate is not proof of reachability. The caller must
// cancel on a move and check the generation again before publication.
func (l *pmpLease) refresh(ctx context.Context, n pmpNetwork) (pmpGrant, error) {
	if err := ctx.Err(); err != nil {
		return pmpGrant{}, err
	}
	path, ok := n.path()
	now := time.Now()
	// The confirmed expiry belongs to the UDP mapping on this path.
	// The publishable endpoint belongs to just one network generation.
	same := ok && path == l.path && now.Before(l.grant.expires)
	if !same || n.generation != l.generation {
		l.grant.endpoint = netip.AddrPort{}
		l.suggest = netip.AddrPort{}
	}
	if !ok || l.port == 0 {
		return pmpGrant{}, errPMPPath
	}
	if l.grant.endpoint.IsValid() && now.Before(l.grant.renewAt) {
		return l.grant, nil
	}
	if !same && now.Before(l.blockedUntil(path)) {
		return pmpGrant{}, errPMPHeld
	}

	// Keep the renewal window through failed rechecks, without ever
	// publishing the old endpoint after a move or malformed reply.
	previous := l.grant
	l.grant.endpoint = netip.AddrPort{}
	exchange := l.exchange
	if exchange == nil {
		exchange = pmpUDP
	}
	to := netip.AddrPortFrom(path.gateway, 5351)
	answer, err := exchange(ctx, path.local.Addr(), to, []byte{0, 0})
	if err != nil {
		return l.grant.lost(ctx, previous, err)
	}
	if err := ctx.Err(); err != nil {
		return pmpGrant{}, err
	}
	epoch, err := pmpResponse(answer, 0, 12)
	if err != nil {
		return pmpGrant{}, err
	}
	ip := netip.AddrFrom4([4]byte(answer[8:]))
	if !pmpPublic(ip) {
		l.suggest = netip.AddrPort{}
		return pmpGrant{}, errSecondNAT
	}
	observed := time.Now()
	var request [12]byte
	request[1] = 1 // UDP
	binary.BigEndian.PutUint16(request[4:], l.port)
	if same && !observed.Before(previous.expires) && observed.Before(l.blockedUntil(path)) {
		return pmpGrant{}, errPMPHeld // renewal window closed during the address query
	}
	if !same || !observed.Before(previous.expires) || pmpRestarted(l.epoch, epoch, observed.Sub(l.observed)) {
		l.grant = pmpGrant{}
		previous = pmpGrant{}
		l.suggest = netip.AddrPort{}
	} else if ip != l.suggest.Addr() {
		l.suggest = netip.AddrPort{}
		previous.endpoint = netip.AddrPort{}
	}
	binary.BigEndian.PutUint16(request[6:], l.suggest.Port())
	binary.BigEndian.PutUint32(request[8:], uint32(lease/time.Second))
	if err := ctx.Err(); err != nil {
		return pmpGrant{}, err
	}
	if l.valid != nil && !l.valid(n) {
		return pmpGrant{}, errPMPPath
	}
	start := time.Now()
	answer, err = exchange(ctx, path.local.Addr(), to, request[:])
	if err == nil && pmpRefused(answer, l.port) {
		// Leave any prior hold in force, without extending it.
		return pmpGrant{}, fmt.Errorf("NAT-PMP result %d", answer[3])
	}
	// Even cancellation or a malformed reply can follow a successful
	// allocation. Count from receipt for exclusion, from send for use.
	l.holdUntil = time.Now().Add(lease)
	if err != nil {
		return l.grant.lost(ctx, previous, err)
	}
	mapped, err := pmpResponse(answer, 1, 16)
	if err != nil {
		return pmpGrant{}, err
	}
	external := binary.BigEndian.Uint16(answer[10:])
	lifetime := time.Duration(binary.BigEndian.Uint32(answer[12:])) * time.Second
	// A reset invalidates the earlier address sample, but the restarted
	// gateway may already have created this mapping.
	if lifetime > lease && external != 0 && binary.BigEndian.Uint16(answer[8:]) == l.port {
		l.grant = pmpGrant{} // also revoke the prior renewal window
		l.longGrants = recordLong(l.longGrants, path, time.Now(), lifetime)
	}
	// Uncorrelated replies cannot set an arbitrary exclusion interval.
	if binary.BigEndian.Uint16(answer[8:]) != l.port || external == 0 || lifetime == 0 ||
		lifetime > lease || pmpRestarted(epoch, mapped, time.Since(observed)) || time.Since(start) >= lifetime/2 {
		return pmpGrant{}, errPMPReply
	}
	if err := ctx.Err(); err != nil {
		return pmpGrant{}, err
	}
	l.holdUntil = time.Now().Add(lifetime)
	l.generation = n.generation
	l.path, l.epoch, l.observed = path, mapped, time.Now()
	l.suggest = netip.AddrPortFrom(ip, external)
	l.grant = newGrant(l.suggest, start, lifetime)
	return l.grant, nil
}

// Detect a reset even if the new epoch has caught up to the old sample.
// Allow for whole seconds, transport delay and a slow router clock.
func pmpRestarted(old, next uint32, elapsed time.Duration) bool {
	return next < old || time.Duration(next-old)*time.Second+2*time.Second < elapsed/8*7
}

func pmpPublic(ip netip.Addr) bool {
	if !isPublic(ip) {
		return false
	}
	for _, reserved := range []string{"0.0.0.0/8", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4"} {
		if netip.MustParsePrefix(reserved).Contains(ip) {
			return false
		}
	}
	return true
}

// Only a matching error can rule out an allocation. Unsupported version
// and opcode may be reported with just the common response header.
func pmpRefused(b []byte, port uint16) bool {
	if len(b) < 8 || b[0] != 0 || b[1] != 129 {
		return false
	}
	code := binary.BigEndian.Uint16(b[2:])
	if len(b) == 8 {
		return code == 1 || code == 5
	}
	return len(b) == 16 && code >= 1 && code <= 5 && binary.BigEndian.Uint16(b[8:]) == port
}

func pmpResponse(b []byte, op byte, size int) (uint32, error) {
	if len(b) < 8 || b[0] != 0 || b[1] != op|128 {
		return 0, errPMPReply
	}
	if code := binary.BigEndian.Uint16(b[2:]); code != 0 {
		return 0, fmt.Errorf("NAT-PMP result %d", code)
	}
	if len(b) != size {
		return 0, errPMPReply
	}
	return binary.BigEndian.Uint32(b[4:]), nil
}

func pmpUDP(ctx context.Context, local netip.Addr, to netip.AddrPort, request []byte) ([]byte, error) {
	return gatewayUDP(ctx, local, to, request, 16, 250*time.Millisecond, 2*time.Second)
}

// Use a fresh connected IPv4 socket per request to filter other senders
// and avoid consuming a delayed reply from the preceding exchange.
func gatewayUDP(ctx context.Context, local netip.Addr, to netip.AddrPort, request []byte,
	maxSize int, initial, budget time.Duration) (reply []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	// Cancellation can race any socket operation, including Write and
	// SetReadDeadline. Report the context error instead of net.ErrClosed.
	defer func() {
		if ctx.Err() != nil {
			reply, err = nil, ctx.Err()
		}
	}()
	d := net.Dialer{LocalAddr: net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, 0))}
	conn, err := d.DialContext(ctx, "udp4", to.String())
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	// Retransmit identical bytes on the same socket within a fixed budget.
	buf := make([]byte, maxSize+1) // reject oversized datagrams
	for attempt, wait := range []time.Duration{initial, 2 * initial, budget} {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, err = conn.Write(request); err != nil {
			return nil, err
		}
		until := time.Now().Add(wait)
		if until.After(deadline) {
			until = deadline
		}
		if err := conn.SetReadDeadline(until); err != nil {
			return nil, err
		}
		n, err := conn.Read(buf[:])
		if err == nil {
			// PCP reserves byte 2. Only NAT-PMP has a 16-bit result.
			if attempt > 0 && n >= 4 && (buf[3] != 0 || (buf[0] == 0 && buf[2] != 0)) {
				// A refusal of a retry cannot rule out earlier success.
				return nil, errRetryRefused
			}
			return buf[:n], nil
		}
		var timeout net.Error
		if !errors.As(err, &timeout) || !timeout.Timeout() || !until.Before(deadline) {
			return nil, err
		}
	}
	return nil, context.DeadlineExceeded
}
