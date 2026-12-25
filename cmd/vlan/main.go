// Command vlan is the headless program: the server for the VPS, the node for
// every machine, and the tools to manage them.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/netif"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/service"
	"github.com/zephyr-zdz/vlan/internal/tunnel"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const socketBuffer = 4 << 20

const usage = `Usage: vlan <command> [flags]

  keygen -out FILE      create a private key and print its public key
  pubkey -key FILE      print the public key of a private key file
  server -config FILE   run the server that introduces nodes (on the VPS)
  node   -config FILE   run a node
  status [-json]        show the node running on this machine

  service install node|server -config FILE   run in the background from now on
  service restart node|server                read a changed configuration
  service uninstall node|server              stop running in the background
`

type serverConfig struct {
	Listen         string             `json:"listen"`
	PrivateKeyFile string             `json:"private_key_file"`
	Network        netip.Prefix       `json:"network"`
	Nodes          []coord.NodeConfig `json:"nodes"`
	Relay          bool               `json:"relay"` // also relay traffic
}

func (c serverConfig) coord() coord.Config {
	return coord.Config{Network: c.Network, Nodes: c.Nodes, Relay: c.Relay}
}

type nodeConfig struct {
	Listen         string `json:"listen"`
	PrivateKeyFile string `json:"private_key_file"`
	ControlSocket  string `json:"control_socket"` // optional
	NoRelay        bool   `json:"no_relay"`       // do not relay for other nodes
	NoInterface    bool   `json:"no_interface"`   // only relay; needs no root rights
	// CaptureBroadcast sends general broadcasts to the virtual network.
	CaptureBroadcast bool `json:"capture_broadcast"`
	Server           struct {
		Address   string   `json:"address"`
		PublicKey wire.Key `json:"public_key"`
	} `json:"server"`
}

func main() {
	err := supervise(func(ctx context.Context) error { return run(ctx, os.Args[1:], os.Stdout) })
	if err != nil {
		fmt.Fprintln(os.Stderr, "vlan:", err)
		os.Exit(1)
	}
}

func interactive(program func(context.Context) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return program(ctx)
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("missing command\n\n" + usage)
	}
	command, args := args[0], args[1:]
	flags := flag.NewFlagSet("vlan "+command, flag.ContinueOnError)
	switch command {
	case "keygen":
		file := flags.String("out", "", "private key file to create")
		if err := parse(flags, args, file); err != nil {
			return err
		}
		return keygen(*file, out)
	case "pubkey":
		file := flags.String("key", "", "private key file")
		if err := parse(flags, args, file); err != nil {
			return err
		}
		id, err := loadIdentity(*file)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, id.Public())
		return err
	case "server", "node":
		file := flags.String("config", "", "configuration file")
		verbose := flags.Bool("v", false, "log debug messages")
		logTo := flags.String("log", "", "log file (default: standard error)")
		socketUser := -1
		if command == "node" {
			if uid, err := strconv.Atoi(os.Getenv("SUDO_UID")); err == nil {
				socketUser = uid
			}
			flags.IntVar(&socketUser, "socket-user", socketUser, "ID of the user who may read the status of a node that runs as root")
		}
		if err := parse(flags, args, file); err != nil {
			return err
		}
		level := slog.LevelInfo
		if *verbose {
			level = slog.LevelDebug
		}
		var target io.Writer = os.Stderr
		if *logTo != "" {
			file, err := openLog(*logTo)
			if err != nil {
				return err
			}
			target = file
		}
		log := slog.New(slog.NewTextHandler(target, &slog.HandlerOptions{Level: level}))
		var err error
		if command == "server" {
			err = runServer(ctx, *file, log)
		} else {
			err = runNode(ctx, *file, socketUser, log)
		}
		if err != nil && *logTo != "" {
			log.Error("stopped", "err", err)
		}
		return err
	case "service":
		if len(args) < 2 {
			return errors.New("missing arguments\n\n" + usage)
		}
		config := flags.String("config", "", "configuration file to install")
		if err := parse(flags, args[2:]); err != nil {
			return err
		}
		return manageService(ctx, args[0], service.Role(args[1]), *config, out)
	case "status":
		socket := flags.String("socket", "", "control socket (default: that of the running node)")
		asJSON := flags.Bool("json", false, "print JSON")
		if err := parse(flags, args); err != nil {
			return err
		}
		return printStatus(ctx, *socket, *asJSON, out)
	case "help", "-h", "--help":
		_, err := io.WriteString(out, usage)
		return err
	}
	return fmt.Errorf("unknown command %q\n\n%s", command, usage)
}

func parse(flags *flag.FlagSet, args []string, required ...*string) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	for _, value := range required {
		if *value == "" {
			flags.Usage()
			return errors.New("missing required flag")
		}
	}
	return nil
}

func keygen(path string, out io.Writer) error {
	id, err := wire.NewIdentity()
	if err != nil {
		return err
	}
	// O_EXCL: losing a key means re-enrolling the node, so never overwrite one.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(file, id.EncodePrivate())
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, id.Public())
	return err
}

func loadIdentity(path string) (*wire.Identity, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	// systemd protects credentials with an access control list, which shows up as
	// group permissions.
	credentials := os.Getenv("CREDENTIALS_DIRECTORY")
	fromSystemd := credentials != "" && filepath.Dir(path) == filepath.Clean(credentials)
	if runtime.GOOS != "windows" && !fromSystemd && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s is accessible by other users; run: chmod 600 %s", path, path)
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	id, err := wire.ParseIdentity(string(text))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return id, nil
}

