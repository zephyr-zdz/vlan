//go:build !darwin

package discovery

import "net/netip"

func scan(ip netip.Addr) ([]uint16, error) {
	open, err := listeners()
	return offered(open, ip), err
}
