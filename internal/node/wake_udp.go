//go:build linux || darwin

package node

import (
	"context"
	"net"
	"net/netip"
	"runtime"
	"time"

	"golang.org/x/sys/unix"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Only Linux is enabled. Darwin also builds the injected syscall tests.
func registeredWakeWriter(conn Conn, c *wakeCall) wakeWriter {
	udp, ok := conn.(*net.UDPConn)
	if runtime.GOOS != "linux" || !ok || udp == nil {
		return nil
	}
	// Reject an unsupported return path before redeeming or charging.
	if !wakeEndpoint(c.b.server) || !wakeEndpoint(c.addr) || c.b.server == c.addr {
		return nil
	}
	raw, err := udp.SyscallConn()
	if err != nil {
		return nil
	}
	return wakeUDP{run: c.run, self: c.n.cfg.Identity.Public(), server: c.b.server, peer: c.addr,
		control: raw.Control, local: unix.Getsockname, send: unix.SendmsgN}
}

func wakeEndpoint(to netip.AddrPort) bool {
	return wire.UsableEndpoint(to) && to.Addr().IsGlobalUnicast() && to.Addr().Zone() == "" && !to.Addr().Is4In6()
}

type wakeUDP struct {
	server, peer netip.AddrPort
	run          context.Context
	self         wire.Key
	control      func(func(uintptr)) error
	local        func(int) (unix.Sockaddr, error)
	send         func(int, []byte, []byte, unix.Sockaddr, int) (int, error)
}

// Only wakeCall.send selects a destination and seals a packet. Control
// pins the original descriptor during this one nonblocking attempt. Do
// not wait on the shared socket's write lock, poller or write deadline.
func (w wakeUDP) WriteWake(ctx context.Context, packet []byte, to netip.AddrPort) bool {
	until, ok := ctx.Deadline()
	if !ok || time.Until(until) > wakeWriteLimit || (to != w.server && to != w.peer) || !wakeEndpoint(to) {
		return false
	}
	if sender, ok := wire.Sender(packet); !ok || sender != w.self || len(packet) > 512 {
		return false
	}
	live := func() bool { return ctx.Err() == nil && w.run.Err() == nil && time.Now().Before(until) }
	if !live() {
		return false
	}
	sent := false
	err := w.control(func(fd uintptr) {
		src, err := w.local(int(fd))
		if err != nil {
			return
		}
		var dst unix.Sockaddr
		switch a := src.(type) {
		case *unix.SockaddrInet4:
			if a.Port == 0 || !to.Addr().Is4() {
				return
			}
			dst = &unix.SockaddrInet4{Port: int(to.Port()), Addr: to.Addr().As4()}
		case *unix.SockaddrInet6:
			if a.Port == 0 {
				return
			}
			// As16 maps normalized IPv4 peers back onto a dual-stack
			// socket. An IPv6-only socket will reject such a send.
			dst = &unix.SockaddrInet6{Port: int(to.Port()), Addr: to.Addr().As16()}
		default:
			return
		}
		if live() {
			n, err := w.send(int(fd), packet, nil, dst, unix.MSG_DONTWAIT)
			sent = err == nil && n == len(packet)
		}
	})
	return err == nil && sent && live()
}
