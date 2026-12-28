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

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/userspace"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// gateway is an alternative to Tunnel, never an additional interface.
// Only the owner reads GatewayChanged. No CLI or backend is wired yet.
type gateway struct {
	running atomic.Bool
	current atomic.Pointer[memberGuard]
}

func (g *gateway) deliver(message []byte, from node.Source) {
	if guard := g.current.Load(); guard != nil && guard.valid() {
		guard.bind.deliver(message, from)
	}
}

func (g *gateway) run(ctx context.Context, id *wire.Identity, n *node.Node, allowed wire.Key, local netip.AddrPort, h gatewayHandler) error {
	if !n.GatewayFor(id.Public(), allowed) || !local.Addr().Is4() || !wire.UsableEndpoint(local) || h.prepare == nil || h.serve == nil {
		return errors.New("invalid exclusive gateway configuration")
	}
	if !g.running.CompareAndSwap(false, true) {
		return errDeviceBusy
	}
	defer g.running.Store(false)
	if _, busy := devices.LoadOrStore(id.Public(), g); busy {
		return errDeviceBusy
	}
	defer devices.Delete(id.Public())
	for ctx.Err() == nil {
		grants := n.GatewayGrants()
		if len(grants) == 1 {
			a := grants[0]
			if a.Key == allowed && a.Local == local.Addr() && a.Valid() {
				guard := &memberGuard{ctx: ctx, live: a.Valid, local: local, peer: a.IP, key: a.Key, self: id.Public(),
					network: a.Network, peers: map[wire.Key]netip.Addr{a.Key: a.IP}, bind: newBind()}
				if err := guard.run(id, n, h, a.Done, g); err != nil {
					return err
				}
				// Re-snapshot after draining, even when events coalesced.
				continue
			}
		}
		select {
		case <-ctx.Done():
		case <-n.GatewayChanged():
		}
	}
	return nil
}

// No mapping, inbox or TCP endpoint survives a generation.
type memberGuard struct {
	ctx       context.Context
	live      func() bool
	local     netip.AddrPort
	network   netip.Prefix
	peer      netip.Addr
	key, self wire.Key
	peers     map[wire.Key]netip.Addr
	bind      *bind
	started   atomic.Bool
	injected  atomic.Int64
}

func (g *memberGuard) valid() bool { return g.ctx.Err() == nil && g.live() }

// A TCP response may already be queued at revocation. Check the same
// generation again at the encrypted send boundary.
type gatewayBind struct {
	*bind
	guard *memberGuard
}

func (b gatewayBind) Send(messages [][]byte, to conn.Endpoint) error {
	if !b.guard.valid() {
		return net.ErrClosed
	}
	return b.bind.Send(messages, to)
}

// WireGuard is the only writer, after decryption and AllowedIPs validation.
// Do not wrap this in lan: local diversion must never reach the listener.
type gatewayIngress struct {
	tun.Device
	guard *memberGuard
}

func (d *gatewayIngress) Write(bufs [][]byte, offset int) (int, error) {
	g := d.guard
	for i, b := range bufs {
		if offset < 0 || offset > len(b) {
			continue
		}
		ip := b[offset:]
		if !g.valid() || !g.accepts(ip) {
			continue
		}
		if _, err := d.Device.Write([][]byte{b}, offset); err != nil {
			return i, err
		}
		g.injected.Add(1)
	}
	return len(bufs), nil
}

func (g *memberGuard) accepts(ip []byte) bool {
	if len(ip) < 40 || len(ip) > MTU || ip[0] != 0x45 || !validIPv4(ip) || ip[9] != 6 ||
		binary.BigEndian.Uint16(ip[6:])&0xbfff != 0 || source(ip) != g.peer || destination(ip) != g.local.Addr() ||
		binary.BigEndian.Uint16(ip[20:]) == 0 || binary.BigEndian.Uint16(ip[22:]) != g.local.Port() {
		return false
	}
	tcpLen := int(ip[32]>>4) * 4
	return tcpLen >= 20 && tcpLen <= len(ip)-20 && sum(0, ip[:20]) == 0xffff && tcpSum(ip) == 0xffff
}

