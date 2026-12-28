// Package control exposes a running node to local programs, as HTTP over a Unix
// domain socket.
package control

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/pipe"
)

const (
	peerHeader    = "X-Vlan-Readiness-Peer"
	readinessPath = "/v1/offline-readiness"
	statusPath    = "/v1/status"
	historyPath   = "/v1/history"
	connectPath   = "/v1/connect"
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
	system, err := SystemSocket()
	if err != nil {
		system = ""
	}
	own, err := userSocket()
	return chooseSocket(system, own, err)
}

// chooseSocket prefers the node of the system, unless it belongs to somebody else and this
// user has one too.
func chooseSocket(system, own string, ownErr error) (string, error) {
	if !isSocket(system) {
		return own, ownErr
	}
	if own != "" && isSocket(own) {
		conn, err := net.DialTimeout("unix", system, time.Second)
		if errors.Is(err, os.ErrPermission) {
			return own, nil
		}
		if err == nil {
			conn.Close()
		}
	}
	return system, nil
}

// MachineID reads a Linux machine ID. An uninitialized image has no identity
// with which to claim an installation in a shared home directory.
func MachineID(path string) string {
	data, err := os.ReadFile(path)
	id := strings.TrimSpace(string(data))
	if err != nil || id == "uninitialized" {
		return ""
	}
	return id
}

// userSocket returns the socket for a node that an ordinary user runs. On Linux it is in a
// directory that belongs to this machine, because some machines share the home directory.
func userSocket() (string, error) {
	var home string
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		home, _ = os.UserHomeDir()
	}
	return userSocketAt(home, RuntimeDir(), "/etc/machine-id")
}

func userSocketAt(home, dir, machineFile string) (string, error) {
	// A standalone user node can start before login and outlive the runtime
	// directory. Its installation is bound to this machine, even on shared homes.
	if home != "" {
		shared := filepath.Join(home, ".config", "vlan")
		if id, err := os.ReadFile(filepath.Join(shared, "daemon")); err == nil {
			machine := MachineID(machineFile)
			if machine == "" || len(id) == 0 || string(id) == "uninitialized" {
				return "", errors.New("cannot confirm that the standalone node belongs to this machine")
			}
			if string(id) == machine {
				return filepath.Join(shared, "control.sock"), nil
			}
			// A different host can run its own node with a local runtime
			// directory. Never fall back to the other host's socket.
			if dir == "" || filepath.Join(dir, "vlan") == shared {
				return "", errors.New("another machine owns the shared node; a local runtime directory is required")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	if dir == "" {
		var err error
		if dir, err = os.UserConfigDir(); err != nil {
			return "", err
		}
	}
	return filepath.Join(dir, "vlan", "control.sock"), nil
}

// RuntimeDir returns the directory that systemd creates for the user, or nothing if there
// is none. The variable is missing in some sessions, for example after su.
func RuntimeDir() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(dir) {
		return dir
	}
	dir := "/run/user/" + strconv.Itoa(os.Geteuid())
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return dir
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
	Readiness func(string) node.Readiness
	Status    func() node.Status
	History   func() node.History
	// Connect opens a TCP connection to another device. It is nil if the node has an
	// interface, through which programs can do that themselves.
	Connect func(ctx context.Context, to netip.AddrPort) (pipe.Conn, error)
}

// Serve answers requests until ctx is cancelled. It closes listener.
func Serve(ctx context.Context, listener net.Listener, source Source) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+statusPath, func(w http.ResponseWriter, _ *http.Request) { answer(w, source.Status()) })
	mux.HandleFunc("GET "+historyPath, func(w http.ResponseWriter, _ *http.Request) { answer(w, source.History()) })
	if source.Readiness != nil {
		mux.HandleFunc("GET "+readinessPath, func(w http.ResponseWriter, r *http.Request) {
			b, err := base64.RawURLEncoding.DecodeString(r.Header.Get(peerHeader))
			if err != nil || len(b) > 63 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			answer(w, source.Readiness(string(b)))
		})
	}
	if source.Connect != nil {
		mux.HandleFunc("GET "+connectPath, func(w http.ResponseWriter, r *http.Request) { connect(ctx, w, r, source) })
	}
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

// connect turns the connection of a request into one to another device.
func connect(ctx context.Context, w http.ResponseWriter, r *http.Request, source Source) {
	to, err := netip.ParseAddrPort(r.FormValue("to"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	remote, err := source.Connect(r.Context(), to)
	if err != nil {
		code := http.StatusBadGateway
		switch {
		case errors.Is(err, syscall.ECONNREFUSED):
			code = http.StatusServiceUnavailable
		case errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
			code = http.StatusGatewayTimeout
		}
		http.Error(w, err.Error(), code)
		return
	}
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		remote.Close()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	local := &stream{UnixConn: conn.(*net.UnixConn), reader: buffered.Reader}
	_ = conn.SetDeadline(time.Time{})
	if _, err := io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+protocol+"\r\n\r\n"); err != nil {
		remote.Close()
		conn.Close()
		return
	}
	_ = pipe.Join(ctx, local, remote) // either side may go away
}

// protocol is what a connection carries after the answer to a request for one: the bytes of
// the TCP connection and nothing else.
const protocol = "vlan-tcp"

// stream is a connection of which the beginning may have been read already.
type stream struct {
	*net.UnixConn
	reader *bufio.Reader
}

func (s *stream) Read(p []byte) (int, error) { return s.reader.Read(p) }

// Connect asks the node that listens on socket for a TCP connection to another device. The
// node must have no interface.
func Connect(ctx context.Context, socket string, to netip.AddrPort) (pipe.Conn, error) {
	conn, err := new(net.Dialer).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("cannot reach a running node at %s: %w", socket, err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	fail := func(err error) (pipe.Conn, error) {
		conn.Close()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("connect to %v: %w", to, err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://vlan"+connectPath+"?to="+to.String(), nil)
	if err != nil {
		return fail(err)
	}
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", protocol)
	if err := request.Write(conn); err != nil {
		return fail(err)
	}
	reader := bufio.NewReader(conn)
	answer, err := http.ReadResponse(reader, request)
	if err != nil {
		return fail(err)
	}
	switch answer.StatusCode {
	case http.StatusSwitchingProtocols:
		if !stop() { // it was cancelled in the last moment
			return fail(ctx.Err())
		}
		return &stream{UnixConn: conn.(*net.UnixConn), reader: reader}, nil
	case http.StatusServiceUnavailable:
		return fail(syscall.ECONNREFUSED)
	case http.StatusGatewayTimeout:
		return fail(os.ErrDeadlineExceeded)
	case http.StatusNotFound:
		return fail(ErrTooOld)
	}
	text, _ := io.ReadAll(io.LimitReader(answer.Body, 1000))
	return fail(errors.New(strings.TrimSpace(string(text))))
}

// ErrTooOld means that the running node does not know the request yet.
var ErrTooOld = errors.New("the running node is an older version")

// Readiness asks only for local membership and cache evidence.
func Readiness(ctx context.Context, socket, name string) (report node.Readiness, err error) {
	err = getLocal(ctx, socket, readinessPath, name, &report)
	return report, err
}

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
	return getLocal(ctx, socket, path, "", value)
}

func getLocal(ctx context.Context, socket, path, name string, value any) error {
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
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	if path == readinessPath {
		// Keep exact names (including spaces) out of the URL and logs.
		if name != "" {
			req.Header.Set(peerHeader, base64.RawURLEncoding.EncodeToString([]byte(name)))
		}
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	resp, err := client.Do(req)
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
