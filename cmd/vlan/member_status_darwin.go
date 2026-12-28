package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"path/filepath"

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
	return membershipEndpoint{filepath.Join(filepath.Dir(abs), name), memberOwner}
}

func memberClient(_ context.Context, path string) membershipEndpoint {
	return serverEndpoint(path, "")
}
