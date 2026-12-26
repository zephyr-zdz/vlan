package discovery

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
)

// Show makes the services of the other devices appear on this machine until ctx is
// cancelled.
func Show(ctx context.Context, status func() node.Status, log *slog.Logger) {
	show(ctx, status, register, log)
}

// register runs the system's own tool for Bonjour, which keeps the registration as long
// as it runs. The option -lo is what keeps it away from the physical network. If the
// node crashes, launchd ends the tool as well.
func register(ctx context.Context, r record) error {
	if r.pc && r.Service != deviceInfo {
		// Finder reads the kind of a device only once, when the device appears.
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
	err := exec.CommandContext(ctx, "/usr/bin/dns-sd", registerArgs(r)...).Run()
	if err == nil {
		err = errors.New("dns-sd has ended by itself")
	}
	return err
}

func registerArgs(r record) []string {
	args := []string{"-lo", "-P", r.name, r.Type, "local", strconv.Itoa(int(r.Port)), r.host(), r.ip.String()}
	if r.Service == deviceInfo {
		args = append(args, "model=Windows") // Finder calls it a PC; there is no name for Linux
	}
	return args
}

// scan tries to take the port of each service at the virtual IP, without accepting
// connections there. That fails if a service has it. The list of open ports is no
// alternative: macOS 27 gives an empty one to netstat when some programs start it.
func scan(ip netip.Addr) ([]uint16, error) {
	var ports []uint16
	for _, s := range Services {
		used, err := taken(netip.AddrPortFrom(ip, s.Port))
		if err != nil {
			return nil, err
		}
		if used {
			ports = append(ports, s.Port)
		}
	}
	return ports, nil
}

// taken holds the port for a moment only. Even then a service can start, unless it does
// without SO_REUSEADDR, which is unusual.
func taken(addr netip.AddrPort) (bool, error) {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		return false, err
	}
	defer syscall.Close(fd)
	err = syscall.Bind(fd, &syscall.SockaddrInet4{Port: int(addr.Port()), Addr: addr.Addr().As4()})
	switch err {
	case syscall.EADDRINUSE:
		return true, nil
	case nil, syscall.EADDRNOTAVAIL: // the latter until the interface has its address
		return false, nil
	}
	return false, os.NewSyscallError("bind", err)
}
