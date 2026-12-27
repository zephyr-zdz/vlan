package underlay

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Read both families in one call. Include the per-family metrics, since
// the preferred adapter can change without losing either gateway.
func observeNetwork(own string) snapshot {
	size := uint32(15 << 10)
	for range 3 {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, windows.GAA_FLAG_INCLUDE_GATEWAYS, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW && size > uint32(len(buf)) {
			continue
		}
		s := snapshot{links: []string{}, routes: []string{}}
		if err == windows.ERROR_NO_DATA {
			return s
		}
		if err != nil {
			return snapshot{}
		}
		for a := first; a != nil; a = a.Next {
			if a.OperStatus != windows.IfOperStatusUp || a.IfType == windows.IF_TYPE_SOFTWARE_LOOPBACK {
				continue
			}
			if a.IfType != windows.IF_TYPE_TUNNEL && watchLink(windows.UTF16PtrToString(a.FriendlyName), own) {
				for u := a.FirstUnicastAddress; u != nil; u = u.Next {
					s.links = addLink(s.links, fmt.Sprint(a.Luid), u.Address.IP(), int(u.OnLinkPrefixLength))
				}
			}
			for g := a.FirstGatewayAddress; g != nil; g = g.Next {
				ip := g.Address.IP()
				metric := a.Ipv4Metric
				if ip.To4() == nil {
					metric = a.Ipv6Metric
				}
				s.routes = append(s.routes, fmt.Sprint(a.Luid, "/", ip, "/", metric))
			}
		}
		return s
	}
	return snapshot{}
}

func listen(chan<- struct{}) func() { return func() {} }
