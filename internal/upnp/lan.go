package upnp

import (
	"encoding/binary"
	"strconv"
	"strings"
)

// OnLink requires a direct route covering the gateway on the selected
// device. Fail closed on competing routes, including VPN overrides.
func (s LAN) OnLink() bool {
	path, ok := (pmpNetwork{device: s.Device, local: s.Local, routes: s.Routes}).path()
	if !ok {
		return false
	}
	b := path.gateway.As4()
	ip := uint64(binary.NativeEndian.Uint32(b[:]))
	direct := false
	for line := range strings.Lines(s.Routes) {
		f := strings.Fields(line)
		if len(f) == 0 || (len(f) > 1 && f[0] == "Iface" && f[1] == "Destination") {
			continue
		}
		if len(f) < 8 {
			return false
		}
		dest, e1 := strconv.ParseUint(f[1], 16, 32)
		mask, e2 := strconv.ParseUint(f[7], 16, 32)
		if e1 != nil || e2 != nil {
			return false
		}
		if mask == 0 || ip&mask != dest {
			continue
		}
		if f[0] != s.Device || f[2] != "00000000" || f[3] != "0001" {
			return false
		}
		direct = true
	}
	return direct
}