// Include the IPv4 pseudo-header and pad the last odd byte for sum.
func tcpSum(ip []byte) uint16 {
	tcp := ip[20:]
	n := len(tcp)
	var tail uint16
	if n%2 != 0 {
		tail = uint16(tcp[n-1]) << 8
		tcp = tcp[:n-1]
	}
	return sum(tail, ip[12:20], []byte{0, 6, byte(n >> 8), byte(n)}, tcp)
}

// The handler must respect cancellation and finish before returning.
// It receives no stack, raw device or dial capability.
type gatewayHandler struct {
	prepare func(context.Context, wire.Key) error
	serve   func(context.Context, wire.Key, net.Conn)
}

const gatewaySlots = 8

func (g *memberGuard) handle(c net.Conn, h gatewayHandler) {
	defer c.Close()
	closed := make(chan struct{})
	stop := context.AfterFunc(g.ctx, func() { c.Close(); close(closed) })
	defer func() {
		if !stop() {
			<-closed
		}
	}()
	local, ok := c.LocalAddr().(*net.TCPAddr)
	remote, tcp := c.RemoteAddr().(*net.TCPAddr)
	if !g.valid() || !ok || !tcp || local.AddrPort() != g.local || remote.AddrPort().Addr() != g.peer {
		return
	}
	pending, cancel := context.WithTimeout(g.ctx, 5*time.Second)
	err := h.prepare(pending, g.key)
	ready := err == nil && pending.Err() == nil
	cancel()
	if ready && g.valid() {
		h.serve(g.ctx, g.key, guardedConn{c, g})
	}
}

type guardedConn struct {
	net.Conn
	guard *memberGuard
}

func (c guardedConn) Read(b []byte) (int, error) {
	if !c.guard.valid() {
		return 0, net.ErrClosed
	}
	if err := c.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return 0, err
	}
	n, err := c.Conn.Read(b)
	if !c.guard.valid() {
		return 0, net.ErrClosed
	}
	return n, err
}

func (c guardedConn) Write(b []byte) (int, error) {
	if !c.guard.valid() {
		return 0, net.ErrClosed
	}
	if err := c.SetWriteDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

// run owns the generation until its listener, workers and device have stopped.
func (g *memberGuard) run(id *wire.Identity, n *node.Node, h gatewayHandler, done <-chan struct{}, owner *gateway) error {
	if id.Public() != g.self || !g.started.CompareAndSwap(false, true) {
		return errors.New("wrong gateway identity or reused generation")
	}
	if !g.valid() {
		return nil
	}
	ctx, cancel := context.WithCancel(g.ctx)
	defer cancel()
	g.ctx = ctx
	dev, ln, err := userspace.Ingress(MTU, g.local, g.network)
	if err != nil {
		return err
	}
	g.bind.node = n
	wg := device.NewDevice(&gatewayIngress{dev, g}, gatewayBind{g.bind, g}, device.NewLogger(device.LogLevelSilent, ""))
	defer wg.Close()
	defer ln.Close()
	wg.DisableSomeRoamingForBrokenMobileSemantics()
	if err := wg.IpcSet("private_key=" + hex.EncodeToString(id.PrivateBytes()) + "\n" + peerChanges(nil, g.peers)); err != nil {
		return errors.New("configure gateway device")
	}
	if err := wg.Up(); err != nil {
		return err
	}
	if !g.valid() {
		return nil
	}
	owner.current.Store(g)
	// A surviving client may still encrypt new SYNs to a retired
	// session. Initiate a fresh handshake on the approved path only.
	if peer := wg.LookupPeer(device.NoisePublicKey(g.key)); peer != nil {
		_ = peer.SendHandshakeInitiation(false)
	}
	var sessions sync.WaitGroup
	slots := make(chan struct{}, gatewaySlots)
	ended := make(chan struct{})
	var acceptErr error
	go func() {
		defer close(ended)
		for {
			c, err := ln.Accept()
			if err != nil {
				acceptErr = err
				return
			}
			select {
			case slots <- struct{}{}:
				sessions.Go(func() { defer func() { <-slots }(); g.handle(c, h) })
			default:
				c.Close()
			}
		}
	}()
	var failure error
	select {
	case <-done:
	case <-ctx.Done():
	case <-wg.Wait():
		failure = errors.New("gateway interface closed")
	case <-ended:
		failure = acceptErr
	}
	owner.current.Store(nil)
	cancel()
	ln.Close()
	<-ended
	sessions.Wait()
	return failure
}
