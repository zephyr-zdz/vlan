package hosts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func names(list ...string) map[string]netip.Addr {
	m := map[string]netip.Addr{}
	for i, name := range list {
		m[name] = netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 2)})
	}
	return m
}

func TestEdit(t *testing.T) {
	const system = "127.0.0.1\tlocalhost\n127.0.1.1 tmp-01\n# 1.2.3.4 b\n"
	for name, test := range map[string]struct {
		old   string
		names map[string]netip.Addr
		want  string
	}{
		"add":              {system, names("b", "a"), system + "10.77.0.3\ta.vlan a\t# added by vlan\n10.77.0.2\tb.vlan b\t# added by vlan\n"},
		"empty file":       {"", names("a"), "10.77.0.2\ta.vlan a\t# added by vlan\n"},
		"nothing to do":    {"1.2.3.4 a", nil, "1.2.3.4 a"},
		"no line end":      {"1.2.3.4 b", names("a"), "1.2.3.4 b\n10.77.0.2\ta.vlan a\t# added by vlan\n"},
		"Windows":          {"# x\r\n", names("a"), "# x\r\n10.77.0.2\ta.vlan a\t# added by vlan\r\n"},
		"replace":          {"1.1.1.1 x\n10.77.0.9\tb.vlan b\t# added by vlan\r\n2.2.2.2 y\n", names("a"), "1.1.1.1 x\n2.2.2.2 y\n10.77.0.2\ta.vlan a\t# added by vlan\n"},
		"remove":           {system + "10.77.0.9\tb.vlan b\t# added by vlan\n", nil, system},
		"name in use":      {"1.2.3.4 other A # mine\n", names("a"), "1.2.3.4 other A # mine\n10.77.0.2\ta.vlan\t# added by vlan\n"},
		"long name in use": {"1.2.3.4 a.vlan\n", names("a"), "1.2.3.4 a.vlan\n"},
		"own host name":    {"", names("My-Mac"), "10.77.0.2\tmy-mac.vlan\t# added by vlan\n"},
		"reserved":         {"", names("localhost", "wpad"), "10.77.0.2\tlocalhost.vlan\t# added by vlan\n10.77.0.3\twpad.vlan\t# added by vlan\n"},
		"same but case":    {"", names("PC", "pc"), "10.77.0.2\tpc.vlan pc\t# added by vlan\n"},
		// The names come from the server, which must not be able to add anything else.
		"not host names": {system, names("", "a b", "a\n1.2.3.4 github.com", "github.com", "-a", "a-", "a#", "书房", strings.Repeat("a", 64)), system},
	} {
		t.Run(name, func(t *testing.T) {
			f := File{Hostname: "my-mac.local"}
			content, _ := f.edit([]byte(test.old), test.names)
			got := string(content)
			if got != test.want {
				t.Errorf("got\n%q, want\n%q", got, test.want)
			}
			if again, _ := f.edit([]byte(got), test.names); string(again) != got {
				t.Errorf("the second time gives\n%q, the first\n%q", again, got)
			}
		})
	}
}

