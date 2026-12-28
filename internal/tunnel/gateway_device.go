package tunnel

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"os"
	"sync/atomic"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const gatewayTotal = 12

type gateway struct {
	running atomic.Bool
	current atomic.Pointer[gatewayDevice]
}

func (g *gateway) deliver(message []byte, from node.Source) {
	if d := g.current.Load(); d != nil {
		d.bind.deliver(message, from)
	}
}

// The only writer publishes a fresh map for every snapshot.
type members map[wire.Key]*memberGuard

func (g *gateway) run(ctx context.Context, id *wire.Identity, n *node.Node, allowed []wire.Key, local netip.AddrPort, h gatewayHandler) error {
	if !n.GatewayFor(id.Public(), allowed...) || !local.Addr().Is4() || !wire.UsableEndpoint(local) ||
		wire.CheckNetwork(h.network) != nil || !h.network.Contains(local.Addr()) ||
		local.Addr() == h.network.Addr() || local.Addr() == wire.Broadcast(h.network) || h.prepare == nil || h.serve == nil {
		return errors.New("invalid exclusive gateway configuration")
	}
	return g.serve(ctx, id, n, h, func(old members) members {
		next := members{}
		seen := map[netip.Addr]bool{}
		for _, a := range n.GatewayGrants() {
			if a.Local != local.Addr() || a.Network != h.network || !a.Valid() {
				continue
			}
			if seen[a.IP] || next[a.Key] != nil {
				return nil
			}
			seen[a.IP] = true
			if m := old[a.Key]; m != nil && m.done == a.Done {
				next[a.Key] = m
			} else {
				next[a.Key] = &memberGuard{
					ctx: ctx, live: a.Valid, done: a.Done, local: local, network: a.Network,
					peer: a.IP, key: a.Key, peers: map[wire.Key]netip.Addr{a.Key: a.IP},
				}
			}
		}
		return next
	})
}

// One writer reconciles complete snapshots. Never reassign a key or /32
// within a device, even after a gap with no grant. Keep unaffected TCP
// stacks across a transport restart, without overlapping private keys.
func (g *gateway) serve(ctx context.Context, id *wire.Identity, n *node.Node, h gatewayHandler, snapshot func(members) members) error {
	if !g.running.CompareAndSwap(false, true) {
		return errDeviceBusy
	}
	defer g.running.Store(false)
	if _, busy := devices.LoadOrStore(id.Public(), g); busy {
		return errDeviceBusy
	}
	defer devices.Delete(id.Public())
	replies := make(chan reply)
	total := make(chan struct{}, gatewayTotal)
	failed := make(chan error, 1)
	active := members{}
	var d *gatewayDevice
	closeDevice := func() {
		if d != nil {
			g.current.Store(nil)
			d.wg.Close()
			d = nil
		}
	}
	defer func() {
		closeDevice()
		for _, m := range active {
			m.stop()
		}
	}()
	for ctx.Err() == nil {
		next := snapshot(active)
		for k, m := range active {
			if next[k] != m {
				m.stop()
				delete(active, k)
			}
		}
		if d != nil && (len(next) == 0 || d.reuses(next)) {
			closeDevice()
		}
		for k, m := range next {
			if active[k] == nil {
				if err := m.start(h, replies, total, failed); err != nil {
					return err
				}
				active[k] = m
			}
		}
		var stopped <-chan struct{}
		if len(next) > 0 {
			if d == nil {
				d = &gatewayDevice{
					bind: newBind(), replies: replies, events: make(chan tun.Event),
					closed: make(chan struct{}), used: map[wire.Key]netip.Addr{},
				}
				d.bind.node = n
				d.wg = device.NewDevice(d, gatewayBind{d.bind, d}, device.NewLogger(device.LogLevelSilent, ""))
				d.wg.DisableSomeRoamingForBrokenMobileSemantics()
				if err := d.wg.IpcSet("private_key=" + hex.EncodeToString(id.PrivateBytes()) + "\n"); err != nil {
					return errors.New("configure gateway device")
				}
				if err := d.wg.Up(); err != nil {
					return err
				}
			}
			g.current.Store(d)
			if err := d.configure(next); err != nil {
				return err
			}
			stopped = d.wg.Wait()
		}
		select {
		case <-ctx.Done():
		case <-n.GatewayChanged():
		case <-stopped:
			return errors.New("gateway device stopped")
		case err := <-failed:
			return err
		}
	}
	return nil
}

