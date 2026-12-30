package coord

import (
	"crypto/sha256"
	"errors"
	"net/netip"
	"slices"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Allow seven seconds of jitter over the ordinary 25s registration interval.
const gatewayFresh = 32 * time.Second

type gatewayBinding struct {
	src    netip.AddrPort
	at     time.Time
	digest [32]byte
}

type gateway struct {
	targets  []wire.Key
	bindings [2]gatewayBinding
	last     time.Time
	// At most one response per second across both families. A challenge
	// cannot fall out of the ring while its binding is still usable.
	recent [gatewayFresh / time.Second][16]byte
	next   int
}

func (s *Server) configureGateways(config map[wire.Key][]wire.Key) error {
	if len(config) == 0 {
		return nil
	}
	s.gateways = make(map[wire.Key]*gateway)
	for key, targets := range config {
		if s.members[key] == nil || len(targets) == 0 || len(targets) > wire.MaxGatewayKeys {
			return errors.New("invalid gateway or target count")
		}
		for i, k := range targets {
			// A removed target must not prevent the coordinator restarting.
			if k == (wire.Key{}) || k == key || slices.Contains(targets[:i], k) {
				return errors.New("invalid gateway target")
			}
		}
		s.gateways[key] = &gateway{targets: slices.Clone(targets)}
	}
	return nil
}

func (g *gateway) register(family int, src netip.AddrPort, at time.Time, packet []byte) {
	g.bindings[family] = gatewayBinding{}
	if packet != nil {
		g.bindings[family] = gatewayBinding{src, at, sha256.Sum256(packet)}
	}
}

func (s *Server) gatewayQuery(conn Conn, from *member, src netip.AddrPort, body []byte) {
	g := s.gateways[from.PublicKey]
	if g == nil {
		return
	}
	now := time.Now()
	family := 0
	if src.Addr().Is6() {
		family = 1
	}
	b := g.bindings[family]
	left := gatewayFresh - now.Sub(b.at)
	if src != b.src || left < time.Second || now.Sub(g.last) < time.Second {
		return
	}
	q, ok := wire.ParseGatewayQuery(body)
	if !ok || q.Binding != b.digest || slices.Contains(g.recent[:], q.Challenge) {
		return
	}
	g.last = now
	g.recent[g.next] = q.Challenge
	g.next = (g.next + 1) % len(g.recent)
	access := make([]wire.GatewayAccess, len(q.Keys))
	for i, k := range q.Keys {
		if !slices.Contains(g.targets, k) {
			continue
		}
		target := s.members[k]
		if target == nil || target.lastSeen.IsZero() {
			continue
		}
		age := now.Sub(target.lastSeen)
		ttl := min(left, onlineFor-age, gatewayFresh-age, wire.MaxGatewaySeconds*time.Second)
		if ttl >= time.Second {
			access[i] = wire.GatewayAccess{IP: target.IP, Seconds: byte(ttl / time.Second)}
		}
	}
	s.write(conn, from, src, from.channel.Seal(wire.TypeGatewayGrant, q.Body(access)))
}
