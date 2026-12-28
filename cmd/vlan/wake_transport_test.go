package main

import (
	"context"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

type wakeSocket struct {
	*simnet.Host
	filter func([]byte) []byte
	send   func(context.Context, []byte, netip.AddrPort) bool
}

func (s wakeSocket) WriteToUDPAddrPort(p []byte, to netip.AddrPort) (int, error) {
	if s.filter != nil {
		p = s.filter(p)
	}
	return s.Host.WriteToUDPAddrPort(p, to)
}

func (s wakeSocket) WriteWake(ctx context.Context, p []byte, to netip.AddrPort) bool {
	if ctx.Err() != nil {
		return false
	}
	if s.send != nil {
		return s.send(ctx, p, to)
	}
	n, err := s.WriteToUDPAddrPort(p, to)
	return n == len(p) && err == nil
}

func TestWakeTransport(t *testing.T) {
	for _, test := range []string{
		"return", "asleep", "no helper", "loss", "failed", "cancel", "revoke", "blocked", "duplicate", "legacy",
		"forged", "relay", "mismatch", "no ack", "wrong ack", "shutdown", "restart", "old helper", "unsupported", "alias", "late",
		"interrupt", "target mismatch", "reorder", "late observed", "duplicate written", "renewal", "stale nonce",
	} {
		t.Run(test, func(t *testing.T) {
			l := newWakeLab(t)
			synctest.Test(t, func(t *testing.T) { runWakeLab(t, l, test, (*node.Node).RequestWake) })
		})
	}
}

func runWakeLab(t *testing.T, l *wakeLab, test string, request func(*node.Node, context.Context, string) node.WakeProgress) {
	var sim simnet.Network
	server := netip.MustParseAddrPort("203.0.113.1:1000")
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(t.Context())
	defer wg.Wait()
	defer cancel()
	requester, target := wakeIdentity(t), wakeIdentity(t)
	r := l.rule
	r.parties.Requester, r.parties.Target = requester.Public(), target.Public()
	l.h.close()
	boundary := l.boundary
	boundary.current, boundary.exchange = nil, nil
	h, err := openWake(l.dir, l.self, l.server.Public(), []wakeRule{r}, boundary)
	if err != nil {
		t.Fatal(err)
	}
	l.h = h
	log := slog.New(slog.DiscardHandler)
	rules := []wire.WakeParties{r.parties}
	if test == "legacy" {
		rules = nil
	}
	s, err := coord.New(l.server, coord.Config{Network: netip.MustParsePrefix("10.77.0.0/24"), WakeRules: rules, Nodes: []coord.NodeConfig{
		{Name: "requester", PublicKey: requester.Public(), IP: netip.MustParseAddr("10.77.0.1")},
		{Name: "helper", PublicKey: l.self.Public(), IP: netip.MustParseAddr("10.77.0.2")},
		{Name: "target", PublicKey: target.Public(), IP: netip.MustParseAddr("10.77.0.3")},
	}}, log)
	if err != nil {
		t.Fatal(err)
	}
	var writes, requests, fault atomic.Int32
	host := wakeSocket{Host: sim.Host(server.Addr().String(), simnet.Open)}
	if test == "late observed" || test == "renewal" || test == "stale nonce" {
		begin := time.Now()
		rx, _ := requester.Channel(l.server.Public())
		host.filter = func(p []byte) []byte {
			kind, body, err := rx.Open(p)
			if err == nil && test == "stale nonce" && kind == wire.TypeWakeObserved {
				q, _ := wire.ParseWake(body)
				q.Nonce[0]--
				tx, _ := l.server.Channel(requester.Public())
				sim.Inject(server, netip.MustParseAddrPort("198.51.100.1:1000"), tx.Seal(kind, q.Body()))
				fault.Add(1)
			}
			delay := test == "late observed" && kind == wire.TypeWakeObserved ||
				test == "renewal" && kind == wire.TypeRegistered && time.Since(begin) >= 25*time.Second
			if err == nil && delay && fault.CompareAndSwap(0, 1) {
				packet := append([]byte(nil), p...)
				wg.Go(func() {
					time.Sleep(1500 * time.Millisecond)
					sim.Inject(server, netip.MustParseAddrPort("198.51.100.1:1000"), packet)
				})
				return nil
			}
			return p
		}
	}
	wg.Go(func() {
		if err := s.Serve(ctx, host); err != nil {
			t.Error(err)
		}
	})
	var saved []byte
	call, stop := context.WithCancel(ctx)
	defer stop()
	var stopHelper context.CancelFunc
	var helper *node.Node
	aliases := map[string]wire.WakeParties{r.name: r.parties}
	start := func(id *wire.Identity, ip string, w *node.WakeConfig) *node.Node {
		n, err := node.New(node.Config{Identity: id, ServerKey: l.server.Public(), Wake: w, Log: log,
			Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{server}, nil },
			LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		sock := wakeSocket{Host: sim.Host(ip, simnet.Open)}
		run := ctx
		if id == l.self {
			run, stopHelper = context.WithCancel(ctx)
		}
		if id == l.self && test == "mismatch" || id == target && test == "target mismatch" {
			toNode, _ := l.server.Channel(id.Public())
			toServer, _ := id.Channel(l.server.Public())
			sock.filter = func(p []byte) []byte {
				if kind, b, err := toNode.Open(p); err == nil && kind == wire.TypeMembershipReceipt {
					fault.Add(1)
					b[len(b)-1] ^= 1
					return toServer.Seal(kind, b)
				}
				return p
			}
		}
		sock.send = func(step context.Context, p []byte, to netip.AddrPort) bool {
			if deadline, ok := step.Deadline(); !ok || time.Until(deadline) > 250*time.Millisecond {
				t.Error("unbounded write")
			}
			if test == "return" && id == l.self {
				// Decode at the actual recipient. No local link metadata
				// belongs in either the fixed coordinator or peer body.
				receiver := requester
				if to == server {
					receiver = l.server
				}
				rx, _ := receiver.Channel(id.Public())
				kind, body, err := rx.Open(p)
				if err != nil {
					t.Error("unauthenticated helper response")
					return false
				}
				if to == server {
					q, ok := wire.ParseWake(body)
					if !ok || q.WakeParties != r.parties || (kind != wire.TypeWakeRedeem && kind != wire.TypeWakeSent) {
						t.Error("unexpected coordinator body")
					}
				} else if len(body) != 32 || (kind != wire.TypeWakeAccepted && kind != wire.TypeWakeWritten) {
					t.Error("unexpected peer body")
				}
			}
			if id == l.self && to == server && (test == "blocked" || test == "shutdown") {
				fault.Add(1)
				if test == "shutdown" {
					stopHelper()
				}
				<-step.Done()
				return false
			}
			if id == l.self && to != server && test == "duplicate written" {
				rx, _ := requester.Channel(l.self.Public())
				if kind, _, err := rx.Open(p); err == nil && kind == wire.TypeWakeWritten {
					fault.Add(1)
					sock.WriteToUDPAddrPort(p, to)
				}
			}
			if id == l.self && to != server && test == "reorder" {
				// An authenticated Written before Accepted cannot advance the call.
				fault.Add(1)
				rx, _ := requester.Channel(l.self.Public())
				_, b, _ := rx.Open(p)
				tx, _ := l.self.Channel(requester.Public())
				p = tx.Seal(wire.TypeWakeWritten, b)
			}
			if id == requester && to != server {
				number := requests.Add(1)
				if test == "interrupt" {
					fault.Add(1)
					stop()
					<-step.Done()
					return false
				}
				if number == 1 && test == "restart" {
					saved = append([]byte(nil), p...)
					return true
				}
				if number == 1 && (test == "forged" || test == "relay" || test == "alias") {
					fault.Add(1)
					switch test {
					case "forged":
						fake, _ := target.Channel(l.self.Public())
						fakePacket := fake.Seal(wire.TypeWakeAsk, make([]byte, 39))
						copy(fakePacket[4:36], p[4:36])
						p = fakePacket
					case "relay":
						ch, _ := l.server.Channel(l.self.Public())
						sim.Inject(server, to, ch.Seal(wire.TypeRelayed, wire.RelayBody(requester.Public(), p)))
						return true
					case "alias":
						ch, _ := l.self.Channel(requester.Public())
						kind, body, _ := ch.Open(p)
						body[32] ^= 1
						tx, _ := requester.Channel(l.self.Public())
						p = tx.Seal(kind, body)
					}
				}
				if number == 2 && test == "wrong ack" {
					fault.Add(1)
					ch, _ := requester.Channel(l.self.Public())
					rx, _ := l.self.Channel(requester.Public())
					kind, b, _ := rx.Open(p)
					b[31] ^= 1
					p = ch.Seal(kind, b)
				}
				if test == "loss" || (number == 2 && test == "no ack") {
					return true
				}
				if test == "duplicate" && number == 1 {
					sock.WriteToUDPAddrPort(p, to)
				}
			}
			size, err := sock.WriteToUDPAddrPort(p, to)
			return size == len(p) && err == nil
		}
		var conn node.Conn = sock
		if id == l.self && test == "unsupported" {
			conn = sock.Host
		}
		wg.Go(func() {
			if err := n.Run(run, conn); err != nil {
				t.Error(err)
			}
		})
		return n
	}
	l.h.io.write = func(f wakeFrame, _ func() bool) bool {
		if f != r.frame() {
			t.Error("wrong local frame")
		}
		writes.Add(1)
		return test != "failed"
	}
	l.h.io.ethernet = func(port wakePort) bool {
		if test == "revoke" && l.h.store.state.Recent[0].At != 0 {
			helper.Moved()
		}
		return r.port == port
	}
	client := start(requester, "198.51.100.1", &node.WakeConfig{Aliases: aliases})
	if test != "no helper" {
		opt := &node.WakeConfig{Aliases: aliases, Deliver: l.h.deliver}
		if test == "old helper" {
			opt = nil
		}
		helper = start(l.self, "198.51.100.2", opt)
	}
	time.Sleep(4 * time.Second)
	synctest.Wait()
	if client.RequestWake(ctx, "other") != node.WakeUnconfirmed {
		t.Fatal("unknown alias")
	}
	if test == "cancel" {
		stop()
	}
	if test == "renewal" {
		time.Sleep(600 * time.Millisecond)
	}
	result := make(chan node.WakeProgress, 1)
	wg.Go(func() { result <- request(client, call, r.name) })
	if test == "duplicate written" || test == "late observed" {
		time.Sleep(time.Second)
		start(target, "198.51.100.3", nil)
	}
	time.Sleep(3 * time.Second)
	synctest.Wait()
	want, count := node.WakeUnconfirmed, int32(0)
	switch test {
	case "duplicate written":
		want, count = node.WakeObserved, 1
	case "return", "duplicate", "stale nonce":
		want, count = node.WakeObserved, 1
		start(target, "198.51.100.3", nil)
	case "late", "renewal":
		want, count = node.WakeObserved, 1
		time.Sleep(32 * time.Second)
		start(target, "198.51.100.3", nil)
	case "no ack", "wrong ack":
		want = node.WakeAccepted
	case "restart":
		if len(saved) == 0 {
			t.Fatal("no captured request")
		}
		stopHelper()
		time.Sleep(time.Second)
		helper = start(l.self, "198.51.100.2", &node.WakeConfig{Aliases: aliases, Deliver: l.h.deliver})
		time.Sleep(5 * time.Second)
		sim.Inject(netip.MustParseAddrPort("198.51.100.1:1000"), netip.MustParseAddrPort("198.51.100.2:1000"), saved)
		time.Sleep(time.Second)
		synctest.Wait()
	case "target mismatch":
		want, count = node.WakeWritten, 1
		start(target, "198.51.100.3", nil)
		time.Sleep(time.Second)
	case "asleep", "late observed": // The coordinator attempts Observed only once.
		want, count = node.WakeWritten, 1
	case "failed":
		want, count = node.WakeAccepted, 1
	}
	select {
	case got := <-result:
		if got != want || writes.Load() != count {
			t.Fatalf("got stage %d writes %d requests %d want %d/%d", got, writes.Load(), requests.Load(), want, count)
		}
	case <-time.After(91 * time.Second):
		t.Fatal("request stuck")
	}
	switch test {
	case "forged", "relay", "alias", "mismatch", "blocked", "shutdown", "wrong ack", "reorder", "interrupt", "target mismatch", "late observed", "duplicate written", "renewal", "stale nonce":
		if fault.Load() == 0 {
			t.Fatal("fault not exercised")
		}
	}
}