// loadConfig decodes a JSON file. Unknown fields are errors, to catch typos.
func loadConfig(path string, config any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(config); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// beside resolves a path in a config file relative to that file.
func beside(config, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(filepath.Dir(config), path)
}

func listen(address string) (*net.UDPConn, error) {
	addr, err := net.ResolveUDPAddr("udp", address)
	if err != nil {
		return nil, fmt.Errorf("listen address: %w", err)
	}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return nil, err
	}
	// Larger buffers absorb bursts. The system may grant less, which is fine.
	_ = conn.SetReadBuffer(socketBuffer)
	_ = conn.SetWriteBuffer(socketBuffer)
	return conn, nil
}

func runServer(ctx context.Context, path string, log *slog.Logger) error {
	config := serverConfig{Listen: ":47700"}
	if err := loadConfig(path, &config); err != nil {
		return err
	}
	id, err := loadIdentity(beside(path, config.PrivateKeyFile))
	if err != nil {
		return err
	}
	server, err := coord.New(id, config.coord(), log)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	conn, err := listen(config.Listen)
	if err != nil {
		return err
	}
	log.Info("server started", "listen", conn.LocalAddr(), "public_key", id.Public(), "nodes", len(config.Nodes), "relay", config.Relay)
	return server.Serve(ctx, conn)
}

func runNode(ctx context.Context, path string, socketUser int, log *slog.Logger) error {
	config := nodeConfig{Listen: ":0"}
	if err := loadConfig(path, &config); err != nil {
		return err
	}
	id, err := loadIdentity(beside(path, config.PrivateKeyFile))
	if err != nil {
		return err
	}
	socket := config.ControlSocket
	if socket != "" {
		socket = beside(path, socket)
	} else if socket, err = control.ListenSocket(); err != nil {
		return err
	}
	conn, err := listen(config.Listen)
	if err != nil {
		return err
	}
	defer conn.Close()
	port := conn.LocalAddr().(*net.UDPAddr).AddrPort().Port()
	nodeSettings := node.Config{
		Identity:  id,
		ServerKey: config.Server.PublicKey,
		Resolve: func(ctx context.Context) ([]netip.AddrPort, error) {
			return node.ResolveServer(ctx, config.Server.Address)
		},
		LocalEndpoints: func(overlay netip.Prefix) []netip.AddrPort {
			return node.InterfaceEndpoints(port, overlay)
		},
		NoRelay: config.NoRelay,
		Log:     log,
	}
	name := ""
	var parts []func() error // what runs until the node stops
	var data *tunnel.Tunnel
	if !config.NoInterface {
		device, err := netif.Create(tunnel.MTU)
		if err != nil {
			return err
		}
		defer func() {
			if parts == nil { // otherwise the tunnel closes it
				device.Close()
			}
		}()
		if name, err = device.Name(); err != nil {
			return err
		}
		data = tunnel.New(id, device, func(ip netip.Addr, network netip.Prefix) error {
			return netif.Configure(netif.Config{
				Name: name, IP: ip, Network: network, MTU: tunnel.MTU, CaptureBroadcast: config.CaptureBroadcast,
			})
		}, log)
		nodeSettings.OnTunnel = data.Deliver
	}
	n, err := node.New(nodeSettings)
	if err != nil {
		return err
	}
	listener, err := control.Listen(socket, socketUser)
	if err != nil {
		return fmt.Errorf("control socket: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	status := func() node.Status {
		s := n.Status()
		s.Interface = name
		return s
	}
	parts = []func() error{
		func() error { return control.Serve(ctx, listener, status) },
		func() error { return n.Run(ctx, conn) },
	}
	if data != nil {
		parts = append(parts, func() error { return data.Run(ctx, n) })
	}
	log.Info("node started", "listen", conn.LocalAddr(), "public_key", id.Public(), "interface", name, "control", socket)
	// The parts depend on each other, so the first one to stop ends them all.
	results := make(chan error)
	for _, part := range parts {
		go func() { results <- part() }()
	}
	for range parts {
		err = errors.Join(err, <-results)
		cancel()
	}
	return err
}

func printStatus(ctx context.Context, socket string, asJSON bool, out io.Writer) error {
	if socket == "" {
		var err error
		if socket, err = control.ClientSocket(); err != nil {
			return err
		}
	}
	status, err := control.Status(ctx, socket)
	if err != nil {
		return err
	}
	if asJSON {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(status)
	}
	server := "not connected"
	if status.Connected {
		server = "connected"
	}
	name, ip := status.Name, "-"
	if name == "" {
		name = "(not registered yet)"
	}
	if status.IP.IsValid() {
		ip = status.IP.String()
	}
	virtual := status.Interface
	if virtual == "" {
		virtual = "none (relay only)"
	}
	fmt.Fprintf(out, "node       %s\nip         %s\ninterface  %s\nserver     %s\n\n", name, ip, virtual, server)
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "PEER\tIP\tPATH\tENDPOINT OR RELAY\tRTT\tLOSS")
	for _, p := range status.Peers {
		endpoint, rtt, loss := "-", "-", "-"
		if p.Endpoint.IsValid() {
			endpoint = p.Endpoint.String()
		} else if p.Via != "" {
			endpoint = p.Via
		}
		if p.Path != node.PathNone {
			rtt, loss = p.RTT.Round(100*time.Microsecond).String(), fmt.Sprintf("%.0f%%", 100*p.Loss)
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, p.IP, p.Path, endpoint, rtt, loss)
	}
	return table.Flush()
}
