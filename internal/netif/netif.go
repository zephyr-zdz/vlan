// Package netif creates the virtual network interface and assigns its address with
// the tools of the operating system.
package netif

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.zx2c4.com/wireguard/tun"
)

// interfaceName is used on Linux and Windows. macOS only allows utun devices, which
// it numbers itself. Package node recognizes both names as tunnels.
const interfaceName = "vlan-net"

// Create creates the virtual interface. It needs root or administrator rights.
func Create(mtu int) (tun.Device, error) {
	name := interfaceName
	if runtime.GOOS == "darwin" {
		name = "utun"
	}
	device, err := tun.CreateTUN(name, mtu)
	if err != nil {
		return nil, fmt.Errorf("create the virtual interface: %w (this needs root or administrator rights; "+
			"set userspace or no_interface to run without one)", err)
	}
	return device, nil
}

// Config describes how to set up an interface.
type Config struct {
	Name    string
	IP      netip.Addr
	Network netip.Prefix
	MTU     int
	// CaptureBroadcast sends general broadcasts and multicasts, which belong to no
	// particular interface, to this one instead of the physical network.
	CaptureBroadcast bool
}

// Configure assigns the address and the route to the virtual network.
func Configure(c Config) error {
	if err := checkOverlap(c); err != nil {
		return err
	}
	list, err := commands(runtime.GOOS, c)
	if err != nil {
		return err
	}
	for _, args := range list {
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// commands returns the commands that set up the interface. The operating system
// undoes all of it when the interface disappears.
func commands(goos string, c Config) ([][]string, error) {
	mtu := strconv.Itoa(c.MTU)
	mask := net.IP(net.CIDRMask(c.Network.Bits(), 32)).String()
	ip, network := c.IP.String(), c.Network.String()
	switch goos {
	case "linux":
		list := [][]string{
			{"ip", "address", "replace", fmt.Sprintf("%s/%d", ip, c.Network.Bits()), "dev", c.Name},
			{"ip", "link", "set", "dev", c.Name, "mtu", mtu, "up"},
		}
		if c.CaptureBroadcast {
			list = append(list,
				[]string{"ip", "route", "replace", "255.255.255.255/32", "dev", c.Name, "src", ip},
				[]string{"ip", "route", "replace", "224.0.0.0/4", "dev", c.Name, "src", ip})
		}
		return list, nil
	case "darwin":
		if c.CaptureBroadcast {
			return nil, fmt.Errorf("capture_broadcast is not supported on macOS")
		}
		return [][]string{
			{"/sbin/ifconfig", c.Name, "inet", ip, ip, "netmask", mask, "mtu", mtu, "up"},
			{"/sbin/route", "-q", "-n", "add", "-inet", "-net", network, "-interface", c.Name},
		}, nil
	case "windows":
		netsh := filepath.Join(os.Getenv("SystemRoot"), "System32", "netsh.exe")
		list := [][]string{
			{netsh, "interface", "ipv4", "set", "address", "name=" + c.Name, "source=static",
				"address=" + ip, "mask=" + mask, "gateway=none", "store=active"},
			{netsh, "interface", "ipv4", "set", "subinterface", c.Name, "mtu=" + mtu, "store=active"},
		}
		if c.CaptureBroadcast {
			// Windows sends general broadcasts to the interface with the lowest metric.
			list = append(list, []string{netsh, "interface", "ipv4", "set", "interface", c.Name, "metric=1", "store=active"})
		}
		return list, nil
	}
	return nil, fmt.Errorf("unsupported operating system %s", goos)
}

// checkOverlap refuses a virtual network that would hide a network in use.
func checkOverlap(c Config) error {
	interfaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, i := range interfaces {
		if i.Name == c.Name || i.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			return err
		}
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Overlaps(c.Network) {
				return fmt.Errorf("the virtual network %v overlaps %v on interface %s; choose another one", c.Network, p.Masked(), i.Name)
			}
		}
	}
	return nil
}
