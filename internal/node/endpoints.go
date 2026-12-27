package node

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// tunnelPrefixes are the interface names of common VPNs, in lower case.
var tunnelPrefixes = []string{"feth", "zt", "zerotier", "tailscale", "utun", "tun", "tap", "wg", "wireguard", "vlan-"}

// IsTunnel reports whether an interface belongs to a VPN. A path through one
// would look direct but depend on, and be wrapped in, that other network.
func IsTunnel(name string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(tunnelPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

// InterfaceEndpoints returns port on every address of the interfaces that are
// up, except loopback, link-local, tunnel and overlay addresses.
func InterfaceEndpoints(port uint16, overlay netip.Prefix) []netip.AddrPort {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil // the server-observed endpoint still works
	}
	var endpoints []netip.AddrPort
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || IsTunnel(i.Name) {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			prefix, err := netip.ParsePrefix(a.String())
			if err != nil {
				continue
			}
			endpoint := netip.AddrPortFrom(prefix.Addr().Unmap(), port)
			if wire.UsableEndpoint(endpoint) && !(overlay.IsValid() && overlay.Contains(endpoint.Addr())) {
				endpoints = append(endpoints, endpoint)
			}
		}
	}
	return endpoints
}

// ParseServerAddress validates a server endpoint without requiring working DNS.
func ParseServerAddress(address string) (string, uint16, error) {
	host, service, err := net.SplitHostPort(address)
	if err != nil {
		return "", 0, err
	}
	if host == "" || strings.ContainsAny(host, " /\\\t\r\n") {
		return "", 0, fmt.Errorf("invalid host in server address %q", address)
	}
	if strings.HasPrefix(address, "[") {
		if ip, err := netip.ParseAddr(host); err != nil || !ip.Is6() {
			return "", 0, fmt.Errorf("invalid IPv6 address %q", host)
		}
	}
	port, err := strconv.ParseUint(service, 10, 16)
	if err != nil || port == 0 {
		return "", 0, fmt.Errorf("invalid port in server address %q", address)
	}
	return host, uint16(port), nil
}

// ResolveServer looks up "host:port" and returns the first address of each
// address family, so that the server can observe both NAT mappings. The function lookup is
// like the method LookupNetIP of net.Resolver.
func ResolveServer(ctx context.Context, address string, lookup func(ctx context.Context, network, host string) ([]netip.Addr, error)) ([]netip.AddrPort, error) {
	host, port, err := ParseServerAddress(address)
	if err != nil {
		return nil, err
	}
	ips, err := lookup(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	var v4, v6 []netip.AddrPort
	for _, ip := range ips {
		endpoint := netip.AddrPortFrom(ip.Unmap(), port)
		if endpoint.Addr().Is4() && v4 == nil {
			v4 = append(v4, endpoint)
		} else if endpoint.Addr().Is6() && v6 == nil {
			v6 = append(v6, endpoint)
		}
	}
	return append(v4, v6...), nil
}
