package node

import (
	"bytes"
	"crypto/sha256"
	"net/netip"
	"slices"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func (n *Node) resetRegistrationBindings() {
	if n.wol != nil {
		n.wol.binding = wakeBinding{}
		n.wol.epoch++
	}
	n.resetGateway()
	n.receiptFloor = n.lastTime
}

// reportMembership runs under the node lock after handleRegistered has
// installed the roster and removed departed peers. A failed check only
// suppresses this report, never the normal registration or gateway path.
func (n *Node) reportMembership(r registration, src netip.AddrPort, packet, body []byte) {
	if n.wol != nil {
		n.wol.binding = wakeBinding{}
	}
	s := n.self
	if !n.running || n.restored || !r.checked || r.time <= n.receiptFloor || r.at != n.lastRegister ||
		r.to != src || !slices.Contains(n.serverAddrs, src) || !wire.UsableEndpoint(src) ||
		!wire.UsableEndpoint(s.Observed) || src.Addr().Is4() != s.Observed.Addr().Is4() ||
		len(packet) > 1280-48 || grantRemaining(r.at, 3*time.Second, time.Now()) <= 0 ||
		len(s.Name) == 0 || len(s.Name) > 63 || !gatewayMembers(s.Members, n.cfg.Identity.Public()) || len(n.peers) >= wire.MaxMembers {
		return
	}
	// Require the negotiated encoding, including a unique check and list.
	// Unknown extensions still work for ordinary registration.
	want := wire.RegisteredCheck{Registered: s, Check: append(r.tag[:], byte(len(s.Members)/8))}
	if !want.Matches(body) {
		return
	}

	known := make([]wire.Assignment, len(s.Members)/8)
	ips := make(map[netip.Addr]bool, len(n.peers)+1)
	add := func(k wire.Key, ip netip.Addr) bool {
		if !s.Network.Contains(ip) || ip == s.Network.Addr() || ip == wire.Broadcast(s.Network) || ips[ip] {
			return false
		}
		for i := range known {
			if bytes.Equal(s.Members[i*8:i*8+8], k[:8]) && !known[i].IP.IsValid() {
				known[i] = wire.Assignment{Key: k, IP: ip}
				ips[ip] = true
				return true
			}
		}
		return false
	}
	if !add(n.cfg.Identity.Public(), s.IP) {
		return
	}
	for key, p := range n.peers {
		if key != p.info.Key || !add(key, p.info.IP) {
			return
		}
	}
	select {
	case <-n.runDone:
		return
	default:
	}
	digest := sha256.Sum256(packet)
	report := wire.CheckedReceipt(digest, known)
	if n.writeTo(n.conn, src, n.server.Seal(wire.TypeMembershipReceipt, report)) && n.wol != nil {
		n.wol.binding = wakeBinding{digest, src, r.at}
	}
}
