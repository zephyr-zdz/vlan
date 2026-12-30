package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/hosts"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/underlay"
)

const serviceTimeout = 5 * time.Second

// examState is the result of one check. Scripts rely on these and on the codes.
type examState string

const (
	examOK      examState = "ok"
	examWarning examState = "warning" // it works, but not in every way
	examFailed  examState = "failed"
	examSkipped examState = "skipped" // because of an earlier failure
)

// exam is one check. The code says more precisely what was found.
type exam struct {
	Check   string    `json:"check"` // node, proxy, membership, device, name, interface, path or service
	State   examState `json:"state"`
	Code    string    `json:"code"`
	Message string    `json:"message"`
	next    string    // what to do about it
}

// diagnosis is the output with -json.
type diagnosis struct {
	Device string     `json:"device"` // as given
	IP     netip.Addr `json:"ip,omitzero"`
	Port   uint16     `json:"tcp_port,omitempty"`
	OK     bool       `json:"ok"` // nothing failed
	Checks []exam     `json:"checks"`
	Next   string     `json:"next,omitempty"`
}

// doctor examines the connection to a device. Tests replace its parts.
type doctor struct {
	status func(context.Context) (node.Status, error)
	// find returns the addresses that the hosts file has for a name.
	find func(name string) ([]netip.Addr, error)
	// source returns the address of this machine from which packets to ip would go. It
	// sends nothing.
	source func(ip netip.Addr) (netip.Addr, error)
	dial   func(ctx context.Context, address string) error
	// connect is like dial, but goes through a node without an interface.
	connect func(ctx context.Context, to netip.AddrPort) error
}

func doctorCommand(flags *flag.FlagSet) runner {
	peer := flags.String("peer", "", "offline readiness for one exact peer `NAME` (case sensitive)")
	offline := flags.Bool("offline-readiness", false, "check restart evidence locally without contacting peers or servers")
	config := flags.String("config", "", "offline readiness from node config `FILE` without a daemon")
	port := flags.String("tcp", "", "also try to connect to this `PORT` of the device")
	asJSON := flags.Bool("json", false, "print JSON, for scripts")
	socket := flags.String("socket", "", "control socket `FILE` of the node, if it is not the usual one")
	return func(ctx context.Context, args []string, out io.Writer) error {
		set := map[string]bool{}
		flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
		if set["offline-readiness"] || set["config"] || set["peer"] {
			if !*offline || set["peer"] && (*peer == "" || len(*peer) > 63) || len(args) != 0 || set["tcp"] || set["socket"] && set["config"] ||
				set["config"] && *config == "" || set["socket"] && *socket == "" {
				return errors.New("use doctor --offline-readiness with optional -peer NAME, -json and either -socket FILE or -config FILE")
			}
			return offlineDoctor(ctx, *socket, *config, *peer, *asJSON, out)
		}
		if len(args) == 0 {
			return errors.New("add the name of the device: vlan doctor DEVICE\nSee the names with: vlan status")
		}
		var number uint16
		if *port != "" {
			var err error
			if number, err = parsePort(*port); err != nil {
				return err
			}
		}
		path := *socket
		if path == "" {
			var err error
			if path, err = control.ClientSocket(); err != nil {
				return err
			}
		}
		d := doctor{
			status: func(ctx context.Context) (node.Status, error) {
				status, err := control.Status(ctx, path)
				if err != nil {
					err = explain(err, *socket)
				}
				return status, err
			},
			find: hosts.System().Find, source: sourceAddress, dial: dialTCP,
			connect: func(ctx context.Context, to netip.AddrPort) error {
				conn, err := control.Connect(ctx, path, to)
				if err != nil {
					return err
				}
				return conn.Close()
			},
		}
		result := d.examine(ctx, args[0], number)
		if *asJSON {
			encoder := json.NewEncoder(out)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(result); err != nil {
				return err
			}
		} else {
			writeDiagnosis(out, result, statusStyle{color: useColor(out)})
		}
		if !result.OK {
			return errReported
		}
		return nil
	}
}

