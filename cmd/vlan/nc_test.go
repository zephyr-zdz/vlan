package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// TestUserspace runs a server and two nodes without rights, as a user would.
func TestUserspace(t *testing.T) {
	t.Run("discovery", func(t *testing.T) { testUserspace(t, false, nil) })
	t.Run("no_discovery", func(t *testing.T) { testUserspace(t, true, nil) })
	t.Run("small_mtu", func(t *testing.T) {
		mtu := 1080
		testUserspace(t, true, &mtu)
	})
}

func testUserspace(t *testing.T, noDiscovery bool, mtu *int) {
	dir, err := os.MkdirTemp("", "vlan") // t.TempDir can be too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	in := func(name string) string { return filepath.Join(dir, name) }
	key := func(name string) wire.Key {
		if err := keygen(in(name), io.Discard); err != nil {
			t.Fatal(err)
		}
		id, err := loadIdentity(in(name))
		if err != nil {
			t.Fatal(err)
		}
		return id.Public()
	}
	write := func(name string, config any) {
		data, err := json.Marshal(config)
		if err == nil {
			err = os.WriteFile(in(name), data, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	var serverLog bytes.Buffer
	done := make(chan error)
	started := 0
	start := func(args ...string) {
		started++
		args = append(args, "-log", in(fmt.Sprint(args[0], started, ".log")))
		go func() { done <- run(ctx, args, io.Discard) }()
	}
	t.Cleanup(func() {
		cancel()
		for range started {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
		if t.Failed() {
			t.Logf("server:\n%s", &serverLog)
			logs, _ := filepath.Glob(in("*.log"))
			for _, file := range logs {
				text, _ := os.ReadFile(file)
				t.Logf("%s:\n%s", filepath.Base(file), text)
			}
		}
	})

	// echo returns the port of a service that listens on this machine only.
	echo := func() uint16 {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { listener.Close() })
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				go func() { _, _ = io.Copy(conn, conn); conn.Close() }()
			}
		}()
		return listener.Addr().(*net.TCPAddr).AddrPort().Port()
	}
	listed, hidden := echo(), echo()

	server, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	coordinator, err := coord.New(server, coord.Config{Network: netip.MustParsePrefix("10.77.0.0/24"),
		Nodes: []coord.NodeConfig{
			{Name: "Lab", PublicKey: key("lab.key"), IP: netip.MustParseAddr("10.77.0.2")},
			{Name: "home", PublicKey: key("home.key"), IP: netip.MustParseAddr("10.77.0.3")},
		}}, slog.New(slog.NewTextHandler(&serverLog, nil)))
	if err != nil {
		t.Fatal(err)
	}
	// Keep the port bound so neither node can take it during startup.
	conn, err := listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := conn.LocalAddr().String()
	started++
	go func() { done <- coordinator.Serve(ctx, conn) }()
	for _, name := range []string{"lab", "home"} {
		config := nodeConfig{Listen: "127.0.0.1:0", PrivateKeyFile: name + ".key", ControlSocket: name + ".sock", Userspace: true, NoUPnP: true, NoBypass: true}
		config.NoDiscovery = noDiscovery
		config.MTU = mtu
		if name == "lab" {
			config.Services = []wire.Offer{{Name: "Echo", Port: listed, Protocol: "tcp"}, {Name: "SSH", Port: 22, Protocol: "tcp"}}
		}
		config.Server.Address, config.Server.PublicKey = address, server.Public()
		write(name+".json", config)
	}
	start("node", "-config", in("lab.json"))
	start("node", "-config", in("home.json"))

	var out bytes.Buffer
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		out.Reset()
		err := run(t.Context(), []string{"doctor", "lab", "-tcp", fmt.Sprint(listed), "-socket", in("home.sock")}, &out)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no connection: %v\n%s", err, &out)
		}
	}

	// Only lab publishes a list. SSH has a known port and is also announced
	// automatically unless discovery is disabled. Neither test dials that port.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		s, err := control.Status(t.Context(), in("home.sock"))
		if err == nil && len(s.Peers) == 1 && len(s.Peers[0].Offers) == 2 {
			p := s.Peers[0]
			if noDiscovery && len(p.Services) != 0 || !noDiscovery && (len(p.Services) != 1 || p.Services[0] != 22) {
				t.Errorf("unexpected automatic announcements %v", p.Services)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing explicit offers: %+v, %v", s.Peers, err)
		}
	}
	s, err := control.Status(t.Context(), in("lab.sock"))
	if err != nil || len(s.Peers) != 1 || len(s.Peers[0].Offers) != 0 || len(s.Peers[0].Services) != 0 {
		t.Errorf("expected no announcements from home: %+v, %v", s.Peers, err)
	}

	nc := func(input string, args ...string) (string, error) {
		ncInput = strings.NewReader(input)
		defer func() { ncInput = os.Stdin }()
		var out bytes.Buffer
		err := run(t.Context(), append([]string{"nc", "-socket", in("home.sock")}, args...), &out)
		return out.String(), err
	}
	long := strings.Repeat("0123456789abcdef", 1<<12)
	for _, device := range []string{"lab", "Lab", "lab.vlan", "10.77.0.2"} {
		if got, err := nc(long, device, fmt.Sprint(listed)); err != nil || got != long {
			t.Errorf("%s: got %d of %d bytes, %v", device, len(got), len(long), err)
		}
	}
	for want, args := range map[string][]string{
		"refused":             {"lab", fmt.Sprint(hidden)},
		"has not heard of":    {"printer", "22"},
		"is this device":      {"home", "22"},
		"not a port":          {"lab", "ssh"},
		"vlan nc DEVICE PORT": {"lab"},
	} {
		if out, err := nc("", args...); err == nil || !strings.Contains(err.Error(), want) || out != "" {
			t.Errorf("%q: %q, %v", args, out, err)
		}
	}
	// The control socket leads to members only.
	for _, to := range []string{"127.0.0.1:" + fmt.Sprint(hidden), "10.77.0.3:22", "10.77.0.9:22"} {
		if _, err := control.Connect(t.Context(), in("home.sock"), netip.MustParseAddrPort(to)); err == nil || !strings.Contains(err.Error(), "no other device") {
			t.Errorf("%s: %v", to, err)
		}
	}
	out.Reset()
	if err := run(t.Context(), []string{"status", "-socket", in("home.sock")}, &out); err != nil || !strings.Contains(out.String(), "vlan nc") {
		t.Errorf("status: %v\n%s", err, &out)
	}
	log, err := os.ReadFile(in("node2.log"))
	if strings.Contains(string(log), "no_discovery disables only automatic discovery") != noDiscovery {
		t.Errorf("unexpected discovery warning in %s", log)
	}
	if err != nil || !strings.Contains(string(log), "device=home") {
		t.Errorf("the log does not name the device: %v\n%s", err, log)
	}
}

