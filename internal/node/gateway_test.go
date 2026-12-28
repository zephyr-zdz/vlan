package node

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

type grantSocket struct {
	Conn
	to     netip.AddrPort
	packet []byte
}

func (s *grantSocket) WriteToUDPAddrPort(b []byte, to netip.AddrPort) (int, error) {
	s.packet, s.to = b, to
	return len(b), nil
}

func grantID(t *testing.T) *wire.Identity {
	t.Helper()
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type grantFixture struct {
	*Node
	socket  *grantSocket
	channel *wire.Channel
	addr    netip.AddrPort
	r       wire.Registered
	access  []wire.GatewayAccess
}

func grants(t *testing.T, count int) *grantFixture {
	id, server := grantID(t), grantID(t)
	var keys []wire.Key
	f := &grantFixture{socket: &grantSocket{}, addr: netip.MustParseAddrPort("192.0.2.1:1000")}
	f.r = wire.Registered{Network: netip.MustParsePrefix("10.77.0.0/24"), IP: netip.MustParseAddr("10.77.0.1"), Observed: netip.MustParseAddrPort("192.0.2.2:2000")}
	f.r.Members = f.r.Members.With(id.Public())
	for i := range count {
		k := grantID(t).Public()
		f.r.Members = f.r.Members.With(k)
		keys = append(keys, k)
		f.access = append(f.access, wire.GatewayAccess{IP: netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 2)}), Seconds: 15})
	}
	var err error
	f.Node, err = New(Config{Identity: id, ServerKey: server.Public(), GatewayKeys: keys, Log: slog.New(slog.DiscardHandler), LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	f.channel, err = server.Channel(id.Public())
	if err != nil {
		t.Fatal(err)
	}
	f.running, f.conn, f.serverAddrs = true, f.socket, []netip.AddrPort{f.addr}
	return f
}

func (f *grantFixture) registrationPacket(t *testing.T) []byte {
	t.Helper()
	f.register(time.Now())
	f.r.Time = f.lastTime
	b, err := f.channel.SealJSON(wire.TypeRegistered, f.r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f *grantFixture) bind(t *testing.T) {
	t.Helper()
	packet := f.registrationPacket(t)
	f.handle(f.addr, packet)
	if f.gateway.query.Binding != sha256.Sum256(packet) {
		t.Fatal("wrong registration binding")
	}
}

func (f *grantFixture) ask(t *testing.T) wire.GatewayQuery {
	t.Helper()
	f.socket.packet = nil
	f.queryGateway(time.Now())
	typ, b, err := f.channel.Open(f.socket.packet)
	q, ok := wire.ParseGatewayQuery(b)
	if err != nil || typ != wire.TypeGatewayQuery || !ok || f.socket.to != f.addr || !slices.Equal(q.Keys, f.cfg.GatewayKeys) {
		t.Fatal("missing or incorrect query")
	}
	return q
}

func (f *grantFixture) reply(q wire.GatewayQuery) []byte {
	return f.channel.Seal(wire.TypeGatewayGrant, q.Body(f.access))
}

func (f *grantFixture) activeGrant(t *testing.T) GatewayGrant {
	t.Helper()
	f.bind(t)
	f.handle(f.addr, f.reply(f.ask(t)))
	a := f.GatewayGrants()
	if len(a) != 1 || !a[0].Valid() {
		t.Fatal("missing initial grant")
	}
	return a[0]
}

func revoked(t *testing.T, a GatewayGrant) {
	t.Helper()
	select {
	case <-a.Done:
	default:
		t.Fatal("grant was not synchronously revoked")
	}
	if a.Valid() {
		t.Fatal("old grant became valid")
	}
}

func TestGatewayCorrelation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := grants(t, 16)
		f.bind(t)
		q := f.ask(t)
		reply := f.reply(q)
		f.handle(netip.MustParseAddrPort("[2001:db8::1]:1000"), reply)
		f.handle(netip.MustParseAddrPort("192.0.2.1:1001"), reply)
		f.handle(f.addr, reply[:len(reply)-1])
		for i := range 3 {
			bad := q
			bad.Keys = slices.Clone(q.Keys)
			switch i {
			case 0:
				bad.Keys[15][31] ^= 1
			case 1:
				bad.Challenge[0] ^= 1
			case 2:
				bad.Binding[0] ^= 1
			}
			f.handle(f.addr, f.reply(bad))
		}
		if len(f.GatewayGrants()) != 0 {
			t.Fatal("accepted mismatched or partial grant")
		}
		f.bind(t)
		time.Sleep(time.Second)
		f.socket.packet = nil
		f.queryGateway(time.Now())
		if f.socket.packet != nil {
			t.Fatal("missing arrival margin")
		}
		time.Sleep(500 * time.Millisecond)
		next := f.ask(t)
		if next.Challenge == q.Challenge || next.Binding == q.Binding {
			t.Fatal("reused query")
		}
		f.handle(f.addr, reply)
		if len(f.GatewayGrants()) != 0 {
			t.Fatal("late prior-registration reply")
		}
		f.handle(f.addr, f.reply(next))
		if len(f.GatewayGrants()) != 16 {
			t.Fatal("did not admit all keys")
		}
		clear(f.access)
		f.handle(f.addr, f.reply(next))
		if len(f.GatewayGrants()) != 16 {
			t.Fatal("consumed a challenge twice")
		}
		f.Moved()
		if len(f.GatewayGrants()) != 0 {
			t.Fatal("move retained access")
		}
	})
}

func TestGatewayExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := grants(t, 1)
		f.bind(t)
		q := f.ask(t)
		time.Sleep(2 * time.Second)
		f.handle(f.addr, f.reply(q))
		a := f.GatewayGrants()[0]
		time.Sleep(13*time.Second - time.Nanosecond)
		if !a.Valid() {
			t.Fatal("expired early")
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		revoked(t, a)
		q = f.ask(t)
		time.Sleep(3 * time.Second)
		f.handle(f.addr, f.reply(q))
		if len(f.GatewayGrants()) != 0 {
			t.Fatal("accepted timeout")
		}
		now := time.Now()
		if grantRemaining(now.Add(time.Second), time.Second, now) > 0 || grantRemaining(now.Round(0).Add(-time.Hour), time.Second, now) > 0 {
			t.Fatal("future or suspended timestamp")
		}
	})
}

func TestGatewayRevocation(t *testing.T) {
	for _, reason := range []string{"goodbye", "legacy", "removal", "rebind", "self", "peer", "denial", "expired", "timeout", "mapped", "cancel", "move"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := grants(t, 1)
				stop := make(chan struct{})
				f.runDone = stop
				a := f.activeGrant(t)
				time.Sleep(5 * time.Second)
				q := f.ask(t)
				late := f.reply(q)
				switch reason {
				case "goodbye":
					p, err := f.channel.SealJSON(wire.TypeGoodbye, wire.Goodbye{Time: f.r.Time})
					if err != nil {
						t.Fatal(err)
					}
					f.handle(f.addr, p)
				case "legacy":
					f.r.Members = nil
					f.handle(f.addr, f.registrationPacket(t))
				case "removal":
					f.r.Members = f.r.Members[:8]
					f.bind(t)
				case "rebind":
					f.r.Observed = netip.MustParseAddrPort("192.0.2.2:9999")
					f.bind(t)
				case "self":
					f.r.IP = netip.MustParseAddr("10.77.0.9")
					f.bind(t)
				case "peer":
					p, err := f.channel.SealJSON(wire.TypePeer, wire.Peer{Time: 1, Key: a.Key, IP: netip.MustParseAddr("10.77.0.8")})
					if err != nil {
						t.Fatal(err)
					}
					f.handle(f.addr, p)
				case "denial":
					clear(f.access)
					f.handle(f.addr, f.reply(q))
				case "expired":
					f.access[0].Seconds = 1
					time.Sleep(time.Second)
					f.handle(f.addr, f.reply(q))
				case "timeout":
					time.Sleep(3 * time.Second)
					synctest.Wait()
				case "mapped":
					f.SetMapped(f.addr)
				case "cancel":
					close(stop)
					f.queryGateway(time.Now())
				case "move":
					f.Moved()
				}
				revoked(t, a)
				f.handle(f.addr, late)
				if len(f.GatewayGrants()) != 0 {
					t.Fatal("stale grant resurrected access")
				}
			})
		})
	}
}

