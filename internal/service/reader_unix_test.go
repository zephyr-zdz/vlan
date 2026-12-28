//go:build !windows

package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestRetainNodeReader(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		for _, reader := range []string{"501", "", "0", "502"} {
			t.Run(goos+"-"+reader, func(t *testing.T) {
				f := newFixture(t, goos)
				o := source(t, Node, "fixture")
				o.User = reader
				if err := f.install(o); err != nil {
					t.Fatal(err)
				}
				before := f.read(f.definition(Node))
				info, err := os.Stat(f.path(f.definition(Node)))
				if err != nil {
					t.Fatal(err)
				}
				o.Config, o.User = f.configFile(Node), "502"
				if err := f.install(o); err != nil {
					t.Fatal(err)
				}
				if f.read(f.definition(Node)) != before {
					t.Errorf("update by 502 changed reader %q", reader)
				}
				after, err := os.Stat(f.path(f.definition(Node)))
				if err != nil || !os.SameFile(info, after) {
					t.Fatal("rewrote the existing service definition")
				}
				o.User = ""
				if err := f.install(o); err != nil {
					t.Fatal(err)
				}
				if f.read(f.definition(Node)) != before {
					t.Errorf("retry by root changed reader %q", reader)
				}
			})
		}
	}
}

func TestInterruptedReaderUpdate(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		f := newFixture(t, goos)
		o := source(t, Node, "fixture")
		if err := f.install(o); err != nil {
			t.Fatal(err)
		}
		before := f.read(f.definition(Node))
		o.Config, o.User = f.configFile(Node), "502"
		f.fail[f.calls[len(f.calls)-1]] = 20 // also exhaust launchd retries
		if err := f.install(o); err == nil {
			t.Fatal("expected restart failure")
		}
		f.fail = nil
		o.User = "503"
		if err := f.install(o); err != nil || f.read(f.definition(Node)) != before {
			t.Fatalf("lost original reader on recovery: %v", err)
		}
		if err := f.uninstall(Node); err != nil {
			t.Fatal(err)
		}
		if err := f.install(o); err != nil || !strings.Contains(f.read(f.definition(Node)), "503") {
			t.Fatalf("explicit restoration did not select new installer: %v", err)
		}
	}
}

func TestRejectNodeDefinition(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		f := newFixture(t, goos)
		o := source(t, Node, "fixture")
		o.User = "501 502"
		if err := f.install(o); err == nil || f.installed(Node) {
			t.Fatal("accepted malformed installer UID")
		}
		o.User = "501"
		if err := f.install(o); err != nil {
			t.Fatal(err)
		}
		f.calls = nil
		o.User = "502"
		path := f.path(f.definition(Node))
		before := f.read(f.definition(Node))
		// The definition error must precede even a missing input configuration.
		o.Config = filepath.Join(t.TempDir(), "missing.json")
		reject := func() {
			t.Helper()
			if err := f.install(o); !errors.Is(err, errNodeDefinition) || len(f.calls) != 0 {
				t.Fatalf("expected refusal before reading configuration or restarting: %v", err)
			}
		}
		for _, id := range []string{"", "-1", "+1", "0501", "4294967295", "4294967296", "501 -socket-user 502", "501\n"} {
			data := strings.Replace(before, "501", id, 1)
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			reject()
			if f.read(f.definition(Node)) != data {
				t.Fatal("rewrote an unrecognized definition")
			}
		}
		for _, data := range []string{before + before, before + "# local change", strings.Repeat("x", 4097)} {
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			reject()
		}
		if err := os.WriteFile(path, []byte(before), 0600); err != nil {
			t.Fatal(err)
		}
		if goos == "linux" {
			if err := os.Mkdir(path+".d", 0700); err != nil {
				t.Fatal(err)
			}
			reject()
			if err := os.Remove(path + ".d"); err != nil {
				t.Fatal(err)
			}
		}
		for _, target := range []string{path, filepath.Dir(path)} {
			info, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(target, info.Mode().Perm()|0020); err != nil {
				t.Fatal(err)
			}
			reject()
			if err := os.Chmod(target, info.Mode().Perm()); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Rename(path, path+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path+".saved", path); err != nil {
			t.Fatal(err)
		}
		reject()
	}
}

type foreignOwner struct{ os.FileInfo }

func (foreignOwner) Sys() any { return &syscall.Stat_t{Uid: uint32(os.Geteuid() + 1)} }

func TestNodeDefinitionOwner(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	if err != nil || protected(foreignOwner{info}) {
		t.Fatal("expected to reject a different owner")
	}
}
