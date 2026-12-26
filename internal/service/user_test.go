//go:build !windows

package service

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

const testHome = "/home/u"

// newUserFixture is a machine on which an ordinary user manages a service.
func newUserFixture(t *testing.T, machine string) *fixture {
	t.Helper()
	f := newFixture(t, "linux")
	f.home = testHome
	f.become(machine)
	return f
}

// become makes f another machine with the same files.
func (f *fixture) become(machine string) {
	f.t.Helper()
	if err := os.MkdirAll(f.path("/etc"), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path(machineID), []byte(machine+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func TestUserService(t *testing.T) {
	f := newUserFixture(t, "abc")
	if err := f.install(source(t, Node, "secret")); err != nil {
		t.Fatal(err)
	}
	const definition = testHome + "/.config/systemd/user/vlan.service"
	for path, mode := range map[string]os.FileMode{
		testHome + "/.local/bin/vlan": 0o755, testHome + "/.config/vlan/node.json": 0o600, testHome + "/.config/vlan/node.key": 0o600,
		testHome + "/.config/vlan": 0o700, definition: 0o644,
	} {
		info, err := os.Stat(f.path(path))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s has mode %v", path, info.Mode())
		}
	}
	unit := f.read(definition)
	for _, want := range []string{"\nConditionHost=abc\n", "\nExecStart=%h/.local/bin/vlan node -config %h/.config/vlan/node.json\n", "\nWantedBy=default.target\n"} {
		if !strings.Contains(unit, want) {
			t.Errorf("the unit lacks %q:\n%s", want, unit)
		}
	}
	if want := []string{"systemctl --user daemon-reload", "systemctl --user enable " + definition, "systemctl --user restart vlan.service"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls %q, want %q", f.calls, want)
	}
	for _, path := range []string{"/etc/vlan", "/usr/local/bin/vlan", "/etc/systemd"} {
		if exists(f.path(path)) {
			t.Errorf("created %s", path)
		}
	}

	// Another machine that has the same home directory.
	f.become("def")
	if f.belongsHere() {
		t.Error("took the service of another machine for its own")
	}
	f.calls = nil
	if err := f.install(source(t, Node, "secret")); err == nil || !strings.Contains(err.Error(), definition) || f.calls != nil {
		t.Errorf("installed it on a second machine: %v, %q", err, f.calls)
	}
	f.become("abc")
	if err := f.install(source(t, Node, "secret")); err != nil {
		t.Errorf("an update on the first one: %v", err)
	}

	if err := f.uninstall(Node); err != nil {
		t.Fatal(err)
	}
	if exists(f.path(definition)) || exists(f.path(testHome+"/.local/bin/vlan")) || !exists(f.path(testHome+"/.config/vlan/node.key")) {
		t.Error("uninstalling has to remove the service and keep the key")
	}
	if slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "systemctl") && !strings.Contains(c, "--user") }) {
		t.Errorf("talked to the systemd of the machine: %q", f.calls)
	}
	if err := f.install(source(t, Server, "secret")); err == nil {
		t.Error("installed a server for a user")
	}
}

// A machine without an ID has a service that runs everywhere.
func TestUserServiceWithoutMachineID(t *testing.T) {
	f := newUserFixture(t, "")
	if err := f.install(source(t, Node, "secret")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.read(f.definition(Node)), "ConditionHost") || !f.belongsHere() {
		t.Error("bound the service to a machine that is not known")
	}
}

func TestLinger(t *testing.T) {
	const enable = "loginctl --no-ask-password enable-linger 1000"
	for name, test := range map[string]struct {
		state string
		fail  bool
		calls []string
	}{
		"on already": {"yes\n", true, nil},
		"allowed":    {"no\n", false, []string{enable}},
		"forbidden":  {"no\n", true, []string{enable}},
	} {
		f := newUserFixture(t, "abc")
		f.states = []string{test.state}
		if test.fail {
			f.fail[enable] = 1
		}
		err := f.linger("1000")
		if (err != nil) != (name == "forbidden") || !slices.Equal(f.calls, test.calls) {
			t.Errorf("%s: %v, calls %q", name, err, f.calls)
		}
	}
	f := newUserFixture(t, "abc") // systemd does not know a user without a login
	f.query = func(string, ...string) (string, error) { return "", errors.New("not logged in") }
	if err := f.linger("1000"); err != nil || len(f.calls) != 1 {
		t.Errorf("without a login: %v, calls %q", err, f.calls)
	}
}
