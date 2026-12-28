package main

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Restrict the first adapter to a small set of integrated copper PCI
// controllers on a trusted bare-metal host. ARPHRD_ETHER alone includes
// virtual and wireless links. Pin the original sysfs object for this run.
func wiredProbe(read func(string) ([]byte, error), link func(string) (string, error), stat func(string) (os.FileInfo, error)) func(string) (wakePort, bool) {
	var first os.FileInfo
	return func(name string) (wakePort, bool) {
		var none wakePort
		if !wakeInterface.MatchString(name) || name == "lo" {
			return none, false
		}
		base := "/sys/class/net/" + name
		info, err := stat(base)
		if err != nil || info.Mode()&os.ModeSymlink == 0 || first != nil && !os.SameFile(first, info) {
			return none, false
		}
		field := func(key string) string {
			b, err := read(base + "/" + key)
			if err != nil {
				return ""
			}
			return strings.TrimSuffix(string(b), "\n")
		}
		isLink := func(key, want string) bool {
			s, err := link(base + "/" + key)
			return err == nil && filepath.Base(s) == want
		}
		for _, key := range []string{"master", "wireless", "phy80211", "device/physfn"} {
			if _, err := stat(base + "/" + key); !os.IsNotExist(err) {
				return none, false
			}
		}
		id := field("device/device")
		if !isLink("device/subsystem", "pci") || !isLink("device/driver", "e1000e") ||
			field("device/vendor") != "0x8086" || (id != "0x15b7" && id != "0x15b8") ||
			field("device/class") != "0x020000" || field("type") != "1" || field("addr_assign_type") != "0" ||
			field("carrier") != "1" || field("operstate") != "up" {
			return none, false
		}
		index := field("ifindex")
		i, err := strconv.ParseInt(index, 10, 32)
		mac := field("address")
		if err != nil || i <= 0 || field("iflink") != index || !individualMAC(mac) {
			return none, false
		}
		end, err := stat(base)
		if err != nil || !os.SameFile(info, end) {
			return none, false
		}
		first = info
		addr, _ := net.ParseMAC(mac)
		return wakePort{int(i), wakeMAC(addr)}, true
	}
}
