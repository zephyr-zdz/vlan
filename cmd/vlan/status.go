package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/discovery"
	"github.com/zephyr-zdz/vlan/internal/hosts"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/service"
)

func statusCommand(flags *flag.FlagSet) runner {
	only := flags.Bool("mapping-only", false, "read only the local router lease, without addresses or keys")
	asJSON := flags.Bool("json", false, "print JSON, for scripts")
	watch := flags.Bool("w", false, "update every second until Ctrl-C")
	verbose := flags.Bool("v", false, "also show addresses, keys and services")
	socket := flags.String("socket", "", "control socket `FILE` of the node, if it is not the usual one")
	return func(ctx context.Context, _ []string, out io.Writer) error {
		if *watch && *asJSON {
			return errors.New("-w and -json do not go together")
		}
		if *only {
			if *watch || *verbose {
				return errors.New("-mapping-only cannot be combined with -w or -v")
			}
			return writeMapping(out, localMapping(ctx, *socket), *asJSON)
		}
		path := *socket
		if path == "" {
			var err error
			if path, err = control.ClientSocket(); err != nil {
				return err
			}
		}
		if *asJSON {
			status, err := control.Status(ctx, path)
			if err != nil {
				return explain(err, *socket)
			}
			encoder := json.NewEncoder(out)
			encoder.SetIndent("", "  ")
			status.Mapping = safeMapping(status.Mapping)
			return encoder.Encode(status)
		}
		style := statusStyle{color: useColor(out), verbose: *verbose}
		if *watch {
			return watchStatus(ctx, path, *socket, style, out)
		}
		status, err := control.Status(ctx, path)
		if err != nil {
			return explain(err, *socket)
		}
		writeStatus(out, status, style)
		return nil
	}
}

