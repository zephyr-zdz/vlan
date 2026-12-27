package control

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/pipe"
)

// tempSocket avoids t.TempDir, whose paths can exceed the socket path limit.
func tempSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "vlan")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "c.sock")
}

func TestStatusRoundTrip(t *testing.T) {
	socket := tempSocket(t)
	listener, err := Listen(socket, -1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(socket, -1); err == nil {
		t.Fatal("a second node took over the socket")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	want := node.Status{Name: "a", IP: netip.MustParseAddr("10.77.0.2"), Connected: true,
		Peers: []node.PeerStatus{{Name: "b", Path: node.PathRelay}}}
	source := Source{
		Status:  func() node.Status { return want },
		History: func() node.History { return node.History{Peers: []node.PeerHistory{{Name: "b"}}} },
	}
	go func() { done <- Serve(ctx, listener, source) }()

	got, err := Status(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != want.Name || got.IP != want.IP || !got.Connected ||
		len(got.Peers) != 1 || got.Peers[0].Path != node.PathRelay {
		t.Fatalf("got %+v", got)
	}
	if h, err := History(ctx, socket); err != nil || len(h.Peers) != 1 || h.Peers[0].Name != "b" {
		t.Fatalf("got %+v, %v", h, err)
	}
	if err := get(ctx, socket, "/v1/later", nil); !errors.Is(err, ErrTooOld) {
		t.Fatalf("a request that the node does not know: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := Status(context.Background(), socket); err == nil {
		t.Fatal("status succeeded after shutdown")
	}
}

func TestListenKeepsRegularFile(t *testing.T) {
	path := tempSocket(t)
	if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(path, -1); err == nil {
		t.Fatal("Listen replaced a regular file")
	}
	if data, _ := os.ReadFile(path); string(data) != "data" {
		t.Fatal("the regular file was modified")
	}
}

// TestConnect passes data in both directions, one of which ends first.
func TestConnect(t *testing.T) {
	socket := tempSocket(t)
	listener, err := Listen(socket, -1)
	if err != nil {
		t.Fatal(err)
	}
	service, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	go func() {
		for {
			conn, err := service.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(conn, "hello ") // at once, so together with the answer of the node
			_, _ = io.Copy(conn, conn)
			conn.Close()
		}
	}()
	problems := map[uint16]error{1: syscall.ECONNREFUSED, 2: context.DeadlineExceeded, 3: errors.New("strange")}
	source := Source{Connect: func(ctx context.Context, to netip.AddrPort) (pipe.Conn, error) {
		if err := problems[to.Port()]; err != nil {
			return nil, err
		}
		conn, err := new(net.Dialer).DialContext(ctx, "tcp", service.Addr().String())
		if err != nil {
			return nil, err
		}
		return conn.(*net.TCPConn), nil
	}}
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	go func() { done <- Serve(ctx, listener, source) }()

	conn, err := Connect(t.Context(), socket, netip.MustParseAddrPort("10.77.0.3:22"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "world"); err != nil {
		t.Fatal(err)
	}
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(conn); err != nil || string(got) != "hello world" {
		t.Errorf("got %q, %v", got, err)
	}
	conn.Close()

	for port, want := range map[uint16]error{1: syscall.ECONNREFUSED, 2: os.ErrDeadlineExceeded} {
		if _, err := Connect(t.Context(), socket, netip.AddrPortFrom(netip.MustParseAddr("10.77.0.3"), port)); !errors.Is(err, want) {
			t.Errorf("port %d: got %v, want %v", port, err, want)
		}
	}
	if _, err := Connect(t.Context(), socket, netip.MustParseAddrPort("10.77.0.3:3")); err == nil || !strings.Contains(err.Error(), "strange") {
		t.Errorf("got %v", err)
	}

	// The end of the node ends the connections.
	if conn, err = Connect(t.Context(), socket, netip.MustParseAddrPort("10.77.0.3:22")); err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
	if _, err := io.ReadAll(conn); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Error("the connection goes on")
	}
}

func TestConnectNeedsNodeWithoutInterface(t *testing.T) {
	socket := tempSocket(t)
	listener, err := Listen(socket, -1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, listener, Source{}) }()
	if _, err := Connect(t.Context(), socket, netip.MustParseAddrPort("10.77.0.3:22")); !errors.Is(err, ErrTooOld) {
		t.Errorf("got %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestSharedHomeSocket(t *testing.T) {
	home, local := t.TempDir(), t.TempDir()
	dir := filepath.Join(home, ".config", "vlan")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	machine := filepath.Join(local, "machine-id")
	localSocket := filepath.Join(local, "vlan", "control.sock")
	sharedSocket := filepath.Join(dir, "control.sock")
	if got, err := userSocketAt(home, local, machine); err != nil || got != localSocket {
		t.Fatalf("no installation: %q, %v", got, err)
	}
	for _, tt := range []struct{ marker, host, runtimeDir, want string }{
		{"a", "a", local, sharedSocket},
		{"a", "a", "", sharedSocket},
		{"a", "b", local, localSocket},
		{"a", "b", "", ""},
		{"a", "b", filepath.Dir(dir), ""},
		{"", "", local, ""},
		{"a", "", local, ""},
		{"uninitialized", "a", local, ""},
		{"a", "uninitialized", local, ""},
	} {
		if err := os.WriteFile(filepath.Join(dir, "daemon"), []byte(tt.marker), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(machine, []byte(tt.host+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := userSocketAt(home, tt.runtimeDir, machine)
		if got != tt.want || (err == nil) != (tt.want != "") {
			t.Errorf("marker %q host %q directory %q: got %q, %v, want %q", tt.marker, tt.host, tt.runtimeDir, got, err, tt.want)
		}
		// A system socket path is configured even when there is no listener.
		client, clientErr := chooseSocket(filepath.Join(local, "absent"), got, err)
		if client != got || !errors.Is(clientErr, err) {
			t.Fatalf("lost the user socket result: %q, %v", client, clientErr)
		}
	}
}

// The node of another user must not hide the one of this user.
func TestChooseSocket(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs permissions that hold for this user")
	}
	system, own := tempSocket(t), tempSocket(t)
	if got, err := chooseSocket(system, own, nil); err != nil || got != own {
		t.Errorf("without any node: %s", got)
	}
	for _, socket := range []string{system, own} {
		listener, err := Listen(socket, -1)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
	}
	if got, err := chooseSocket(system, own, nil); err != nil || got != system {
		t.Errorf("with access to both: %s", got)
	}
	if got, err := chooseSocket(system, "", os.ErrPermission); err != nil || got != system {
		t.Errorf("with only a system socket: %q, %v", got, err)
	}
	if err := os.Chmod(system, 0); err != nil {
		t.Fatal(err)
	}
	if got, err := chooseSocket(system, own, nil); err != nil || got != own {
		t.Errorf("without access to that of the system: %s", got)
	}
	if got, err := chooseSocket(system, own+"x", nil); err != nil || got != system {
		t.Errorf("without a node of this user: %s", got)
	}
}
