// Command vlan is the headless program: the server for the VPS, the node for
// every machine, and the tools to manage them.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/discovery"
	"github.com/zephyr-zdz/vlan/internal/hosts"
	"github.com/zephyr-zdz/vlan/internal/mailbox"
	"github.com/zephyr-zdz/vlan/internal/netcheck"
	"github.com/zephyr-zdz/vlan/internal/netif"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/pipe"
	"github.com/zephyr-zdz/vlan/internal/tunnel"
	"github.com/zephyr-zdz/vlan/internal/underlay"
	"github.com/zephyr-zdz/vlan/internal/upnp"
	"github.com/zephyr-zdz/vlan/internal/userspace"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const (
	socketBuffer = 4 << 20
	// stunServer is used only together with a mailbox, which is at Cloudflare as well.
	stunServer = "stun.cloudflare.com:3478"
)

type serverConfig struct {
	WakeRules      []wakeServerRule   `json:"wake_rules,omitempty"`
	Gateway        *gatewayPolicy     `json:"gateway,omitempty"`
	Listen         string             `json:"listen"`
	PrivateKeyFile string             `json:"private_key_file"`
	Network        netip.Prefix       `json:"network"`
	Nodes          []coord.NodeConfig `json:"nodes"`
	Relay          bool               `json:"relay"` // also relay traffic
	// Mailbox is the URL of a mailbox that the devices use while this server is down.
	Mailbox string `json:"mailbox,omitempty"`
}

func (c serverConfig) coord() coord.Config {
	cfg := coord.Config{Network: c.Network, Nodes: c.Nodes, Relay: c.Relay, Mailbox: c.Mailbox}
	if g := c.Gateway; g != nil {
		cfg.GatewayTargets = map[wire.Key][]wire.Key{g.Member: g.Allow}
	}
	return cfg
}

type nodeConfig struct {
	WakeRequester []wakeRequesterRule `json:"wake_requester,omitempty"`
	WakeHelper    *wakeHelperConfig   `json:"wake_helper,omitempty"`

	Listen         string `json:"listen"`
	PrivateKeyFile string `json:"private_key_file"`
	ControlSocket  string `json:"control_socket,omitempty"` // optional
	NoRelay        bool   `json:"no_relay,omitempty"`       // do not relay for other nodes
	NoInterface    bool   `json:"no_interface,omitempty"`   // only relay; needs no root rights
	// RelayBudget only limits forwarding for other members.
	RelayBudget relayBudget `json:"relay_budget,omitzero"`
	// Userspace replaces the interface with a network stack in the node. It needs no root
	// rights, but other programs have to go through the node.
	Userspace bool `json:"userspace,omitempty"`
	MTU       *int `json:"mtu,omitempty"` // IPv4 packet size on the virtual network
	// CaptureBroadcast sends general broadcasts to the virtual network.
	CaptureBroadcast bool `json:"capture_broadcast,omitempty"`
	// NetworkCategory is what Windows takes the virtual network for, private or public.
	// Without it, the choice stays with Windows.
	NetworkCategory string `json:"network_category,omitempty"`
	NoHosts         bool   `json:"no_hosts,omitempty"` // do not add names to the hosts file
	// NoDiscovery disables automatic announcements and local Bonjour display.
	// Explicit offers and incoming peer status are independent of this switch.
	NoDiscovery bool `json:"no_discovery,omitempty"`
	// Services are listed on the other devices, whether they run or not. With Userspace
	// they are also the only ones that the others can reach.
	Services []wire.Offer `json:"services,omitempty"`
	// NoUPnP does not ask the router to open a port.
	NoUPnP          bool     `json:"no_upnp,omitempty"`
	RouterProtocols []string `json:"router_protocols,omitzero"`
	// Older configurations never count as consent, even with no_bypass set to false.
	AllowBypass bool `json:"allow_bypass,omitempty"`
	NoBypass    bool `json:"no_bypass,omitempty"`
	Server      struct {
		Address   string   `json:"address"`
		PublicKey wire.Key `json:"public_key"`
	} `json:"server"`
}

func (c nodeConfig) bypassAllowed() bool { return c.AllowBypass && !c.NoBypass }

func (c nodeConfig) mtu() int {
	if c.MTU == nil {
		return tunnel.MTU
	}
	return *c.MTU
}

