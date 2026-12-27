package underlay

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"syscall"

	"golang.org/x/sys/unix"
)

func routeSocket() (int, error) {
	return unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, unix.AF_UNSPEC)
}

func routeEvent(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	switch b[3] { // rtm_type follows length and version
	case unix.RTM_ADD, unix.RTM_DELETE, unix.RTM_CHANGE, unix.RTM_IFINFO, unix.RTM_NEWADDR, unix.RTM_DELADDR:
		return true
	}
	return false
}

func defaultRoutes() []string {
	data, err := syscall.RouteRIB(syscall.NET_RT_DUMP, 0)
	if err != nil {
		return nil
	}
	return parseRoutes(data)
}

// Darwin aligns route records on four bytes. Decode each header instead
// of casting a potentially unaligned slice to an RtMsghdr.
func parseRoutes(data []byte) []string {
	routes := []string{}
	for len(data) > 0 {
		var h syscall.RtMsghdr
		n, err := binary.Decode(data, binary.NativeEndian, &h)
		if err != nil || int(h.Msglen) < n || int(h.Msglen) > len(data) {
			return nil
		}
		body := data[n:h.Msglen]
		data = data[h.Msglen:]
		if h.Flags&unix.RTF_UP == 0 || h.Flags&unix.RTF_HOST != 0 {
			continue
		}
		addrs, err := syscall.ParseRoutingSockaddr(&syscall.RouteMessage{Header: h, Data: body})
		if err != nil || len(addrs) <= unix.RTAX_GATEWAY {
			continue
		}
		dst := routeIP(addrs[unix.RTAX_DST])
		if !dst.IsUnspecified() {
			continue
		}
		if len(addrs) > unix.RTAX_NETMASK {
			if mask := routeIP(addrs[unix.RTAX_NETMASK]); mask.IsValid() && !mask.IsUnspecified() {
				continue
			}
		}
		routes = append(routes, fmt.Sprint(h.Index, "/", dst, "/", routeIP(addrs[unix.RTAX_GATEWAY]), "/", h.Flags&unix.RTF_IFSCOPE))
	}
	return routes
}

func routeIP(addr syscall.Sockaddr) netip.Addr {
	switch a := addr.(type) {
	case *syscall.SockaddrInet4:
		return netip.AddrFrom4(a.Addr)
	case *syscall.SockaddrInet6:
		return netip.AddrFrom16(a.Addr)
	}
	return netip.Addr{}
}
