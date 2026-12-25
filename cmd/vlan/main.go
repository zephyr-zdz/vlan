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
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const usage = `Usage: vlan <command> [flags]

  keygen -out FILE      create a private key and print its public key
  pubkey -key FILE      print the public key of a private key file
  server -config FILE   run the server that introduces nodes (on the VPS)
  node   -config FILE   run a node
  status [-json]        show the node running on this machine
`

type serverConfig struct {
	Listen         string             `json:"listen"`
	PrivateKeyFile string             `json:"private_key_file"`
	Network        netip.Prefix       `json:"network"`
	Nodes          []coord.NodeConfig `json:"nodes"`
	Relay          bool               `json:"relay"` // also relay traffic
}

type nodeConfig struct {
	Listen         string `json:"listen"`
	PrivateKeyFile string `json:"private_key_file"`
	ControlSocket  string `json:"control_socket"` // optional
	NoRelay        bool   `json:"no_relay"`       // do not relay for other nodes
	Server         struct {
		Address   string   `json:"address"`
		PublicKey wire.Key `json:"public_key"`
	} `json:"server"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "vlan:", err)
		os.Exit(1)
	}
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
		if err := parse(flags, args, file); err != nil {
			return err
		}
		level := slog.LevelInfo
		if *verbose {
			level = slog.LevelDebug
		}
		log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
		if command == "server" {
			return runServer(ctx, *file, log)
		}
		return runNode(ctx, *file, log)
	case "status":
		socket := flags.String("socket", "", "control socket (default: the per-user socket)")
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
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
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
	return net.ListenUDP("udp", addr)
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
	server, err := coord.New(id, coord.Config{Network: config.Network, Nodes: config.Nodes, Relay: config.Relay}, log)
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

func runNode(ctx context.Context, path string, log *slog.Logger) error {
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
	} else if socket, err = control.DefaultSocket(); err != nil {
		return err
	}
	conn, err := listen(config.Listen)
	if err != nil {
		return err
	}
	defer conn.Close()
	port := conn.LocalAddr().(*net.UDPAddr).AddrPort().Port()
	n, err := node.New(node.Config{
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
	})
	if err != nil {
		return err
	}
	listener, err := control.Listen(socket)
	if err != nil {
		return fmt.Errorf("control socket: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	served := make(chan error, 1)
	go func() {
		defer cancel()
		served <- control.Serve(ctx, listener, n.Status)
	}()
	log.Info("node started", "listen", conn.LocalAddr(), "public_key", id.Public(), "control", socket)
	err = n.Run(ctx, conn)
	cancel()
	return errors.Join(err, <-served)
}

func printStatus(ctx context.Context, socket string, asJSON bool, out io.Writer) error {
	if socket == "" {
		var err error
		if socket, err = control.DefaultSocket(); err != nil {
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
	fmt.Fprintf(out, "node    %s\nip      %s\nserver  %s\n\n", name, ip, server)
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
