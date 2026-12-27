package upnp

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	randv2 "math/rand/v2"
	"net/netip"
	"time"
)

const (
	pcpMax         = 1100
	pcpMap         = 1
	pcpUDPProtocol = 17
)

var (
	errPCPReply = errors.New("invalid PCP MAP reply")
	errPCPHeld  = errors.New("previous PCP mapping may still exist")
	errPCPEpoch = errors.New("PCP server epoch changed")
)

type pcpResult byte

func (r pcpResult) Error() string { return fmt.Sprintf("PCP result %d", byte(r)) }

// One serialized owner, bound to one node socket. Only an explicitly
// opted-in owner may call refresh. A move cancels the in-flight context.
// As with NAT-PMP, the owner checks the generation before publication.
type pcpLease struct {
	allowed    bool // explicit permission from the owner, false by default
	port       uint16
	exchange   func(context.Context, netip.Addr, netip.AddrPort, []byte) ([]byte, error)
	holdUntil  time.Time // across paths, at most the requested lifetime
	longGrants map[pmpPath]time.Time
	pcpBinding
}

// A nonce belongs to one mapping on one network. Clearing grant.endpoint
// alone hides the candidate but preserves the binding for another renewal.
type pcpBinding struct {
	path       pmpPath
	internal   uint16
	generation uint64
	nonce      [12]byte
	assigned   netip.AddrPort
	grant      pmpGrant
	epoch      uint32
	observed   time.Time
}

// Never send a delete. Keep the exclusion deadline even on withdrawal.
func (l *pcpLease) withdraw() { l.pcpBinding = pcpBinding{} }

// The owner checks this before any new allocation, even via another
// protocol. A longer grant must not disable unrelated gateways forever.
func (l *pcpLease) blockedUntil(path pmpPath) time.Time {
	if until := l.longGrants[path]; until.After(l.holdUntil) {
		return until
	}
	return l.holdUntil
}

func (l *pcpLease) refresh(ctx context.Context, n pmpNetwork) (pmpGrant, error) {
	if !l.allowed || l.port == 0 {
		l.withdraw()
		return pmpGrant{}, errors.New("PCP mapping disabled or missing node port")
	}
	path, ok := n.path()
	now := time.Now()
	if !ok || path != l.path || l.internal != l.port || n.generation != l.generation || !now.Before(l.grant.expires) {
		l.withdraw()
	}
	if err := ctx.Err(); err != nil {
		l.grant.endpoint = netip.AddrPort{}
		return pmpGrant{}, err
	}
	if !ok {
		return pmpGrant{}, errors.New("no eligible PCP path")
	}
	if l.grant.endpoint.IsValid() && now.Before(l.grant.renewAt) {
		return l.grant, nil
	}
	renewal := l.assigned.IsValid()
	if !renewal {
		if now.Before(l.blockedUntil(path)) {
			return pmpGrant{}, errPCPHeld
		}
		rand.Read(l.nonce[:])
		defer func() {
			if !l.assigned.IsValid() {
				l.withdraw()
			}
		}()
	}

	previous := l.grant
	l.grant.endpoint = netip.AddrPort{}
	request := l.request(path.local.Addr())
	exchange := l.exchange
	if exchange == nil {
		exchange = pcpUDP
	}
	start := time.Now()
	answer, err := exchange(ctx, path.local.Addr(), netip.AddrPortFrom(path.gateway, 5351), request)
	received := time.Now()
	// Even a timeout or cancellation may follow successful allocation.
	// Only a correlated first-attempt refusal leaves the prior hold intact.
	prior := l.holdUntil
	l.holdUntil = received.Add(lease)
	if err != nil {
		return l.grant.lost(ctx, previous, err)
	}
	reply, err := l.parse(answer)
	if err != nil {
		if ctx.Err() != nil {
			return pmpGrant{}, ctx.Err()
		}
		var result pcpResult
		if errors.As(err, &result) {
			l.holdUntil = prior
			if result == 1 || result == 4 || (renewal && pcpRestarted(l.epoch, reply.epoch, received.Sub(l.observed))) {
				l.withdraw()
			}
		}
		return pmpGrant{}, err
	}
	// A correlated success can grant more than we requested. Do not
	// publish it, but exclude replacements for its actual lifetime.
	if reply.lifetime > lease {
		if l.longGrants == nil {
			l.longGrants = make(map[pmpPath]time.Time)
		}
		for old, until := range l.longGrants {
			if !received.Before(until) {
				delete(l.longGrants, old)
			}
		}
		l.longGrants[path] = received.Add(reply.lifetime)
		l.withdraw()
		return pmpGrant{}, errPCPReply
	}
	if ctx.Err() != nil {
		return pmpGrant{}, ctx.Err()
	}
	// A failed renewal (e.g. a reset with a shorter reply) must
	// not shorten the prior binding's exclusion window.
	until := received.Add(reply.lifetime)
	l.holdUntil = until
	if prior.After(until) {
		l.holdUntil = prior
	}
	if renewal && pcpRestarted(l.epoch, reply.epoch, received.Sub(l.observed)) {
		l.withdraw()
		return pmpGrant{}, errPCPEpoch
	}
	if !pmpPublic(reply.endpoint.Addr()) {
		l.withdraw()
		return pmpGrant{}, errSecondNAT
	}
	if received.Sub(start) >= reply.lifetime/2 {
		l.withdraw()
		return pmpGrant{}, errPCPReply
	}
	if ctx.Err() != nil {
		return pmpGrant{}, ctx.Err()
	}
	l.holdUntil = until
	l.path, l.internal, l.generation = path, l.port, n.generation
	l.epoch, l.observed = reply.epoch, received
	l.assigned = reply.endpoint
	l.grant = newGrant(reply.endpoint, start, reply.lifetime)
	return l.grant, nil
}

