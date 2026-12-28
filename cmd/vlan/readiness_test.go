package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestOfflineReadiness(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("STATE_DIRECTORY", "")
	id := func() *wire.Identity {
		k, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	me, server, p := id(), id().Public(), id().Public()
	const config = "sensitive.json"
	const socket = "sensitive.sock"
	const url = "https://mailbox.invalid/abcdefghijklmnopqrstuvwxyz"
	const mode = "--offline-readiness"
	var cfg nodeConfig
	cfg.Server.PublicKey = server
	cfg.Server.Address = "sensitive.invalid"
	cfg.PrivateKeyFile = "sensitive.key" // intentionally absent
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(config, b)
	path := stateFile(config)
	s := node.State{Time: time.Now().UTC().Add(-time.Hour), Node: me.Public(), Server: server,
		Self:  wire.Registered{Name: "sensitive", IP: netip.MustParseAddr("10.77.0.2"), Network: netip.MustParsePrefix("10.77.0.0/24"), Members: wire.Members{}.With(me.Public()).With(p), Mailbox: url},
		Peers: []wire.Peer{{Name: "sensitive-peer", Key: p, IP: netip.MustParseAddr("10.77.0.3"), Endpoints: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:42")}}}}
	check := func(want string, args ...string) string {
		t.Helper()
		out, why := cli(t, append([]string{"doctor", mode}, args...)...)
		for _, token := range []string{"sensitive", "mailbox.invalid", "abcdefghi", "10.77.", "192.0.", server.String(), p.String(), me.Public().String()} {
			if strings.Contains(out+why, token) {
				t.Fatal("private output")
			}
		}
		if why != "" || !strings.Contains(out, want) {
			t.Fatalf("expected %s", want)
		}
		return out
	}
	check("offline", "-socket", socket)
	check("config_unavailable", "-config", "sensitive-absent")
	check("missing", "-config", config)
	write(path, []byte(`{"sensitive":`))
	check("invalid", "-config", config)
	save := saveState(path, slog.New(slog.DiscardHandler))
	if !save(s) {
		t.Fatal("save")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write(path, append([]byte(`{"Time":null,`), data[1:]...))
	check("invalid", "-config", config)
	// The JSON decoder accepts long s as a case alias of ASCII s.
	write(path, append([]byte(`{"ſelf":null,`), data[1:]...))
	check("invalid", "-config", config)
	write(path, data)
	out := check("unverified_node", "-config", config, "-json")
	var result node.Readiness
	if json.Unmarshal([]byte(out), &result) != nil || !result.Snapshot.Confirmed.Equal(s.Time) || result.Snapshot.Mailbox != "configured" || result.Snapshot.Age < 3600 || !result.Snapshot.Peers[0].Endpoint {
		t.Fatal("wrong saved evidence")
	}
	if got := check("device-1", "-config", config, "-json"); strings.Contains(got, "selected_peer") {
		t.Fatal("unexpected selection")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(data, got) {
		t.Fatal("file changed")
	}
	// A laptop has just one saved peer. The default report looks the
	// same if that peer is NAS or another device with an endpoint.
	for _, name := range []string{"NAS", "desktop"} {
		s.Self.Name = "laptop"
		s.Peers[0].Name = name
		if !save(s) {
			t.Fatal("fixture save")
		}
		want := "not_listed"
		if name == "NAS" {
			want = "remembered"
		}
		got := check(`"selected_peer":"`+want+`"`, "-config", config, "-peer", "NAS", "-json")
		if strings.Contains(got, "device-") || strings.Contains(got, "NAS") || strings.Contains(got, "desktop") || strings.Contains(got, "laptop") {
			t.Fatal("echoed roster or selector")
		}
	}
	s.Self.Mailbox = ""
	s.Time = time.Now().Add(-8 * 24 * time.Hour)
	if !save(s) {
		t.Fatal("save")
	}
	check("No mailbox", "-config", config)
	check("expired", "-config", config, "-json")
	s.Server = p
	if !save(s) {
		t.Fatal("save")
	}
	check("key_mismatch", "-config", config)
	for _, args := range [][]string{{"-peer="}, {"-peer", strings.Repeat("x", 64)}, {"lab"}, {"-tcp", "42"}, {"-config", config, "-socket", socket}, {"-config="}, {"sensitive", "sensitive"}, {"-json=sensitive"}} {
		out, why := cli(t, append([]string{"doctor", mode}, args...)...)
		if out != "" || why == "" || strings.Contains(why, "sensitive") {
			t.Fatal("unsafe flag handling")
		}
	}
	if _, why := cli(t, "doctor", "-socket", mode, "lab"); why == "" || !strings.Contains(why, "invalid offline") {
		t.Fatal("missing socket value")
	}
	if _, why := cli(t, "doctor", "-config", config, "lab"); why == "" {
		t.Fatal("accepted config without readiness")
	}
	n, err := node.New(node.Config{Identity: me, ServerKey: server})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	serve := func(fn func(string) node.Readiness, run func()) {
		t.Helper()
		l, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- control.Serve(ctx, l, control.Source{Readiness: fn, Status: func() node.Status { calls.Add(1); return node.Status{} }})
		}()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
		run()
	}
	serve(nil, func() { check("old_daemon", "-socket", socket) })
	serve(func(name string) node.Readiness { return localReadiness(n, path, name) }, func() {
		check("key_mismatch", "-socket", socket)
		write(path, data)
		check("unverified_roster", "-socket", socket)
		check("unconfirmed", "-socket", socket, "-json")
		check("Selected peer  remembered", "-peer", "sensitive-peer", "-socket", socket)
		check("not_listed", "-peer", "Sensitive-peer", "-socket", socket, "-json")
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(data, got) {
			t.Fatal("selected peer query changed file")
		}
	})
	serve(func(string) node.Readiness {
		return node.Readiness{Memory: node.Evidence{State: url}, Snapshot: node.Evidence{State: "compatible", Selected: url, Mailbox: url, Peers: []node.RememberedPeer{{Alias: url}}}}
	}, func() {
		check("device-1", "-socket", socket, "-json")
		if got := check(`"selected_peer":"unknown"`, "-socket", socket, "-peer", "sensitive-peer", "-json"); strings.Contains(got, "device-") {
			t.Fatal("unexpected roster")
		}
	})
	if calls.Load() != 0 {
		t.Fatal("queried ordinary status")
	}
	if files, err := os.ReadDir("."); err != nil || len(files) != 2 {
		t.Fatal("unexpected files")
	}
}
