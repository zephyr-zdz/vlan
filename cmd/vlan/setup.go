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
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/hosts"
	"github.com/zephyr-zdz/vlan/internal/service"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const (
	defaultPort = "47700"
	nodeFile    = "node.json"
	serverFile  = "server.json"
)

func initServerCommand(flags *flag.FlagSet) runner {
	network := flags.String("network", "10.77.0.0/24", "`RANGE` of private addresses for the virtual LAN (default: 10.77.0.0/24)")
	return func(_ context.Context, _ []string, out io.Writer) error {
		prefix, err := netip.ParsePrefix(*network)
		if err != nil {
			return fmt.Errorf("network %q must be a prefix such as 10.77.0.0/24", *network)
		}
		if err := wire.CheckNetwork(prefix); err != nil {
			return err
		}
		id, err := create(serverFile, "server.key", serverConfig{
			Listen: ":" + defaultPort, PrivateKeyFile: "server.key", Network: prefix, Nodes: []coord.NodeConfig{},
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(out, `Created server.json and server.key.

Next:
1. Open UDP port %s in the firewall of this machine and of its provider.
2. Start the server here:

     sudo vlan service install server

3. On each device, with the name or IP address of this machine as ADDRESS:

     vlan init node %s@ADDRESS
`, defaultPort, id.Public())
		return nil
	}
}

func initNodeCommand(*flag.FlagSet) runner {
	return func(_ context.Context, args []string, out io.Writer) error {
		if len(args) == 0 {
			return errors.New("add the key and address of the server: vlan init node SERVER-KEY@ADDRESS\n" +
				"\"vlan init server\" prints the key on the VPS")
		}
		config := nodeConfig{Listen: ":0", PrivateKeyFile: "node.key"}
		var err error
		if config.Server.PublicKey, config.Server.Address, err = parseServer(args[0]); err != nil {
			return err
		}
		id, err := create(nodeFile, "node.key", config)
		if err != nil {
			return err
		}
		install := "sudo vlan service install node"
		if runtime.GOOS == "windows" {
			install = "vlan service install node     (in a terminal that runs as administrator)"
		}
		fmt.Fprintf(out, `Created node.json and node.key.

Next:
1. Let this device in, on the VPS:

     sudo vlan member add %s %s

2. Start the node here:

     %s
`, suggestName(), id.Public(), install)
		return nil
	}
}

// parseServer splits KEY@ADDRESS and adds the default port.
func parseServer(text string) (key wire.Key, address string, err error) {
	keyText, address, ok := strings.Cut(text, "@")
	if !ok || address == "" {
		return key, "", fmt.Errorf("%q must have the form SERVER-KEY@ADDRESS", text)
	}
	if err := key.UnmarshalText([]byte(keyText)); err != nil {
		return key, "", err
	}
	if ip, err := netip.ParseAddr(strings.Trim(address, "[]")); err == nil {
		return key, net.JoinHostPort(ip.String(), defaultPort), nil
	}
	if !strings.Contains(address, ":") {
		return key, net.JoinHostPort(address, defaultPort), nil
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || port == "" {
		return key, "", fmt.Errorf("%q is not an address such as vps.example.com or vps.example.com:%s", address, defaultPort)
	}
	return key, address, nil
}

// suggestName returns the name of this machine in a form that suits a member.
func suggestName() string {
	host, _ := os.Hostname()
	if runtime.GOOS == "darwin" {
		// Unless someone has set it, the host name of a Mac depends on the network. This
		// one is in the system settings, for the local network.
		if name, err := exec.Command("/usr/sbin/scutil", "--get", "LocalHostName").Output(); err == nil {
			host = string(name)
		}
	}
	return memberName(host)
}

func memberName(host string) string {
	host, _, _ = strings.Cut(host, ".")
	name := strings.Map(func(r rune) rune {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-') {
			return unicode.ToLower(r)
		}
		return -1
	}, host)
	name = strings.Trim(name[:min(len(name), 63)], "-")
	if name == "" {
		return "NAME"
	}
	return name
}

// create writes a configuration file. It uses an existing key and creates a missing
// one, but does not overwrite anything.
func create(path, keyPath string, config any) (*wire.Identity, error) {
	if exists(path) {
		return nil, fmt.Errorf("%s exists already in this directory; edit it, or move it away to start again", path)
	}
	if !exists(keyPath) {
		if err := keygen(keyPath, io.Discard); err != nil {
			return nil, err
		}
	}
	id, err := loadIdentity(keyPath)
	if err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return nil, err
	}
	return id, service.ReplaceConfig(path, append(data, '\n'))
}

const memberDetails = "Changes the configuration of the installed server and restarts it. Without an installed\n" +
	"server it changes server.json in the current directory."

// members is the list of devices in a configuration file of the server.
type members struct {
	path      string
	installed bool
	config    serverConfig
}

func memberFlags(flags *flag.FlagSet) func() (*members, error) {
	path := flags.String("config", "", "change this `FILE` instead")
	return func() (*members, error) {
		m := &members{path: *path, config: serverConfig{Listen: ":" + defaultPort}}
		if m.path == "" {
			m.path = serverFile
			if m.installed = service.Installed(service.Server); m.installed {
				m.path = service.ConfigFile(service.Server)
			}
		}
		err := loadConfig(m.path, &m.config)
		switch {
		case errors.Is(err, os.ErrPermission):
			return nil, fmt.Errorf("only administrators can read %s; use sudo", m.path)
		case errors.Is(err, os.ErrNotExist):
			return nil, fmt.Errorf("there is no %s; this command belongs on the VPS, where the server runs", m.path)
		}
		return m, err
	}
}

// save checks and writes the list, and makes an installed server use it.
func (m *members) save(ctx context.Context, done string, out io.Writer) error {
	id, err := loadIdentity(beside(m.path, m.config.PrivateKeyFile))
	if err != nil {
		return err
	}
	if _, err := coord.New(id, m.config.coord(), slog.New(slog.DiscardHandler)); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m.config, "", "  ")
	if err != nil {
		return err
	}
	if err := service.ReplaceConfig(m.path, append(data, '\n')); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s in %s\n", done, m.path)
	if !m.installed {
		fmt.Fprintln(out, "Restart the server if it is running, so that it reads the change.")
		return nil
	}
	return restartService(ctx, service.Server, out)
}

