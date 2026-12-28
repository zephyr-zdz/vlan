package coord

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Copy only receipt state on the Serve goroutine between datagrams.
type receiptHost struct {
	*simnet.Host
	member   *member
	snapshot atomic.Pointer[member]
}

func (h *receiptHost) ReadFromUDPAddrPort(buf []byte) (int, netip.AddrPort, error) {
	h.snapshot.Store(&member{lastSeen: h.member.lastSeen, receipt: h.member.receipt})
	return h.Host.ReadFromUDPAddrPort(buf)
}

func TestCheckedReceiptSimnet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var net simnet.Network
		addr := netip.MustParseAddrPort("203.0.113.1:1000")
		log := slog.New(slog.DiscardHandler)
		id, a, b := newID(t), newID(t), newID(t)
		cfg := Config{Network: network, Nodes: []NodeConfig{
			{"a", a.Public(), netip.MustParseAddr("10.77.0.1")},
			{"b", b.Public(), netip.MustParseAddr("10.77.0.2")},
		}}
		ctx, cancel := context.WithCancel(t.Context())
		var running sync.WaitGroup
		defer running.Wait()
		defer cancel()
		start := func(client *wire.Identity, ip string, cached *node.State) *node.Node {
			n, err := node.New(node.Config{Identity: client, ServerKey: id.Public(), Log: log, Saved: cached,
				Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{addr}, nil },
				LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil }})
			if err != nil {
				t.Fatal(err)
			}
			host := net.Host(ip, simnet.Open)
			running.Go(func() {
				if err := n.Run(ctx, host); err != nil {
					t.Error(err)
				}
			})
			return n
		}
		var current *receiptHost
		var stop context.CancelFunc
		serve := func() {
			s, err := New(id, cfg, log)
			if err != nil {
				t.Fatal(err)
			}
			var run context.Context
			run, stop = context.WithCancel(ctx)
			host := &receiptHost{Host: net.Host(addr.Addr().String(), simnet.Open), member: s.members[a.Public()]}
			current = host
			running.Go(func() {
				if err := s.Serve(run, host); err != nil {
					t.Error(err)
				}
			})
		}
		check := func(want string) {
			t.Helper()
			synctest.Wait()
			if got := current.snapshot.Load().receiptStatus(time.Now()); got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		}

		// Only count authenticated control packets from A to the coordinator.
		ch := channel(t, id, a.Public())
		var registers, reports, size atomic.Int64
		net.SetTap(func(p []byte) {
			typ, _, err := ch.Open(p)
			if err != nil {
				return
			}
			switch typ {
			case wire.TypeRegister:
				registers.Add(1)
			case wire.TypeMembershipReceipt:
				reports.Add(1)
				size.Store(int64(len(p)))
			}
		})
		cached := &node.State{Node: a.Public(), Server: id.Public(), Time: time.Now(),
			Self: wire.Registered{Network: network, IP: cfg.Nodes[0].IP}}
		n := start(a, "198.51.100.1", cached)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if n.Status().Remembered.IsZero() || reports.Load() != 0 {
			t.Fatal("expected silent cache restore without roster")
		}
		serve()
		// A legacy registration still gets an ordinary response.
		legacy := net.Host("198.51.100.3", simnet.Open)
		old := channel(t, b, id.Public())
		if _, err := legacy.WriteToUDPAddrPort(register(t, old, 1), addr); err != nil {
			t.Fatal(err)
		}
		var buf [1232]byte
		length, _, err := legacy.ReadFromUDPAddrPort(buf[:])
		if err != nil {
			t.Fatal(err)
		}
		typ, body, err := old.Open(buf[:length])
		var reply wire.RegisteredCheck
		if err != nil || typ != wire.TypeRegistered || json.Unmarshal(body, &reply) != nil || reply.Check != nil || !reply.Members.HasCount(2) {
			t.Fatal("legacy registration failed")
		}
		legacy.Close()
		start(b, "198.51.100.2", nil)
		time.Sleep(5 * time.Second)
		check("applied")
		if peers := n.Status().Peers; len(peers) != 1 || peers[0].Path != node.PathDirect {
			t.Fatal("missing direct peer")
		}
		// B goes offline at the server. A still has the genuine old record.
		net.SetDrop(func(from, to netip.AddrPort) bool { return from.Addr().String() == "198.51.100.2" && to == addr })
		for _, change := range []string{"ip", "key", "remove"} {
			stop()
			time.Sleep(4 * time.Second)
			switch change {
			case "ip":
				cfg.Nodes[1].IP = netip.MustParseAddr("10.77.0.3")
			case "key":
				cfg.Nodes[1].IP = netip.MustParseAddr("10.77.0.2")
				cfg.Nodes[1].PublicKey[15] ^= 1
			case "remove":
				cfg.Nodes = cfg.Nodes[:1]
			}
			serve()
			check("offline")
			before := reports.Load()
			time.Sleep(5 * time.Second)
			synctest.Wait()
			if reports.Load() == before {
				t.Fatal("no consistency report after reconnect")
			}
			if change != "remove" {
				check("pending")
				if len(n.Status().Peers) != 1 {
					t.Fatal("missing retained peer")
				}
			}
		}
		check("applied")
		if len(n.Status().Peers) != 0 {
			t.Fatal("departed peer survived")
		}
		for range 2 {
			// Lose the return path while registrations still arrive.
			net.SetDrop(func(from, to netip.AddrPort) bool { return from == addr })
			time.Sleep(85 * time.Second)
			check("pending")
			net.SetDrop(nil)
			time.Sleep(5 * time.Second)
			check("applied")
		}
		before, sent := reports.Load(), registers.Load()
		time.Sleep(100 * time.Second)
		check("applied")
		t.Logf("100s steady state: %d registrations, %d checked receipts of %d bytes", registers.Load()-sent, reports.Load()-before, size.Load())
		if reports.Load()-before != 4 || registers.Load()-sent != 4 || size.Load() != 138 {
			t.Fatal("unexpected receipt traffic")
		}
	})
}
