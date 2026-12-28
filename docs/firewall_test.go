package docs

import (
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Only parse the examples. Never pass README text as a command or load firewall modules.
func TestFirewallExamples(t *testing.T) {
	data, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, start := strings.Cut(strings.ReplaceAll(string(data), "\r\n", "\n"), "### Firewalls\n")
	section, _, end := strings.Cut(section, "\n### ")
	if !start || !end {
		t.Fatal("missing Firewalls section")
	}
	blocks := regexp.MustCompile("(?ms)^```([^\n]*)\n(.*?)^```$").FindAllStringSubmatch(section, -1)
	var shell, ps strings.Builder
	var add, remove []string
	names := map[string]bool{}
	var removed []string
	var windows, linux []permission
	for _, block := range blocks {
		switch block[1] {
		case "powershell":
			ps.WriteString(block[2])
		case "bash":
			shell.WriteString(block[2])
		case "text":
			a := strings.Fields(block[2])
			checkArgs(t, a, "-A ufw-before-input -i * -s * -d * -p * --icmp-type * -j ACCEPT")
			linux = append(linux, permission{a[3], a[5], a[7], a[9], a[11]})
		default:
			t.Fatalf("unrecognized example %q", block[1])
		}
	}
	for _, line := range strings.Split(ps.String(), "\n") {
		a := strings.Fields(line)
		if len(a) == 0 || strings.HasPrefix(a[0], "Get-") {
			continue
		}
		if a[0] == "Remove-NetFirewallRule" {
			checkArgs(t, a, "Remove-NetFirewallRule -Name *")
			removed = append(removed, a[2])
			continue
		}
		if a[0] != "New-NetFirewallRule" || len(a) != 19 {
			t.Fatalf("unexpected command %q", line)
		}
		options := make(map[string]string)
		for i := 1; i < len(a); i += 2 {
			options[a[i]] = a[i+1]
		}
		name := options["-Name"]
		if !regexp.MustCompile("^[a-zA-Z0-9-]+$").MatchString(name) || names[name] || options["-DisplayName"] != name {
			t.Fatalf("unsafe or duplicate name %q", name)
		}
		names[name] = true
		if options["-Direction"] != "Inbound" || options["-Action"] != "Allow" {
			t.Fatalf("expected inbound allow: %q", line)
		}
		rule := permission{iface: options["-InterfaceAlias"], source: options["-RemoteAddress"], destination: options["-LocalAddress"]}
		switch {
		case options["-Protocol"] == "ICMPv4" && options["-IcmpType"] == "8":
			rule.protocol, rule.portOrType = "icmp", "echo-request"
		case options["-Protocol"] == "TCP":
			rule.protocol, rule.portOrType = "tcp", options["-LocalPort"]
		default:
			t.Fatalf("unexpected service %q", line)
		}
		windows = append(windows, rule)
	}
	for _, name := range removed {
		if !names[name] {
			t.Fatalf("unmatched removal %q", name)
		}
		delete(names, name)
	}
	if len(names) != 0 {
		t.Fatalf("missing removal for %v", names)
	}
	for _, line := range strings.Split(shell.String(), "\n") {
		a := strings.Fields(line)
		if len(a) == 0 || a[0] == "ip" || strings.HasPrefix(line, "sudo ufw status ") || line == "sudo ufw show raw" {
			continue
		}
		if strings.HasPrefix(line, "sudo ufw delete ") && remove == nil {
			remove = a[3:]
			continue
		}
		checkArgs(t, a, "sudo ufw allow in on * from * to * port * proto *")
		add = a[2:]
		linux = append(linux, permission{a[5], a[7], a[9], a[13], a[11]})
	}
	if len(add) == 0 || !slices.Equal(add, remove) {
		t.Fatal("UFW removal does not match addition")
	}
	checkPermissions(t, "Windows", windows)
	checkPermissions(t, "Linux", linux)

	if runtime.GOOS == "windows" {
		// Keep the source separate from -Command and PowerShell's stdin handling.
		// Require the parser to acknowledge the entire example, even on a clean exit.
		const parse = `
$source = $env:VLAN_DOCS_EXAMPLE
if ([string]::IsNullOrWhiteSpace($source)) { exit 1 }
$tokens = $errorsFound = $null
[void][System.Management.Automation.Language.Parser]::ParseInput($source, [ref]$tokens, [ref]$errorsFound)
if ($errorsFound.Count) { $errorsFound.Message; exit 1 }
[Console]::Write($source)
`
		cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", parse)
		cmd.Env = append(os.Environ(), "VLAN_DOCS_EXAMPLE="+ps.String())
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != ps.String() {
			t.Fatalf("PowerShell parse failed or input changed: %v (%d of %d bytes)", err, len(out), ps.Len())
		}
	} else {
		cmd := exec.Command("/bin/sh", "-n")
		cmd.Stdin = strings.NewReader(shell.String())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("shell parse: %v %s", err, out)
		}
	}
}

// The recipes use only literal, space-separated arguments.
func checkArgs(t *testing.T, args []string, pattern string) {
	t.Helper()
	want := strings.Fields(pattern)
	if len(args) != len(want) {
		t.Fatalf("unexpected arguments %q", args)
	}
	for i, arg := range args {
		if want[i] != "*" && arg != want[i] {
			t.Fatalf("expected %q, got %q", want[i], arg)
		}
	}
}

type permission struct {
	iface, source, destination, protocol, portOrType string
}

// Model only the two literal allow tuples, not policy order or other host rules.
func checkPermissions(t *testing.T, platform string, rules []permission) {
	t.Helper()
	if len(rules) != 2 {
		t.Fatalf("%s: expected two rules, got %v", platform, rules)
	}
	for _, test := range []struct {
		packet permission
		allow  bool
	}{
		{permission{"vlan-net", "10.77.0.34", "10.77.0.12", "tcp", "22"}, true},
		{permission{"vlan-net", "10.77.0.34", "10.77.0.12", "icmp", "echo-request"}, true},
		{permission{"vlan-net", "10.77.0.34", "10.77.0.12", "tcp", "443"}, false},
		{permission{"vlan-net", "10.77.0.35", "10.77.0.12", "tcp", "22"}, false},
		{permission{"eth0", "10.77.0.34", "10.77.0.12", "tcp", "22"}, false},
		{permission{"vlan-net", "10.77.0.34", "10.77.0.12", "udp", "22"}, false},
	} {
		if slices.Contains(rules, test.packet) != test.allow {
			t.Errorf("%s: %v, want allow=%t with %v", platform, test.packet, test.allow, rules)
		}
	}
}
