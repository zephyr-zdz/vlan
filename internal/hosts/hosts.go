// Package hosts makes the names of the devices known to the system, by adding lines
// to its hosts file. It only ever changes the lines that it has marked as its own.
package hosts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// Update replaces the names in the file. Names that are not valid are left out.
func (f File) Update(names map[string]netip.Addr) error {
	old, err := os.ReadFile(f.Path)
	if errors.Is(err, fs.ErrNotExist) && len(names) == 0 {
		return nil
	} else if err != nil {
		return err
	}
	return write(f.Path, old, f.edit(old, names))
}

// edit returns the content of the file with other names. A short name that is in use
// already is left out, so that it keeps its meaning.
func (f File) edit(old []byte, names map[string]netip.Addr) []byte {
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
	for _, name := range slices.Sorted(maps.Keys(names)) {
		short := strings.ToLower(name)
		long := short + "." + Domain
		if !Valid(name) || used[long] {
			continue
		}
		all := long
		if !used[short] {
			all += " " + short
		}
		used[long], used[short] = true, true
		content = fmt.Appendf(content, "%v\t%s\t%s%s", names[name], all, mark, newline)
	}
	return content
}

// write changes the file in place, starting with the first difference. Replacing the
// file is not possible, because the service on Linux may write to this file only, but
// not to its directory.
func write(path string, old, new []byte) error {
	if bytes.Equal(old, new) {
		return nil
	}
	same := 0
	for same < min(len(old), len(new)) && old[same] == new[same] {
		same++
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = file.WriteAt(new[same:], int64(same))
	if err == nil {
		err = file.Truncate(int64(len(new)))
	}
	return errors.Join(err, file.Close())
}

// Run keeps the file up to date until ctx is cancelled, and then removes the names.
// While the names are nil, they are not known yet. Everything but the names works
// without the file, so errors only go to the log.
func (f File) Run(ctx context.Context, names func() map[string]netip.Addr, log *slog.Logger) {
	var written map[string]netip.Addr
	var checked time.Time
	problem := ""
	update := func(names map[string]netip.Addr) {
		now := ""
		if err := f.Update(names); err != nil {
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
