//go:build !windows

package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The server reports that it is ready only once it has its port.
func TestServerNotifiesSystemd(t *testing.T) {
	dir, err := os.MkdirTemp("", "vlan") // t.TempDir can be too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Chdir(dir)
	socket := filepath.Join(dir, "n")
	systemd, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer systemd.Close()
	t.Setenv("NOTIFY_SOCKET", socket)
	received := func(wait time.Duration) string {
		buf := make([]byte, 100)
		_ = systemd.SetReadDeadline(time.Now().Add(wait))
		n, _ := systemd.Read(buf)
		return string(buf[:n])
	}
	taken, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	if err := keygen("server.key", io.Discard); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	start := func(ctx context.Context, listen string) error {
		config := `{"listen": "` + listen + `", "private_key_file": "server.key", "network": "10.77.0.0/24", "nodes": []}`
		if err := os.WriteFile(serverFile, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		return runServer(ctx, serverFile, log)
	}
	if err := start(t.Context(), taken.LocalAddr().String()); err == nil {
		t.Error("the server started on a port that is in use")
	}
	if got := received(50 * time.Millisecond); got != "" {
		t.Errorf("without a port it reported %q", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- start(ctx, "127.0.0.1:0") }()
	if got := received(5 * time.Second); got != "READY=1" {
		t.Errorf("got %q", got)
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}
