package underlay

import (
	"context"
	"net"
	"net/netip"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const supported = true

func scutil(ctx context.Context, option string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "/usr/sbin/scutil", option).Output() // a failure shows as nothing found
	return string(out)
}

func physical() string { return primary(scutil(context.Background(), "--nwi")) }

func serversOf(ctx context.Context, name string) []netip.Addr {
	return nameservers(scutil(ctx, "--dns"), name)
}

func bindRaw(c syscall.RawConn, name string) error {
	index := 0
	if name != "" {
		i, err := net.InterfaceByName(name)
		if err != nil {
			return err
		}
		index = i.Index
	}
	var failed error
	err := c.Control(func(fd uintptr) {
		// On a socket for both families, this one counts for IPv4 too.
		if failed = unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF, index); failed != nil {
			failed = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_BOUND_IF, index)
		}
	})
	if err != nil {
		return err
	}
	return failed
}
