package tunnel

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func (h gatewayHandler) valid(local netip.AddrPort) bool {
	return local.Addr().Is4() && wire.UsableEndpoint(local) &&
		wire.CheckNetwork(h.network) == nil && h.network.Contains(local.Addr()) &&
		local.Addr() != h.network.Addr() && local.Addr() != wire.Broadcast(h.network) && h.prepare != nil && h.serve != nil
}

// ServiceGateway owns both loops. It cannot be attached to an ordinary
// tunnel, a host interface, a service advertisement or a saved roster.
type ServiceGateway struct {
	Identity  *wire.Identity
	ServerKey wire.Key
	Server    netip.AddrPort
	Network   netip.Prefix
	Listen    netip.AddrPort
	Target    string
	Allow     []wire.Key
}

// Start validates everything before opening the UDP transport. A nil dial
// uses the system TCP dialer. Tests substitute a closed synthetic network.
func (c ServiceGateway) Start(ctx context.Context, open func() (node.Conn, error), dial func(context.Context, string, string) (net.Conn, error)) error {
	h, err := fixedTarget(c.Network, c.Target, dial)
	if open == nil || err != nil || !h.valid(c.Listen) || c.Identity == nil || c.ServerKey == c.Identity.Public() ||
		!c.Server.Addr().Is4() || !wire.UsableEndpoint(c.Server) || c.Network.Contains(c.Server.Addr()) || len(c.Allow) == 0 || len(c.Allow) > wire.MaxGatewayKeys {
		return errors.New("invalid gateway settings")
	}
	for _, k := range c.Allow {
		if _, err := c.Identity.Channel(k); err != nil {
			return errors.New("invalid gateway client key")
		}
	}
	var g gateway
	n, err := node.New(node.Config{
		Identity: c.Identity, ServerKey: c.ServerKey, GatewayKeys: c.Allow, NoRelay: true, Log: slog.New(slog.DiscardHandler),
		Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{c.Server}, nil },
		LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil },
		OnTunnel:       g.deliver,
	})
	if err != nil {
		return errors.New("invalid gateway identities")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	conn, err := open()
	if err != nil {
		return errors.New("cannot open gateway transport")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- n.Run(ctx, conn); cancel() }()
	err = g.run(ctx, c.Identity, n, c.Allow, c.Listen, h)
	cancel()
	if nodeErr := <-done; nodeErr != nil || err != nil {
		return errors.New("gateway stopped unexpectedly")
	}
	return nil
}
