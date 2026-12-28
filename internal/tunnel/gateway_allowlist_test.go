package tunnel

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/userspace"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

type allowlistTest struct {
	admitted atomic.Int32
	pending  atomic.Bool
	waiting  chan struct{}
	canceled chan error
}

func (a *allowlistTest) handler(t *testing.T, keys []wire.Key) gatewayHandler {
	a.waiting = make(chan struct{})
	a.canceled = make(chan error, 1)
	return gatewayHandler{network: network,
		prepare: func(ctx context.Context, k wire.Key) (net.Conn, error) {
			a.admitted.Add(1)
			if k == keys[0] && a.pending.CompareAndSwap(true, false) {
				close(a.waiting)
				<-ctx.Done()
				a.canceled <- ctx.Err()
				return nil, nil
			}
			return nil, nil
		},
		serve: func(ctx context.Context, k wire.Key, c, _ *guardedConn) {
			if k != keys[0] && k != keys[1] {
				t.Error("unauthorized member")
				return
			}
			// Return the authenticated identity with each byte.
			var b [1]byte
			for {
				if _, err := io.ReadFull(c, b[:]); err != nil {
					return
				}
				if _, err := c.Write(append(b[:], k[:]...)); err != nil {
					return
				}
			}
		},
	}
}

func guardJoined(m *memberGuard) bool {
	select {
	case <-m.joined:
		return true
	default:
		return false
	}
}

func (a *allowlistTest) exercise(t *testing.T, ctx context.Context, sim *simnet.Network, owner *gateway, keys []wire.Key, clients [4]*userspace.Stack, server *wire.Channel, local netip.AddrPort, denied *atomic.Int64) {
	t.Helper()
	lookup := func(i int) *memberGuard {
		if d := owner.current.Load(); d != nil {
			return d.table()[keys[i-1]]
		}
		return nil
	}
	wait := func(f func() bool) {
		t.Helper()
		for !f() {
			select {
			case <-ctx.Done():
				t.Fatal("missing grant transition")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	wait(func() bool { return lookup(1) != nil && lookup(2) != nil })
	old, stable, d := lookup(1), lookup(2), owner.current.Load()
	if old.dev == stable.dev {
		t.Fatal("shared stack")
	}
	dial := func(i int) net.Conn {
		t.Helper()
		deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		c, err := clients[i].Dial(deadline, local)
		if err != nil {
			t.Fatal(err)
		}
		return c.(net.Conn)
	}
	probe := func(c net.Conn, i int) {
		t.Helper()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Write([]byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
		var b [33]byte
		if _, err := io.ReadFull(c, b[:]); err != nil || b[0] != byte(i) || wire.Key(b[1:]) != keys[i-1] {
			t.Fatalf("wrong stream identity or lost session for client %d: %v", i, err)
		}
	}
	isTimeout := func(err error) bool { var e net.Error; return errors.As(err, &e) && e.Timeout() }
	reject := func(i int) {
		t.Helper()
		before := a.admitted.Load()
		c := dial(i)
		defer c.Close()
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		var b [1]byte
		if _, err := c.Read(b[:]); err == nil || errors.Is(err, os.ErrDeadlineExceeded) || isTimeout(err) || a.admitted.Load() != before {
			t.Fatal("overflow was admitted or stalled")
		}
	}
	deny, stop := context.WithTimeout(ctx, time.Second)
	if c, err := clients[3].Dial(deny, local); err == nil {
		c.Close()
		t.Fatal("unauthorized connection")
	}
	stop()
	if denied.Load() == 0 || a.admitted.Load() != 0 || old.injected.Load() != 0 || stable.injected.Load() != 0 {
		t.Fatal("missing denial evidence")
	}
	one, two := dial(1), dial(2)
	defer one.Close()
	defer two.Close()
	// Exchange traffic for longer than a normal five-second grant refresh.
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end); {
		probe(one, 1)
		probe(two, 2)
		time.Sleep(200 * time.Millisecond)
	}
	if owner.current.Load() != d {
		t.Fatal("renewal replaced transport")
	}
	renewed := d.table()
	if renewed[keys[0]] != old || renewed[keys[1]] != stable {
		t.Fatalf("renewal replaced guard: first=%t second=%t", renewed[keys[0]] != old, renewed[keys[1]] != stable)
	}
	a.pending.Store(true)
	pending := dial(1)
	defer pending.Close()
	select {
	case <-a.waiting:
	case <-time.After(time.Second):
		t.Fatal("no pending work")
	}
	restore := withdraw(t, sim, server, old)
	select {
	case err := <-a.canceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("preparation timed out before revocation")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending work survived")
	}
	select {
	case <-old.joined:
	case <-time.After(5 * time.Second):
		t.Fatal("workers survived retirement")
	}
	wait(func() bool { return lookup(1) == nil })
	if old.valid() {
		t.Fatal("retired grant remains valid")
	}
	if owner.current.Load() != d {
		t.Fatal("partial removal replaced transport")
	}
	if d.table()[keys[1]] != stable || !stable.valid() {
		t.Fatal("partial removal lost healthy grant")
	}
	restore()
	probe(two, 2)
	// Read both members from the same immutable table. A transport
	// may be visible before its first table, but a missing survivor in
	// the table that admits the replacement is a failure.
	var replacement *gatewayDevice
	var snapshot members
	wait(func() bool {
		replacement = owner.current.Load()
		if replacement == nil {
			return false
		}
		snapshot = replacement.table()
		return snapshot[keys[0]] != nil
	})

	freshGuard, survivor := snapshot[keys[0]], snapshot[keys[1]]
	if freshGuard == old || freshGuard.done == old.done || freshGuard.dev == old.dev {
		t.Errorf("reapproval reused retired state: guard=%t lease=%t stack=%t", freshGuard == old, freshGuard.done == old.done, freshGuard.dev == old.dev)
	}
	if replacement == d {
		t.Error("reapproval reused the retired transport")
	}
	if survivor != stable || !stable.valid() {
		t.Errorf("healthy guard: present=%t same=%t originalValid=%t originalJoined=%t", survivor != nil, survivor == stable, stable.valid(), guardJoined(stable))
	}
	if t.Failed() {
		t.FailNow()
	}
	probe(two, 2)
	fresh := dial(1)
	defer fresh.Close()
	probe(fresh, 1)
	// One live session each. Saturate n1 first, then the shared budget.
	for i := 1; i < 8; i++ {
		c := dial(1)
		defer c.Close()
		probe(c, 1)
		probe(two, 2)
	}
	reject(1)
	for i := 9; i < 12; i++ {
		c := dial(2)
		defer c.Close()
		probe(c, 2)
	}
	reject(2)
	probe(two, 2)
}

// Without a new transport, even a delayed write which already passed
// AllowedIPs could reach a replacement stack at the same /32.
func TestGatewayReuse(t *testing.T) {
	d := &gatewayDevice{used: map[wire.Key]netip.Addr{}}
	active := members{}
	for i := range wire.MaxGatewayKeys {
		k := wire.Key{byte(i + 1)}
		ip := netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 3)})
		active[k] = &memberGuard{key: k, peer: ip}
		d.used[k] = ip
	}
	d.routes.Store(&active)
	if d.reuses(active) {
		t.Fatal("unchanged snapshot requires restart")
	}
	old := active[wire.Key{1}]
	remaining := members{}
	for k, v := range active {
		if k != old.key {
			remaining[k] = v
		}
	}
	if d.reuses(remaining) {
		t.Fatal("removal requires restart")
	}
	d.routes.Store(&remaining)
	twin := old.key
	twin[31] = 1
	other := addr("10.77.0.99")
	for _, m := range []*memberGuard{old, {key: twin, peer: old.peer}, {key: old.key, peer: other}} {
		if !d.reuses(members{m.key: m}) {
			t.Fatal("retired mapping could be reused")
		}
	}
	if d.reuses(members{twin: {key: twin, peer: other}}) {
		t.Fatal("unrelated first grant requires restart")
	}
}