func (l *pcpLease) request(local netip.Addr) []byte {
	b := make([]byte, 60)
	b[0], b[1] = 2, pcpMap
	binary.BigEndian.PutUint32(b[4:], uint32(lease/time.Second))
	client := local.As16()
	copy(b[8:], client[:])
	copy(b[24:], l.nonce[:])
	b[36] = pcpUDPProtocol
	binary.BigEndian.PutUint16(b[40:], l.port)
	binary.BigEndian.PutUint16(b[42:], l.assigned.Port())
	ip := l.assigned.Addr()
	if !ip.IsValid() {
		ip = netip.IPv4Unspecified()
	}
	suggested := ip.As16()
	copy(b[44:], suggested[:])
	return b
}

type pcpReply struct {
	epoch    uint32
	endpoint netip.AddrPort
	lifetime time.Duration
}

func (l *pcpLease) parse(b []byte) (pcpReply, error) {
	// A NAT-PMP-only gateway rejects PCP with its version-zero header.
	if len(b) == 8 && b[0] == 0 && (b[1] == 128 || b[1] == 128|pcpMap) && binary.BigEndian.Uint16(b[2:]) == 1 {
		return pcpReply{}, pcpResult(1)
	}
	// A version refusal can advertise the server's supported version.
	if len(b) < 24 || len(b) > pcpMax || len(b)%4 != 0 || b[1] != 128|pcpMap ||
		b[0] == 0 || (b[0] != 2 && b[3] != 1) {
		return pcpReply{}, errPCPReply
	}
	// Unsupported version or opcode can carry just the common header.
	if len(b) == 24 && (b[3] == 1 || b[3] == 4) {
		return pcpReply{}, pcpResult(b[3])
	}
	if len(b) < 60 || [12]byte(b[24:]) != l.nonce || b[36] != pcpUDPProtocol ||
		binary.BigEndian.Uint16(b[40:]) != l.port || !pcpOptions(b[60:]) {
		return pcpReply{}, errPCPReply
	}
	if b[3] > 13 {
		return pcpReply{}, errPCPReply
	}
	if b[3] != 0 {
		return pcpReply{epoch: binary.BigEndian.Uint32(b[8:])}, pcpResult(b[3])
	}
	ip := netip.AddrFrom16([16]byte(b[44:]))
	port := binary.BigEndian.Uint16(b[42:])
	lifetime := time.Duration(binary.BigEndian.Uint32(b[4:])) * time.Second
	if !ip.Is4In6() || port == 0 || lifetime == 0 {
		return pcpReply{}, errPCPReply
	}
	return pcpReply{binary.BigEndian.Uint32(b[8:]), netip.AddrPortFrom(ip.Unmap(), port), lifetime}, nil
}

// The mandatory bit is for requests. Ignore unknown response options
// after framing checks. Never accept an unsolicited THIRD_PARTY mapping.
func pcpOptions(b []byte) bool {
	for len(b) > 0 {
		if len(b) < 4 || b[0] == 1 {
			return false
		}
		n := 4 + int(binary.BigEndian.Uint16(b[2:]))
		padded := (n + 3) &^ 3
		if padded > len(b) {
			return false
		}
		b = b[padded:]
	}
	return true
}

// PCP epochs can jump forward as well as back. Allow two seconds of
// quantization and a clock rate difference of one sixteenth.
func pcpRestarted(old, next uint32, elapsed time.Duration) bool {
	d := time.Duration(int64(next)-int64(old)) * time.Second
	return d+2*time.Second < elapsed-elapsed/16 || elapsed+2*time.Second < d-d/16
}

func pcpUDP(ctx context.Context, local netip.Addr, to netip.AddrPort, request []byte) ([]byte, error) {
	initial := 2700*time.Millisecond + randv2.N(600*time.Millisecond)
	return gatewayUDP(ctx, local, to, request, pcpMax, initial, 8*time.Second)
}