type reply struct {
	member *memberGuard
	packet []byte
}

// Each published table is immutable. used is owner-only and bounded by
// the configured allowlist. Retired entries cannot receive or send.
type gatewayDevice struct {
	wg      *device.Device
	bind    *bind
	routes  atomic.Pointer[members]
	used    map[wire.Key]netip.Addr
	peers   map[wire.Key]netip.Addr
	replies <-chan reply
	events  chan tun.Event
	closed  chan struct{}
}

func (d *gatewayDevice) reuses(next members) bool {
	for k, m := range next {
		if d.table()[k] == m {
			continue
		}
		for key, ip := range d.used {
			if key == k || ip == m.peer {
				return true
			}
		}
	}
	return false
}

func (d *gatewayDevice) configure(next members) error {
	peers := map[wire.Key]netip.Addr{}
	for _, m := range next {
		for key, ip := range m.peers {
			peers[key] = ip
		}
	}
	d.routes.Store(&next)
	if delta := peerChanges(d.peers, peers); delta != "" {
		if err := d.wg.IpcSet(delta); err != nil {
			return errors.New("configure gateway peers")
		}
	}
	d.peers = peers
	for k, m := range next {
		if !d.used[k].IsValid() {
			d.used[k] = m.peer
			if p := d.wg.LookupPeer(device.NoisePublicKey(k)); p != nil {
				_ = p.SendHandshakeInitiation(false)
			}
		}
	}
	return nil
}

func (d *gatewayDevice) table() members {
	if t := d.routes.Load(); t != nil {
		return *t
	}
	return nil
}

type gatewayBind struct {
	*bind
	d *gatewayDevice
}

func (b gatewayBind) Send(messages [][]byte, to conn.Endpoint) error {
	if e, ok := to.(endpoint); ok {
		for _, m := range b.d.table() {
			if m.peers[e.Origin].IsValid() && m.valid() {
				return b.bind.Send(messages, to)
			}
		}
	}
	return net.ErrClosed
}

// WireGuard validates AllowedIPs before Write. Dispatch only to the
// original stack of the unique authenticated source.
func (d *gatewayDevice) Write(bufs [][]byte, offset int) (int, error) {
	for i, b := range bufs {
		if offset < 0 || len(b) < 20 || offset > len(b)-20 {
			continue
		}
		src := source(b[offset:])
		for _, m := range d.table() {
			if m.peer == src {
				ingress := gatewayIngress{m.dev, m}
				if _, err := ingress.Write([][]byte{b}, offset); err != nil && m.valid() {
					return i, err
				}
				break
			}
		}
	}
	return len(bufs), nil
}

func (d *gatewayDevice) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	for {
		select {
		case <-d.closed:
			return 0, net.ErrClosed
		case r := <-d.replies:
			if d.table()[r.member.key] == r.member && r.member.valid() && validIPv4(r.packet) && destination(r.packet) == r.member.peer {
				sizes[0] = copy(bufs[0][offset:], r.packet)
				return 1, nil
			}
		}
	}
}

func (d *gatewayDevice) File() *os.File           { return nil }
func (d *gatewayDevice) MTU() (int, error)        { return MTU, nil }
func (d *gatewayDevice) Name() (string, error)    { return "", nil }
func (d *gatewayDevice) BatchSize() int           { return 1 }
func (d *gatewayDevice) Events() <-chan tun.Event { return d.events }
func (d *gatewayDevice) Close() error             { close(d.closed); close(d.events); return nil }
