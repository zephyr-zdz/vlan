package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/allowance"
	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestBudgetConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STATE_DIRECTORY", dir)
	path := filepath.Join(dir, nodeFile)
	const prefix = `"network":"10.77.0.0/24","bytes_per_utc_hour":`
	for _, raw := range []string{"null", "false", "{}", `{"bytes_per_utc_hour":4096}`, `{"network":"10.0.0.1/24","bytes_per_utc_hour":3000}`,
		"{" + prefix + "0}", "{" + prefix + "2131}", "{" + prefix + "9223372036854775808}", "{" + prefix + `"4096"}`,
		"{" + prefix + "3000.5}", "{" + prefix + `4096,"path":"elsewhere"}`, "{" + prefix + `4096,"bytes_per_utc_hour":5000}`,
		"{" + prefix + `4096},"relay_budget":null`} {
		if err := os.WriteFile(path, []byte(`{"relay_budget":`+raw+"}"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := cli(t, "relay", "init", "-config", path); !strings.Contains(err, "relay_budget") {
			t.Fatal(raw, err)
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if out, err := cli(t, "help", "relay", "init"); err != "" || !strings.Contains(out, "bytes_per_utc_hour") {
		t.Fatal(out, err)
	}
	for _, n := range []uint64{node.MinRelayBudget, 1<<63 - 1} {
		var c nodeConfig
		if err := json.Unmarshal([]byte(fmt.Sprintf(`{"relay_budget":{%s%d},"no_interface":true}`, prefix, n)), &c); err != nil || c.RelayBudget.Bytes != n || c.check() != nil {
			t.Fatal(n, err)
		}
	}
}

// Temporary roots such as /var on macOS may be aliases. Only fixtures
// resolve them. Production requires the original path to be trusted.
func privateFixtureDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestBudgetLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the installed service directory is required on Windows")
	}
	dir := privateFixtureDir(t)
	t.Setenv("STATE_DIRECTORY", dir)
	t.Chdir(dir)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Chmod(dir, 0700))
	if _, err := cli(t, "init", "node", "-relay-only", newKey(t)+"@127.0.0.1:12345"); err != "" {
		t.Fatal(err)
	}
	var c nodeConfig
	must(loadConfig(nodeFile, &c))
	id, err := loadIdentity(c.PrivateKeyFile)
	must(err)
	state := stateFile(nodeFile)
	path := state + ".relay"
	var logs bytes.Buffer
	open := func() (*allowance.Policy, func()) {
		cfg := node.Config{Identity: id, ServerKey: c.Server.PublicKey, NoRelay: c.NoRelay, Log: slog.New(slog.NewTextHandler(&logs, nil))}
		_, closeBudget := attachBudget(&cfg, state, c)
		return cfg.Allowance, closeBudget
	}
	unavailable := func() {
		t.Helper()
		p, closeBudget := open()
		defer closeBudget()
		if p == nil {
			t.Fatal("unlimited after failure")
		}
		if finish, reason := p.Admit(true, 200); finish != nil || reason != "storage" || p.Status(true).Remaining != nil {
			t.Fatal(reason)
		}
	}
	if p, closeBudget := open(); p != nil {
		t.Fatal("default changed")
	} else {
		closeBudget()
	}
	if _, err := cli(t, "relay", "init"); err == "" {
		t.Fatal("allowed absent budget")
	}
	must(json.Unmarshal([]byte(`{"network":"10.77.0.0/24","bytes_per_utc_hour":10000}`), &c.RelayBudget))
	write := func() { b, err := json.Marshal(c); must(err); must(os.WriteFile(nodeFile, b, 0600)) }
	c.NoRelay = true
	write()
	if _, err := cli(t, "relay", "init"); err == "" {
		t.Fatal("initialized with no_relay")
	}
	if p, closeBudget := open(); p != nil {
		t.Fatal("opened with no_relay")
	} else {
		closeBudget()
	}
	c.NoRelay = false
	write()
	unavailable()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("created missing state")
	}
	must(os.Chmod(dir, 0755))
	if _, err := cli(t, "relay", "init"); err == "" {
		t.Fatal("accepted unsafe directory")
	}
	must(os.Chmod(dir, 0700))
	if _, err := cli(t, "relay", "init"); err != "" {
		t.Fatal(err)
	}
	if _, err := cli(t, "relay", "init"); err == "" {
		t.Fatal("replaced ledger")
	}
	p, release := open()
	must(p.Refresh())
	unavailable() // contended
	finish, why := p.Admit(true, 3000)
	if finish == nil {
		t.Fatal(why)
	}
	finish(true)
	release()
	p, release = open()
	if s := p.Status(true); s.Charged != 3000 || s.Reserved != 3000 {
		t.Fatal(s)
	}
	release()
	old := c.Server.PublicKey
	must(c.Server.PublicKey.UnmarshalText([]byte(newKey(t))))
	unavailable()
	c.Server.PublicKey = old
	must(os.Chmod(path, 0644))
	unavailable()
	must(os.Chmod(path, 0600))
	must(os.Link(path, path+".alias"))
	unavailable()
	must(os.Remove(path + ".alias"))
	must(os.Rename(path, path+".saved"))
	must(os.Symlink(path+".saved", path))
	unavailable()
	must(os.Remove(path))
	must(os.WriteFile(path, []byte("broken"), 0600))
	unavailable()
	if _, err := cli(t, "relay", "init"); err == "" {
		t.Fatal("overwrote damaged ledger")
	}
	b, err := os.ReadFile(path)
	must(err)
	if string(b) != "broken" || strings.Contains(logs.String(), dir) || strings.Contains(logs.String(), old.String()) {
		t.Fatal("changed state or exposed binding")
	}
}

