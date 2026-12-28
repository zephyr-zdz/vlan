package tunnel

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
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

func TestGatewayIdentity(t *testing.T) { testGatewayIdentity(t, 0, nil) }
func TestGatewayLeases(t *testing.T)   { testGatewayIdentity(t, 1, nil) }

func TestGatewayAllowlist(t *testing.T) { testGatewayIdentity(t, 2, nil) }

func testGatewayIdentity(t *testing.T, count int, fixed *targetTest) {
	real := count > 0
	// n0 is the gateway, n1 is allowed, n2 needs a second grant and n3 sends
	// TCP from n1's address under its own authenticated WireGuard key.
	var sim simnet.Network
	log := slog.New(slog.DiscardHandler)
	limit := 60 * time.Second
	if count == 2 {
		limit = 95 * time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), limit)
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
	allowed := ids[1].Public()
	policy := []wire.Key{allowed}
	if count == 2 {
		policy = append(policy, ids[2].Public())
	}
	if real {
		cfg.GatewayTargets = map[wire.Key][]wire.Key{ids[0].Public(): policy}
	}
	s, err := coord.New(server, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	// Only the original multi-peer proof uses the fixture lifetime as
	// its authority. The other cases use grants from the network.
	duration := 25 * time.Second
	if real {
		duration = limit - 5*time.Second
	}
	live, revoke := context.WithTimeout(ctx, duration)
	defer revoke()
	run(func() error {
		defer revoke()
		return s.Serve(live, sim.Host(serverAddr.Addr().String(), simnet.Open))
	})
	local := netip.AddrPortFrom(cfg.Nodes[0].IP, 631)
	var owner gateway
	var g *memberGuard
	if !real {
		g, err = (gatewayLease{live, cfg}).guard(ids[0].Public(), allowed, local)
		if err != nil {
			t.Fatal(err)
		}
	}
	var admitted, served atomic.Int64
	var recovered atomic.Bool
	resumed := make(chan struct{}, gatewaySlots)
	pending := make(chan struct{})
	drained := make(chan struct{})
	active := make(chan struct{})
	handler := gatewayHandler{network: network,
		prepare: func(c context.Context, k wire.Key) (net.Conn, error) {
			if k != allowed {
				t.Error("wrong member")
				return nil, net.ErrClosed
			}
			if admitted.Add(1) == 2 {
				close(pending)
				<-c.Done()
				return nil, nil // even a late success cannot promote this session
			}
			return nil, nil
		},
		serve: func(c context.Context, k wire.Key, conn, _ *guardedConn) {
			if recovered.Load() {
				resumed <- struct{}{}
				_, _ = io.Copy(conn, conn)
				return
			}
			if served.Add(1) != 1 || k != allowed {
				t.Error("unexpected session")
				return
			}
			close(active)
			_, _ = io.Copy(conn, conn)
			close(drained)
		},
	}
	var multi allowlistTest
	if fixed != nil {
		handler = fixed.handler(t)
	} else if count == 2 {
		handler = multi.handler(t, policy)
	}
	var nodes [4]*node.Node
	var clients [4]*userspace.Stack
	var encrypted, attempts [4]atomic.Int64
	captured := make(chan []byte, 1)
	setup := make(chan struct{}, 3)
	ended := make(chan struct{})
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
				err := stack.Configure(ip, network)
				if err == nil {
					setup <- struct{}{}
				}
				return err
			}, log)
		}
		var keys []wire.Key
		if real && i == 0 {
			keys = policy
		}
		n, err := node.New(node.Config{GatewayKeys: keys, Identity: id, ServerKey: server.Public(), Log: log,
			Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{serverAddr}, nil },
			LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil },
			OnTunnel: func(msg []byte, from node.Source) {
				if i != 0 {
					data.Deliver(msg, from)
					return
				}
				if len(msg) > 32 && from.Addr.Addr().Is4() {
					j := int(from.Addr.Addr().As4()[3]) - 1
					if j > 0 && j < len(encrypted) {
						attempts[j].Add(1)
						if msg[0] == 4 {
							encrypted[j].Add(1)
							if real && j == 1 && served.Load() > 0 {
								select {
								case captured <- append([]byte(nil), msg...):
								default:
								}
							}
						}
					}
					if msg[0] == 4 {
						from = node.Source{Origin: allowed}
					} // deliberately misleading for n2 and n3
				}
				owner.deliver(msg, from)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		nodes[i] = n
		conn := sim.Host(fmt.Sprintf("198.51.100.%d", i+1), simnet.Open)
		run(func() error { return n.Run(ctx, conn) })
		if i == 0 {
			run(func() error {
				defer close(ended)
				if real {
					return owner.run(ctx, id, n, policy, local, handler)
				}
				return owner.serve(live, id, n, handler, func(members) members { return members{allowed: g} })
			})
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
	waitGuard := func() *memberGuard {
		t.Helper()
		for live.Err() == nil {
			if d := owner.current.Load(); d != nil {
				if next := d.table()[allowed]; next != nil && next.valid() {
					return next
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no live generation")
		return nil
	}
	g = waitGuard()
	original := owner.current.Load()
	if real {
		duplicate := New(ids[0], newFakeTUN(), nil, log)
		if err := duplicate.Run(ctx, nodes[0]); err != errDeviceBusy {
			t.Fatal("concurrent device was not rejected")
		}
		var other gateway
		if nodes[0].GatewayFor(ids[2].Public(), allowed) || nodes[0].GatewayFor(ids[0].Public(), ids[2].Public()) || nodes[1].GatewayFor(ids[1].Public(), allowed) {
			t.Fatal("gateway accepted a wrong identity or policy")
		}
		if err := other.run(ctx, ids[0], nodes[0], policy, local, handler); err != errDeviceBusy {
			t.Fatal("second owner was not rejected")
		}
	}
	for _, n := range nodes {
		for len(n.Reachable()) < len(nodes)-1 {
			select {
			case <-time.After(20 * time.Millisecond):
			case <-live.Done():
				t.Fatal("mesh not ready")
			}
		}
	}
	for range 3 {
		await(setup)
	}
	if count == 2 {
		if nodes[0].GatewayFor(ids[0].Public(), allowed) {
			t.Fatal("accepted policy subset")
		}
		channel, err := server.Channel(ids[0].Public())
		if err != nil {
			t.Fatal(err)
		}
		if fixed != nil {
			fixed.exercise(t, ctx, &sim, &owner, policy, clients, channel, local, &attempts[3])
		} else {
			multi.exercise(t, ctx, &sim, &owner, policy, clients, channel, local, &attempts[3])
		}
		cancel()
		await(ended)
		return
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
		// Only the original multi-peer fixture permits denied keys to
		// handshake. The real single-peer device drops them even earlier.
		if attempts[i].Load() == 0 || ((!real || i == 1) && encrypted[i].Load() == 0) || g.injected.Load() != 0 || admitted.Load() != 0 {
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
	if real {
		time.Sleep(6 * time.Second)
		if owner.current.Load() != original {
			t.Fatal("stable renewal rotated device")
		}
		a.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := a.Write([]byte("ok")); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(a, reply[:]); err != nil || string(reply[:]) != "ok" {
			t.Fatal("session lost during renewal")
		}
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
	if real {
		select {
		case <-drained:
		case <-time.After(16 * time.Second):
			t.Fatal("lease did not expire")
		}
		sim.SetDrop(nil)
		nodes[0].Moved()
		next := waitGuard()
		if next == g || original.bind.inbox == owner.current.Load().bind.inbox {
			t.Fatal("reused revoked generation")
		}
		select {
		case old := <-captured:
			owner.deliver(old, node.Source{Origin: allowed})
		default:
			t.Fatal("no encrypted data captured")
		}
		time.Sleep(200 * time.Millisecond)
		if next.injected.Load() != 0 || admitted.Load() != 2 {
			t.Fatal("replayed old data")
		}
		recovered.Store(true)
		for range gatewaySlots {
			dial, stop := context.WithTimeout(ctx, 5*time.Second)
			c, err := clients[1].Dial(dial, local)
			stop()
			if err != nil {
				t.Fatalf("fresh session after reapproval: %v", err)
			}
			defer c.Close()
			await(resumed)
			conn := c.(net.Conn)
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			if _, err := conn.Write([]byte("go")); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(conn, reply[:]); err != nil || string(reply[:]) != "go" {
				t.Fatal("missing fresh echo")
			}
		}
		overflow := open()
		defer overflow.Close()
		overflow.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := overflow.Read(reply[:]); err == nil || errors.Is(err, os.ErrDeadlineExceeded) || admitted.Load() != 2+gatewaySlots {
			t.Fatal("session limit bypassed")
		}
		cancel()
	} else {
		revoke()
		await(drained)
	}
	await(ended)
	_, _, known := nodes[0].Members()
	want := int64(2)
	if real {
		want += gatewaySlots
	}
	if known[allowed] != g.peer || served.Load() != 1 || admitted.Load() != want || g.valid() {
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
		binary.BigEndian.PutUint16(packet[20:], 1000)
		binary.BigEndian.PutUint16(packet[22:], local.Port())
		packet[32] = 5 << 4
		packet[8], packet[33] = 64, 2
		fixChecksums(packet)
		if !(&gatewayDevice{used: old.peers}).reuses(members{fresh.key: fresh}) {
			t.Fatal("address reuse did not require a new device")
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

func fixChecksums(b []byte) {
	clear(b[10:12])
	clear(b[36:38])
	binary.BigEndian.PutUint16(b[10:], ^sum(0, b[:20]))
	binary.BigEndian.PutUint16(b[36:], ^tcpSum(b))
}

func TestGatewayPackets(t *testing.T) {
	g := &memberGuard{local: netip.MustParseAddrPort("10.77.0.2:631"), peer: addr("10.77.0.3"), ctx: t.Context(), live: func() bool { return true }}
	packet := make([]byte, 41)
	packet[0], packet[8], packet[9], packet[32], packet[33], packet[40] = 0x45, 64, 6, 0x50, 0x18, 7
	binary.BigEndian.PutUint16(packet[2:], 41)
	copy(packet[12:], g.peer.AsSlice())
	copy(packet[16:], g.local.Addr().AsSlice())
	binary.BigEndian.PutUint16(packet[20:], 12345)
	binary.BigEndian.PutUint16(packet[22:], 631)
	fixChecksums(packet)
	if !g.accepts(packet) {
		t.Fatal("odd-length segment rejected")
	}
	for i := range packet {
		if g.accepts(packet[:i]) {
			t.Fatal("accepted truncated packet")
		}
	}
	// Recompute both checksums so each structural rejection stands alone.
	for _, bad := range [][2]byte{{0, 0x46}, {0, 0x65}, {3, 40}, {6, 0x20}, {6, 0x80}, {7, 1}, {9, 17}, {15, 4}, {19, 3}, {23, 2}, {32, 0x40}, {32, 0x60}} {
		b := slices.Clone(packet)
		b[bad[0]] = bad[1]
		fixChecksums(b)
		if g.accepts(b) {
			t.Fatalf("accepted mutation %v", bad)
		}
	}
	for _, i := range []int{10, 36, 40} {
		b := slices.Clone(packet)
		b[i] ^= 1
		if g.accepts(b) {
			t.Fatal("invalid checksum")
		}
	}
	d := gatewayIngress{newFakeTUN(), g}
	for _, offset := range []int{-1, 42} {
		if _, err := d.Write([][]byte{packet}, offset); err != nil || g.injected.Load() != 0 {
			t.Fatal("invalid offset")
		}
	}
}
