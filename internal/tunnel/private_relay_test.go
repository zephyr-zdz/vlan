package tunnel

import (
	"context"
	"log/slog"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// TestPrivateRelay runs WireGuard only on the two clients. The third member
// has neither a tunnel nor an OnTunnel callback, just like no_interface.
func TestPrivateRelay(t *testing.T) {
	t.Parallel()
	var sim simnet.Network
	a, b := addr("198.51.100.1"), addr("198.51.100.2")
	blockDirect := func(from, to netip.AddrPort) bool {
		return from.Addr() == a && to.Addr() == b || from.Addr() == b && to.Addr() == a
	}
	sim.SetDrop(blockDirect)
	log := slog.New(slog.DiscardHandler)
	identity := func() *wire.Identity {
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	server := identity()
	ids := []*wire.Identity{identity(), identity(), identity()}
	var members []coord.NodeConfig
	for i, name := range []string{"alice", "bob", "nas"} {
		members = append(members, coord.NodeConfig{
			Name: name, PublicKey: ids[i].Public(), IP: netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 2)}),
		})
	}

	// Wait for shutdown before reusing a simulated address.
	run := func(f func(context.Context) error) func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- f(ctx) }()
		stop := sync.OnceFunc(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(stop)
		return stop
	}
	serve := func(approved []coord.NodeConfig) func() {
		s, err := coord.New(server, coord.Config{Network: network, Nodes: approved, Relay: false}, log)
		if err != nil {
			t.Fatal(err)
		}
		conn := sim.Host(serverAddr.Addr().String(), simnet.Open)
		return run(func(ctx context.Context) error { return s.Serve(ctx, conn) })
	}
	var nas *node.Node
	startNode := func(i int, ip string, client *member) func() {
		cfg := node.Config{
			Identity: ids[i], ServerKey: server.Public(), Log: log, Version: "test",
			Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{serverAddr}, nil },
			LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil },
		}
		var tun *Tunnel
		if client != nil {
			client.ip, client.fakeTUN = members[i].IP, newFakeTUN()
			tun = New(ids[i], client.fakeTUN, func(netip.Addr, netip.Prefix) error { return nil }, log)
			cfg.OnTunnel = tun.Deliver
		}
		n, err := node.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		// Check reset before the new relay can receive handshake retries.
		if client == nil {
			r := n.Status().Relay
			if r == nil || r.Ready || r.ActiveSessions != 0 || r.TunnelBytes != 0 || r.ControlBytes != 0 {
				t.Fatalf("unexpected initial relay status: %+v", r)
			}
		}
		conn := sim.Host(ip, simnet.Open)
		stop := run(func(ctx context.Context) error { return n.Run(ctx, conn) })
		if client != nil {
			client.node = n
			run(func(ctx context.Context) error { return tun.Run(ctx, n) })
		} else {
			nas = n
		}
		return stop
	}
	var alice, bob member
	stopServer := serve(members)
	startNode(0, a.String(), &alice)
	startNode(1, b.String(), &bob)
	const relay = "198.51.100.3"
	stopRelay := startNode(2, relay, nil)

	// Check membership, path and relay in one snapshot per client. A
	// transient loss of connectivity alone does not prove removal of nas.
	waitForPair := func(kind node.PathKind, via string) {
		t.Helper()
		// Allow another minute-long punching cycle after lifting the block.
		deadline := time.Now().Add(90 * time.Second)
		check := func(from member, peer string) {
			t.Helper()
			for {
				peers := from.node.Status().Peers
				for _, p := range peers {
					if p.Name == peer && p.Path == kind && p.Via == via && (kind != node.PathNone || len(peers) == 1) {
						return
					}
				}
				if time.Now().After(deadline) {
					t.Fatalf("expected %s path to %s via %q, got %+v", kind, peer, via, peers)
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
		check(alice, "bob")
		check(bob, "alice")
	}
	exchange := func(kind node.PathKind, via, payload string) {
		t.Helper()
		waitForPair(kind, via)
		before := nas.Status()
		if before.Version != "test" || before.Relay == nil || !before.Relay.Ready {
			t.Fatalf("relay not ready: %s %+v", before.Version, before.Relay)
		}
		if kind == node.PathRelay && before.Relay.ControlBytes == 0 {
			t.Fatal("no forwarded probes")
		}
		request := udp(alice.ip, bob.ip, payload)
		alice.fromOS <- request
		bob.expect(t, request)
		reply := udp(bob.ip, alice.ip, payload+" reply")
		bob.fromOS <- reply
		alice.expect(t, reply)
		after := nas.Status().Relay
		t.Logf("%s: %+v", payload, after)
		if kind == node.PathRelay {
			if after.TunnelBytes <= before.Relay.TunnelBytes || after.ActiveSessions != 1 {
				t.Fatalf("missing relayed data: %+v", after)
			}
		} else if after.TunnelBytes != before.Relay.TunnelBytes {
			t.Fatal("direct traffic counted as relayed")
		}
	}
	waitForPair(node.PathRelay, "nas")
	if r := nas.Status().Relay; r.ActiveSessions != 0 || r.ControlBytes == 0 {
		t.Fatalf("want forwarded probes and no active sessions before data, got %+v", r)
	}
	exchange(node.PathRelay, "nas", "approved")
	stopServer()
	stopServer = serve(members[:2])
	waitForPair(node.PathNone, "")
	before := nas.Status().Relay.TunnelBytes
	alice.fromOS <- udp(alice.ip, bob.ip, "removed")
	bob.expectNothing(t)
	if nas.Status().Relay.TunnelBytes != before {
		t.Fatal("removed relay still forwarded tunnel traffic")
	}

	stopRelay()
	stopServer()
	stopServer = serve(members)
	startNode(2, relay, nil)
	exchange(node.PathRelay, "nas", "reapproved and restarted")
	sim.SetDrop(nil)
	exchange(node.PathDirect, "", "direct again")

	// Direct recovery can outlast the idle timeout. Refresh the pair and
	// verify it is active immediately before revoking an endpoint.
	sim.SetDrop(blockDirect)
	exchange(node.PathRelay, "nas", "before endpoint removal")
	stopServer()
	serve([]coord.NodeConfig{members[0], members[2]})
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		s := nas.Status()
		if len(s.Peers) == 1 && s.Peers[0].Name == "alice" {
			if s.Relay.ActiveSessions != 0 {
				t.Fatal("removed member still counted")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("relay did not learn of member removal")
		}
	}
}