func file(t *testing.T, content string) File {
	f := File{Path: filepath.Join(t.TempDir(), "hosts")}
	if err := os.WriteFile(f.Path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f File) read(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestUpdateKeepsTheFile(t *testing.T) {
	const content = "127.0.0.1 localhost\n"
	f := file(t, content)
	before, err := os.Stat(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []map[string]netip.Addr{names("a", "b", "c"), names("a"), names("b", "a"), nil} {
		if _, err := f.Update(step); err != nil {
			t.Fatal(err)
		}
		want, _ := f.edit([]byte(content), step)
		if got := f.read(t); got != string(want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	after, err := os.Stat(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	// systemd allows writing to this file alone, so it must not be replaced.
	if !os.SameFile(before, after) || before.Mode() != after.Mode() {
		t.Error("the file was replaced")
	}
	missing := File{Path: filepath.Join(t.TempDir(), "hosts")}
	if _, err := missing.Update(nil); err != nil {
		t.Errorf("a missing file matters only if there are names: %v", err)
	}
	if _, err := missing.Update(names("a")); err == nil {
		t.Error("nobody notices that the file is missing")
	}
}

func TestRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const content = "127.0.0.1 localhost\n"
		const line = "10.77.0.2\ta.vlan a\t# added by vlan\n"
		f := file(t, content+"10.77.0.9\told.vlan old\t# added by vlan\n")
		var mu sync.Mutex
		var current map[string]netip.Addr
		set := func(m map[string]netip.Addr) {
			mu.Lock()
			defer mu.Unlock()
			current = m
		}
		var log bytes.Buffer
		var result Result // written only while this goroutine sleeps
		ctx, cancel := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Go(func() {
			f.Run(ctx, func() map[string]netip.Addr {
				mu.Lock()
				defer mu.Unlock()
				return maps.Clone(current)
			}, func(r Result) { result = r }, slog.New(slog.NewTextHandler(&log, nil)))
		})
		want := func(content string) {
			t.Helper()
			if got := f.read(t); got != content {
				t.Errorf("got %q, want %q", got, content)
			}
		}
		time.Sleep(time.Minute)
		want(content + "10.77.0.9\told.vlan old\t# added by vlan\n") // the server has not answered
		set(names("a", "not valid"))
		time.Sleep(3 * time.Second)
		want(content + line)
		synctest.Wait()
		problems := result.Problems
		if !maps.Equal(result.Names, names("a", "not valid")) || !maps.Equal(problems, map[string]Problem{"not valid": Invalid}) {
			t.Errorf("problems: %v", problems)
		}

		// Someone replaces the file, and later makes it unusable for a while.
		if err := os.WriteFile(f.Path, []byte("1.1.1.1 x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(63 * time.Second)
		want("1.1.1.1 x\n" + line)
		if err := os.Remove(f.Path); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if result.Names != nil {
			t.Fatal("kept old names after a failed update")
		}
		if err := os.WriteFile(f.Path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(63 * time.Second)
		want(content + line)

		cancel()
		running.Wait()
		want(content)
		if got := log.String(); strings.Count(got, "\n") != 2 || strings.Count(got, "cannot be used") != 1 || strings.Count(got, "cannot change") != 1 {
			t.Errorf("log:\n%s", got)
		}
	})
}

func TestProblems(t *testing.T) {
	f := file(t, "192.0.2.10 nas.vlan\n192.0.2.11 PC # mine\n")
	f.Hostname = "laptop"
	all := map[string]netip.Addr{}
	for i, name := range []string{"nas", "pc", "TV", "tv", "a b", "laptop", "good"} {
		all[name] = netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 2)})
	}
	problems, err := f.Update(all)
	want := map[string]Problem{"nas": InUse, "pc": ShortUsed, "tv": Duplicate, "a b": Invalid, "laptop": ShortUsed}
	if err != nil || !maps.Equal(problems, want) {
		t.Errorf("got %v, %v, want %v", problems, err, want)
	}
	if again, err := f.Update(all); err != nil || !maps.Equal(again, want) {
		t.Errorf("without a change: got %v, %v", again, err)
	}
	for name, want := range map[string]string{"NAS.vlan": "[192.0.2.10]", "pc": "[192.0.2.11]", "good": "[10.77.0.8]", "mine": "[]", "192.0.2.10": "[]"} {
		if got, err := f.Find(name); err != nil || fmt.Sprint(got) != want {
			t.Errorf("Find(%q) = %v, %v, want %s", name, got, err, want)
		}
	}
}

// Someone else changes the file between reading and writing.
func TestOthersChangeTheFile(t *testing.T) {
	const content = "127.0.0.1 localhost\r\n"
	const line = "10.77.0.2\ta.vlan a\t# added by vlan\r\n"
	const theirs = "192.0.2.1 theirs\r\n"
	for name, change := range map[string]func(path string) error{
		"append": func(path string) error {
			file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				return err
			}
			_, err = file.WriteString(theirs)
			return errors.Join(err, file.Close())
		},
		"replace": func(path string) error {
			old, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := os.WriteFile(path+".new", append(old, theirs...), 0o644); err != nil {
				return err
			}
			return os.Rename(path+".new", path)
		},
	} {
		for _, test := range []struct {
			before string
			names  map[string]netip.Addr
			after  string
		}{
			{content, names("a"), content + theirs + line},
			{content + line, nil, content + theirs}, // when the node stops
		} {
			t.Run(name, func(t *testing.T) {
				// Windows does not let others replace a file that is open. They get an
				// error, so nothing of theirs is lost.
				refused := name == "replace" && runtime.GOOS == "windows"
				if refused {
					test.after = strings.Replace(test.after, theirs, "", 1)
				}
				f := file(t, test.before)
				changed := false
				f.beforeWrite = func() {
					if !changed {
						changed = true
						if err := change(f.Path); (err != nil) != refused {
							t.Fatal(err)
						}
					}
				}
				if _, err := f.Update(test.names); err != nil {
					t.Fatal(err)
				}
				if got := f.read(t); got != test.after {
					t.Errorf("got %q, want %q", got, test.after)
				}
			})
		}
	}

	f := file(t, content)
	n := 0
	f.beforeWrite = func() {
		n++
		if err := os.WriteFile(f.Path, fmt.Appendf(nil, "%d\n", n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Update(names("a")); err == nil || n != attempts || f.read(t) != fmt.Sprintln(n) {
		t.Errorf("%d attempts, %v, left %q", n, err, f.read(t))
	}
}

func TestVlanProcessesTakeTurns(t *testing.T) {
	f := file(t, "127.0.0.1 localhost\n")
	var running sync.WaitGroup
	for range 20 {
		running.Go(func() {
			if _, err := f.Update(names("a", "b")); err != nil {
				t.Error(err)
			}
			if _, err := f.Update(nil); err != nil {
				t.Error(err)
			}
		})
	}
	running.Wait()
	if got := f.read(t); got != "127.0.0.1 localhost\n" {
		t.Errorf("got %q", got)
	}
}
