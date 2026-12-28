package tunnel

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Test-only authority. Only the fixture running the coordinator can supply
// its complete roster. Neither Registered.Members nor a saved node.State
// supplies this capability. Cancellation ends the entire generation.
type gatewayLease struct {
	live   context.Context
	roster coord.Config
}

// Freeze all /32s before starting WireGuard. Never mutate this device's
// peer table. Even a same-key readmission needs a fresh stack and bind.
func (l gatewayLease) guard(self, allowed wire.Key, local netip.AddrPort) (*memberGuard, error) {
	invalid := errors.New("invalid gateway membership")
	if l.live == nil || wire.CheckNetwork(l.roster.Network) != nil || local.Port() == 0 ||
		self == allowed || len(l.roster.Nodes) > wire.MaxMembers {
		return nil, invalid
	}
	until, ok := l.live.Deadline()
	if !ok || !time.Now().Before(until) || l.live.Err() != nil {
		return nil, invalid
	}
	peers := make(map[wire.Key]netip.Addr)
	seen := make(map[netip.Addr]bool)
	for _, m := range l.roster.Nodes {
		if m.PublicKey == (wire.Key{}) || peers[m.PublicKey].IsValid() || seen[m.IP] ||
			!l.roster.Network.Contains(m.IP) || m.IP == l.roster.Network.Addr() || m.IP == wire.Broadcast(l.roster.Network) {
			return nil, invalid
		}
		seen[m.IP] = true
		peers[m.PublicKey] = m.IP
	}
	if peers[self] != local.Addr() || !local.Addr().Is4() || !peers[allowed].IsValid() {
		return nil, invalid
	}
	delete(peers, self)
	return &memberGuard{
		ctx: l.live, live: func() bool { return time.Now().Before(until) }, local: local, peer: peers[allowed], network: l.roster.Network,
		key: allowed, self: self, peers: peers, bind: newBind(),
	}, nil
}