func TestGatewayReplyIsolation(t *testing.T) {
	newMember := func() *memberGuard {
		return &memberGuard{key: wire.Key{1}, peer: addr("10.77.0.3"), ctx: t.Context(), live: func() bool { return true }}
	}
	old, fresh := newMember(), newMember()
	routes := members{fresh.key: fresh}
	replies := make(chan reply, 3)
	d := gatewayDevice{replies: replies, closed: make(chan struct{})}
	d.routes.Store(&routes)
	for i, m := range []*memberGuard{old, fresh, fresh} {
		b := make([]byte, 20)
		b[0], b[3], b[8] = 0x45, 20, byte(i)
		copy(b[16:], m.peer.AsSlice())
		if i == 1 {
			b[19]++
		}
		replies <- reply{m, b}
	}
	stop := time.AfterFunc(time.Second, func() { close(d.closed) })
	defer stop.Stop()
	var b [20]byte
	if n, err := d.Read([][]byte{b[:]}, []int{0}, 0); err != nil || n != 1 || b[8] != 2 {
		t.Fatal("reply crossed generations or destinations")
	}
}

// withdraw sends a conflicting authenticated report and returns the
// restoration step. Only a subsequent coordinator grant restores access.
func withdraw(t *testing.T, sim *simnet.Network, server *wire.Channel, old *memberGuard) func() {
	// Hold coordinator replies until the partial removal is observable.
	// Otherwise a concurrent refresh could replace the device before
	// the test sees the intermediate state. Simnet serializes tap and
	// drop under its network lock. Inject bypasses this outbound filter.
	gatewayAddr := netip.MustParseAddrPort("198.51.100.1:1000")
	var packet []byte
	var held [][]byte
	sim.SetTap(func(p []byte) { packet = p })
	sim.SetDrop(func(from, to netip.AddrPort) bool {
		if from != serverAddr || to != gatewayAddr {
			return false
		}
		if len(held) < 32 {
			held = append(held, append([]byte(nil), packet...))
		} else {
			t.Error("unexpected coordinator burst during removal")
		}
		return true
	})
	// An authenticated conflicting assignment revokes access while a
	// preparation is pending. A peer report alone can never grant access.
	stamp := time.Now().UnixNano()
	report := func(ip netip.Addr) {
		stamp++
		packet, err := server.SealJSON(wire.TypePeer, wire.Peer{
			Time: stamp, Key: old.key, Name: "n1", IP: ip,
			Endpoints: []netip.AddrPort{netip.MustParseAddrPort("198.51.100.2:1000")},
		})
		if err != nil {
			t.Fatal(err)
		}
		sim.Inject(serverAddr, gatewayAddr, packet)
	}
	report(addr("10.77.0.99"))
	return func() {
		report(old.peer)
		sim.SetDrop(nil)
		sim.SetTap(nil)
		for _, p := range held {
			sim.Inject(serverAddr, gatewayAddr, p)
		}
	}
}
