// Package tunnel carries IP packets between a TUN device and the peers of a node,
// encrypted by WireGuard. See docs/design.md, section 5.
package tunnel

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"

	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// MTU is the default for the virtual interface. At this size a full packet grows
// by up to 196 bytes: 20 for a broadcast wrapper, 12 of padding, 32 for WireGuard,
// 84 for a relay and 48 for UDP over IPv6. The result fits PPPoE (1492).
const MTU = 1280

// Tunnel connects one TUN device to one node.
type Tunnel struct {
	id        *wire.Identity
	device    tun.Device
	configure func(ip netip.Addr, network netip.Prefix) error
	log       *slog.Logger
	bind      *bind
}

// New returns a tunnel for the device, which Run closes. Configure is called once
// with the address that the server assigns.
func New(id *wire.Identity, device tun.Device, configure func(netip.Addr, netip.Prefix) error, log *slog.Logger) *Tunnel {
	return &Tunnel{id: id, device: device, configure: configure, log: log, bind: newBind()}
}

// Deliver accepts a WireGuard message; use it as node.Config.OnTunnel.
func (t *Tunnel) Deliver(message []byte, from node.Source) { t.bind.deliver(message, from) }

// Both tunnel modes reserve the public identity until device shutdown.
var devices sync.Map

var errDeviceBusy = errors.New("a WireGuard device already owns this identity")

// Run operates the tunnel until ctx is cancelled.
func (t *Tunnel) Run(ctx context.Context, n *node.Node) error {
	if owner, busy := devices.LoadOrStore(t.id.Public(), t); busy {
		if owner != t {
			t.device.Close()
		}
		return errDeviceBusy
	}
	defer devices.Delete(t.id.Public())
	t.bind.node = n
	lan := newLAN(t.device, n.Reachable)
	wg := device.NewDevice(lan, t.bind, &device.Logger{
		Verbosef: func(format string, args ...any) { t.log.Debug("wireguard: " + fmt.Sprintf(format, args...)) },
		Errorf:   func(format string, args ...any) { t.log.Error("wireguard: " + fmt.Sprintf(format, args...)) },
	})
	defer wg.Close()
	// The node chooses the paths, so WireGuard must keep the endpoints it is given.
	// This has to come before any peer is added.
	wg.DisableSomeRoamingForBrokenMobileSemantics()
	if err := wg.IpcSet("private_key=" + hex.EncodeToString(t.id.PrivateBytes()) + "\n"); err != nil {
		return fmt.Errorf("configure wireguard: %w", err)
	}

	var self netip.Addr
	var network netip.Prefix
	known := map[wire.Key]netip.Addr{}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-wg.Wait():
			return errors.New("the virtual interface was closed")
		case <-n.Changed():
		}
		ip, prefix, peers := n.Members()
		if !ip.IsValid() {
			continue
		}
		if !self.IsValid() {
			if err := t.configure(ip, prefix); err != nil {
				return fmt.Errorf("configure the virtual interface: %w", err)
			}
			self, network = ip, prefix
			lan.address.Store(newAddress(ip, prefix))
			if err := wg.Up(); err != nil {
				return fmt.Errorf("start wireguard: %w", err)
			}
			t.log.Info("virtual interface ready", "ip", ip, "network", prefix)
		} else if ip != self || prefix != network {
			return fmt.Errorf("the server changed the address from %v to %v in %v; restart the node", self, ip, prefix)
		}
		if changes := peerChanges(known, peers); changes != "" {
			if err := wg.IpcSet(changes); err != nil {
				return fmt.Errorf("configure wireguard peers: %w", err)
			}
			known = peers
		}
	}
}

// peerChanges returns the WireGuard configuration that leads from one set of peers
// to another. Removed peers come first, because a new one may take over the address.
func peerChanges(from, to map[wire.Key]netip.Addr) string {
	var b strings.Builder
	for key := range from {
		if _, ok := to[key]; !ok {
			fmt.Fprintf(&b, "public_key=%x\nremove=true\n", key[:])
		}
	}
	for key, ip := range to {
		if from[key] != ip {
			fmt.Fprintf(&b, "public_key=%x\nendpoint=%v\nreplace_allowed_ips=true\nallowed_ip=%v/32\n", key[:], key, ip)
		}
	}
	return b.String()
}