func TestBudgetDisplay(t *testing.T) {
	s := &node.RelayStatus{Reason: "paused", Allowance: &allowance.Status{Period: "utc_hour", Reason: "paused", Limit: 4096, Remaining: new(uint64(0)), Until: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}}
	var out bytes.Buffer
	writeRelayStatus(&out, s)
	if !strings.Contains(out.String(), "0 bytes remaining of 4096 per UTC hour") || !strings.Contains(out.String(), "2026-01-02T03:04:05Z") {
		t.Fatal(out.String())
	}
	b, err := json.Marshal(s)
	if err != nil || !bytes.Contains(b, []byte(`"remaining":0`)) || !bytes.Contains(b, []byte(`"period":"utc_hour"`)) {
		t.Fatal(string(b), err)
	}
	s.Allowance.Remaining = nil
	out.Reset()
	writeRelayStatus(&out, s)
	if !strings.Contains(out.String(), "unknown") {
		t.Fatal(out.String())
	}
}

func TestBudgetDaemon(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a private Unix fixture")
	}
	dir := privateFixtureDir(t)
	t.Chdir(dir)
	t.Setenv("STATE_DIRECTORY", "")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Chmod(".", 0700))
	server, err := wire.NewIdentity()
	must(err)
	conn, err := listen("127.0.0.1:0")
	must(err)
	defer conn.Close()
	if _, why := cli(t, "init", "node", "-relay-only", server.Public().String()+"@"+conn.LocalAddr().String()); why != "" {
		t.Fatal(why)
	}
	var c nodeConfig
	must(loadConfig(nodeFile, &c))
	c.Listen, c.ControlSocket = "127.0.0.1:0", "control.sock"
	c.RelayBudget = relayBudget{Bytes: 8192, Network: netip.MustParsePrefix("10.77.0.0/24")}
	id, err := loadIdentity(c.PrivateKeyFile)
	must(err)
	log := slog.New(slog.DiscardHandler)
	coordinator, err := coord.New(server, coord.Config{Network: c.RelayBudget.Network, Nodes: []coord.NodeConfig{{Name: "nas", PublicKey: id.Public(), IP: netip.MustParseAddr("10.77.0.2")}}}, log)
	must(err)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- coordinator.Serve(ctx, conn) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	runOnce := func(reason string, change ...string) {
		t.Helper()
		text, err := json.Marshal(c)
		must(err)
		must(os.WriteFile(nodeFile, text, 0600))
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		result := make(chan error, 1)
		go func() { result <- runNode(ctx, nodeFile, -1, log); close(result) }()
		defer func() {
			cancel()
			if err := <-result; err != nil {
				t.Error(err)
			}
		}()
		for {
			select {
			case err := <-result:
				t.Fatalf("node stopped waiting for %s: %v", reason, err)
			case <-time.After(25 * time.Millisecond):
			}
			s, err := control.Status(ctx, c.ControlSocket)
			if err != nil || !s.Connected || s.Relay == nil || s.Relay.Reason != reason {
				continue
			}
			a := s.Relay.Allowance
			if s.Relay.Ready != (reason == "registered") || (a == nil) != c.NoRelay {
				t.Fatal(s.Relay)
			}
			if a != nil && (a.Period != "utc_hour" || a.Limit != 8192 || reason != "paused" && (a.Remaining == nil) != (reason == "storage")) {
				t.Fatal(a)
			}
			if reason == "registered" || reason == "paused" {
				// The read-only socket and the private handler start independently.
				var marker pauseReply
				if !readPause(stateFile(nodeFile)+".relay.control", &marker) {
					continue
				}
			}
			if len(change) > 0 {
				out, problem := cli(t, append([]string{"relay"}, change...)...)
				if reason == "storage" || reason == "disabled" {
					if problem == "" {
						t.Fatal("accepted change while unavailable")
					}
				} else {
					if problem != "" || !strings.Contains(out, "Relay change saved.") || strings.Contains(out, "Paused until:") != (change[0] == "pause") {
						t.Fatal(out, problem)
					}
					s, err = control.Status(ctx, c.ControlSocket)
					must(err)
					if s.Relay.Allowance.Until.IsZero() != (change[0] == "resume") || !s.Relay.PausedUntil.Equal(s.Relay.Allowance.Until) {
						t.Fatal("wrong live deadline")
					}
				}
			}
			return
		}
	}
	runOnce("storage", "pause", "1m")
	if _, err := cli(t, "relay", "init"); err != "" {
		t.Fatal(err)
	}
	runOnce("registered", "pause", "30m")
	runOnce("paused", "resume")
	runOnce("registered") // previous Run released its lock
	c.NoRelay = true
	runOnce("disabled", "resume")
}