func TestNodeMTU(t *testing.T) {
	for _, tc := range []struct {
		config string
		want   int // zero for an invalid configuration
	}{
		{`{}`, 1280},
		{`{"no_interface":true}`, 1280},
		{`{"mtu":576}`, 576},
		{`{"userspace":true,"mtu":1080}`, 1080},
		{`{"mtu":1420}`, 1420},
		{`{"mtu":0}`, 0},
		{`{"mtu":-1}`, 0},
		{`{"mtu":575}`, 0},
		{`{"userspace":true,"mtu":1421}`, 0},
		{`{"no_interface":true,"mtu":1080}`, 0},
	} {
		var config nodeConfig
		if err := json.Unmarshal([]byte(tc.config), &config); err != nil {
			t.Fatal(err)
		}
		err := config.check()
		if tc.want == 0 {
			if err == nil || !strings.Contains(err.Error(), "mtu") {
				t.Errorf("%s: expected an mtu error, got %v", tc.config, err)
			}
		} else if err != nil || config.mtu() != tc.want {
			t.Errorf("%s: got %d, %v, want %d", tc.config, config.mtu(), err, tc.want)
		}
	}
}

func TestNetworkCategoryConfig(t *testing.T) {
	for _, tc := range []struct {
		fields string
		ok     bool
	}{
		{`{}`, true},
		{`{"network_category":"private"}`, true},
		{`{"network_category":"public"}`, true},
		{`{"network_category":"Private"}`, false},
		{`{"network_category":"domain"}`, false},
		{`{"network_category":"private","no_interface":true}`, false},
	} {
		var config nodeConfig
		if err := json.Unmarshal([]byte(tc.fields), &config); err != nil {
			t.Fatal(err)
		}
		if err := config.check(); (err == nil) != tc.ok || err != nil && !strings.Contains(err.Error(), "network_category") {
			t.Errorf("%s: got %v", tc.fields, err)
		}
	}
}

