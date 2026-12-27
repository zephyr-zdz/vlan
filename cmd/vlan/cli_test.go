package main

import (
	"bytes"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/hosts"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// cli runs the program in the current directory and returns its output and error.
func cli(t *testing.T, args ...string) (string, string) {
	t.Helper()
	var out bytes.Buffer
	if err := run(t.Context(), args, &out); err != nil {
		return out.String(), err.Error()
	}
	return out.String(), ""
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}, {"-h"}, {"--help"}} {
		if out, err := cli(t, args...); err != "" || !strings.Contains(out, "member add") {
			t.Errorf("%q: %q, %s", args, out, err)
		}
	}
	for _, c := range commands() {
		words := strings.Fields(c.name)
		help, err := cli(t, append([]string{"help"}, words...)...)
		if err != "" || !strings.HasPrefix(help, "Usage: vlan "+c.name) {
			t.Errorf("help %s: %q, %s", c.name, help, err)
		}
		if same, err := cli(t, append(words, "-h")...); err != "" || same != help {
			t.Errorf("%s -h: %q, %s", c.name, same, err)
		}
		for _, line := range strings.Split(help, "\n") {
			if len(line) > 100 {
				t.Errorf("help %s has a long line: %s", c.name, line)
			}
		}
	}
	for _, args := range [][]string{{"member"}, {"help", "member"}, {"member", "-h"}} {
		if out, err := cli(t, args...); err != "" || !strings.Contains(out, "member remove NAME") || strings.Contains(out, "keygen") {
			t.Errorf("%q: %q, %s", args, out, err)
		}
	}
}

func TestMistakes(t *testing.T) {
	t.Chdir(t.TempDir())
	for args, want := range map[string]string{
		"stauts":                  `Did you mean "vlan status"?`,
		"member ad":               `Did you mean "vlan member add"?`,
		"service instal":          `Did you mean "vlan service install"?`,
		"frobnicate":              `unknown command "frobnicate".` + "\n",
		"status extra":            `unexpected argument "extra"`,
		"status -x":               "See: vlan help status",
		"node":                    "vlan init node",
		"service install":         "vlan init",
		"service install bridge":  "use node or server",
		"init node":               "SERVER-KEY@ADDRESS",
		"init node foo":           "SERVER-KEY@ADDRESS",
		"init server -network x":  "10.77.0.0/24",
		"member add a":            "member add NAME PUBLIC-KEY",
		"member list -config x.y": "on the VPS",
	} {
		if _, err := cli(t, strings.Fields(args)...); !strings.Contains(err, want) || strings.Count(err, "\n") > 1 {
			t.Errorf("%s: %q lacks %q", args, err, want)
		}
	}
}

func TestParseAllowsFlagsAnywhere(t *testing.T) {
	flags := flag.NewFlagSet("", flag.ContinueOnError)
	config, on := flags.String("config", "", ""), flags.Bool("f", false, "")
	args, err := parse(flags, []string{"a", "-config", "x", "b", "-f"})
	if err != nil || strings.Join(args, " ") != "a b" || *config != "x" || !*on {
		t.Errorf("%q %q %v %v", args, *config, *on, err)
	}
}

func TestParseServer(t *testing.T) {
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{
		"vps.example.com":      "vps.example.com:47700",
		"vps.example.com:1234": "vps.example.com:1234",
		"192.0.2.1":            "192.0.2.1:47700",
		"2001:db8::1":          "[2001:db8::1]:47700",
		"[2001:db8::1]":        "[2001:db8::1]:47700",
		"[2001:db8::1]:99":     "[2001:db8::1]:99",
		"":                     "",
		"vps:":                 "",
		":47700":               "",
	} {
		key, address, err := parseServer(id.Public().String() + "@" + text)
		if (err == nil) != (want != "") || err == nil && (address != want || key != id.Public()) {
			t.Errorf("%q: %q, %v", text, address, err)
		}
	}
}

