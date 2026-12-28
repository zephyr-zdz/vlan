package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func memberOwner(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	ok := false
	err = raw.Control(func(fd uintptr) {
		peer, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		ok = err == nil && peer.Uid == uint32(os.Geteuid())
	})
	return err == nil && ok
}

func serverEndpoint(path, _ string) membershipEndpoint {
	if path == "" {
		return membershipEndpoint{}
	}
	abs, err := filepath.Abs(path)
	if err != nil || !privateBudgetDir(filepath.Dir(abs)) {
		return membershipEndpoint{}
	}
	hash := sha256.Sum256([]byte(abs))
	name := fmt.Sprintf(".m%x", hash[:8])
	return membershipEndpoint{filepath.Join(filepath.Dir(abs), name), memberOwner, bindMembership}
}

func memberClient(_ context.Context, path string) membershipEndpoint {
	return serverEndpoint(path, "")
}

// Serialize bind and recovery in the private directory. Only reclaim an
// owned socket after a definite refusal, never a timeout or permission error.
func bindMembership(a *net.UnixAddr) (*net.UnixListener, error) {
	dir := filepath.Dir(a.Name)
	if !privateBudgetDir(dir) {
		return nil, errMembership
	}
	d, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	if err := unix.Flock(int(d.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, err
	}
	l, err := net.ListenUnix("unix", a)
	if !errors.Is(err, unix.EADDRINUSE) {
		return l, err
	}
	fi, err := os.Lstat(a.Name)
	if err != nil || fi.Mode()&os.ModeSocket == 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errMembership
	}
	c, err := net.DialTimeout("unix", a.Name, 250*time.Millisecond)
	if err == nil {
		c.Close()
		return nil, errMembership
	}
	if !errors.Is(err, unix.ECONNREFUSED) {
		return nil, errMembership
	}
	now, err := os.Lstat(a.Name)
	if err != nil || !os.SameFile(fi, now) || os.Remove(a.Name) != nil {
		return nil, errMembership
	}
	return net.ListenUnix("unix", a)
}