// check finds mistakes in the services, and fields that contradict each other.
func (c nodeConfig) check() error {
	if err := c.checkRouter(); err != nil {
		return err
	}
	if c.MTU != nil && c.NoInterface {
		return errors.New("mtu: a relay with no_interface has no tunnel of its own")
	}
	if mtu := c.mtu(); mtu < 576 || mtu > 1420 {
		return errors.New("mtu: expected an integer from 576 to 1420 bytes")
	}
	if err := wire.CheckOffers(c.Services); err != nil {
		return fmt.Errorf("services: %w", err)
	}
	if len(c.Services) > 0 && c.NoInterface {
		return errors.New("services: with no_interface nobody can reach them")
	}
	if c.NetworkCategory != "" {
		if !slices.Contains(netif.Categories, c.NetworkCategory) {
			return errors.New(`network_category: expected "private" or "public"`)
		}
		if c.NoInterface || c.Userspace {
			return errors.New("network_category needs a network interface, so it does not go together with userspace or no_interface")
		}
	}
	if !c.Userspace {
		return nil
	}
	switch {
	case c.NoInterface:
		return errors.New("userspace and no_interface do not go together; with no_interface this device only relays")
	case c.CaptureBroadcast:
		return errors.New("capture_broadcast needs a network interface, so it does not go together with userspace")
	}
	for _, s := range c.Services {
		if s.Protocol == "udp" {
			return fmt.Errorf("services: %q uses udp, which others cannot reach with userspace", s.Name)
		}
	}
	return nil
}

// ports returns the TCP ports of the services.
func (c nodeConfig) ports() []uint16 {
	var ports []uint16
	for _, s := range c.Services {
		if s.Protocol != "udp" {
			ports = append(ports, s.Port)
		}
	}
	return ports
}

func main() {
	err := supervise(func(ctx context.Context) error { return run(ctx, os.Args[1:], os.Stdout) })
	if err != nil {
		if !errors.Is(err, errReported) {
			fmt.Fprintln(os.Stderr, "vlan:", err)
		}
		os.Exit(1)
	}
}

// errReported ends the program with an error that the output explains already.
var errReported = errors.New("see the output")