func TestGatewaySimnet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var net simnet.Network
		addr := netip.MustParseAddrPort("203.0.113.1:1000")
		log := slog.New(slog.DiscardHandler)
		server, client, target := grantID(t), grantID(t), grantID(t)
		cfg := coord.Config{Network: netip.MustParsePrefix("10.77.0.0/24"), Nodes: []coord.NodeConfig{
			{Name: "client", PublicKey: client.Public(), IP: netip.MustParseAddr("10.77.0.1")},
			{Name: "target", PublicKey: target.Public(), IP: netip.MustParseAddr("10.77.0.2")},
		}, GatewayTargets: map[wire.Key][]wire.Key{client.Public(): {target.Public()}}}
		s, err := coord.New(server, cfg, log)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 3)
		serverHost := net.Host(addr.Addr().String(), simnet.Open)
		go func() { done <- s.Serve(ctx, serverHost) }()
		start := func(id *wire.Identity, host string, keys ...wire.Key) *Node {
			n, err := New(Config{Identity: id, ServerKey: server.Public(), GatewayKeys: keys, Log: log,
				Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{addr}, nil },
				LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil }})
			if err != nil {
				t.Fatal(err)
			}
			c := net.Host(host, simnet.FullCone)
			go func() { done <- n.Run(ctx, c) }()
			synctest.Wait()
			return n
		}
		ordinary := start(target, "198.51.100.1")
		n := start(client, "198.51.100.2", target.Public())
		defer func() {
			cancel()
			for range 3 {
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
		}()
		time.Sleep(2 * time.Second)
		if ordinary.GatewayChanged() != nil || len(ordinary.GatewayGrants()) != 0 {
			t.Fatal("default node opted in")
		}
		select {
		case <-n.GatewayChanged():
		default:
			t.Fatal("no grant signal")
		}
		a := n.GatewayGrants()[0]
		// Both an existing session and pending preparation may await the
		// same revocation without consuming either node notification.
		var work [2]chan struct{}
		for i := range work {
			work[i] = make(chan struct{})
			go func() { <-a.Done; close(work[i]) }()
		}
		if a.IP != cfg.Nodes[1].IP || a.Key != target.Public() {
			t.Fatal("wrong peer")
		}
		time.Sleep(55 * time.Second)
		if !a.Valid() || n.GatewayGrants()[0].Done != a.Done {
			t.Fatal("unchanged assignment rotated")
		}
		select {
		case <-n.GatewayChanged():
			t.Fatal("redundant notification")
		default:
		}
		// The server rate-limits arrivals. Delay a query by 300ms, then
		// register on a faster path while the first response is in flight.
		net.SetLatency(func(from, to netip.Addr) time.Duration { return 300 * time.Millisecond })
		var sent time.Time
		for range 110 {
			time.Sleep(50 * time.Millisecond)
			n.mu.Lock()
			sent = n.gateway.sent
			n.mu.Unlock()
			if !sent.IsZero() {
				break
			}
		}
		if sent.IsZero() {
			t.Fatal("no renewal query")
		}
		time.Sleep(time.Until(sent.Add(400 * time.Millisecond)))
		net.SetLatency(nil)
		n.mu.Lock()
		n.register(time.Now())
		n.mu.Unlock()
		// Exercise the earliest tick at which a zero-margin client would
		// send again. At the server the two arrivals would be 710ms apart.
		time.Sleep(time.Until(sent.Add(time.Second)))
		n.mu.Lock()
		n.queryGateway(time.Now())
		n.mu.Unlock()
		time.Sleep(2200 * time.Millisecond)
		if !a.Valid() {
			t.Fatal("rate-limited after faster registration")
		}
		net.SetDrop(func(from, to netip.AddrPort) bool { return from == addr || to == addr })
		time.Sleep(9 * time.Second)
		synctest.Wait()
		revoked(t, a)
		for _, ended := range work {
			select {
			case <-ended:
			default:
				t.Fatal("consumer still active")
			}
		}
		if _, _, known := n.Members(); known[a.Key] != a.IP {
			t.Fatal("ordinary membership was lost")
		}
		net.SetDrop(nil)
		time.Sleep(7 * time.Second)
		synctest.Wait()
		current := n.GatewayGrants()
		if len(current) != 1 || current[0].Done == a.Done {
			t.Fatal("missing fresh grant on recovery")
		}
		cancel()
		synctest.Wait()
		revoked(t, current[0])
	})
}

func TestGatewayRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, reason := range []string{"default", "cache", "legacy", "wrong-source", "missing-self", "duplicate", "stale", "goodbye", "move"} {
			f := grants(t, 1)
			switch reason {
			case "default":
				cfg := f.cfg
				cfg.GatewayKeys = nil
				n, err := New(cfg)
				if err != nil || n.gateway != nil || n.GatewayChanged() != nil {
					t.Fatal("default state")
				}
				continue
			case "cache":
				f.cfg.Saved = &State{Node: f.cfg.Identity.Public(), Server: f.cfg.ServerKey, Time: time.Now(), Self: f.r}
				f.restore(time.Now())
				if !f.restored {
					t.Fatal("fixture did not restore")
				}
			default:
				src := f.addr
				switch reason {
				case "legacy":
					f.r.Members = nil
				case "missing-self":
					f.r.Members = f.r.Members[8:]
				case "duplicate":
					f.r.Members = f.r.Members.With(f.cfg.Identity.Public())
				case "wrong-source":
					src = netip.MustParseAddrPort("192.0.2.1:9999")
				}
				reply := f.registrationPacket(t)
				switch reason {
				case "stale":
					time.Sleep(3 * time.Second)
				case "move":
					f.Moved()
				case "goodbye":
					bye, err := f.channel.SealJSON(wire.TypeGoodbye, wire.Goodbye{Time: f.lastTime})
					if err != nil {
						t.Fatal(err)
					}
					f.handle(f.addr, bye)
				}
				f.handle(src, reply)
			}
			f.socket.packet = nil
			f.queryGateway(time.Now())
			if f.socket.packet != nil || len(f.GatewayGrants()) != 0 {
				t.Fatalf("queried with %s state", reason)
			}
		}
		// A server that supports membership but ignores the new operation.
		f := grants(t, 1)
		f.bind(t)
		attempts := 0
		for range 70 {
			f.socket.packet = nil
			f.queryGateway(time.Now())
			if f.socket.packet != nil {
				attempts++
			}
			time.Sleep(500 * time.Millisecond)
		}
		if attempts != 7 || len(f.GatewayGrants()) != 0 {
			t.Fatalf("silent server: %d attempts", attempts)
		}
	})
}

func TestGatewayReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := grants(t, 1)
		a := f.activeGrant(t)
		time.Sleep(5 * time.Second)
		q := f.ask(t)
		f.access[0].IP = netip.MustParseAddr("10.77.0.10")
		f.handle(f.addr, f.reply(q))
		revoked(t, a)
		b := f.GatewayGrants()[0]
		if b.IP != f.access[0].IP || !b.Valid() {
			t.Fatal("missing new assignment")
		}
		twin := a.Key
		twin[31] ^= 1
		f.gateway.checkPeer(wire.Peer{Key: twin, IP: a.IP})
		revoked(t, b)
	})
}

func TestGatewayPolicy(t *testing.T) {
	f := grants(t, 1)
	k := f.cfg.GatewayKeys[0]
	for _, keys := range [][]wire.Key{{{}}, {k, k}, {f.cfg.Identity.Public()}, {f.cfg.ServerKey}, make([]wire.Key, 17)} {
		cfg := f.cfg
		cfg.GatewayKeys = keys
		if _, err := New(cfg); err == nil {
			t.Fatal("accepted invalid policy")
		}
	}
	f.cfg.GatewayKeys[0] = wire.Key{}
	if f.gateway.query.Keys[0] != k {
		t.Fatal("aliased caller policy")
	}
}

