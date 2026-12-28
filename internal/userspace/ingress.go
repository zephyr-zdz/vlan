package userspace

import (
	"errors"
	"net"
	"net/netip"

	"golang.zx2c4.com/wireguard/tun"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Ingress builds a private, passive TCP stack. Only its WireGuard owner
// gets the packet interface. Neither the stack nor Dial escapes.
func Ingress(mtu int, local netip.AddrPort, network netip.Prefix) (tun.Device, net.Listener, error) {
	if wire.CheckNetwork(network) != nil || local.Port() == 0 || !network.Contains(local.Addr()) ||
		local.Addr() == network.Addr() || local.Addr() == wire.Broadcast(network) {
		return nil, nil, errors.New("invalid virtual listener")
	}
	s, err := newStack(mtu, nil, nil, true)
	if err != nil {
		return nil, nil, err
	}
	dev := &passiveDevice{Device: s, wait: s.stack.Wait}
	fail := func(err error) (tun.Device, net.Listener, error) { dev.Close(); return nil, nil, err }
	for _, option := range []tcpip.SettableTransportProtocolOption{
		&tcpip.TCPSendBufferSizeRangeOption{Min: 4096, Default: 32768, Max: 65536},
		&tcpip.TCPReceiveBufferSizeRangeOption{Min: 4096, Default: 32768, Max: 65536},
	} {
		if problem := s.stack.SetTransportProtocolOption(tcp.ProtocolNumber, option); problem != nil {
			return fail(errors.New(problem.String()))
		}
	}
	if err := s.Configure(local.Addr(), network); err != nil {
		return fail(err)
	}
	var q waiter.Queue
	ep, problem := s.stack.NewEndpoint(tcp.ProtocolNumber, ipv4.ProtocolNumber, &q)
	if problem != nil {
		return fail(errors.New(problem.String()))
	}
	problem = ep.Bind(tcpip.FullAddress{NIC: nic, Addr: tcpip.AddrFrom4(local.Addr().As4()), Port: local.Port()})
	if problem == nil {
		problem = ep.Listen(8)
	}
	if problem != nil {
		ep.Close()
		return fail(errors.New(problem.String()))
	}
	return dev, gonet.NewTCPListener(s.stack, &q, ep), nil
}

type passiveDevice struct {
	tun.Device
	wait func()
}

func (d *passiveDevice) Close() error {
	err := d.Device.Close()
	d.wait()
	return err
}
