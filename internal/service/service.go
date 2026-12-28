// Package service installs the node or the server as a background service that
// starts with the machine: systemd on Linux, launchd on macOS and a Windows service
// on Windows.
//
// The service runs with high privileges, so the program, its configuration and its
// key are copied to places that only administrators can write to.
//
// On Linux, a user service or a built-in supervisor can run a node instead. It has only the
// rights of that user, so everything is in the home directory.
package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/filelock"
)

// Role is what the service runs.
type Role string

const (
	Node   Role = "node"
	Server Role = "server"
)

// ErrNotReady means that the server is installed but did not start to work.
var ErrNotReady = errors.New("the server does not run")

// Options describes an installation.
type Options struct {
	Role   Role
	Config string // validated configuration file to copy, together with its key
	// User may read the status of the node: a user ID, or a SID on Windows.
	User string
	// ByUser installs a service of the user who runs this, without root rights.
	ByUser bool
}

// convert adapts a configuration file for its new place. The key is renamed to key
// beside it, and the control socket is the given one, or the default if empty. It
// returns the new configuration and the path of the present key.
func convert(path, key, socket string) (config []byte, keyPath string, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	fields, err := ConfigFields(data)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	// Replace the actual fields, even when a legacy spelling was used.
	for name, raw := range fields {
		switch {
		case strings.EqualFold(name, "private_key_file"):
			if json.Unmarshal(raw, &keyPath) != nil {
				return nil, "", errors.New("invalid private_key_file")
			}
			delete(fields, name)
		case strings.EqualFold(name, "control_socket"):
			delete(fields, name)
		}
	}
	if keyPath == "" {
		return nil, "", fmt.Errorf("%s: private_key_file is missing", path)
	}
	if !filepath.IsAbs(keyPath) {
		keyPath = filepath.Join(filepath.Dir(path), keyPath)
	}
	fields["private_key_file"], err = json.Marshal(key)
	if err != nil {
		return nil, "", err
	}
	if socket != "" {
		fields["control_socket"], err = json.Marshal(socket)
		if err != nil {
			return nil, "", err
		}
	}
	config, err = json.MarshalIndent(fields, "", "  ")
	return append(config, '\n'), keyPath, err
}

// copyConfig installs a configuration and its key in dir. It keeps the previous
// configuration as a backup and never replaces a different key.
func copyConfig(o Options, dir, socket string) error {
	key := string(o.Role) + ".key"
	installed := filepath.Join(dir, string(o.Role)+".json")
	// An update reads and writes the same file, which someone may be editing with vlan.
	release, err := LockConfig(installed)
	if err != nil {
		return err
	}
	defer release()
	config, keyPath, err := convert(o.Config, key, socket)
	if err != nil {
		return err
	}
	secret, err := os.ReadFile(keyPath)
	if err != nil {
		return err
	}
	target := filepath.Join(dir, key)
	switch old, err := os.ReadFile(target); {
	case errors.Is(err, os.ErrNotExist):
		if err := WriteFile(target, secret, 0o600); err != nil {
			return err
		}
	case err != nil:
		return err
	case !bytes.Equal(bytes.TrimSpace(old), bytes.TrimSpace(secret)):
		return fmt.Errorf("%s holds a different key; move it away first if it is no longer needed", target)
	}
	return ReplaceConfig(installed, config)
}

// lockWait is much longer than any change takes.
const lockWait = 10 * time.Second

// LockConfig keeps other vlan processes from changing a configuration file until the
// returned function is called. Take it before reading what the change is based on. The
// lock is a file of its own, because a change replaces the configuration file.
func LockConfig(path string) (release func(), err error) {
	file, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	unlock, err := filelock.Lock(file, lockWait)
	if err != nil {
		file.Close()
		if errors.Is(err, filelock.ErrBusy) {
			return nil, fmt.Errorf("another vlan command has been changing %s for %v; nothing was changed, try again", path, lockWait)
		}
		return nil, &fs.PathError{Op: "lock", Path: path, Err: err}
	}
	return func() { unlock(); file.Close() }, nil
}

// ReplaceConfig writes a configuration file and keeps the previous one as a backup.
func ReplaceConfig(path string, config []byte) error {
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	if old, err := os.ReadFile(path); err == nil && !bytes.Equal(old, config) {
		if err := WriteFile(path+".bak", old, mode); err != nil {
			return err
		}
	}
	return WriteFile(path, config, mode)
}

// UI returns the installed graphical front end, which is optional.
func UI() string { return beside(Program(), "vlan-ui") }

const updateState = "vlan-update.json"

// UpdateState is the file in which an update notes what it still has to do. Everyone may
// look for updates, but not into the directory of the configuration, so it is beside the
// program.
func UpdateState() string { return filepath.Join(filepath.Dir(Program()), updateState) }

// PreviousProgram is where an update keeps the program that worked before, until the new
// one does.
func PreviousProgram() string { return beside(Program(), "vlan-previous") }

// beside returns the path of another program in the same directory.
func beside(program, name string) string {
	return filepath.Join(filepath.Dir(program), name+filepath.Ext(program))
}

// neighbour returns the running program, or another file from its directory.
func neighbour(name string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil || name == "" {
		return self, err
	}
	return filepath.Join(filepath.Dir(self), name), nil
}

// copyUI installs the graphical front end if it is in the directory of the running
// program. Without it, one that is installed already stays.
func copyUI(target string) error {
	file, err := neighbour(filepath.Base(target))
	if err != nil || !exists(file) {
		return err
	}
	return copyProgram(filepath.Base(target), target)
}

// copyProgram installs a file from the directory of the running program.
func copyProgram(name, target string) error {
	self, err := neighbour(name)
	if err != nil {
		return err
	}
	if same, err := sameFile(self, target); same || err != nil {
		return err // the installed program installs itself again
	}
	data, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	if old, err := os.ReadFile(target); err == nil && bytes.Equal(old, data) {
		return nil
	}
	if err := makeWay(target); err != nil {
		return err
	}
	return WriteFile(target, data, 0o755)
}

func sameFile(a, b string) (bool, error) {
	infoA, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	infoB, err := os.Stat(b)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil && os.SameFile(infoA, infoB), err
}

// WriteFile replaces a file in one step, so that a running program or a reader
// never sees half of it.
func WriteFile(path string, data []byte, mode os.FileMode) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".new-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	_, err = temporary.Write(data)
	if err := errors.Join(err, temporary.Close()); err != nil {
		return err
	}
	if err := os.Chmod(temporary.Name(), mode); err != nil {
		return err
	}
	return replaceFile(temporary.Name(), path)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
