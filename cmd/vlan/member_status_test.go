package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestMemberStatusOutput(t *testing.T) {
	help, err := cli(t, "help", "member", "status")
	if err != "" || !strings.Contains(help, "-json") || !strings.Contains(help, "loaded configuration") {
		t.Fatal(help, err)
	}
	at := time.Unix(1234, 0).UTC()
	s := coord.Membership{Revision: strings.Repeat("a", 64), Members: []coord.MemberStatus{
		{Slot: 1, State: "offline", LastConfirmed: at, LastReport: "compact"},
		{Slot: 2, State: "pending"},
		{Slot: 3, State: "applied", LastConfirmed: at, LastReport: "checked"},
		{Slot: 4, State: "unsupported", Reason: "no_capability"},
		{Slot: 5, State: "unsupported", Reason: "packet_limit"},
	}}
	if !validMembership(s) {
		t.Fatal(s)
	}
	for _, asJSON := range []bool{true, false} {
		var out bytes.Buffer
		if err := printMembership(&out, s, asJSON); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{s.Revision, "offline", "pending", "applied", "unsupported", "no_capability", "packet_limit", "checked", "compact", at.Format(time.RFC3339)} {
			if !strings.Contains(out.String(), want) {
				t.Fatal(out.String(), want)
			}
		}
	}
	for _, bad := range []coord.MemberStatus{{Slot: 1, State: "applied"}, {Slot: 2, State: "pending"}, {Slot: 1, State: "unsupported", Reason: "\x1b"}, {Slot: 1, State: "offline", LastReport: "private"}, {Slot: 1, State: "unknown"}} {
		s.Members[0] = bad
		if validMembership(s) {
			t.Fatal(bad)
		}
	}
}

func TestMemberIPC(t *testing.T) {
	dir := privateFixtureDir(t)
	path := filepath.Join(dir, "synthetic.json")
	unavailable := func() {
		t.Helper()
		out, err := cli(t, "member", "status", "-json", "-config", path)
		if out != "{\"error\":\"unavailable\"}\n" || (!strings.Contains(err, "member status") || strings.Contains(err, dir)) {
			t.Fatal(out, err)
		}
	}
	unavailable()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	e := serverEndpoint(path, "")
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	client, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	cfg := coord.Config{Network: netip.MustParsePrefix("10.77.0.0/24"), Nodes: []coord.NodeConfig{
		{Name: "private\x1b", PublicKey: client.Public(), IP: netip.MustParseAddr("10.77.0.1")},
	}}
	s, err := coord.New(id, cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	stop, err := serveMembership(e, s.Membership)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err := serveMembership(e, s.Membership); err == nil {
		t.Fatal("replaced existing listener")
	}
	if _, err := cli(t, "member", "status", "-config", filepath.Join(dir, "node.json")); err == "" {
		t.Fatal("accepted different endpoint")
	}
	for _, args := range [][]string{nil, {"-json"}} {
		out, msg := cli(t, append([]string{"member", "status", "-config", path}, args...)...)
		if msg != "" || !strings.Contains(out, "offline") || !strings.Contains(out, s.Membership().Revision) {
			t.Fatal(out, msg)
		}
		for _, secret := range []string{dir, "private", "10.77", client.Public().String(), id.Public().String()} {
			if strings.Contains(out, secret) {
				t.Fatal("disclosed private data")
			}
		}
		if len(args) > 0 {
			want, _ := json.Marshal(s.Membership())
			if strings.TrimSpace(out) != string(want) {
				t.Fatal(out)
			}
		}
	}
	c, err := net.DialTimeout("unix", e.address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	io.WriteString(c, "GET /v1/status HTTP/1.1\r\n\r\n")
	if data, _ := io.ReadAll(c); len(data) > 0 {
		t.Fatal("answered node request")
	}
	stop()
	unavailable()
	denied := e
	denied.allow = func(*net.UnixConn) bool { return false }
	stopDenied, err := serveMembership(denied, func() coord.Membership { t.Error("unauthorized snapshot"); return s.Membership() })
	if err != nil {
		t.Fatal(err)
	}
	unavailable()
	stopDenied()
	fake, err := net.Listen("unix", e.address)
	if err != nil {
		t.Fatal(err)
	}
	defer fake.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := fake.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(time.Second))
		io.CopyN(io.Discard, conn, int64(len(membershipProtocol)))
		io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\nprivate")
	}()
	unavailable()
	fake.Close()
	<-done
	if runtime.GOOS == "darwin" {
		stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: e.address, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		stale.SetUnlinkOnClose(false)
		stale.Close()
		restart, err := serveMembership(e, s.Membership)
		if err != nil {
			t.Fatal("stale socket blocked restart")
		}
		restart()
		if err := os.WriteFile(e.address, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := serveMembership(e, s.Membership); err == nil {
			t.Fatal("replaced regular file")
		}
		if b, err := os.ReadFile(e.address); err != nil || string(b) != "fixture" {
			t.Fatal("damaged regular file")
		}
	}
}
