package tunnel

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"golang.zx2c4.com/wireguard/tun"

	"github.com/zephyr-zdz/vlan/internal/userspace"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Each identity owns its passive stack until its grant ends.
type memberGuard struct {
	ctx      context.Context
	live     func() bool
	done     <-chan struct{}
	local    netip.AddrPort
	network  netip.Prefix
	peer     netip.Addr
	key      wire.Key
	peers    map[wire.Key]netip.Addr
	injected atomic.Int64
	inject   sync.Mutex // serialize final packet injection with stack teardown
	dev      tun.Device
	cancel   context.CancelFunc
	joined   chan struct{}
}

func (g *memberGuard) valid() bool { return g.ctx.Err() == nil && g.live() }

// WireGuard is the only writer, after decryption and AllowedIPs validation.
// Do not wrap this in lan: local diversion must never reach the listener.
type gatewayIngress struct {
	tun.Device
	guard *memberGuard
}

func (d *gatewayIngress) Write(bufs [][]byte, offset int) (int, error) {
	g := d.guard
	g.inject.Lock()
	defer g.inject.Unlock()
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

// start owns the listener, pending and active handlers and reply pump.
// Grant expiry cancels work even if another member is still draining.
func (g *memberGuard) start(h gatewayHandler, replies chan<- reply, total chan struct{}, failed chan<- error) error {
	dev, ln, err := userspace.Ingress(MTU, g.local, g.network)
	if err != nil {
		return err
	}
	g.dev = dev
	g.ctx, g.cancel = context.WithCancel(g.ctx)
	g.joined = make(chan struct{})
	go func() {
		defer close(g.joined)
		var workers sync.WaitGroup
		report := func(err error) {
			if g.valid() {
				select {
				case failed <- err:
				default:
				}
			}
		}
		workers.Go(func() {
			for {
				b := make([]byte, MTU)
				var sizes [1]int
				if _, err := dev.Read([][]byte{b}, sizes[:], 0); err != nil {
					report(err)
					return
				}
				select {
				case replies <- reply{g, b[:sizes[0]]}:
				case <-g.ctx.Done():
					return
				}
			}
		})
		slots := make(chan struct{}, gatewaySlots)
		workers.Go(func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					report(err)
					return
				}
				if len(slots) < cap(slots) {
					select {
					case total <- struct{}{}:
						slots <- struct{}{}
						workers.Go(func() {
							defer func() { <-slots; <-total }()
							g.handle(c, h)
						})
						continue
					default:
					}
				}
				c.Close()
			}
		})
		select {
		case <-g.done:
		case <-g.ctx.Done():
		}
		g.cancel()
		ln.Close()
		g.inject.Lock()
		dev.Close()
		g.inject.Unlock()
		workers.Wait()
	}()
	return nil
}

func (g *memberGuard) stop() {
	g.cancel()
	<-g.joined
}