// TestSetup goes through the steps that the program itself suggests. It names the
// file in all member commands, to never change a server installed on this machine.
func TestSetup(t *testing.T) {
	vps, laptop := t.TempDir(), t.TempDir()
	t.Chdir(vps)
	out, err := cli(t, "init", "server", "-network", "10.9.0.0/29")
	_, join, ok := strings.Cut(out, "vlan init node ")
	if err != "" || !ok {
		t.Fatal(out, err)
	}
	if _, err := cli(t, "init", "server"); !strings.Contains(err, "exists already") {
		t.Errorf("second init: %q", err)
	}
	if out, err := cli(t, "member", "list", "-config", serverFile); err != "" || !strings.Contains(out, "no devices yet") {
		t.Error(out, err)
	}

	t.Chdir(laptop)
	out, err = cli(t, "init", "node", strings.Replace(strings.TrimSpace(join), "ADDRESS", "192.0.2.1", 1))
	_, add, ok := strings.Cut(out, "sudo vlan member add ")
	if err != "" || !ok {
		t.Fatal(out, err)
	}
	key := strings.Fields(add)[1]
	if err := checkConfig("node", nodeFile); err != nil {
		t.Error(err)
	}

	t.Chdir(vps)
	if out, err := cli(t, "member", "add", "laptop", key, "-config", serverFile); err != "" || !strings.Contains(out, "Added laptop as 10.9.0.2") || strings.Contains(out, "cannot be used") {
		t.Error(out, err)
	}
	if err := checkConfig("server", serverFile); err != nil {
		t.Error(err)
	}
	before, _ := os.ReadFile(serverFile)
	other := func() string {
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		return id.Public().String()
	}
	for _, args := range [][]string{
		{"again", key}, {"laptop", other()}, {"LapTop", other()}, {"x", "nokey"}, {"a b", other()},
		{"x", other(), "10.9.0.2"}, {"x", other(), "10.8.0.1"}, {"x", other(), "ip"},
	} {
		if out, err := cli(t, append([]string{"member", "add", "-config", serverFile}, args...)...); err == "" {
			t.Errorf("%q: %s", args, out)
		}
	}
	if _, err := cli(t, "member", "remove", "nobody", "-config", serverFile); err == "" {
		t.Error("removed a device that does not exist")
	}
	if after, _ := os.ReadFile(serverFile); !bytes.Equal(before, after) {
		t.Error("a refused change was written")
	}

	// 10.9.0.4 is taken by hand; only 3, 5 and 6 are left for the others.
	if out, err := cli(t, "member", "add", "four_4", other(), "10.9.0.4", "-config", serverFile); err != "" || !strings.Contains(out, "cannot be used in place of the IP") {
		t.Error(out, err)
	}
	for _, want := range []string{"10.9.0.3", "10.9.0.5", "10.9.0.6"} {
		if out, err := cli(t, "member", "add", "n"+want, other(), "-config", serverFile); err != "" || !strings.Contains(out, want) {
			t.Error(out, err)
		}
	}
	if _, err := cli(t, "member", "add", "late", other(), "-config", serverFile); !strings.Contains(err, "no free address") {
		t.Errorf("full network: %q", err)
	}
	if out, err := cli(t, "member", "remove", "laptop", "-config", serverFile); err != "" || !strings.Contains(out, "Removed laptop") {
		t.Error(out, err)
	}
	if out, err := cli(t, "member", "list", "-config", serverFile); err != "" || strings.Contains(out, "laptop") || !strings.Contains(out, "four") {
		t.Error(out, err)
	}
}

func TestRoleToInstall(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(wantRole, wantFile string, config string, args ...string) {
		t.Helper()
		role, file, err := roleToInstall(args, config)
		if (err == nil) != (wantRole != "") || string(role) != wantRole || file != wantFile {
			t.Errorf("%q %q: %q %q %v", args, config, role, file, err)
		}
	}
	check("", "", "")
	write("server.json", `{"network": "10.0.0.0/24"}`)
	check("server", "server.json", "")
	write("node.json", `{"server": {}}`)
	check("", "", "")
	check("node", "node.json", "", "node")
	write("a.json", `{"server": {}}`)
	check("node", "a.json", "a.json")
	check("server", "a.json", "a.json", "server") // checkConfig finds this mistake
	write("b.json", `{}`)
	check("", "", "b.json")
}