func TestGatewayFamilies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := grants(t, 1)
		v6 := netip.MustParseAddrPort("[2001:db8::1]:1000")
		f.serverAddrs = append(f.serverAddrs, v6)
		round := func() ([]byte, []byte) {
			f.r.Observed = netip.MustParseAddrPort("192.0.2.2:2000")
			f.register(time.Now())
			f.r.Time = f.unanswered[0].time
			v4packet, err := f.channel.SealJSON(wire.TypeRegistered, f.r)
			if err != nil {
				t.Fatal(err)
			}
			f.r.Time = f.unanswered[1].time
			f.r.Observed = netip.MustParseAddrPort("[2001:db8::2]:2000")
			v6packet, err := f.channel.SealJSON(wire.TypeRegistered, f.r)
			if err != nil {
				t.Fatal(err)
			}
			return v4packet, v6packet
		}
		v4packet, v6packet := round()
		f.handle(v6, v6packet)
		f.handle(f.addr, v4packet)
		f.addr = v6
		q := f.ask(t)
		if q.Binding != sha256.Sum256(v6packet) {
			t.Fatal("older family replaced applied registration")
		}
		wrong, err := grantID(t).Channel(f.cfg.Identity.Public())
		if err != nil {
			t.Fatal(err)
		}
		forged := wrong.Seal(wire.TypeGatewayGrant, q.Body(f.access))
		reply := f.reply(q)
		copy(forged[:36], reply[:36])
		f.handle(v6, forged)
		if len(f.GatewayGrants()) != 0 {
			t.Fatal("wrong coordinator identity")
		}
		f.handle(v6, reply)
		a := f.GatewayGrants()[0]
		// The first family can also answer before the higher sequence
		// number. Both registrations apply, but the assignment is unchanged.
		time.Sleep(5 * time.Second)
		v4packet, v6packet = round()
		f.handle(f.serverAddrs[0], v4packet)
		if !a.Valid() {
			t.Fatal("first family rotated live assignment")
		}
		f.addr = f.serverAddrs[0]
		f.socket.packet = nil
		f.queryGateway(time.Now())
		if f.socket.packet != nil {
			t.Fatal("did not wait for the second family")
		}
		time.Sleep(time.Second)
		v4query := f.ask(t)
		deny := f.channel.Seal(wire.TypeGatewayGrant, v4query.Body([]wire.GatewayAccess{{}}))
		f.handle(v6, v6packet)
		f.handle(f.addr, deny)
		if !a.Valid() {
			t.Fatal("stale family revoked assignment")
		}
		f.addr = v6
		time.Sleep(time.Second)
		f.socket.packet = nil
		f.queryGateway(time.Now())
		if f.socket.packet != nil {
			t.Fatal("missing arrival margin")
		}
		time.Sleep(500 * time.Millisecond)
		next := f.ask(t)
		if next.Binding != sha256.Sum256(v6packet) {
			t.Fatal("wrong latest binding")
		}
		f.handle(v6, f.reply(next))
		if !a.Valid() || f.GatewayGrants()[0].Done != a.Done {
			t.Fatal("dual-stack renewal rotated assignment")
		}
		f.Moved()
		revoked(t, a)
		f.handle(v6, reply)
		if len(f.GatewayGrants()) != 0 {
			t.Fatal("replayed after move")
		}
	})
}

func TestGatewayRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := grants(t, 1)
		a := f.activeGrant(t)
		time.Sleep(5 * time.Second)
		reply := f.reply(f.ask(t))
		packet := f.registrationPacket(t)
		bye, err := f.channel.SealJSON(wire.TypeGoodbye, wire.Goodbye{Time: f.r.Time})
		if err != nil {
			t.Fatal(err)
		}
		f.handle(f.addr, bye)
		revoked(t, a)
		f.handle(f.addr, packet)
		if f.gateway.server.IsValid() {
			t.Fatal("pre-restart registration rebound gateway")
		}
		time.Sleep(1500 * time.Millisecond)
		f.bind(t)
		q := f.ask(t)
		f.handle(f.addr, reply)
		if len(f.GatewayGrants()) != 0 {
			t.Fatal("old response survived restart")
		}
		f.handle(f.addr, f.reply(q))
		b := f.GatewayGrants()
		if len(b) != 1 || b[0].Done == a.Done {
			t.Fatal("missing new generation")
		}
	})
}

func TestGatewayRecoveryAtExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := grants(t, 1)
		f.bind(t)
		time.Sleep(32*time.Second - time.Millisecond)
		pending := f.registrationPacket(t)
		time.Sleep(time.Millisecond)
		f.queryGateway(time.Now())
		if f.gateway.server.IsValid() {
			t.Fatal("old binding did not expire")
		}
		f.handle(f.addr, pending)
		if !f.gateway.server.IsValid() {
			t.Fatal("old expiry discarded fresh registration")
		}
		f.handle(f.addr, f.reply(f.ask(t)))
		if len(f.GatewayGrants()) != 1 {
			t.Fatal("did not recover immediately")
		}
	})
}

