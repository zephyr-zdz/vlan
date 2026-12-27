package tunnel

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/netstack"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Test-only authority. Only the fixture running the coordinator can supply
// its complete roster. Neither Registered.Members nor a saved node.State
// supplies this capability. Cancellation ends the entire generation.
type gatewayLease struct {
	live   context.Context
	roster coord.Config
}

type memberGuard struct {
	ctx      context.Context
	until    time.Time
	local    netip.AddrPort
	peer     netip.Addr
	key      wire.Key
	self     wire.Key
	peers    map[wire.Key]netip.Addr
	bind     *bind // fresh encrypted inbox, never shared across generations
	started  atomic.Bool
	injected atomic.Int64
}

func (g *memberGuard) valid() bool {
	return g.ctx.Err() == nil && time.Now().Before(g.until)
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
		ctx: l.live, until: until, local: local, peer: peers[allowed],
		key: allowed, self: self, peers: peers, bind: newBind(),
	}, nil
}

// WireGuard is the only writer. No OS TUN, lan.divert loopback, local
// Dial or other NIC shares this listener. Drop fragments and IP options
// rather than letting reassembly or another parser change the decision.
type gatewayIngress struct {
	tun.Device
	guard *memberGuard
}

func (d *gatewayIngress) Write(bufs [][]byte, offset int) (int, error) {
	g := d.guard
	for _, b := range bufs {
		ip := b[offset:]
		if !g.valid() || !validIPv4(ip) || len(ip) < 40 || ip[0] != 0x45 || ip[9] != 6 ||
			binary.BigEndian.Uint16(ip[6:])&0xbfff != 0 ||
			source(ip) != g.peer || destination(ip) != g.local.Addr() ||
			binary.BigEndian.Uint16(ip[22:]) != g.local.Port() {
			continue
		}
		g.injected.Add(1)
		if _, err := d.Device.Write([][]byte{b}, offset); err != nil {
			return 0, err
		}
	}
	return len(bufs), nil
}

// This models cancellable work before admission and the live session.
// No connection to a backend is opened.
type gatewayHandler struct {
	prepare func(context.Context, wire.Key) error
	serve   func(context.Context, wire.Key, net.Conn)
}

func (g *memberGuard) handle(c net.Conn, h gatewayHandler) {
	defer c.Close()
	stop := context.AfterFunc(g.ctx, func() { c.Close() })
	defer stop()
	local, localTCP := c.LocalAddr().(*net.TCPAddr)
	remote, remoteTCP := c.RemoteAddr().(*net.TCPAddr)
	if !g.valid() || !localTCP || !remoteTCP || local.AddrPort() != g.local ||
		remote.AddrPort().Addr() != g.peer {
		return
	}
	if h.prepare(g.ctx, g.key) != nil || !g.valid() {
		return
	}
	h.serve(g.ctx, g.key, c)
}

// The generation owns a single device, TCP stack and listener. The
// coordinator waits for return before making a replacement available.
func (g *memberGuard) run(id *wire.Identity, n *node.Node, h gatewayHandler, ready chan<- struct{}) error {
	if !g.valid() || id.Public() != g.self || !g.started.CompareAndSwap(false, true) {
		return errors.New("inactive or wrong gateway")
	}
	dev, stack, err := netstack.CreateNetTUN([]netip.Addr{g.local.Addr()}, nil, MTU)
	if err != nil {
		return err
	}
	g.bind.node = n
	wg := device.NewDevice(&gatewayIngress{dev, g}, g.bind, device.NewLogger(device.LogLevelSilent, ""))
	defer wg.Close()
	wg.DisableSomeRoamingForBrokenMobileSemantics()
	if err := wg.IpcSet("private_key=" + hex.EncodeToString(id.PrivateBytes()) + "\n" + peerChanges(nil, g.peers)); err != nil {
		return errors.New("configure gateway device")
	}
	if err := wg.Up(); err != nil {
		return err
	}
	ln, err := stack.ListenTCPAddrPort(g.local)
	if err != nil {
		return err
	}
	// Bound both pending and established fixture connections.
	slots := make(chan struct{}, 8)
	var sessions sync.WaitGroup
	defer sessions.Wait()
	stop := context.AfterFunc(g.ctx, func() { ln.Close() })
	defer stop()
	close(ready)
	for {
		c, err := ln.Accept()
		if err != nil {
			if g.ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case slots <- struct{}{}:
			sessions.Go(func() {
				defer func() { <-slots }()
				g.handle(c, h)
			})
		default:
			c.Close()
		}
	}
}