func TestWriteStatus(t *testing.T) {
	s := node.Status{
		Name: "mac", IP: netip.MustParseAddr("10.77.0.2"), Network: netip.MustParsePrefix("10.77.0.0/24"), Interface: "utun5", Connected: true, Version: version(),
		Observed: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.9:7")}, BehindNAT: true, Country: "JP",
		Peers: []node.PeerStatus{
			{Name: "客厅", IP: netip.MustParseAddr("10.77.0.3"), Path: node.PathDirect, Endpoint: netip.MustParseAddrPort("192.0.2.1:5"), RTT: 4567 * time.Microsecond, Services: []uint16{445, 22, 9},
				OS: "darwin", Country: "DE", Version: "v0.7.0", Public: []netip.Addr{netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("192.0.2.1")},
				Offers: []wire.Offer{{Name: "照片", Port: 8080, Protocol: "https"}}},
			{Name: "desktop", IP: netip.MustParseAddr("10.77.0.4"), Path: node.PathRelay, Via: "客厅", RTT: 45 * time.Millisecond, Loss: 0.03},
			{Name: "nas", IP: netip.MustParseAddr("10.77.0.5"), Path: node.PathNone},
		},
	}
	var out bytes.Buffer
	writeStatus(&out, s, statusStyle{})
	want := `mac  10.77.0.2  ` + version() + `

Server:     connected
Interface:  utun5, network 10.77.0.0/24
Public IP:  192.0.2.9 (behind NAT)
Mapping:    unknown
Region:     JP

DEVICE   IP         CONNECTION    LATENCY  LOSS  VERSION
客厅     10.77.0.3  direct, IPv4  4.6 ms   0%    v0.7.0
desktop  10.77.0.4  via 客厅      45 ms    3%    < v0.7.0
nas      10.77.0.5  unreachable   -        -     -
`
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", &out, want)
	}

	// Names that do not lead to their devices come with the IP to use instead.
	s.Peers[2].NameProblem = "in-use"
	s.Peers[1].NameProblem = "short-used"
	out.Reset()
	writeStatus(&out, s, statusStyle{})
	if text, ok := strings.CutPrefix(out.String(), want); !ok || !strings.Contains(text, "use 10.77.0.5") || !strings.Contains(text, "Use desktop.vlan or 10.77.0.4") {
		t.Errorf("got\n%s", &out)
	}
	s.Peers[1].NameProblem, s.Peers[2].NameProblem = "", ""

	// Colors must not change the text.
	var colored bytes.Buffer
	writeStatus(&colored, s, statusStyle{color: true})
	plain := colored.String()
	for _, code := range []string{green, yellow, red, bold, dim, "0"} {
		plain = strings.ReplaceAll(plain, "\x1b["+code+"m", "")
	}
	if plain != want || colored.String() == want {
		t.Errorf("colored output differs:\n%s", plain)
	}

	out.Reset()
	writeStatus(&out, s, statusStyle{verbose: true})
	if !strings.Contains(out.String(), " OS     REGION  PUBLIC IPV4  ADDRESS      SERVICES\n") ||
		!strings.Contains(out.String(), " macOS  DE      192.0.2.1    192.0.2.1:5  ssh, files, 照片 (https 8080)\n") {
		t.Errorf("verbose status:\n%s", &out)
	}

	// A VPN or proxy matters most to a device that cannot reach the server yet.
	for _, name := range []string{s.Name, ""} {
		for bypass, want := range map[string]string{"en0": "goes past it through en0", "": "also that of vlan"} {
			out.Reset()
			writeStatus(&out, node.Status{Name: name, Proxy: "utun7", Bypass: bypass}, statusStyle{})
			if !strings.Contains(out.String(), "utun7 takes all traffic") || !strings.Contains(out.String(), want) {
				t.Errorf("name %q, bypass %q:\n%s", name, bypass, &out)
			}
		}
	}

	s.Version = ""
	out.Reset()
	writeStatus(&out, s, statusStyle{})
	if !strings.Contains(out.String(), "The node runs < v0.7.0, but this command is "+version()+".") {
		t.Errorf("another version of the node is not mentioned:\n%s", &out)
	}

	out.Reset()
	writeStatus(&out, node.Status{Key: wire.Key{1}}, statusStyle{})
	if !strings.Contains(out.String(), "member add "+hosts.SuggestName()+" "+wire.Key{1}.String()) {
		t.Errorf("a new device gets no help:\n%s", &out)
	}
}

func TestMemberRename(t *testing.T) {
	t.Chdir(t.TempDir())
	if _, err := cli(t, "init", "server"); err != "" {
		t.Fatal(err)
	}
	for _, name := range []string{"laptop", "desktop"} {
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cli(t, "member", "add", "-config", serverFile, name, id.Public().String()); err != "" {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	before, backup := read(serverFile), read(serverFile+".bak")
	rename := func(args ...string) (string, string) {
		return cli(t, append([]string{"member", "rename", "-config", serverFile}, args...)...)
	}
	for _, args := range [][]string{{"laptop"}, {"laptop", "desktop"}, {"laptop", "DESKTOP"}, {"laptop", "a b"}, {"laptop", strings.Repeat("a", 64)}, {"laptop", ""}} {
		if _, err := rename(args...); err == "" {
			t.Errorf("accepted %q", args)
		}
	}
	if _, err := rename("missing", "new"); !strings.Contains(err, "vlan member list") {
		t.Fatal(err)
	}
	if read(serverFile) != before || read(serverFile+".bak") != backup {
		t.Fatal("failed rename changed the configuration or backup")
	}
	if out, err := rename("laptop", "Laptop"); err != "" || !strings.Contains(out, "Renamed laptop to Laptop") {
		t.Fatal(out, err)
	}
	if read(serverFile) != strings.Replace(before, `"laptop"`, `"Laptop"`, 1) || read(serverFile+".bak") != before {
		t.Fatal("unexpected change to configuration or backup")
	}
	if out, err := rename("Laptop", "dev_2"); err != "" || !strings.Contains(out, "cannot be used in place of the IP") {
		t.Fatal(out, err)
	}
	if out, err := cli(t, "help", "member"); err != "" || !strings.Contains(out, "member rename OLD NEW") {
		t.Fatal(out, err)
	}
}
