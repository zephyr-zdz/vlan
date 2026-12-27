package tunnel

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/userspace"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestGatewayIdentity(t *testing.T) {
	// n0 is the gateway, n1 is allowed, n2 is denied and n3 sends
	// TCP from n1's address under its own authenticated WireGuard key.
	var sim simnet.Network
	log := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	var running sync.WaitGroup
	t.Cleanup(func() { cancel(); running.Wait() })
	run := func(f func() error) {
		running.Go(func() {
			if err := f(); err != nil && ctx.Err() == nil {
				t.Error(err)
			}
		})
	}
	identity := func() *wire.Identity {
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	server := identity()
	ids := []*wire.Identity{identity(), identity(), identity(), identity()}
	cfg := coord.Config{Network: network}
	for i, id := range ids {
		cfg.Nodes = append(cfg.Nodes, coord.NodeConfig{Name: fmt.Sprint("n", i), PublicKey: id.Public(), IP: addr(fmt.Sprintf("10.77.0.%d", i+2))})
	}
	s, err := coord.New(server, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	// Out-of-band lease issued directly by this fixture's coordinator.
	// The gateway has no access to the issuing context's cancel function.
	live, revoke := context.WithTimeout(ctx, 25*time.Second)
	defer revoke()
	run(func() error {
		defer revoke()
		return s.Serve(live, sim.Host(serverAddr.Addr().String(), simnet.Open))
	})
	local := netip.AddrPortFrom(cfg.Nodes[0].IP, 631)
	allowed := ids[1].Public()
	g, err := (gatewayLease{live, cfg}).guard(ids[0].Public(), allowed, local)
	if err != nil {
		t.Fatal(err)
	}
	var admitted, served atomic.Int64
	pending := make(chan struct{})
	drained := make(chan struct{})
	active := make(chan struct{})
	handler := gatewayHandler{
		prepare: func(c context.Context, k wire.Key) error {
			if k != allowed {
				t.Error("wrong member")
				return net.ErrClosed
			}
			if admitted.Add(1) == 2 {
				close(pending)
				<-c.Done()
				return nil // even a late success cannot promote this session
			}
			return nil
		},
		serve: func(c context.Context, k wire.Key, conn net.Conn) {
			if served.Add(1) != 1 || k != allowed {
				t.Error("unexpected session")
				return
			}
			close(active)
			_, _ = io.Copy(conn, conn)
			close(drained)
		},
	}
	var nodes [4]*node.Node
	var clients [4]*userspace.Stack
	var encrypted [4]atomic.Int64
	ready, ended := make(chan struct{}), make(chan struct{})
	for i, id := range ids {
		var data *Tunnel
		if i != 0 {
			stack, err := userspace.New(MTU, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			clients[i] = stack
			data = New(id, stack, func(ip netip.Addr, network netip.Prefix) error {
				if i == 3 {
					ip = cfg.Nodes[1].IP
				}
				return stack.Configure(ip, network)
			}, log)
		}
		n, err := node.New(node.Config{Identity: id, ServerKey: server.Public(), Log: log,
			Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{serverAddr}, nil },
			LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil },
			OnTunnel: func(msg []byte, from node.Source) {
				if i != 0 {
					data.Deliver(msg, from)
					return
				}
				if len(msg) > 32 && msg[0] == 4 && from.Addr.Addr().Is4() {
					j := int(from.Addr.Addr().As4()[3]) - 1
					if j > 0 && j < len(encrypted) {
						encrypted[j].Add(1)
					}
					from = node.Source{Origin: allowed} // deliberately misleading for n2 and n3
				}
				g.bind.deliver(msg, from)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		nodes[i] = n
		conn := sim.Host(fmt.Sprintf("198.51.100.%d", i+1), simnet.Open)
		run(func() error { return n.Run(ctx, conn) })
		if i == 0 {
			run(func() error { defer close(ended); return g.run(id, n, handler, ready) })
		} else {
			run(func() error { return data.Run(ctx, n) })
		}
	}
	await := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("gateway transition timed out")
		}
	}
	await(ready)
	for _, n := range nodes {
		for len(n.Reachable()) < len(nodes)-1 {
			select {
			case <-time.After(20 * time.Millisecond):
			case <-live.Done():
				t.Fatal("mesh not ready")
			}
		}
	}
	for _, i := range []int{2, 3, 1} {
		to := local
		if i == 1 {
			to = netip.AddrPortFrom(local.Addr(), local.Port()+1)
		}
		dial, stop := context.WithTimeout(ctx, time.Second)
		c, err := clients[i].Dial(dial, to)
		stop()
		if err == nil {
			c.Close()
			t.Fatal("denied connection succeeded")
		}
		if encrypted[i].Load() == 0 || g.injected.Load() != 0 || admitted.Load() != 0 {
			t.Fatalf("n%d: expected encrypted data and no injection or admission", i)
		}
	}
	open := func() net.Conn {
		t.Helper()
		c, err := clients[1].Dial(ctx, local)
		if err != nil {
			t.Fatal(err)
		}
		return c.(net.Conn)
	}
	a := open()
	defer a.Close()
	await(active)
	a.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := a.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	var reply [2]byte
	if _, err := io.ReadFull(a, reply[:]); err != nil || string(reply[:]) != "ok" {
		t.Fatal("no authenticated echo")
	}
	b := open()
	defer b.Close()
	await(pending)
	// Drop the coordinator's Goodbye. Existing node membership is still
	// cached at the gateway when the test authority withdraws the grant.
	sim.SetDrop(func(a, b netip.AddrPort) bool { return a == serverAddr || b == serverAddr })
	if !g.valid() {
		t.Fatal("lease expired before revocation")
	}
	revoke()
	await(drained)
	await(ended)
	_, _, known := nodes[0].Members()
	if known[allowed] != g.peer || served.Load() != 1 || admitted.Load() != 2 || g.valid() {
		t.Fatal("revoked generation remained active")
	}
}

func TestGatewayRoster(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local := netip.MustParseAddrPort("10.77.0.2:631")
		self := coord.NodeConfig{Name: "gateway", IP: local.Addr(), PublicKey: wire.Key{1}}
		a := coord.NodeConfig{Name: "client", IP: addr("10.77.0.3"), PublicKey: wire.Key{2}}
		b := a
		b.PublicKey[31] = 1 // same name, IP and eight-byte Registered prefix
		live, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		roster := func(nodes ...coord.NodeConfig) gatewayLease {
			return gatewayLease{live, coord.Config{Network: network, Nodes: nodes}}
		}
		cached := roster(self, a)
		cached.live = nil
		unbounded := roster(self, a)
		unbounded.live = context.Background()
		duplicateKey := a
		duplicateKey.IP = addr("10.77.0.4")
		for name, l := range map[string]gatewayLease{
			"no authority": cached, "no expiry": unbounded, "missing self": roster(a),
			"missing peer": roster(self), "replacement": roster(self, b),
			"ambiguous IP": roster(self, a, b), "ambiguous key": roster(self, a, duplicateKey),
		} {
			if _, err := l.guard(self.PublicKey, a.PublicKey, local); err == nil {
				t.Fatalf("accepted %s", name)
			}
		}
		lease := roster(self, a)
		old, err := lease.guard(self.PublicKey, a.PublicKey, local)
		if err != nil {
			t.Fatal(err)
		}
		lease.roster.Nodes[1] = b
		if old.peers[a.PublicKey] != a.IP || old.peers[b.PublicKey].IsValid() {
			t.Fatal("changed a frozen mapping")
		}
		time.Sleep(time.Minute)
		if old.valid() {
			t.Fatal("old grant still live during outage")
		}
		if _, err := lease.guard(self.PublicKey, b.PublicKey, local); err == nil {
			t.Fatal("expired grant accepted")
		}

		// Same address and port, newly approved key. A delayed plaintext
		// packet addressed to the old stack must die with that stack.
		live, cancelNew := context.WithTimeout(t.Context(), time.Minute)
		defer cancelNew()
		fresh, err := roster(self, b).guard(self.PublicKey, b.PublicKey, local)
		if err != nil || fresh.key != b.PublicKey || !fresh.valid() {
			t.Fatal("new generation rejected")
		}
		packet := make([]byte, 40)
		packet[0], packet[9] = 0x45, 6
		binary.BigEndian.PutUint16(packet[2:], 40)
		copy(packet[12:], a.IP.AsSlice())
		copy(packet[16:], local.Addr().AsSlice())
		binary.BigEndian.PutUint16(packet[22:], local.Port())
		if old.bind == fresh.bind || old.bind.inbox == fresh.bind.inbox {
			t.Fatal("inherited queued WireGuard messages")
		}
		for _, g := range []*memberGuard{old, fresh} {
			d := gatewayIngress{newFakeTUN(), g}
			if _, err := d.Write([][]byte{packet}, 0); err != nil {
				t.Fatal(err)
			}
		}
		if old.injected.Load() != 0 || fresh.injected.Load() != 1 {
			t.Fatal("wrong generation accepted packet")
		}
	})
}
