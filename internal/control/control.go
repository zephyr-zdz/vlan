// Package control exposes a running node to local programs, as HTTP over a Unix
// domain socket.
package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
)

const statusPath = "/v1/status"

// DefaultSocket returns the per-user socket path.
func DefaultSocket() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "vlan", "control.sock"), nil
}

// Listen creates the control socket. It replaces the socket of a node that did
// not shut down cleanly but refuses to take over from a running one.
func Listen(socket string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(socket); err == nil {
		if conn, err := net.DialTimeout("unix", socket, time.Second); err == nil {
			conn.Close()
			return nil, fmt.Errorf("another node is already using %s", socket)
		}
		if err := removeSocket(socket); err != nil {
			return nil, err
		}
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func removeSocket(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	// Windows reports sockets as irregular files on some versions.
	if info.Mode()&(os.ModeSocket|os.ModeIrregular) == 0 {
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	return os.Remove(path)
}

// Serve answers requests until ctx is cancelled. It closes listener.
func Serve(ctx context.Context, listener net.Listener, status func() node.Status) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+statusPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(status()) // the client may have gone away
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer context.AfterFunc(ctx, func() { server.Close() })()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Status queries the node that listens on socket.
func Status(ctx context.Context, socket string) (node.Status, error) {
	var status node.Status
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://vlan"+statusPath, nil)
	if err != nil {
		return status, err
	}
	resp, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return status, fmt.Errorf("no running node at %s: %w", socket, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return status, fmt.Errorf("control socket returned %s", resp.Status)
	}
	return status, json.NewDecoder(resp.Body).Decode(&status)
}
