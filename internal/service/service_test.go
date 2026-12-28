//go:build !windows

package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type fixture struct {
	*system
	t     *testing.T
	calls []string
	fail  map[string]int // failures left per command
	// states is what systemd says about the server, one after the other. The last one stays.
	states []string
}

func newFixture(t *testing.T, goos string) *fixture {
	f := &fixture{t: t, fail: map[string]int{}}
	f.system = &system{goos: goos, root: t.TempDir(), run: func(command string, args ...string) error {
		call := command + " " + strings.Join(args, " ")
		f.calls = append(f.calls, call)
		if f.fail[call] > 0 {
			f.fail[call]--
			return errors.New("failed")
		}
		return nil
	}, query: func(string, ...string) (string, error) {
		if len(f.states) == 0 {
			return "", errors.New("no systemd")
		}
		state := f.states[0]
		if len(f.states) > 1 {
			f.states = f.states[1:]
		}
		return state, nil
	}}
	// Each start of the server works.
	for i := range 20 {
		f.states = append(f.states, state("notify", "active", "running", i/2))
	}
	return f
}

// state is the output of systemctl for a certain process of the server.
func state(kind, active, sub string, process int) string {
	return fmt.Sprintf("Type=%s\nActiveState=%s\nSubState=%s\nResult=exit-code\nInvocationID=%d\n", kind, active, sub, process)
}

