package discovery

import (
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// These read the lists of open ports of Linux and Windows. They are here together so
// that their tests run everywhere.

// offered returns the ports of the services that can be reached at the virtual IP.
func offered(open []netip.AddrPort, ip netip.Addr) []uint16 {
	var ports []uint16
	for _, s := range Services {
		if slices.ContainsFunc(open, func(a netip.AddrPort) bool {
			return a.Port() == s.Port && (a.Addr().IsUnspecified() || a.Addr().Unmap() == ip)
		}) {
			ports = append(ports, s.Port)
		}
	}
	return ports
}

// parseProc reads the Linux kernel's table of sockets. It has addresses as words in the byte
// order of the machine. The table does not tell which IPv6 sockets accept IPv4 as well;
// most do.
func parseProc(table string) []netip.AddrPort {
	const listening = "0A"
	var open []netip.AddrPort
	for line := range strings.Lines(table) {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[3] != listening {
			continue
		}
		address, portText, _ := strings.Cut(fields[1], ":")
		data, err := hex.DecodeString(address)
		port, portErr := strconv.ParseUint(portText, 16, 16)
		if err != nil || portErr != nil || len(data)%4 != 0 {
			continue
		}
		for i := 0; i < len(data); i += 4 {
			binary.NativeEndian.PutUint32(data[i:], binary.BigEndian.Uint32(data[i:]))
		}
		if ip, ok := netip.AddrFromSlice(data); ok {
			open = append(open, netip.AddrPortFrom(ip, uint16(port)))
		}
	}
	return open
}

// parseTable reads a MIB_TCPTABLE: the number of rows, and then for each one the state
// and the local and remote address and port. Addresses and ports are in network order.
func parseTable(table []uint32) []netip.AddrPort {
	const columns = 5
	var open []netip.AddrPort
	for rows := table[1:]; len(rows) >= columns && len(open) < int(table[0]); rows = rows[columns:] {
		var ip, port [4]byte
		binary.LittleEndian.PutUint32(ip[:], rows[1])
		binary.LittleEndian.PutUint32(port[:], rows[2])
		open = append(open, netip.AddrPortFrom(netip.AddrFrom4(ip), binary.BigEndian.Uint16(port[:2])))
	}
	return open
}