func interactive(program func(context.Context) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return program(ctx)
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

// loadConfig decodes a JSON file. To catch mistakes, unknown fields are errors, and
// so is anything after the configuration, which would otherwise be ignored.
func loadConfig(path string, config any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(config); err != nil {
		return fmt.Errorf("%s: %s", path, strings.TrimPrefix(err.Error(), "json: "))
	}
	end := decoder.InputOffset()
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("%s: there is something after the end of the configuration (byte %d); remove it", path, end)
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

// listenAddress checks the field listen of both kinds of configuration.
func listenAddress(address string) (*net.UDPAddr, error) {
	addr, err := net.ResolveUDPAddr("udp", address)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	return addr, nil
}

func listen(address string) (*net.UDPConn, error) {
	addr, err := listenAddress(address)
	if err != nil {
		return nil, err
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
	return runConfiguredServer(ctx, path, log, false)
}

func runConfiguredServer(ctx context.Context, path string, log *slog.Logger, wake bool) error {
	config := serverConfig{Listen: ":" + defaultPort}
	if err := loadConfig(path, &config); err != nil {
		return err
	}
	id, err := loadIdentity(beside(path, config.PrivateKeyFile))
	if err != nil {
		return err
	}
	settings := config.wakeCoordinator(wake)
	server, err := coord.New(id, settings, log)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	conn, err := listen(config.Listen)
	if err != nil {
		return err
	}
	if len(config.WakeRules) > 0 && len(settings.WakeRules) == 0 {
		log.Warn(wakeInactive)
	}
	if closeStatus, err := serveMembership(memberServer(path), server.Membership); err == nil {
		defer closeStatus()
	} else {
		log.Warn("local member status unavailable")
	}
	if config.Gateway != nil {
		log.Info("server started with gateway policy")
	} else {
		log.Info("server started", "listen", conn.LocalAddr(), "public_key", id.Public(), "nodes", len(config.Nodes), "relay", config.Relay)
	}
	if err := notifyReady(); err != nil {
		log.Warn("cannot tell systemd that the server is ready", "err", err)
	}
	return server.Serve(ctx, conn)
}

// Withdraw the old mapping before the node can register on the new network.
func recheckPaths(n *node.Node, withdraw func(), reason underlay.NetworkChange) {
	if withdraw != nil {
		withdraw()
	}
	n.Recheck(string(reason))
}

func runNode(ctx context.Context, path string, socketUser int, log *slog.Logger) error {
	return runNodeWithProtocols(ctx, path, socketUser, log, nil, wakePlatform{})
}

func runNodeWithProtocols(ctx context.Context, path string, socketUser int, log *slog.Logger, order []string, wake wakePlatform) error {
	config := nodeConfig{Listen: ":0"}
	if err := loadConfig(path, &config); err != nil {
		return err
	}
	if err := config.selectRouter(order); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	id, err := loadIdentity(beside(path, config.PrivateKeyFile))
	if err != nil {
		return err
	}
	if err := config.check(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := config.checkWakeIdentity(id); err != nil {
		return err
	}
	if config.NoDiscovery && len(config.Services) > 0 {
		log.Warn("no_discovery disables only automatic discovery. Other devices still see the configured services. Remove services to stop advertising them.")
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
	way := &underlay.Keeper{Conn: conn, Off: !config.bypassAllowed(), Log: log}
	state := stateFile(path)
	nodeSettings := node.Config{
		Identity:  id,
		ServerKey: config.Server.PublicKey,
		Resolve: func(ctx context.Context) ([]netip.AddrPort, error) {
			return node.ResolveServer(ctx, config.Server.Address, way.LookupServer)
		},
		LocalEndpoints: func(overlay netip.Prefix) []netip.AddrPort {
			return node.InterfaceEndpoints(port, overlay)
		},
		NoRelay:  config.NoRelay,
		Offers:   config.Services,
		Version:  version(),
		Locate:   netcheck.TraceURL,
		Exchange: mailbox.Exchange,
		ResolveSTUN: func(ctx context.Context) ([]netip.AddrPort, error) {
			return node.ResolveServer(ctx, stunServer, way.Lookup)
		},
		Saved: loadState(state, log),
		Save:  saveState(state, log),
		Log:   log,
	}
	name := ""
	var parts []func() error // what runs until the node stops
	var data *tunnel.Tunnel
	var local discovery.Local
	var stack *userspace.Stack
	var n *node.Node
	configured := make(chan struct{}) // closed when the interface has its address
	mtu := config.mtu()
	switch {
	case config.Userspace:
		stack, err = userspace.New(mtu, config.ports(), func(from netip.AddrPort, port uint16, err error) {
			reportConnection(n.Names(), from, port, err, log)
		})
		if err != nil {
			return err
		}
		defer stack.Close() // harmless if the tunnel did it
		data = tunnel.New(id, stack, stack.Configure, log)
		nodeSettings.OnTunnel = data.Deliver
		if !config.NoDiscovery {
			// Others cannot reach what else runs on this machine.
			var known []uint16
			for _, s := range discovery.Known(config.ports()) {
				known = append(known, s.Port)
			}
			nodeSettings.Services = func() []uint16 { return known }
		}
	case !config.NoInterface:
		device, err := netif.Create(mtu)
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
			defer close(configured) // the tunnel calls this once
			return netif.Configure(netif.Config{
				Name: name, IP: ip, Network: network, MTU: mtu, CaptureBroadcast: config.CaptureBroadcast,
			})
		}, log)
		nodeSettings.OnTunnel = data.Deliver
		if !config.NoDiscovery {
			nodeSettings.Services = local.Ports
		}
	}
	ledger, closeBudget := attachBudget(&nodeSettings, state, config)
	defer closeBudget()
	w := wake.attach(ctx, config, id)
	if w.close != nil {
		defer w.close()
	}
	nodeSettings.Wake = w.config
	if w.config == nil && (config.WakeRequester != nil || config.WakeHelper != nil) {
		log.Warn(wakeInactive)
	}
	n, err = node.New(nodeSettings)
	if err != nil {
		return err
	}
	bound := conn.LocalAddr().(*net.UDPAddr).AddrPort()
	keeper, err := config.router(bound,
		func() []netip.AddrPort { return node.InterfaceEndpoints(port, n.Status().Network) },
		func() upnp.LAN { return routerLAN(bound.Addr(), name, n.Network()) }, n.SetMapped, log)
	if err != nil {
		return err
	}
	monitor := underlay.NewMonitor(name)
	way.Changed = monitor.Moved
	way.Reached = func() bool {
		s := n.Status()
		return s.Connected || slices.ContainsFunc(s.Peers, func(p node.PeerStatus) bool { return p.Path != node.PathNone })
	}
	listener, err := control.Listen(socket, socketUser)
	if err != nil {
		return fmt.Errorf("control socket: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mappings atomic.Pointer[hosts.Result]
	manageHosts := data != nil && stack == nil && !config.NoHosts
	status := func() node.Status {
		s := n.Status()
		s.Interface, s.Userspace = name, stack != nil
		config.describeRouter(&s, keeper)
		s.BypassAllowed = config.bypassAllowed()
		used := way.Way()
		s.Proxy, s.Bypass = used.Proxy, used.Bypass
		describeMappings(s.Peers, manageHosts, mappings.Load())
		return s
	}
	source := control.Source{Status: status, History: n.History, Readiness: func(peer string) node.Readiness {
		return localReadiness(n, state, peer)
	}}
	if stack != nil {
		source.Connect = func(ctx context.Context, to netip.AddrPort) (pipe.Conn, error) { return connectTo(ctx, n, stack, to) }
	}
	parts = []func() error{
		func() error { way.Run(ctx); return nil },
		func() error { return control.Serve(ctx, listener, source) },
		func() error { return n.Run(ctx, conn) },
	}
	if w.control != nil {
		parts = append(parts, func() error { return w.run(ctx, n, log) })
	}
	if ledger != "" {
		parts = append(parts, func() error {
			if err := servePause(ctx, ledger, nodeSettings.Allowance, n.Status); err != nil {
				log.Warn("local relay pause control unavailable")
				<-ctx.Done() // a control failure must not stop the node
			}
			return nil
		})
	}
	var withdraw func()
	if keeper != nil {
		withdraw = keeper.Moved
		parts = append(parts, func() error { keeper.Run(ctx); return nil })
	}
	parts = append(parts, func() error {
		monitor.Run(ctx, func(reason underlay.NetworkChange) {
			log.Debug("rechecking network paths", "reason", reason)
			recheckPaths(n, withdraw, reason)
		})
		return nil
	})
	way.Start()
	if data != nil {
		parts = append(parts, func() error { return data.Run(ctx, n) })
	}
	if data != nil && stack == nil { // the rest is for programs that use the interface
		if manageHosts {
			parts = append(parts, func() error {
				hosts.System().Run(ctx, n.Names, func(r hosts.Result) { mappings.Store(&r) }, log)
				return nil
			})
		}
		if config.NetworkCategory != "" {
			parts = append(parts, func() error {
				select {
				case <-configured:
					err := netif.SetCategory(ctx, name, config.NetworkCategory)
					if err != nil && ctx.Err() == nil {
						log.Warn("cannot set network_category", "category", config.NetworkCategory, "error", err)
					}
				case <-ctx.Done():
				}
				<-ctx.Done() // a wrong category must not stop the node
				return nil
			})
		}
		if !config.NoDiscovery {
			ip := func() netip.Addr { return n.Status().IP }
			parts = append(parts,
				func() error { local.Run(ctx, ip, log); return nil },
				func() error { discovery.Show(ctx, n.Status, log); <-ctx.Done(); return nil })
		}
	}
	log.Info("node started", "listen", conn.LocalAddr(), "public_key", id.Public(), "interface", name, "userspace", stack != nil, "control", socket)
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

// Only trust a mapping for the same peer address that was last written.
func describeMappings(peers []node.PeerStatus, enabled bool, result *hosts.Result) {
	for i := range peers {
		p := &peers[i]
		switch {
		case !enabled:
			p.NameState = "disabled"
		case result == nil:
			p.NameState = "pending"
		case result.Names == nil:
			p.NameState = "failed"
		case !p.IP.IsValid() || result.Names[p.Name] != p.IP:
			p.NameState = "pending"
		default:
			problem := result.Problems[p.Name]
			p.NameProblem = string(problem)
			if problem == "" || problem == hosts.ShortUsed {
				p.NameState = "confirmed"
			} else {
				p.NameState = "unavailable"
			}
		}
	}
}
