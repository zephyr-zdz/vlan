package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/upnp"
)

// The default decoder accepts repeated, case-folded fields and silently
// ignores null booleans. Neither may erase a router opt-out.
func (c *nodeConfig) UnmarshalJSON(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return errors.New("expected a node configuration object")
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		var raw json.RawMessage
		if err = d.Decode(&raw); err != nil {
			return err
		}
		for _, name := range []string{"no_upnp", "router_protocols"} {
			if strings.EqualFold(key.(string), name) {
				if key != name || seen[name] || string(raw) == "null" {
					return errors.New(name + ": use the exact field once with a non-null value")
				}
				seen[name] = true
			}
		}
	}
	type plain nodeConfig
	d = json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode((*plain)(c)); err != nil {
		return err
	}
	return c.checkRouter()
}

func (c nodeConfig) checkRouter() error {
	p := c.RouterProtocols
	if len(p) == 0 {
		return nil
	}
	if c.NoUPnP {
		return errors.New("no_upnp disables all mapping and conflicts with router_protocols")
	}
	if len(p) == 1 && p[0] == "upnp" {
		return nil
	}
	for i, name := range p {
		if (name != "pcp" && name != "nat-pmp") || slices.Contains(p[:i], name) {
			return errors.New("router_protocols: select upnp alone or a unique ordered list of pcp and nat-pmp")
		}
	}
	return nil
}

func routerFlag(flags *flag.FlagSet) *[]string {
	var order []string
	flags.Func("router-protocols", " use `LIST` of pcp,nat-pmp (Linux), upnp alone, or off", func(value string) error {
		if order != nil {
			return errors.New("specify router-protocols only once")
		}
		if value == "off" {
			order = []string{}
		} else {
			order = strings.Split(value, ",")
		}
		return (nodeConfig{RouterProtocols: order}).checkRouter()
	})
	return &order
}

func (c *nodeConfig) selectRouter(order []string) error {
	if order != nil {
		if len(order) > 0 && c.RouterProtocols != nil && !slices.Equal(c.RouterProtocols, order) {
			return errors.New("-router-protocols conflicts with configured router_protocols")
		}
		c.RouterProtocols = order
	}
	return c.checkRouter()
}

func (c nodeConfig) router(bound netip.AddrPort, local func() []netip.AddrPort, snapshot func() upnp.LAN, opened func(netip.AddrPort), log *slog.Logger) (*upnp.Keeper, error) {
	if err := c.checkRouter(); err != nil {
		return nil, err
	}
	if c.NoUPnP || (c.RouterProtocols != nil && len(c.RouterProtocols) == 0) {
		return nil, nil
	}
	if c.RouterProtocols == nil || c.RouterProtocols[0] == "upnp" {
		return &upnp.Keeper{Port: bound.Port(), Local: local, Opened: opened, Log: log}, nil
	}
	return upnp.NewLeaseKeeper(bound.Port(), c.NoUPnP, c.RouterProtocols, snapshot, opened, log)
}

// No SSDP, HTTP or probing. The backend validates the complete route
// table again, including the on-link private gateway and unique default.
func routerLAN(bound netip.Addr, own string, overlay netip.Prefix) upnp.LAN {
	if runtime.GOOS != "linux" {
		return upnp.LAN{}
	}
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return upnp.LAN{}
	}
	return selectLAN(string(data), bound, own, overlay, func(name string) (net.Flags, []net.Addr, error) {
		nic, err := net.InterfaceByName(name)
		if err != nil {
			return 0, nil, err
		}
		// Exclude software links even when their names look physical.
		if _, err := os.Stat("/sys/class/net/" + nic.Name + "/device"); err != nil {
			return 0, nil, err
		}
		addrs, err := nic.Addrs()
		return nic.Flags, addrs, err
	})
}

func selectLAN(routes string, bound netip.Addr, own string, overlay netip.Prefix, lookup func(string) (net.Flags, []net.Addr, error)) upnp.LAN {
	var device string
	for line := range strings.Lines(routes) {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == "00000000" {
			if device != "" || len(f) < 8 || f[7] != "00000000" {
				return upnp.LAN{}
			}
			device = f[0]
		}
	}
	if !bound.IsValid() || device == "" || device == own || device == "lo" || node.IsTunnel(device) {
		return upnp.LAN{}
	}
	flags, addrs, err := lookup(device)
	if err != nil || flags&net.FlagUp == 0 || flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
		return upnp.LAN{}
	}
	var local netip.Prefix
	for _, addr := range addrs {
		p, err := netip.ParsePrefix(addr.String())
		if err != nil {
			return upnp.LAN{}
		}
		if !p.Addr().Is4() {
			continue
		}
		if local.IsValid() || !p.Addr().IsPrivate() || overlay.Overlaps(p) || (!bound.IsUnspecified() && bound.Unmap() != p.Addr()) {
			return upnp.LAN{}
		}
		local = p
	}
	if !local.IsValid() {
		return upnp.LAN{}
	}
	lan := upnp.LAN{Device: device, Local: local, Routes: routes}
	if !lan.OnLink() {
		return upnp.LAN{}
	}
	return lan
}
