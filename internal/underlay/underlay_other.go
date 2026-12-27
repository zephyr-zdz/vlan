//go:build !darwin

package underlay

import (
	"context"
	"errors"
	"net/netip"
	"syscall"
)

const supported = false

func physical() string { return "" }

func serversOf(context.Context, string) []netip.Addr { return nil }

func bindRaw(syscall.RawConn, string) error {
	return errors.New("not supported on this operating system")
}
