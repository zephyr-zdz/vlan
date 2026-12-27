// Package hosts makes the names of the devices known to the system, by adding lines
// to its hosts file. It only ever changes the lines that it has marked as its own.
package hosts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/filelock"
)

// Domain follows the names of the devices. There is no such domain on the internet.
const Domain = "vlan"

const mark = "# added by vlan"

const (
	pollInterval  = 2 * time.Second
	checkInterval = time.Minute // someone else may have changed the file
)

// reserved short names have a meaning of their own: a proxy found through "wpad", for
// example, would see all web traffic.
var reserved = []string{"localhost", "wpad", "isatap"}

// File is a hosts file.
type File struct {
	Path     string
	Hostname string // of this machine; its short form keeps its meaning

	beforeWrite func() // for tests
}

// System returns the hosts file of the system.
func System() File {
	f := File{Path: "/etc/hosts"}
	if runtime.GOOS == "windows" {
		f.Path = filepath.Join(os.Getenv("SystemRoot"), "System32", "drivers", "etc", "hosts")
	}
	f.Hostname, _ = os.Hostname()
	return f
}

// Valid reports whether the name of a device can be used as a host name.
func Valid(name string) bool {
	return name != "" && len(name) <= 63 && name[0] != '-' && name[len(name)-1] != '-' &&
		!strings.ContainsFunc(name, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-'
		})
}

// Problem is the reason why the name of a device does not lead to it.
type Problem string

const (
	Invalid   Problem = "invalid"    // it cannot be a host name
	Duplicate Problem = "duplicate"  // another device has the same one, apart from case
	InUse     Problem = "in-use"     // the file has another line for the long name
	ShortUsed Problem = "short-used" // only the long name leads to the device
)

const (
	attempts = 5 // while others keep changing the file
	lockWait = 2 * time.Second
)

var errChanged = errors.New("the file kept changing")

// Update replaces the names in the file. It returns those that do not lead to their
// devices.
func (f File) Update(names map[string]netip.Addr) (map[string]Problem, error) {
	for range attempts {
		problems, err := f.update(names)
		if !errors.Is(err, errChanged) {
			return problems, err
		}
	}
	return nil, fmt.Errorf("%s: %w", f.Path, errChanged)
}

// update makes one attempt. It returns errChanged if someone else changed the file in the
// meantime. Between the last check and the end of the write, a few microseconds remain in
// which a program that does not know about the lock can still lose a change.
func (f File) update(names map[string]netip.Addr) (map[string]Problem, error) {
	old, err := os.ReadFile(f.Path)
	if errors.Is(err, fs.ErrNotExist) && len(names) == 0 {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if content, problems := f.edit(old, names); bytes.Equal(old, content) {
		return problems, nil // this needs no right to write
	}
	file, err := os.OpenFile(f.Path, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	release, err := filelock.Lock(file, lockWait)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.Path, err)
	}
	defer release()
	if old, err = readAll(file); err != nil {
		return nil, err
	}
	content, problems := f.edit(old, names)
	if f.beforeWrite != nil {
		f.beforeWrite()
	}
	if now, err := readAll(file); err != nil {
		return nil, err
	} else if !bytes.Equal(now, old) || !f.is(file) {
		return nil, errChanged
	}
	if err := write(file, old, content); err != nil {
		return nil, err
	}
	if !f.is(file) {
		return nil, errChanged // the names went into a file that is gone
	}
	return problems, nil
}

// is reports whether the path still leads to the open file.
func (f File) is(file *os.File) bool {
	opened, err := file.Stat()
	if err != nil {
		return false
	}
	current, err := os.Stat(f.Path)
	return err == nil && os.SameFile(opened, current)
}

func readAll(file *os.File) ([]byte, error) {
	return io.ReadAll(io.NewSectionReader(file, 0, 1<<62))
}

