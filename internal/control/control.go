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
	"runtime"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
)

const (
	statusPath  = "/v1/status"
	historyPath = "/v1/history"
)

// SystemSocket returns the socket of a node that runs as a service or as root.
func SystemSocket() (string, error) {
	if runtime.GOOS != "windows" {
		return "/var/run/vlan/control.sock", nil
	}
	dir := os.Getenv("ProgramFiles")
	if dir == "" {
		return "", errors.New("the environment variable ProgramFiles is not set")
	}
	return filepath.Join(dir, "vlan", "run", "control.sock"), nil
}

// ListenSocket returns the default socket for a node to listen on. The Windows
// service names its socket explicitly.
func ListenSocket() (string, error) {
	if os.Geteuid() == 0 { // never on Windows
		return SystemSocket()
	}
	return userSocket()
}

// ClientSocket returns the default socket for finding a running node.
func ClientSocket() (string, error) {
	if socket, err := SystemSocket(); err == nil && isSocket(socket) {
		return socket, nil
	}
	return userSocket()
}

func userSocket() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "vlan", "control.sock"), nil
}

// Listen creates the control socket. It replaces the socket of a node that did
// not shut down cleanly but refuses to take over from a running one. A node that
// runs as root gives access to the user with the ID owner, unless that is negative.
func Listen(socket string, owner int) (net.Listener, error) {
	mode := os.FileMode(0o700)
	system, err := SystemSocket()
	if err != nil {
		return nil, err
	}
	if socket == system {
		mode = 0o755 // the socket itself is protected
	}
	if err := os.MkdirAll(filepath.Dir(socket), mode); err != nil {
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
	if owner >= 0 && socket == system {
		if err := os.Lchown(socket, owner, -1); err != nil {
			listener.Close()
			return nil, err
		}
	}
	return listener, nil
}

func removeSocket(path string) error {
	if !isSocket(path) {
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	return os.Remove(path)
}

func isSocket(path string) bool {
	info, err := os.Lstat(path)
	// Windows reports sockets as irregular files on some versions.
	return err == nil && info.Mode()&(os.ModeSocket|os.ModeIrregular) != 0
}

// Source is what a node shows to local programs.
type Source struct {
	Status  func() node.Status
	History func() node.History
}

// Serve answers requests until ctx is cancelled. It closes listener.
func Serve(ctx context.Context, listener net.Listener, source Source) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+statusPath, func(w http.ResponseWriter, _ *http.Request) { answer(w, source.Status()) })
	mux.HandleFunc("GET "+historyPath, func(w http.ResponseWriter, _ *http.Request) { answer(w, source.History()) })
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer context.AfterFunc(ctx, func() { server.Close() })()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func answer(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value) // the client may have gone away
}

// ErrTooOld means that the running node does not know the request yet.
var ErrTooOld = errors.New("the running node is an older version")

// Status queries the node that listens on socket.
func Status(ctx context.Context, socket string) (status node.Status, err error) {
	err = get(ctx, socket, statusPath, &status)
	return status, err
}

// History asks the node that listens on socket what happened to its connections.
func History(ctx context.Context, socket string) (history node.History, err error) {
	err = get(ctx, socket, historyPath, &history)
	return history, err
}

func get(ctx context.Context, socket, path string, value any) error {
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://vlan"+path, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach a running node at %s: %w", socket, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return json.NewDecoder(resp.Body).Decode(value)
	case http.StatusNotFound:
		return ErrTooOld
	}
	return fmt.Errorf("control socket returned %s", resp.Status)
}
