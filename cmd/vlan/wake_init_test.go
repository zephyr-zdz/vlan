//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func wakeInstallation(t *testing.T) (wakeHome, nodeConfig, [32]byte) {
	t.Helper()
	h := wakeHome{config: privateFixtureDir(t), state: privateFixtureDir(t)}
	for _, dir := range []string{h.config, h.state} {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	key := filepath.Join(h.config, "node.key")
	if err := keygen(key, io.Discard); err != nil {
		t.Fatal(err)
	}
	id, err := loadIdentity(key)
	if err != nil {
		t.Fatal(err)
	}
	c := nodeConfig{PrivateKeyFile: "node.key", NoInterface: true}
	c.Server.Address = "offline.invalid:1234"
	c.Server.PublicKey = wakeIdentity(t).Public()
	c.WakeHelper = &wakeHelperConfig{Interface: "wired7", LocalMAC: "02:00:00:00:00:01",
		Targets: []wakeHelperTarget{{"desktop", wakeIdentity(t).Public(), wakeIdentity(t).Public(), "02:00:00:00:00:02"}}}
	wakeFixtureFile(t, filepath.Join(h.config, nodeFile), mustWakeJSON(t, c))
	return h, c, wakeScope(id.Public(), c.Server.PublicKey)
}

func TestWakeInit(t *testing.T) {
	if out, err := cli(t, "help", "init", "wake-helper"); err != "" || !strings.Contains(out, "does not enable") {
		t.Fatal("missing inactivity warning")
	}
	for _, arg := range []string{"sensitive", "-config=sensitive"} {
		if _, err := cli(t, "init", "wake-helper", arg); err == "" || strings.Contains(err, "sensitive") {
			t.Fatal("accepted or echoed arguments")
		}
	}
	h, c, scope := wakeInstallation(t)
	other := privateFixtureDir(t)
	t.Setenv("STATE_DIRECTORY", other)
	t.Setenv("CREDENTIALS_DIRECTORY", other)
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- h.provision(t.Context()) }()
	}
	a, b := <-results, <-results
	if !(a == nil && b == errWake || b == nil && a == errWake) {
		t.Fatal("expected one exclusive setup")
	}
	if entries, err := os.ReadDir(other); err != nil || len(entries) > 0 {
		t.Fatal("followed environment")
	}
	s, err := lockWake(h.directory(), scope, false)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := lockWake(h.directory(), scope, false); err != errWake || again != nil {
		t.Fatal("second writer")
	}
	q := wakeCharge{time.Unix(1800000000, 0).UnixNano(), [32]byte{1}, [32]byte{2}, [32]byte{3}}
	ok := s.consume(q)
	s.close()
	if !ok {
		t.Fatal("charge failed")
	}
	c.WakeHelper.Targets[0].Alias = "renamed"
	wakeFixtureFile(t, filepath.Join(h.config, nodeFile), mustWakeJSON(t, c))
	if h.provision(t.Context()) != errWake {
		t.Fatal("configuration edit reset quota")
	}
	if _, err := lockWake(h.directory(), [32]byte{4}, false); err != errWake {
		t.Fatal("wrong helper or server")
	}
	reopened, err := lockWake(h.directory(), scope, false)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	q.At += int64(time.Hour)
	if reopened.consume(q) {
		t.Fatal("replayed after restart")
	}
	for _, path := range []string{s.path, s.path + ".head"} {
		data, err := os.ReadFile(path)
		if err != nil || !privateBudgetFile(path) || bytes.Contains(data, []byte("wired7")) || bytes.Contains(data, []byte("desktop")) || bytes.Contains(data, []byte("02:00")) {
			t.Fatal("invalid private state")
		}
	}
}

func TestWakeInitRefusal(t *testing.T) {
	for _, name := range []string{"cancel", "state mode", "config directory", "config mode", "key mode", "key link", "config link", "state link", "key path", "role", "missing", "partial"} {
		t.Run(name, func(t *testing.T) {
			h, c, _ := wakeInstallation(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			config, key := filepath.Join(h.config, nodeFile), filepath.Join(h.config, "node.key")
			must := func(err error) {
				if err != nil {
					t.Fatal(err)
				}
			}
			link := func(path string) { must(os.Rename(path, path+".original")); must(os.Symlink(path+".original", path)) }
			switch name {
			case "cancel":
				cancel()
			case "state mode":
				must(os.Chmod(h.state, 0755))
			case "config directory":
				// A standard installation can have private files in a 0755 directory.
				must(os.Chmod(h.config, 0755))
				if (&fakeWired{}).platform(h).trusted(config, "node") {
					t.Fatal("runtime accepted non-private directory")
				}
			case "config mode":
				must(os.Chmod(config, 0644))
			case "key mode":
				must(os.Chmod(key, 0644))
			case "key link":
				link(key)
			case "config link":
				link(config)
			case "state link":
				link(h.state)
			case "key path":
				c.PrivateKeyFile = key
				wakeFixtureFile(t, config, mustWakeJSON(t, c))
			case "role":
				c.WakeHelper = nil
				wakeFixtureFile(t, config, mustWakeJSON(t, c))
			case "missing":
				must(os.Remove(key))
			case "partial":
				must(os.Mkdir(h.directory(), 0700))
			}
			if h.provision(ctx) != errWake {
				t.Fatal("unsafe provisioning")
			}
			if name == "partial" {
				files, err := os.ReadDir(h.directory())
				must(err)
				if len(files) != 0 {
					t.Fatal("repaired incomplete setup")
				}
			} else if _, err := os.Lstat(h.directory()); !os.IsNotExist(err) {
				t.Fatal("side effect")
			}
		})
	}
}

func TestWakeStateContinuity(t *testing.T) {
	for _, name := range []string{"missing", "stale snapshot", "stale head", "head mode", "head link", "head corruption"} {
		t.Run(name, func(t *testing.T) {
			h, _, scope := wakeInstallation(t)
			if err := h.provision(t.Context()); err != nil {
				t.Fatal(err)
			}
			s, err := lockWake(h.directory(), scope, false)
			if err != nil {
				t.Fatal(err)
			}
			old := s.state.encode()
			ok := s.consume(wakeCharge{1, [32]byte{1}, [32]byte{2}, [32]byte{3}})
			s.close()
			if !ok {
				t.Fatal("charge failed")
			}
			head := s.path + ".head"
			switch name {
			case "missing":
				err = os.Remove(s.path)
			case "stale snapshot":
				wakeFixtureFile(t, s.path, old)
			case "stale head":
				wakeFixtureFile(t, head, old[len(old)-32:])
			case "head mode":
				err = os.Chmod(head, 0644)
			case "head link":
				err = os.Link(head, head+".extra")
			case "head corruption":
				wakeFixtureFile(t, head, []byte("broken"))
			}
			if err != nil {
				t.Fatal(err)
			}
			if h.provision(t.Context()) != errWake {
				t.Fatal("reprovisioned")
			}
			if _, err := lockWake(h.directory(), scope, false); err != errWake {
				t.Fatal("accepted inconsistent state")
			}
		})
	}
}
