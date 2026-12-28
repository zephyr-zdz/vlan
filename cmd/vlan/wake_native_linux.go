package main

import (
	"context"
	"os"

	"golang.org/x/sys/unix"

	"github.com/zephyr-zdz/vlan/internal/node"
)

func nativeWake() wakePlatform {
	return wakePlatform{
		wakeHome: wakeHome{config: "/etc/vlan", state: "/var/lib/vlan"},
		owner:    func(ctx context.Context, dir string, n *node.Node) error { return serveWakeOwner(ctx, dir, n) },
		driver:   packetCalls{unix.Socket, unix.Bind, unix.Getsockname, unix.Write, unix.Close}.driver(wiredProbe(os.ReadFile, os.Readlink, os.Lstat)),
	}
}

type packetCalls struct {
	socket func(int, int, int) (int, error)
	bind   func(int, unix.Sockaddr) error
	local  func(int) (unix.Sockaddr, error)
	write  func(int, []byte) (int, error)
	close  func(int) error
}

func (s packetCalls) driver(inspect func(string) (wakePort, bool)) wakeDriver {
	return wakeDriver{
		inspect: inspect,
		// Protocol zero subscribes to no receive traffic. Never
		// supply a send address or rebind after device removal.
		socket: func() (int, error) {
			return s.socket(unix.AF_PACKET, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
		},
		bind: func(fd, index int) error { return s.bind(fd, &unix.SockaddrLinklayer{Ifindex: index}) },
		bound: func(fd int, p wakePort) bool {
			sa, err := s.local(fd)
			a, ok := sa.(*unix.SockaddrLinklayer)
			return err == nil && ok && a.Protocol == 0 && a.Hatype == unix.ARPHRD_ETHER && a.Ifindex == p.index &&
				a.Halen == 6 && wakeMAC(a.Addr[:6]) == p.local
		},
		write: func(fd int, b [116]byte) (int, error) { return s.write(fd, b[:]) },
		close: s.close,
	}
}