func TestGatewayShortIDCannotAuthorize(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := grants(t, 1)
		f.bind(t)
		q := f.ask(t)
		pinned := q.Keys[0]
		twin := pinned
		twin[30] ^= 1
		if !f.r.Members.Contains(twin) {
			t.Fatal("fixture requires a short ID collision")
		}
		// Same authenticated server, binding, challenge, short ID and IP.
		// Only the complete key echoed in the grant differs.
		wrong := q
		wrong.Keys = []wire.Key{twin}
		f.handle(f.addr, f.reply(wrong))
		if len(f.GatewayGrants()) != 0 {
			t.Fatal("short ID authorized a different key")
		}
		f.handle(f.addr, f.reply(q))
		if got := f.GatewayGrants(); len(got) != 1 || got[0].Key != pinned {
			t.Fatal("expected only the exact pinned key")
		}
	})
}

func (f *grantFixture) reportIP(t *testing.T, seq int64, ip netip.Addr) {
	t.Helper()
	p, err := f.channel.SealJSON(wire.TypePeer, wire.Peer{Time: seq, Key: f.cfg.GatewayKeys[0], IP: ip})
	if err != nil {
		t.Fatal(err)
	}
	f.handle(f.addr, p)
}

// A peer correction can arrive after a refresh was sent but before its
// authenticated reply. The other member still has an unchanged assignment.
func TestGatewayPartialWithdrawalDuringRefresh(t *testing.T) {
	for _, mode := range []string{"restored", "persistent", "timeout", "denied", "reassigned", "expired", "missing"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := grants(t, 3)
				f.bind(t)
				first := f.ask(t)
				if mode == "expired" {
					f.access[1].Seconds = 6
				}
				third := f.access[2]
				f.access[2] = wire.GatewayAccess{}
				f.handle(f.addr, f.reply(first))
				old, stable := f.gateway.active[first.Keys[0]], f.gateway.active[first.Keys[1]]
				if !old.Valid() || !stable.Valid() {
					t.Fatal("missing initial grants")
				}
				time.Sleep(gatewayRefresh)
				q := f.ask(t)
				f.access[1].Seconds = 15
				f.access[2] = third
				f.reportIP(t, 1, netip.MustParseAddr("10.77.0.99"))
				revoked(t, old)
				if mode != "persistent" {
					f.reportIP(t, 2, old.IP)
				}
				switch mode {
				case "denied":
					f.access[1] = wire.GatewayAccess{}
				case "reassigned":
					f.access[1].IP = old.IP
					f.access[0] = wire.GatewayAccess{}
				case "timeout", "missing":
					time.Sleep(gatewayReply - time.Nanosecond)
					if !stable.Valid() {
						t.Fatal("unaffected lease expired early")
					}
					time.Sleep(time.Nanosecond)
					// Let the expiry callback run at the same fake instant.
					synctest.Wait()
				case "expired":
					time.Sleep(time.Second)
				}
				reply := f.reply(q)
				if mode != "missing" {
					f.handle(f.addr, reply)
				}
				switch mode {
				case "timeout", "missing", "denied", "reassigned", "expired":
					revoked(t, stable)
					f.handle(f.addr, reply)
					if len(f.GatewayGrants()) != 0 {
						t.Fatal("unconfirmed or replaced grant survived")
					}
					return
				}
				checkSurvivor := func() {
					t.Helper()
					if !stable.Valid() || f.gateway.active[stable.Key].Done != stable.Done {
						t.Fatal("unchanged generation lost")
					}
					if len(f.GatewayGrants()) != 1 {
						t.Fatal("conflicted refresh admitted a new generation")
					}
				}
				checkSurvivor()
				time.Sleep(gatewayReply)
				synctest.Wait()
				checkSurvivor()
				time.Sleep(gatewayRefresh - gatewayReply)
				if mode == "persistent" {
					f.handle(f.addr, f.reply(f.ask(t)))
					checkSurvivor()
					f.reportIP(t, 2, old.IP)
					time.Sleep(gatewayRefresh)
				}
				f.handle(f.addr, f.reply(f.ask(t)))
				fresh := f.gateway.active[old.Key]
				if !fresh.Valid() || fresh.Done == old.Done || !stable.Valid() || f.gateway.active[stable.Key].Done != stable.Done || len(f.GatewayGrants()) != 3 {
					t.Fatal("wrong generations after reapproval")
				}
				revoked(t, old)
			})
		})
	}
}
