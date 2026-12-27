package underlay

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func routeSocket() (int, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return -1, err
	}
	err = unix.Bind(fd, &unix.SockaddrNetlink{
		Family: unix.AF_NETLINK,
		Groups: unix.RTMGRP_LINK | unix.RTMGRP_IPV4_IFADDR | unix.RTMGRP_IPV6_IFADDR |
			unix.RTMGRP_IPV4_ROUTE | unix.RTMGRP_IPV6_ROUTE,
	})
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func routeEvent(b []byte) bool {
	return len(b) > 0 // the socket subscribes only to address, link and route groups
}

func defaultRoutes() []string {
	ipv4, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return nil
	}
	ipv6, err := os.ReadFile("/proc/net/ipv6_route")
	if err != nil && !os.IsNotExist(err) {
		return nil
	}
	return parseRoutes(string(ipv4), string(ipv6))
}

// Include next hop, interface, flags and metric. Use counts and reference
// counts can change with every packet.
func parseRoutes(ipv4, ipv6 string) []string {
	routes := []string{}
	for line := range strings.Lines(ipv4) {
		f := strings.Fields(line)
		if len(f) >= 8 && f[1] == "00000000" && f[7] == "00000000" {
			routes = append(routes, strings.Join([]string{"4", f[0], f[2], f[3], f[6]}, "/"))
		}
	}
	for line := range strings.Lines(ipv6) {
		f := strings.Fields(line)
		if len(f) == 10 && f[1] == "00" && f[9] != "lo" {
			routes = append(routes, strings.Join([]string{"6", f[9], f[4], f[8], f[5]}, "/"))
		}
	}
	return routes
}