func (f *fixture) read(path string) string {
	f.t.Helper()
	data, err := os.ReadFile(f.path(path))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

// source writes a configuration and a key to install.
func source(t *testing.T, role Role, secret string) Options {
	dir := t.TempDir()
	config := `{"private_key_file": "my.key", "control_socket": "/tmp/x", "listen": ":1", "big": 12345678901234567890}`
	for name, data := range map[string]string{"my.key": secret, "my.json": config} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Options{Role: role, Config: filepath.Join(dir, "my.json"), User: "501"}
}

func TestAmbiguousBeforeInstall(t *testing.T) {
	f := newFixture(t, "linux")
	path := filepath.Join(t.TempDir(), "server.json")
	if err := os.WriteFile(path, []byte(`{"private_key_file":"absent","relay":true,"Relay":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.install(Options{Role: Server, Config: path}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatal("missed preflight")
	}
	if files, err := os.ReadDir(f.root); err != nil || len(files) != 0 || len(f.calls) != 0 {
		t.Fatal("service changed before validation")
	}
}

func TestInstall(t *testing.T) {
	for _, test := range []struct {
		goos       string
		role       Role
		program    string
		dir        string
		definition string
		wants      []string
		lastCall   string
	}{
		{"linux", Node, "/usr/local/bin/vlan", "/etc/vlan", "/etc/systemd/system/vlan.service",
			[]string{"node -config /etc/vlan/node.json -socket-user 501\n", "\nReadWritePaths=-/etc/hosts\n"}, "systemctl restart vlan.service"},
		{"linux", Server, "/usr/local/bin/vlan", "/etc/vlan", "/etc/systemd/system/vlan-server.service",
			[]string{"DynamicUser=yes", "LoadCredential=server.key:/etc/vlan/server.key", "Type=notify"}, "systemctl restart --no-block vlan-server.service"},
		{"darwin", Node, darwinDir + "/vlan", darwinDir, "/Library/LaunchDaemons/" + launchdLabel + ".plist",
			[]string{"<string>" + darwinDir + "/node.json</string>", "<string>501</string>"},
			"/bin/launchctl bootstrap system /Library/LaunchDaemons/" + launchdLabel + ".plist"},
	} {
		t.Run(test.goos+"-"+string(test.role), func(t *testing.T) {
			f := newFixture(t, test.goos)
			o := source(t, test.role, "secret\n")
			if err := f.install(o); err != nil {
				t.Fatal(err)
			}
			for _, want := range test.wants {
				if got := f.read(test.definition); !strings.Contains(got, want) {
					t.Errorf("the definition lacks %q:\n%s", want, got)
				}
			}
			if got := f.calls[len(f.calls)-1]; got != test.lastCall {
				t.Errorf("last call is %q", got)
			}
			config := test.dir + "/" + string(test.role) + ".json"
			key := test.dir + "/" + string(test.role) + ".key"
			for path, mode := range map[string]os.FileMode{test.program: 0o755, config: 0o600, key: 0o600, test.definition: 0o644} {
				info, err := os.Stat(f.path(path))
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != mode {
					t.Errorf("%s has mode %v", path, info.Mode())
				}
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(f.read(config)), &fields); err != nil {
				t.Fatal(err)
			}
			if string(fields["private_key_file"]) != `"`+string(test.role)+`.key"` || string(fields["big"]) != "12345678901234567890" || fields["control_socket"] != nil {
				t.Errorf("configuration: %s", f.read(config))
			}

			// Installing again with a changed configuration keeps the old one.
			before := f.read(config)
			changed, _ := os.ReadFile(o.Config)
			if err := os.WriteFile(o.Config, []byte(strings.Replace(string(changed), ":1", ":2", 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := f.install(o); err != nil {
				t.Fatal(err)
			}
			if f.read(config+".bak") != before || !strings.Contains(f.read(config), ":2") {
				t.Error("the update did not keep a backup")
			}

			// A different key would change the identity of the machine.
			calls := len(f.calls)
			if err := f.install(source(t, test.role, "other")); err == nil {
				t.Error("replaced a different key")
			}
			if f.read(key) != "secret\n" || len(f.calls) != calls {
				t.Error("a refused installation changed something")
			}

			if err := f.uninstall(test.role); err != nil {
				t.Fatal(err)
			}
			if exists(f.path(test.definition)) || exists(f.path(test.program)) || !exists(f.path(key)) || !exists(f.path(config)) {
				t.Error("uninstalling has to remove the service and keep configuration and key")
			}
			if err := f.uninstall(test.role); err == nil {
				t.Error("uninstalled twice")
			}
		})
	}
}

// The graphical front end is optional and comes along if it is beside the program.
func TestInstallUI(t *testing.T) {
	file, err := neighbour("vlan-ui")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("front end"), 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(file)
	for _, test := range []struct {
		goos, target, link string
		role               Role
	}{
		{"linux", "/usr/local/bin/vlan-ui", "", Node},
		{"darwin", darwinDir + "/vlan-ui", "/usr/local/bin/vlan-ui", Node},
		{"linux", "", "", Server},
	} {
		f := newFixture(t, test.goos)
		if err := f.install(source(t, test.role, "secret")); err != nil {
			t.Fatal(err)
		}
		if test.target == "" {
			if exists(f.path("/usr/local/bin/vlan-ui")) {
				t.Error("a server does not need the front end")
			}
			continue
		}
		if got := f.read(test.target); got != "front end" {
			t.Errorf("%s: installed %q", test.goos, got)
		}
		if test.link != "" {
			if got, err := os.Readlink(f.path(test.link)); got != test.target {
				t.Errorf("%s leads to %q, %v", test.link, got, err)
			}
		}
		if err := f.uninstall(test.role); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{test.target, test.link} {
			if path != "" && exists(f.path(path)) {
				t.Errorf("%s remains", path)
			}
		}
	}
}

func TestUninstallRemovesNames(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		f := newFixture(t, goos)
		if err := f.install(source(t, Node, "secret")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(f.path("/etc"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path("/etc/hosts"), []byte("127.0.0.1 localhost\n10.77.0.3\ta.vlan a\t# added by vlan\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.uninstall(Node); err != nil {
			t.Fatal(err)
		}
		if got := f.read("/etc/hosts"); got != "127.0.0.1 localhost\n" {
			t.Errorf("%s: %q remains", goos, got)
		}
	}
}

func TestProgramIsSharedOnLinux(t *testing.T) {
	f := newFixture(t, "linux")
	for _, role := range []Role{Node, Server} {
		if err := f.install(source(t, role, "secret")); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.uninstall(Node); err != nil {
		t.Fatal(err)
	}
	if !exists(f.path(f.program())) {
		t.Error("removed the program that the server still needs")
	}
}

func TestDarwin(t *testing.T) {
	f := newFixture(t, "darwin")
	if err := f.install(source(t, Server, "secret")); err == nil {
		t.Error("installed a server on macOS")
	}
	o := source(t, Node, "secret")
	if err := f.install(o); err != nil {
		t.Fatal(err)
	}
	if !f.installed(Node) || f.installed(Server) || f.uninstall(Server) == nil {
		t.Error("mistook the node for a server")
	}
	if target, err := os.Readlink(f.path("/usr/local/bin/vlan")); err != nil || target != f.program() {
		t.Errorf("link: %q, %v", target, err)
	}
	// An update stops the old instance and waits for it.
	f.calls = nil
	bootstrap := "/bin/launchctl bootstrap system " + f.definition(Node)
	f.fail[bootstrap] = 3
	if err := f.install(o); err != nil {
		t.Fatal(err)
	}
	if f.calls[0] != "/bin/launchctl bootout system/"+launchdLabel || len(f.calls) != 6 {
		t.Errorf("calls: %q", f.calls)
	}
	if err := f.uninstall(Node); err != nil {
		t.Fatal(err)
	}
	if exists(f.path("/usr/local/bin/vlan")) {
		t.Error("the link remains")
	}

	// A file of someone else at the place of the link stays.
	if err := os.WriteFile(f.path("/usr/local/bin/vlan"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.install(o), f.uninstall(Node)); err != nil {
		t.Fatal(err)
	}
	if f.read("/usr/local/bin/vlan") != "mine" {
		t.Error("replaced a foreign file")
	}
	if slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, "systemctl") }) {
		t.Error("used systemctl on macOS")
	}
}

// TestWriteDefinitions writes the definitions for checking them with the tools of
// the systems.
func TestWriteDefinitions(t *testing.T) {
	dir := os.Getenv("VLAN_DEFINITIONS")
	if dir == "" {
		t.Skip("VLAN_DEFINITIONS is not set")
	}
	for name, text := range map[string]string{
		"vlan.service":        unit(Options{Role: Node, User: "1000"}),
		"vlan-server.service": unit(Options{Role: Server}),
		"vlan-user.service":   userUnit("0123456789abcdef0123456789abcdef"),
		"vlan.plist":          plist(Options{Role: Node, User: "501"}),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestServerReadiness(t *testing.T) {
	old := state("notify", "active", "running", 1)
	for name, test := range map[string]struct {
		states []string
		want   string // in the error
	}{
		"healthy":            {[]string{old, old, state("notify", "deactivating", "stop", 1), state("notify", "activating", "start", 2), state("notify", "active", "running", 2)}, ""},
		"first start":        {[]string{state("notify", "inactive", "dead", 0), state("notify", "active", "running", 1)}, ""},
		"port in use":        {[]string{old, state("notify", "activating", "start", 2), state("notify", "activating", "auto-restart", 2)}, "ended at once (exit-code)"},
		"was in a loop":      {[]string{state("notify", "activating", "auto-restart", 1), state("notify", "activating", "auto-restart", 1), state("notify", "active", "running", 2)}, ""},
		"failed":             {[]string{old, state("notify", "failed", "failed", 2)}, "ended at once"},
		"hangs":              {[]string{old, state("notify", "activating", "start", 2)}, "in time (activating, start)"},
		"does not restart":   {[]string{old}, "in time"},
		"old kind":           {[]string{state("simple", "active", "running", 1), state("simple", "active", "running", 2)}, ""},
		"old kind that ends": {[]string{state("simple", "active", "running", 1), state("simple", "active", "running", 2), state("simple", "activating", "auto-restart", 2)}, "ended at once"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "linux")
			f.states = test.states
			err := f.restart(Server)
			if test.want == "" && err != nil || test.want != "" && (!errors.Is(err, ErrNotReady) || !strings.Contains(err.Error(), test.want)) {
				t.Errorf("got %v, want %q", err, test.want)
			}
		})
	}
	// The files stay, so that the next attempt has something to start.
	f := newFixture(t, "linux")
	f.states = []string{old, state("notify", "failed", "failed", 2)}
	if err := f.install(source(t, Server, "secret")); !errors.Is(err, ErrNotReady) || !f.installed(Server) {
		t.Errorf("installed %v, %v", f.installed(Server), err)
	}
}

func TestUninstallRemovesLeftoversOfAnUpdate(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		f := newFixture(t, goos)
		if err := f.install(source(t, Node, "secret")); err != nil {
			t.Fatal(err)
		}
		left := []string{filepath.Join(filepath.Dir(f.program()), "vlan-previous"), filepath.Join(filepath.Dir(f.program()), "vlan-update.json")}
		for _, file := range left {
			if err := os.WriteFile(f.path(file), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.uninstall(Node); err != nil {
			t.Fatal(err)
		}
		for _, file := range left {
			if exists(f.path(file)) {
				t.Errorf("%s: %s remains", goos, file)
			}
		}
	}
}

func TestRestartInstalled(t *testing.T) {
	for _, test := range []struct {
		goos         string
		role         Role
		user, daemon bool
	}{
		{"linux", Server, false, false},
		{"linux", Node, false, false},
		{"linux", Node, true, false},
		{"linux", Node, true, true},
		{"darwin", Node, false, false},
		{"darwin", Server, false, false},
	} {
		f := newFixture(t, test.goos)
		if test.user {
			f.home = testHome
		}
		target := f.definition(test.role)
		if test.daemon {
			target = f.marker()
		}
		checked := 0
		var failure error
		check := func(role Role, path string, user bool) error {
			checked++
			if role != test.role || path != f.path(f.configDir()+"/"+string(role)+".json") || user != test.user {
				t.Fatalf("wrong restart target for %+v", test)
			}
			return failure
		}
		absent := func() {
			t.Helper()
			err := f.restartInstalled(test.role, check)
			if err == nil || !strings.Contains(err.Error(), "not installed") || checked != 0 || len(f.calls) != 0 {
				t.Fatalf("unexpected restart of uninstalled service %+v: %v", test, err)
			}
		}
		absent()
		if err := os.MkdirAll(filepath.Dir(f.path(target)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path(target), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if test.goos == "darwin" && test.role == Server {
			absent()
			continue
		}
		for i, cause := range []error{os.ErrNotExist, os.ErrPermission, errors.New("read error")} {
			failure = cause
			if err := f.restartInstalled(test.role, check); err != cause || checked != i+1 || len(f.calls) != 0 {
				t.Fatalf("failed check reached manager for %+v: %v, %v", test, err, f.calls)
			}
		}
		if !test.daemon { // only exercise fake systemctl and launchctl
			failure = nil
			if err := f.restartInstalled(test.role, check); err != nil || len(f.calls) != 1 {
				t.Fatalf("restart after repair for %+v: %v, %v", test, err, f.calls)
			}
		}
	}
}
