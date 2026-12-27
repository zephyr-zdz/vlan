//go:build !windows

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/filelock"
)

// The installed copy of the test executable is both the real supervisor
// and a stand-in for a node that crashes once and then stays up.
func TestMain(m *testing.M) {
	if root := os.Getenv("VLAN_TEST_DAEMON_ROOT"); root != "" && len(os.Args) > 1 {
		s := system{goos: "linux", root: root, home: testHome}
		switch os.Args[1] {
		case "_supervise":
			log, err := os.Create(s.path(s.configDir() + "/vlan.log"))
			if err != nil {
				panic(err)
			}
			defer log.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := s.supervise(ctx, log, 20*time.Millisecond); err != nil {
				panic(err)
			}
			return
		case "node":
			if !slices.Equal(os.Args[2:], []string{"-config", s.path(s.configDir() + "/node.json")}) {
				os.Exit(2)
			}
			if !exists(root + "/crashed") {
				if err := os.WriteFile(root+"/crashed", nil, 0o600); err != nil {
					panic(err)
				}
				os.Exit(3)
			}
			fmt.Fprintln(os.Stderr, "running")
			time.Sleep(30 * time.Second)
			return
		}
	}
	os.Exit(m.Run())
}

func TestStandaloneNeedsMachineID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, id := range []string{"missing", "", "uninitialized"} {
		f := newFixture(t, "linux")
		f.home, f.states = testHome, nil
		if id != "missing" {
			f.become(id)
		}
		if err := f.install(source(t, Node, "fixture")); err == nil || !strings.Contains(err.Error(), "machine ID") {
			t.Errorf("machine %q: got %v", id, err)
		}
		for _, name := range []string{f.marker(), f.program(), f.configDir() + "/node.json", f.configDir() + "/node.key"} {
			if exists(f.path(name)) {
				t.Fatalf("machine %q: installed %s", id, name)
			}
		}
	}
}

func TestStaleBootEntry(t *testing.T) {
	f := newUserFixture(t, "abc")
	if err := f.boot(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.path(f.configDir()), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{f.marker() + ".cron", f.marker() + ".pid"} {
		if err := os.WriteFile(f.path(name), []byte("untouched"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"other", "", "uninitialized"} {
		if err := os.WriteFile(f.path(f.marker()), []byte(id), 0o600); err != nil {
			t.Fatal(err)
		}
		if id != "other" {
			f.become(id)
		}
		if f.belongsHere() {
			t.Fatalf("claimed a shared installation with marker %q", id)
		}
		if err := f.boot(); err != nil {
			t.Fatal(err)
		}
		if exists(f.path(f.marker()+".lock")) || f.read(f.marker()+".pid") != "untouched" {
			t.Fatal("a stale boot entry touched the other installation")
		}
	}
}

func TestStandaloneNode(t *testing.T) {
	f := newUserFixture(t, "abc")
	t.Setenv("VLAN_TEST_DAEMON_ROOT", f.root)
	o := source(t, Node, "unchanged")
	// Reproduce a generated unit left by a failed daemon-reload.
	f.fail["systemctl --user daemon-reload"] = 1
	if err := f.install(o); err == nil {
		t.Fatal("expected systemd error")
	}
	f.states, f.calls = nil, nil
	t.Cleanup(func() { _ = f.stopDaemon() })
	if err := f.install(o); err != nil {
		t.Fatal(err)
	}
	if !f.installed(Node) || !f.daemon() || exists(f.path(f.definition(Node))) || len(f.calls) != 0 {
		t.Fatal("failed to migrate the inactive unit")
	}
	if !slices.Equal(f.daemonLogs(true), []string{"tail", "-n", "50", "-F", f.configDir() + "/vlan.log"}) {
		t.Fatal("wrong log command")
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(30 * time.Millisecond) {
		data, _ := os.ReadFile(f.path(f.configDir() + "/vlan.log"))
		if strings.Contains(string(data), "restarting") && strings.Contains(string(data), "running") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no restart: %s", data)
		}
	}
	if release, err := f.lifetime(0); !errors.Is(err, filelock.ErrBusy) {
		if release != nil {
			release()
		}
		t.Fatalf("second supervisor was not excluded: %v", err)
	}
	pid := f.read(f.marker() + ".pid")
	if err := f.manageDaemon(false); err != nil {
		t.Fatal(err)
	}
	if f.read(f.marker()+".pid") == pid {
		t.Fatal("did not replace supervisor")
	}
	f.become("other")
	if f.belongsHere() || f.install(o) == nil {
		t.Fatal("another machine took over")
	}
	f.become("abc")
	f.states = []string{"systemd available again"}
	if err := f.install(o); err != nil || !f.daemon() || len(f.calls) != 0 {
		t.Fatalf("update changed backend: %v", err)
	}
	if err := f.uninstall(Node); err != nil {
		t.Fatal(err)
	}
	if f.installed(Node) || exists(f.path(f.marker()+".pid")) || exists(f.path(f.program())) || f.read(f.configDir()+"/node.key") != "unchanged" {
		t.Fatal("uninstall did not stop the supervisor and preserve the key")
	}
}

func TestKeepEnabledUnit(t *testing.T) {
	f := newUserFixture(t, "abc")
	if err := f.install(source(t, Node, "original")); err != nil {
		t.Fatal(err)
	}
	f.states = nil
	dir := filepath.Join(filepath.Dir(f.path(f.definition(Node))), "default.target.wants")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../vlan.service", filepath.Join(dir, "vlan.service")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.useDaemon(); err == nil {
		t.Fatal("replaced an enabled unit")
	}
}

func TestRebootEntry(t *testing.T) {
	f := newUserFixture(t, "abc")
	if err := os.MkdirAll(f.path(f.configDir()), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", f.root)
	t.Setenv("JOBS", f.root+"/jobs")
	const script = `#!/bin/sh
case "$1" in
-l) if [ -n "$DENIED" ]; then echo denied >&2; exit 1; fi
    if [ ! -f "$JOBS" ]; then echo "no crontab for test" >&2; exit 1; fi
    /bin/cat "$JOBS" ;;
-) if [ -n "$DENY_WRITE" ]; then exit 1; fi
   /bin/cat >"$JOBS" ;;
*) exit 2 ;;
esac
`
	if err := os.WriteFile(f.root+"/crontab", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if jobs, err := readCron(); jobs != "" || err != nil {
		t.Fatal(jobs, err)
	}
	const original = "# unrelated\n@reboot /bin/true\n"
	if err := os.WriteFile(f.root+"/jobs", []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DENIED", "1")
	if f.changeReboot(true) == nil || f.read("/jobs") != original {
		t.Fatal("ignored failed read")
	}
	t.Setenv("DENIED", "")
	t.Setenv("DENY_WRITE", "1")
	if f.changeReboot(true) == nil || exists(f.path(f.marker()+".cron")) || f.read("/jobs") != original {
		t.Fatal("failed cron write left a managed entry")
	}
	t.Setenv("DENY_WRITE", "")
	for range 2 {
		if err := f.changeReboot(true); err != nil {
			t.Fatal(err)
		}
	}
	if f.read("/jobs") != original+rebootLine+"\n" {
		t.Fatal("incorrect schedule")
	}
	if err := f.removeReboot(); err != nil || f.read("/jobs") != original {
		t.Fatal("failed to restore schedule", err)
	}
}