// watchStatus redraws the status. It goes on while the node restarts.
func watchStatus(ctx context.Context, socket, named string, style statusStyle, out io.Writer) error {
	file, ok := out.(*os.File)
	redraw := ok && isTerminal(file) && enableEscapes(file)
	for {
		var screen strings.Builder
		if status, err := control.Status(ctx, socket); err != nil {
			fmt.Fprintln(&screen, explain(err, named))
		} else {
			writeStatus(&screen, status, style)
		}
		if ctx.Err() != nil {
			return nil
		}
		text := screen.String() + time.Now().Format("\n15:04:05, Ctrl-C to stop\n")
		if redraw {
			// Clear what is left of each line and of the screen, which avoids flicker.
			text = "\x1b[H" + strings.ReplaceAll(text, "\n", "\x1b[K\n") + "\x1b[J"
		}
		if _, err := io.WriteString(out, text); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

// explain turns the failure to reach the node into what to do about it. The socket is
// empty unless the user named one.
func explain(err error, socket string) error {
	problem := service.Diagnose(err)
	switch {
	case problem == service.NoAccess:
		return errors.New("the node belongs to another user; use sudo")
	case problem == service.Unknown:
		return err
	case socket != "":
		return fmt.Errorf("no node answers at %s", socket)
	case problem == service.Stopped:
		return errors.New("the node is installed but does not run\n" +
			"See why with:   vlan logs\nStart it with:  " + nodeCommand("service restart node"))
	case problem == service.ServerOnly:
		return errors.New("this machine runs the server and no node; see its log with: vlan logs")
	}
	return errors.New("no node runs on this machine\nTo set one up, see: vlan help init")
}

// nodeCommand returns the command line for managing the service of the node.
func nodeCommand(command string) string {
	if service.ByUser() || runtime.GOOS == "windows" {
		return "vlan " + command
	}
	return "sudo vlan " + command
}

type statusStyle struct {
	color   bool
	verbose bool
}

const (
	green  = "32"
	yellow = "33"
	red    = "31"
	bold   = "1"
	dim    = "2"
)

func (s statusStyle) paint(code, text string) string {
	if !s.color {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func useColor(out io.Writer) bool {
	file, ok := out.(*os.File)
	return ok && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" && isTerminal(file) && enableEscapes(file)
}

// proxyText tells about a VPN or proxy that takes all traffic of this machine.
func proxyText(s node.Status, style statusStyle) string {
	if s.Bypass != "" {
		return fmt.Sprintf("%s takes all traffic; vlan goes past it through %s", s.Proxy, s.Bypass)
	}
	return style.paint(yellow, s.Proxy+" takes all traffic, also that of vlan")
}

func writeRelayStatus(out io.Writer, relay *node.RelayStatus) {
	if relay == nil { // Older daemons have no counters.
		return
	}
	state := "not ready"
	if relay.Ready {
		state = "ready"
	}
	fmt.Fprintf(out, "Relay:      %s (%s), %d active sessions, forwarded %d tunnel bytes and %d control bytes\n",
		state, relay.Reason, relay.ActiveSessions, relay.TunnelBytes, relay.ControlBytes)
	if a := relay.Allowance; a != nil {
		if a.Limit != 0 {
			left := "unknown"
			if a.Remaining != nil {
				left = fmt.Sprint(*a.Remaining)
			}
			fmt.Fprintf(out, "Budget:     %s bytes remaining of %d per UTC hour (%s)\n", left, a.Limit, a.Reason)
		}
		if !a.Until.IsZero() {
			fmt.Fprintf(out, "Paused until: %s\n", a.Until.UTC().Format(time.RFC3339Nano))
		}
	}
}

func writeStatus(out io.Writer, s node.Status, style statusStyle) {
	server := style.paint(green, "connected")
	if !s.Connected {
		server = style.paint(red, "not connected")
	}
	if s.Name == "" {
		if s.Relay != nil {
			fmt.Fprintf(out, "Node:       %s\n", versionText(s.Version))
			writeRelayStatus(out, s.Relay)
		}
		fmt.Fprintf(out, "Server:  %s\n", server)
		writeMapping(out, s.Mapping, false)
		if s.Proxy != "" {
			fmt.Fprintf(out, "Proxy:   %s\n", proxyText(s, style))
		}
		fmt.Fprintln(out)
		fmt.Fprintf(out, "This device has not been let into the virtual LAN yet.\n"+
			"If it is new, run this on the VPS. You can choose another name:\n\n"+
			"  sudo vlan member add %s %s\n\n"+
			"Otherwise the server is down or its UDP port is blocked. Its log tells more:\n\n"+
			"  sudo vlan logs server\n", hosts.SuggestName(), s.Key)
		return
	}

	fmt.Fprintf(out, "%s  %s  %s\n\n", style.paint(bold, s.Name), s.IP, versionText(s.Version))
	if mine := version(); s.Version != mine {
		fmt.Fprintf(out, "The node runs %s, but this command is %s. To update the node: %s\n\n", versionText(s.Version), mine, updateHint())
	}
	fmt.Fprintf(out, "Server:     %s\n", server)
	if !s.Connected {
		fmt.Fprint(out, "            Existing connections go on, new ones may fail until it is back.\n")
		if !s.Remembered.IsZero() {
			fmt.Fprintf(out, "            Names and addresses are from %s.\n", s.Remembered.Local().Format("2006-01-02 15:04"))
		}
	}
	writeRelayStatus(out, s.Relay)
	if s.Userspace {
		fmt.Fprintf(out, "Interface:  none, network %s; connect with: vlan nc DEVICE PORT\n", s.Network)
	} else if s.Interface == "" {
		fmt.Fprint(out, "Interface:  none, relay-only mode\n")
	} else {
		fmt.Fprintf(out, "Interface:  %s, network %s\n", s.Interface, s.Network)
	}
	if s.Proxy != "" {
		fmt.Fprintf(out, "Proxy:      %s\n", proxyText(s, style))
	}
	fmt.Fprintf(out, "Public IP:  %s\n", publicText(s))
	writeMapping(out, s.Mapping, false)
	if s.Country != "" {
		fmt.Fprintf(out, "Region:     %s\n", s.Country)
	}
	if style.verbose {
		var observed []string
		for _, e := range s.Observed {
			observed = append(observed, e.String())
		}
		fmt.Fprintf(out, "Public key: %s\nSeen as:    %s\n", s.Key, strings.Join(observed, ", "))
	}
	fmt.Fprintln(out)
	if len(s.Peers) == 0 {
		fmt.Fprintln(out, "No other device has been online since this one started.")
		return
	}

	header := []string{"DEVICE", "IP", "CONNECTION", "LATENCY", "LOSS", "VERSION"}
	if style.verbose {
		header = append(header, "OS", "REGION", "PUBLIC IPV4", "ADDRESS", "SERVICES")
	}
	rows := [][]cell{{}}
	for _, title := range header {
		rows[0] = append(rows[0], cell{title, dim})
	}
	for _, p := range s.Peers {
		connection, latency, loss, address := cell{directText(p), green}, cell{latencyText(p.RTT), ""}, lossCell(p.Loss), "-"
		switch p.Path {
		case node.PathRelay:
			connection = cell{"via " + p.Via, yellow}
			if p.RelayKind == "peer" && p.Via == "server" {
				connection = cell{"via peer server", yellow}
			}
		case node.PathNone:
			connection, latency, loss = cell{"unreachable", red}, cell{"-", ""}, cell{"-", ""}
		}
		if p.Endpoint.IsValid() {
			address = p.Endpoint.String()
		}
		version := p.Version
		if version == "" && p.Path != node.PathNone {
			version = versionText(version)
		}
		row := []cell{{p.Name, bold}, {p.IP.String(), ""}, connection, latency, loss, {orDash(version), ""}}
		if style.verbose {
			services := "-"
			var names []string
			if p.Path != node.PathNone {
				for _, s := range discovery.Known(p.Services) {
					names = append(names, s.Name)
				}
			}
			for _, o := range p.Offers {
				names = append(names, fmt.Sprintf("%s (%s %d)", o.Name, o.Protocol, o.Port))
			}
			if len(names) > 0 {
				services = strings.Join(names, ", ")
			}
			public := ""
			for _, a := range p.Public {
				if a.Is4() && public == "" {
					public = a.String()
				}
			}
			row = append(row, cell{orDash(osName(p.OS)), ""}, cell{orDash(p.Country), ""}, cell{orDash(public), ""},
				cell{address, ""}, cell{services, ""})
		}
		rows = append(rows, row)
	}
	writeTable(out, rows, style)
	separator := "\n"
	for _, p := range s.Peers {
		if text := nameProblem(p); text != "" {
			fmt.Fprint(out, separator, text, "\n")
			separator = ""
		}
	}
}

// nameProblem says what to use instead of a name that does not lead to its device.
func nameProblem(p node.PeerStatus) string {
	short := strings.ToLower(p.Name)
	long := short + "." + hosts.Domain
	switch hosts.Problem(p.NameProblem) {
	case hosts.Invalid:
		return fmt.Sprintf("The name %s cannot be used in place of the IP. Use %v.", p.Name, p.IP)
	case hosts.Duplicate:
		return fmt.Sprintf("%s leads to another device, whose name differs from %s only in case. Use %v.", long, p.Name, p.IP)
	case hosts.InUse:
		return fmt.Sprintf("The hosts file has an entry of its own for %s. To reach the device %s, use %v.", long, p.Name, p.IP)
	case hosts.ShortUsed:
		return fmt.Sprintf("The short name %s has another meaning on this machine. Use %s or %v.", short, long, p.IP)
	}
	return ""
}

// versionText names a version. Those before v0.7.0 do not tell theirs.
func versionText(version string) string {
	if version == "" {
		return "< v0.7.0"
	}
	return version
}

func updateHint() string {
	if runtime.GOOS == "windows" {
		return service.UpdateCommand() + ", as administrator"
	}
	return service.UpdateCommand()
}

func publicText(s node.Status) string {
	var addrs []string
	for _, e := range s.Observed {
		text := e.Addr().String()
		if e.Addr().Is4() && s.BehindNAT {
			text += " (behind NAT)"
		}
		addrs = append(addrs, text)
	}
	if addrs == nil {
		return "unknown until the server answers"
	}
	return strings.Join(addrs, ", ")
}

// directText says over what a direct path goes, for example "direct, IPv6 LAN".
func directText(p node.PeerStatus) string {
	family := "IPv4"
	if p.Endpoint.Addr().Is6() {
		family = "IPv6"
	}
	if p.Local {
		return "direct, " + family + " LAN"
	}
	return "direct, " + family
}

func osName(goos string) string {
	switch goos {
	case "darwin":
		return "macOS"
	case "linux":
		return "Linux"
	case "windows":
		return "Windows"
	}
	return goos
}

func orDash(text string) string {
	if text == "" {
		return "-"
	}
	return text
}

func latencyText(d time.Duration) string {
	ms := float64(d) / float64(time.Millisecond)
	if ms < 10 {
		return fmt.Sprintf("%.1f ms", ms)
	}
	return fmt.Sprintf("%.0f ms", ms)
}

func lossCell(loss float64) cell {
	c := cell{fmt.Sprintf("%.0f%%", 100*loss), ""}
	if loss >= 0.1 {
		c.color = red
	} else if loss >= 0.02 {
		c.color = yellow
	}
	return c
}

type cell struct{ text, color string }

// writeTable aligns columns. Unlike text/tabwriter it copes with colors and with
// characters that take two columns.
func writeTable(out io.Writer, rows [][]cell, style statusStyle) {
	var widths []int
	for _, row := range rows {
		for i, c := range row {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], width(c.text))
		}
	}
	for _, row := range rows {
		var line strings.Builder
		for i, c := range row {
			text := c.text
			if c.color != "" {
				text = style.paint(c.color, text)
			}
			line.WriteString(text)
			if i < len(row)-1 {
				line.WriteString(strings.Repeat(" ", widths[i]-width(c.text)+2))
			}
		}
		fmt.Fprintln(out, line.String())
	}
}

// width approximates how many columns a terminal uses for text.
func width(text string) int {
	n := 0
	for _, r := range text {
		n++
		if r >= 0x1100 && r <= 0x115f || r >= 0x2e80 && r <= 0xd7a3 || r >= 0xf900 && r <= 0xfaff || r >= 0xff00 && r <= 0xff60 || r >= 0x1f300 && r <= 0x1faff {
			n++
		}
	}
	return n
}
