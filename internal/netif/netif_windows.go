package netif

import (
	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/tun"
)

func init() {
	tun.WintunTunnelType = "vlan"
	// A fixed ID lets Windows recognize the network, and keep its firewall
	// profile, each time the adapter is created.
	tun.WintunStaticRequestedGUID = &windows.GUID{
		Data1: 0x6d2f3a51, Data2: 0x8c04, Data3: 0x4e7b,
		Data4: [8]byte{0x9a, 0x1e, 0x57, 0xc3, 0x20, 0xb8, 0x64, 0xf9},
	}
}