func sourceAddress(ip netip.Addr) (netip.Addr, error) {
	conn, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 9))) // only looks up the route
	if err != nil {
		return netip.Addr{}, err
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap(), nil
}

func dialTCP(ctx context.Context, address string) error {
	dialer := net.Dialer{Timeout: serviceTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return conn.Close()
}

// examine goes from this machine towards the service. It skips what cannot work after a
// failure, so that the first failure is the one to look after.
func (d doctor) examine(ctx context.Context, device string, port uint16) diagnosis {
	result := diagnosis{Device: device, Port: port}
	add := func(e exam) bool {
		result.Checks = append(result.Checks, e)
		return e.State != examFailed
	}
	finish := func() diagnosis {
		all := []string{"node", "membership", "device", "name", "interface", "path"}
		if port != 0 {
			all = append(all, "service")
		}
		for _, check := range all {
			if !slices.ContainsFunc(result.Checks, func(e exam) bool { return e.Check == check }) {
				result.Checks = append(result.Checks, exam{Check: check, State: examSkipped, Code: "skipped", Message: "not checked"})
			}
		}
		result.OK = true
		for _, state := range []examState{examFailed, examWarning} {
			for _, e := range result.Checks {
				result.OK = result.OK && e.State != examFailed
				if e.State == state && result.Next == "" {
					result.Next = e.next
				}
			}
		}
		return result
	}

	status, err := d.status(ctx)
	if err != nil {
		reason, next, _ := strings.Cut(err.Error(), "\n")
		if next == "" {
			next = "Make sure that the node runs: vlan status"
		}
		add(exam{"node", examFailed, "not-running", reason, next})
		return finish()
	}
	add(exam{"node", examOK, "running", "the node runs on this machine", ""})
	if status.Proxy != "" {
		add(examineProxy(status))
	}
	if !add(examineMembership(status)) {
		return finish()
	}
	peer, e := findPeer(status, device)
	if !add(e) {
		return finish()
	}
	result.IP = peer.IP
	if status.Userspace {
		add(exam{"name", examOK, "userspace", "vlan nc finds the device by its name", ""})
		add(exam{"interface", examOK, "userspace", "this node has no interface; programs reach the device through vlan nc", ""})
		dial := d.connect
		d.dial = func(ctx context.Context, address string) error {
			ctx, cancel := context.WithTimeout(ctx, serviceTimeout)
			defer cancel()
			return dial(ctx, netip.MustParseAddrPort(address))
		}
	} else {
		add(d.examineName(peer))
		if !add(d.examineInterface(status, peer)) {
			return finish()
		}
	}
	if !add(examinePath(peer)) || port == 0 {
		return finish()
	}
	add(d.examineService(ctx, peer, port))
	return finish()
}

// examineProxy is only for a machine with a VPN or proxy that takes all traffic.
func examineProxy(s node.Status) exam {
	if s.Bypass != "" {
		return exam{"proxy", examOK, "bypassed", fmt.Sprintf("%s takes all traffic, but vlan goes past it through %s", s.Proxy, s.Bypass), ""}
	}
	return exam{"proxy", examWarning, "used", "a VPN or proxy takes all traffic, also that of vlan: " + s.Proxy,
		"Check your VPN routing policy. Direct physical routing can reveal your public IP"}
}

func examineMembership(s node.Status) exam {
	switch {
	case s.Name == "":
		return exam{"membership", examFailed, "not-a-member", "the server has not let this device in, or it cannot be reached",
			fmt.Sprintf("If this device is new, run on the VPS: sudo vlan member add %s %s", hosts.SuggestName(), s.Key)}
	case s.Connected:
		return exam{"membership", examOK, "current", "the server is connected, so the list of devices is current", ""}
	case !s.Remembered.IsZero():
		return exam{"membership", examWarning, "remembered", "the server is not connected; names and addresses are from " + s.Remembered.Local().Format("2006-01-02 15:04"),
			"Check the server, on the VPS: sudo vlan logs server"}
	}
	return exam{"membership", examWarning, "server-offline", "the server is not connected, so the list of devices may be out of date",
		"Check the server, on the VPS: sudo vlan logs server"}
}

func findPeer(s node.Status, device string) (node.PeerStatus, exam) {
	name := strings.TrimSuffix(strings.ToLower(device), "."+hosts.Domain)
	if name == strings.ToLower(s.Name) || device == s.IP.String() {
		return node.PeerStatus{}, exam{"device", examFailed, "this-device", device + " is this device itself", "Name another device; see them with: vlan status"}
	}
	var found []node.PeerStatus
	for _, p := range s.Peers {
		if p.Name == device || p.IP.String() == device {
			found = []node.PeerStatus{p}
			break
		}
		if strings.ToLower(p.Name) == name {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 1:
		p := found[0]
		return p, exam{"device", examOK, "known", fmt.Sprintf("%s has the address %v", p.Name, p.IP), ""}
	case 0:
		return node.PeerStatus{}, exam{"device", examFailed, "unknown", "this node has not heard of " + device,
			"Check that the device is switched on, runs vlan and is in the list on the VPS: sudo vlan member list"}
	}
	return node.PeerStatus{}, exam{"device", examFailed, "ambiguous", "the names of several devices differ only in case", "Use the exact name or the IP; see them with: vlan status"}
}

func (d doctor) examineName(p node.PeerStatus) exam {
	short := strings.ToLower(p.Name)
	long := short + "." + hosts.Domain
	use := fmt.Sprintf("Use the address %v instead of the name", p.IP)
	if !hosts.Valid(p.Name) {
		return exam{"name", examWarning, "invalid", "the name " + p.Name + " cannot be used in place of the address", use}
	}
	var leads [2][]netip.Addr
	for i, name := range []string{long, short} {
		found, err := d.find(name)
		if err != nil {
			return exam{"name", examWarning, "unreadable", "cannot read the hosts file: " + err.Error(), use}
		}
		leads[i] = found
	}
	only := func(found []netip.Addr) bool {
		return len(found) > 0 && !slices.ContainsFunc(found, func(ip netip.Addr) bool { return ip != p.IP })
	}
	describe := func(name string, found []netip.Addr) string {
		var all []string
		for _, ip := range found {
			all = append(all, ip.String())
		}
		return fmt.Sprintf("the hosts file leads %s to %s and not to %v", name, strings.Join(all, " and "), p.IP)
	}
	switch {
	case len(leads[0]) > 0 && !only(leads[0]):
		return exam{"name", examFailed, "wrong-address", describe(long, leads[0]), fmt.Sprintf("%s, or remove the other entry from the hosts file", use)}
	case len(leads[0]) == 0:
		return exam{"name", examWarning, "missing", "the hosts file has no entry for " + long, use}
	case len(leads[1]) > 0 && !only(leads[1]):
		return exam{"name", examWarning, "short-elsewhere", describe(short, leads[1]), fmt.Sprintf("Use the name %s or the address %v", long, p.IP)}
	case len(leads[1]) == 0:
		return exam{"name", examWarning, "short-missing", "only the long name " + long + " leads to the device", fmt.Sprintf("Use the name %s or the address %v", long, p.IP)}
	}
	return exam{"name", examOK, "correct", fmt.Sprintf("%s and %s lead to %v", short, long, p.IP), ""}
}

func (d doctor) examineInterface(s node.Status, p node.PeerStatus) exam {
	if s.Interface == "" {
		return exam{"interface", examFailed, "none", "this node has no network interface and only relays for others",
			"Remove no_interface from node.json, then run: " + nodeCommand("service restart node")}
	}
	source, err := d.source(p.IP)
	if err != nil {
		return exam{"interface", examFailed, "no-route", fmt.Sprintf("the system has no way to %v: %v", p.IP, err), "Restart the node: " + nodeCommand("service restart node")}
	}
	if source != s.IP {
		next := fmt.Sprintf("Look for another VPN or route that covers %v", s.Network)
		if underlay.ProxyAddress(source) {
			// The route of vlan can still be there: such options go before all routes.
			next = fmt.Sprintf("Make your proxy leave out %v. In Shadowrocket, open Settings > Tunnel (设置 > 隧道), "+
				"turn off Enforce Routes (强制路由) and Include All Networks (包括所有网络), and connect it again", s.Network)
		}
		return exam{"interface", examFailed, "other-interface", fmt.Sprintf("the system sends packets for %v from %v and not through %s", p.IP, source, s.Interface), next}
	}
	return exam{"interface", examOK, "used", "the system reaches the device through " + s.Interface, ""}
}

func examinePath(p node.PeerStatus) exam {
	quality := fmt.Sprintf("%s, %.0f%% loss", latencyText(p.RTT), 100*p.Loss)
	how := "directly"
	code := "direct"
	switch p.Path {
	case node.PathNone:
		return exam{"path", examFailed, "unreachable", p.Name + " does not answer, neither directly nor through another device",
			"Check that " + p.Name + " is switched on and online, and run there: vlan status"}
	case node.PathRelay:
		how, code = "through "+p.Via, "relay"
	}
	if p.Loss >= 0.1 {
		return exam{"path", examWarning, "lossy", fmt.Sprintf("%s answers %s, but many packets get lost (%s)", p.Name, how, quality), "Check the network of both devices, for example the Wi-Fi"}
	}
	return exam{"path", examOK, code, fmt.Sprintf("%s answers %s (%s)", p.Name, how, quality), ""}
}

// examineService says only what the result proves. In particular it cannot tell a
// firewall from other reasons.
func (d doctor) examineService(ctx context.Context, p node.PeerStatus, port uint16) exam {
	address := netip.AddrPortFrom(p.IP, port).String()
	err := d.dial(ctx, address)
	var timeout net.Error
	switch {
	case err == nil:
		return exam{"service", examOK, "open", "something accepts connections at " + address, ""}
	case isRefused(err):
		return exam{"service", examFailed, "refused", address + " refused the connection",
			fmt.Sprintf("On %s, check that the service runs and listens on %v or on all addresses, not only on 127.0.0.1.\n"+
				"If that node uses userspace, its services have to list the port", p.Name, p.IP)}
	case errors.As(err, &timeout) && timeout.Timeout():
		return exam{"service", examFailed, "timeout", fmt.Sprintf("%s did not answer within %v; the reason cannot be seen from here", address, serviceTimeout),
			fmt.Sprintf("On %s, check whether its firewall lets TCP port %d in on the virtual interface", p.Name, port)}
	}
	return exam{"service", examFailed, "unknown", fmt.Sprintf("cannot connect to %s: %v", address, err), "Try again, and look at the log of the service on " + p.Name}
}

func isRefused(err error) bool {
	const windowsRefused = syscall.Errno(10061) // WSAECONNREFUSED; syscall.ECONNREFUSED is another number there
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, windowsRefused)
}

func writeDiagnosis(out io.Writer, d diagnosis, style statusStyle) {
	marks := map[examState]cell{
		examOK: {"ok", green}, examWarning: {"warning", yellow}, examFailed: {"failed", red}, examSkipped: {"-", dim},
	}
	var rows [][]cell
	for _, e := range d.Checks {
		rows = append(rows, []cell{{e.Check, bold}, marks[e.State], {e.Message, ""}})
	}
	writeTable(out, rows, style)
	switch {
	case d.Next != "":
		fmt.Fprintf(out, "\nNext: %s\n", d.Next)
	case d.Port == 0:
		fmt.Fprintf(out, "\nThe device can be reached. To test one of its services, add its port: vlan doctor %s -tcp PORT\n", d.Device)
	}
}
