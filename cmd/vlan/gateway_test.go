package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/tunnel"
	"github.com/zephyr-zdz/vlan/internal/userspace"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func gatewayFixture(t *testing.T) (string, gatewayConfig, []*wire.Identity) {
	dir := t.TempDir()
	var ids []*wire.Identity
	for range 4 {
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := os.WriteFile(filepath.Join(dir, "gateway.key"), []byte(ids[1].EncodePrivate()), 0600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "gateway.json"), gatewayConfig{
		Name: "printer", PrivateKeyFile: "gateway.key", Network: netip.MustParsePrefix("10.77.0.0/24"),
		Listen: "10.77.0.2:631", Target: "192.168.1.50:631", Server: "203.0.113.1:1000",
		ServerPublicKey: ids[0].Public().String(), Allow: []string{ids[2].Public().String()},
	}, ids
}

func TestGatewayInvalid(t *testing.T) {
	path, c, ids := gatewayFixture(t)
	data, _ := json.Marshal(c)
	if json.Unmarshal(data, &nodeConfig{}) == nil || json.Unmarshal(data, &serverConfig{}) == nil {
		t.Fatal("role confusion")
	}
	f := flag.NewFlagSet("gateway", flag.ContinueOnError)
	start := gatewayRunner(f, func() (node.Conn, error) { t.Fatal("opened transport"); return nil, nil }, nil)
	if f.Parse([]string{"-config", path}) != nil {
		t.Fatal("flag")
	}
	invalid := func(raw string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		err := start(t.Context(), nil, io.Discard)
		if err == nil || strings.Contains(err.Error(), c.Target) || strings.Contains(err.Error(), c.ServerPublicKey) {
			t.Fatal("invalid input accepted or disclosed")
		}
	}
	for _, raw := range []string{`{}`, `null`, string(data) + " {}", `{"userspace":true}`, `{"gateway":false}`} {
		invalid(raw)
	}
	for _, field := range []string{`"Name":`, `"target":null,"name":`, `"no_interface":false,"name":`, `"services":[],"name":`} {
		invalid(strings.Replace(string(data), `"name":`, field, 1))
	}
	invalid(`{"name":"a",` + string(data[1:]))
	invalid(strings.Replace(string(data), `"allow":[`+fmt.Sprintf("%q", c.Allow[0])+`]`, `"allow":[]`, 1))
	for old, replacement := range map[string][]string{
		c.Name: {"", "a.b"}, c.Server: {"localhost:1000", "10.77.0.3:123", "0.0.0.0:123"},
		c.Listen:          {"0.0.0.0:631", "10.77.0.255:631", "10.77.0.1:0", "192.168.1.20:631"},
		c.Target:          {"localhost:80", "10.77.0.3:631", "127.0.0.1:631"},
		c.Allow[0]:        {ids[1].Public().String(), c.ServerPublicKey, "bad"},
		c.ServerPublicKey: {ids[1].Public().String(), "bad"},
	} {
		for _, s := range replacement {
			invalid(strings.Replace(string(data), old, s, 1))
		}
	}
	for _, args := range [][]string{{"gateway"}, {"gateway", "-config", path, "-config", path}, {"gateway", c.Target}, {"gateway", "-unknown", c.Target}} {
		if err := run(t.Context(), args, io.Discard); err == nil || strings.Contains(err.Error(), c.Target) {
			t.Fatal("argument handling")
		}
	}
}

func TestGatewayCommand(t *testing.T) {
	path, c, ids := gatewayFixture(t)
	// Both clients are requested locally. Only the first has server approval.
	c.Allow = append(c.Allow, ids[3].Public().String())
	data, _ := json.Marshal(c)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := serverConfig{Network: c.Network, Gateway: &gatewayPolicy{Member: ids[1].Public(), Allow: []wire.Key{ids[2].Public()}}}
	for i, id := range ids[1:] {
		cfg.Nodes = append(cfg.Nodes, coord.NodeConfig{Name: fmt.Sprint("n", i), PublicKey: id.Public(), IP: netip.MustParseAddr(fmt.Sprintf("10.77.0.%d", i+2))})
	}
	raw, _ := json.Marshal(cfg)
	var parsed serverConfig
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	bad := parsed.coord()
	bad.GatewayTargets[ids[1].Public()] = []wire.Key{ids[0].Public()}
	if _, err := coord.New(ids[0], bad, log); err == nil {
		t.Fatal("server accepted as a gateway client")
	}
	s, err := coord.New(ids[0], parsed.coord(), log)
	if err != nil {
		t.Fatal(err)
	}
	var sim simnet.Network
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	launch := func(fn func() error) {
		wg.Go(func() {
			if err := fn(); err != nil {
				t.Error(err)
			}
		})
	}
	online, withdraw := context.WithCancel(ctx)
	defer withdraw()
	endpoint := netip.MustParseAddrPort(c.Server)
	launch(func() error { return s.Serve(online, sim.Host(endpoint.Addr().String(), simnet.Open)) })
	ready := make(chan struct{}, 2)
	var clients []*userspace.Stack
	for i, id := range ids[2:] {
		stack, err := userspace.New(tunnel.MTU, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, stack)
		var once sync.Once
		d := tunnel.New(id, stack, func(ip netip.Addr, p netip.Prefix) error {
			if err := stack.Configure(ip, p); err != nil {
				return err
			}
			once.Do(func() { ready <- struct{}{} })
			return nil
		}, log)
		n, err := node.New(node.Config{Identity: id, ServerKey: ids[0].Public(), Log: log, OnTunnel: d.Deliver,
			Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{endpoint}, nil },
			LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		launch(func() error { return n.Run(ctx, sim.Host(fmt.Sprintf("198.51.100.%d", i+2), simnet.Open)) })
		launch(func() error { return d.Run(ctx, n) })
	}
	for range clients {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("clients not ready")
		}
	}
	backend := make(chan net.Conn, 1)
	f := flag.NewFlagSet("gateway", flag.ContinueOnError)
	start := gatewayRunner(f, func() (node.Conn, error) { return sim.Host("198.51.100.1", simnet.Open), nil },
		func(ctx context.Context, network, address string) (net.Conn, error) {
			if network != "tcp4" || address != c.Target {
				t.Error("target changed")
				return nil, net.ErrClosed
			}
			a, b := net.Pipe()
			select {
			case backend <- b:
				return a, nil
			case <-ctx.Done():
				a.Close()
				b.Close()
				return nil, ctx.Err()
			}
		})
	if err := f.Parse([]string{"-config", path}); err != nil {
		t.Fatal(err)
	}
	launch(func() error { return start(ctx, nil, io.Discard) })
	local := netip.MustParseAddrPort(c.Listen)
	front, err := clients[0].Dial(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	var back net.Conn
	select {
	case back = <-backend:
	case <-ctx.Done():
		t.Fatal("missing backend")
	}
	defer back.Close()
	back.SetDeadline(time.Now().Add(18 * time.Second))
	request := "POST /ipp/print HTTP/1.1\r\nHost: other.invalid\r\nContent-Type: application/ipp\r\nContent-Length: 0\r\n\r\n"
	if _, err := io.WriteString(front, request); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(request))
	if _, err := io.ReadFull(back, buf); err != nil || string(buf) != request {
		t.Fatal("IPP request not passed through")
	}
	denied := func(i int) {
		attempt, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		if conn, err := clients[i].Dial(attempt, local); err == nil {
			conn.Close()
			t.Fatal("unauthorized client admitted")
		}
		select {
		case b := <-backend:
			b.Close()
			t.Fatal("unauthorized dial")
		default:
		}
	}
	denied(1)
	withdraw()
	if _, err := back.Read(buf); err != io.EOF {
		t.Fatalf("expected revocation, got %v", err)
	}
	denied(0)
}

func TestGatewayMemberRemoval(t *testing.T) {
	path, c, ids := gatewayFixture(t)
	dir := filepath.Dir(path)
	if err := os.WriteFile(filepath.Join(dir, "server.key"), []byte(ids[0].EncodePrivate()), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := serverConfig{Listen: ":47700", Network: c.Network, PrivateKeyFile: "server.key", Gateway: &gatewayPolicy{Member: ids[1].Public(), Allow: []wire.Key{ids[2].Public(), ids[3].Public()}}}
	for i, id := range ids[1:] {
		cfg.Nodes = append(cfg.Nodes, coord.NodeConfig{Name: fmt.Sprint("n", i), PublicKey: id.Public(), IP: netip.MustParseAddr(fmt.Sprintf("10.77.0.%d", i+2))})
	}
	file := filepath.Join(dir, "server.json")
	data, err := json.Marshal(cfg)
	if err != nil || os.WriteFile(file, data, 0600) != nil {
		t.Fatal("server fixture")
	}
	for _, name := range []string{"n1", "n0"} {
		if err := run(t.Context(), []string{"member", "remove", name, "-config", file}, io.Discard); err != nil {
			t.Fatal(err)
		}
		var got serverConfig
		if err := loadConfig(file, &got); err != nil {
			t.Fatal(err)
		}
		if name == "n1" && (got.Gateway == nil || len(got.Gateway.Allow) != 1 || got.Gateway.Allow[0] != ids[3].Public()) {
			t.Fatal("removal did not preserve only the other client")
		}
		if name == "n0" && got.Gateway != nil {
			t.Fatal("gateway removal left an active policy")
		}
	}
}