func TestUserspaceConfig(t *testing.T) {
	offers := []wire.Offer{{Name: "a", Port: 22, Protocol: "tcp"}, {Name: "b", Port: 80, Protocol: "http"}}
	for want, config := range map[string]nodeConfig{
		"":                  {Userspace: true, Services: offers, NoHosts: true, NoDiscovery: true, NoRelay: true},
		"no_interface":      {Userspace: true, NoInterface: true},
		"capture_broadcast": {Userspace: true, CaptureBroadcast: true},
		"network_category":  {Userspace: true, NetworkCategory: "private"},
		"udp":               {Userspace: true, Services: append(offers, wire.Offer{Name: "c", Port: 53, Protocol: "udp"})},
	} {
		if err := config.check(); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v", want, err)
		}
	}
	if err := (nodeConfig{Services: []wire.Offer{{Name: "c", Port: 53, Protocol: "udp"}}}).check(); err != nil {
		t.Errorf("udp with an interface: %v", err)
	}
	t.Chdir(t.TempDir())
	if out, err := cli(t, "init", "node", wire.Key{1}.String()+"@vps.example.com", "-userspace"); err != "" || strings.Contains(out, "sudo vlan service install node") {
		t.Errorf("init: %q, %s", out, err)
	}
	var config nodeConfig
	if err := loadConfig("node.json", &config); err != nil || !config.Userspace {
		t.Errorf("created %+v, %v", config, err)
	}
	if err := checkRights("node.json"); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile("other.json", []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkRights("other.json"); err == nil || !strings.Contains(err.Error(), "userspace") {
		t.Errorf("a node with an interface, but without rights: %v", err)
	}
}

type exchangeConn struct {
	net.Conn
	writeErr, closeErr error
}

func (c exchangeConn) Write(p []byte) (int, error) {
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	return c.Conn.Write(p)
}
func (c exchangeConn) CloseWrite() error { return c.closeErr }

func TestExchangeFailures(t *testing.T) {
	failure := errors.New("stream failed")
	for _, tt := range []struct {
		name               string
		input              io.Reader
		writeErr, closeErr error
	}{
		{"read", iotest.ErrReader(failure), nil, nil},
		{"write", strings.NewReader("data"), failure, nil},
		{"half-close", strings.NewReader(""), nil, failure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, b := net.Pipe()
			defer b.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := exchange(ctx, exchangeConn{a, tt.writeErr, tt.closeErr}, tt.input, io.Discard); !errors.Is(err, failure) {
				t.Fatalf("got %v, want stream failure", err)
			}
		})
	}
}

func TestExchangeIdleInput(t *testing.T) {
	for _, stop := range []string{"peer EOF", "cancel"} {
		t.Run(stop, func(t *testing.T) {
			a, b := net.Pipe()
			defer b.Close()
			in, w := io.Pipe()
			defer w.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if stop == "cancel" {
				cancel()
			} else {
				b.Close()
			}
			if err := exchange(ctx, exchangeConn{Conn: a}, in, io.Discard); err != nil || ctx.Err() == context.DeadlineExceeded {
				t.Fatalf("exchange: %v, context: %v", err, ctx.Err())
			}
		})
	}
}