// Find returns the addresses that the file has for a name.
func (f File) Find(name string) ([]netip.Addr, error) {
	content, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, err
	}
	var found []netip.Addr
	for line := range bytes.Lines(content) {
		entry, _, _ := strings.Cut(string(line), "#")
		fields := strings.Fields(entry)
		if len(fields) < 2 || !slices.ContainsFunc(fields[1:], func(n string) bool { return strings.EqualFold(n, name) }) {
			continue
		}
		if ip, err := netip.ParseAddr(fields[0]); err == nil {
			found = append(found, ip)
		}
	}
	return found, nil
}

// edit returns the content of the file with other names, and the problems with them. A
// short name that is in use already is left out, so that it keeps its meaning.
func (f File) edit(old []byte, names map[string]netip.Addr) ([]byte, map[string]Problem) {
	hostname, _, _ := strings.Cut(strings.ToLower(f.Hostname), ".")
	used := map[string]bool{hostname: true}
	for _, name := range reserved {
		used[name] = true
	}
	var content []byte
	for line := range bytes.Lines(old) {
		if bytes.HasSuffix(bytes.TrimSpace(line), []byte(mark)) {
			continue
		}
		content = append(content, line...)
		entry, _, _ := strings.Cut(string(line), "#")
		for i, name := range strings.Fields(entry) {
			used[strings.ToLower(name)] = used[strings.ToLower(name)] || i > 0
		}
	}
	newline := "\n"
	if bytes.Contains(content, []byte("\r\n")) {
		newline = "\r\n"
	}
	if len(names) > 0 && len(content) > 0 && content[len(content)-1] != '\n' {
		content = append(content, newline...)
	}
	problems := map[string]Problem{}
	added := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		short := strings.ToLower(name)
		long := short + "." + Domain
		switch {
		case !Valid(name):
			problems[name] = Invalid
			continue
		case added[short]:
			problems[name] = Duplicate
			continue
		case used[long]:
			problems[name] = InUse
			continue
		}
		all := long
		if !used[short] {
			all += " " + short
		} else { // for this machine itself nobody needs to know
			problems[name] = ShortUsed
		}
		added[short] = true
		content = fmt.Appendf(content, "%v\t%s\t%s%s", names[name], all, mark, newline)
	}
	return content, problems
}

// write changes the file in place, starting with the first difference. Replacing the
// file is not possible, because the service on Linux may write to this file only, but
// not to its directory.
func write(file *os.File, old, new []byte) error {
	same := 0
	for same < min(len(old), len(new)) && old[same] == new[same] {
		same++
	}
	if _, err := file.WriteAt(new[same:], int64(same)); err != nil {
		return err
	}
	if len(new) < len(old) {
		return file.Truncate(int64(len(new)))
	}
	return nil
}

// Result associates a successful update with the exact name and IP pairs it checked.
// A zero Result means the file could not be updated.
type Result struct {
	Names    map[string]netip.Addr
	Problems map[string]Problem
}

// Run keeps the file up to date until ctx is cancelled, and then removes the names.
// While the names are nil, they are not known yet. Everything but the names works
// without the file, so errors only go to the log. Report receives each result, including failures.
func (f File) Run(ctx context.Context, names func() map[string]netip.Addr, report func(Result), log *slog.Logger) {
	var written map[string]netip.Addr
	var checked time.Time
	problem := ""
	update := func(names map[string]netip.Addr) {
		now := ""
		problems, err := f.Update(names)
		if err == nil {
			report(Result{names, problems})
		} else {
			report(Result{})
			now = err.Error()
			if now != problem {
				log.Warn("cannot change the names of the devices in the hosts file; if it has been replaced, run: vlan service restart", "err", err)
			}
		}
		problem = now
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		current := names()
		if current != nil && (!maps.Equal(current, written) || time.Since(checked) >= checkInterval) {
			for name := range current {
				if _, known := written[name]; !known && !Valid(name) {
					log.Warn("the name of a device cannot be used as a host name", "name", name)
				}
			}
			update(current)
			written, checked = current, time.Now()
		}
		select {
		case <-ctx.Done():
			update(nil)
			return
		case <-ticker.C:
		}
	}
}