func memberListCommand(flags *flag.FlagSet) runner {
	load := memberFlags(flags)
	return func(_ context.Context, _ []string, out io.Writer) error {
		m, err := load()
		if err != nil {
			return err
		}
		if len(m.config.Nodes) == 0 {
			fmt.Fprintln(out, "There are no devices yet. Add one with: vlan member add NAME PUBLIC-KEY")
			return nil
		}
		rows := [][]cell{{{"DEVICE", dim}, {"IP", dim}, {"PUBLIC KEY", dim}}}
		for _, n := range m.config.Nodes {
			rows = append(rows, []cell{{n.Name, bold}, {n.IP.String(), ""}, {n.PublicKey.String(), ""}})
		}
		writeTable(out, rows, statusStyle{color: useColor(out)})
		return nil
	}
}

func memberAddCommand(flags *flag.FlagSet) runner {
	load := memberFlags(flags)
	return func(ctx context.Context, args []string, out io.Writer) error {
		if len(args) < 2 {
			return errors.New("add a name and the public key of the device: vlan member add NAME PUBLIC-KEY\n" +
				"\"vlan init node\" and \"vlan status\" print the key on the device")
		}
		n := coord.NodeConfig{Name: args[0]}
		if strings.ContainsFunc(n.Name, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
			return fmt.Errorf("the name %q must not contain spaces", n.Name)
		}
		if err := n.PublicKey.UnmarshalText([]byte(args[1])); err != nil {
			return err
		}
		m, err := load()
		if err != nil {
			return err
		}
		for _, other := range m.config.Nodes {
			if other.PublicKey == n.PublicKey {
				return fmt.Errorf("this key already belongs to %s, %v", other.Name, other.IP)
			}
		}
		if len(args) == 3 {
			if n.IP, err = netip.ParseAddr(args[2]); err != nil {
				return fmt.Errorf("%q is not an IP address", args[2])
			}
		} else if n.IP, err = freeIP(m.config); err != nil {
			return err
		}
		if len(m.config.Nodes) >= wire.MaxMembers {
			return fmt.Errorf("a network can have at most %d devices", wire.MaxMembers)
		}
		m.config.Nodes = append(m.config.Nodes, n)
		if err := m.save(ctx, fmt.Sprintf("Added %s as %v", n.Name, n.IP), out); err != nil {
			return err
		}
		if !hosts.Valid(n.Name) {
			fmt.Fprintln(out, "\nThis name cannot be used in place of the IP, for example with ssh. For that it may\n"+
				"only have the letters a to z, digits and hyphens.")
		}
		return nil
	}
}

func memberRemoveCommand(flags *flag.FlagSet) runner {
	load := memberFlags(flags)
	return func(ctx context.Context, args []string, out io.Writer) error {
		if len(args) == 0 {
			return errors.New("add the name of the device: vlan member remove NAME\nSee the names with: vlan member list")
		}
		m, err := load()
		if err != nil {
			return err
		}
		i := slices.IndexFunc(m.config.Nodes, func(n coord.NodeConfig) bool { return n.Name == args[0] })
		if i < 0 {
			return fmt.Errorf("there is no device %q\nSee the names with: vlan member list", args[0])
		}
		m.config.Nodes = slices.Delete(m.config.Nodes, i, i+1)
		if err := m.save(ctx, "Removed "+args[0], out); err != nil {
			return err
		}
		if m.installed {
			fmt.Fprintln(out, "\nThe other devices drop it as soon as they hear from the server, normally within\n"+
				"seconds. A device that is offline does so when it comes back. One with a version\n"+
				"from before this feature goes on until its node restarts.")
		}
		return nil
	}
}

// freeIP returns the first unused address. It leaves out the very first one, which
// people expect to be a router.
func freeIP(config serverConfig) (netip.Addr, error) {
	if err := wire.CheckNetwork(config.Network); err != nil {
		return netip.Addr{}, err
	}
	last := wire.Broadcast(config.Network)
	for ip := config.Network.Addr().Next().Next(); ip.Less(last); ip = ip.Next() {
		if !slices.ContainsFunc(config.Nodes, func(n coord.NodeConfig) bool { return n.IP == ip }) {
			return ip, nil
		}
	}
	return netip.Addr{}, fmt.Errorf("the network %v has no free address left", config.Network)
}
