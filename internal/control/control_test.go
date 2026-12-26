package control

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/node"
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
