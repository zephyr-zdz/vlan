package discovery

import (
	"errors"
	"io/fs"
	"net/netip"
	"os"
)

func listeners() ([]netip.AddrPort, error) {
	var open []netip.AddrPort
	for _, file := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) && file == "/proc/net/tcp6" {
			continue // IPv6 is off
		} else if err != nil {
			return nil, err
		}
		open = append(open, parseProc(string(data))...)
	}
	return open, nil
}
