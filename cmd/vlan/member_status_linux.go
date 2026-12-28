package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// An abstract Unix socket survives neither process exit nor reboot. Its
// name is public. Authenticate both ends with kernel credentials.
func linuxEndpoint(address string, allow func(*unix.Ucred) bool) membershipEndpoint {
	bind := func(a *net.UnixAddr) (*net.UnixListener, error) { return net.ListenUnix("unix", a) }
	check := func(c *net.UnixConn) bool {
		raw, err := c.SyscallConn()
		if err != nil {
			return false
		}
		ok := false
		err = raw.Control(func(fd uintptr) {
			peer, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
			ok = err == nil && allow(peer)
		})
		return err == nil && ok
	}
	return membershipEndpoint{address, check, bind}
}

func foregroundEndpoint(path string) membershipEndpoint {
	abs, err := filepath.Abs(path)
	if err != nil {
		return membershipEndpoint{}
	}
	uid := uint32(os.Geteuid())
	return linuxEndpoint(fmt.Sprintf("@vlan-members-v1-%d-%x", uid, sha256.Sum256([]byte(abs))), func(p *unix.Ucred) bool { return p.Uid == uid })
}

func installedAddress(pid int) string { return fmt.Sprintf("@vlan-server-members-v1-%d", pid) }

func serverEndpoint(path, credentials string) membershipEndpoint {
	if credentials != "" && path == filepath.Join(credentials, serverFile) {
		return linuxEndpoint(installedAddress(os.Getpid()), func(p *unix.Ucred) bool { return p.Uid == 0 })
	}
	return foregroundEndpoint(path)
}

func memberClient(ctx context.Context, path string) membershipEndpoint {
	if path != "" {
		return foregroundEndpoint(path)
	}
	if os.Geteuid() != 0 {
		return membershipEndpoint{}
	}
	// DynamicUser has no stable UID or writable configuration directory.
	e := serviceEndpoint(ctx)
	if e.address != "" {
		verify := e.allow
		// Pin the connected process across a second lookup in case systemd
		// restarted the service while the client was connecting.
		e.allow = func(c *net.UnixConn) bool {
			return verify(c) && serviceEndpoint(ctx).address == e.address
		}
	}
	return e
}

func serviceEndpoint(ctx context.Context) membershipEndpoint {
	cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--property=MainPID", "--value", "vlan-server.service")
	cmd.Env = []string{"LC_ALL=C"}
	data, err := cmd.Output()
	if err != nil {
		return membershipEndpoint{}
	}
	return installedClient(strings.TrimSpace(string(data)))
}

func installedClient(value string) membershipEndpoint {
	pid, err := strconv.Atoi(value)
	if err != nil || pid <= 1 {
		return membershipEndpoint{}
	}
	return linuxEndpoint(installedAddress(pid), func(p *unix.Ucred) bool { return int(p.Pid) == pid })
}
