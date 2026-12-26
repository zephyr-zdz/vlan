package discovery

import (
	"errors"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

var getExtendedTCPTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

// listeners returns the IPv4 sockets only. The services of interest have one.
func listeners() ([]netip.AddrPort, error) {
	const basicListeners = 0 // TCP_TABLE_BASIC_LISTENER
	if err := getExtendedTCPTable.Find(); err != nil {
		return nil, err
	}
	table := make([]uint32, 1024)
	for range 5 { // the table can grow between two calls
		size := uint32(4 * len(table))
		result, _, _ := getExtendedTCPTable.Call(uintptr(unsafe.Pointer(&table[0])), uintptr(unsafe.Pointer(&size)),
			0, windows.AF_INET, basicListeners, 0)
		switch windows.Errno(result) {
		case windows.ERROR_SUCCESS:
			return parseTable(table), nil
		case windows.ERROR_INSUFFICIENT_BUFFER:
			table = make([]uint32, size/4+256)
		default:
			return nil, windows.Errno(result)
		}
	}
	return nil, errors.New("the table of open ports keeps growing")
}
