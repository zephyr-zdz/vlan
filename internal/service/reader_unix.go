//go:build !windows

package service

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

var errNodeDefinition = errors.New("cannot preserve node control access: check the installed system service definition, its ownership, permissions and overrides before retrying")

// CheckNodeUpdate runs before staging an update, including a server-first update.
// The receiving installer checks again, even when called by an old updater.
func CheckNodeUpdate() error {
	s, err := current(false)
	if err != nil {
		return err
	}
	installed, err := s.managedNode()
	if err != nil {
		return err
	}
	if !installed {
		return errors.New("the system node is no longer installed; check the installed services and retry")
	}
	return nil
}

// current requires root for a system installation. In a fixture the test
// process owns its private tree instead. Check each directory before descent.
func protected(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid() && info.Mode().Perm()&0022 == 0
}

func (s *system) managedNode() (bool, error) {
	path := s.path("/")
	for _, dir := range strings.Split(strings.TrimPrefix(filepath.Dir(s.definition(Node)), "/"), "/") {
		path = filepath.Join(path, dir)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil || !info.IsDir() || !protected(info) {
			return false, errNodeDefinition
		}
	}
	path = s.path(s.definition(Node))
	if s.goos == "linux" {
		if _, err := os.Lstat(path + ".d"); !errors.Is(err, os.ErrNotExist) {
			return false, errNodeDefinition
		}
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	const limit = 4096
	if err != nil || !info.Mode().IsRegular() || !protected(info) || info.Size() > limit {
		return false, errNodeDefinition
	}
	file, err := os.Open(path)
	if err != nil {
		return false, errNodeDefinition
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) || !protected(opened) {
		return false, errNodeDefinition
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit || !s.nodeTemplate(string(data)) {
		return false, errNodeDefinition
	}
	return true, nil
}

// The only variable part of a generated system node is its optional UID.
// Never interpret directives or copy a value out of an edited unit or plist.
func (s *system) nodeTemplate(text string) bool {
	render := unit
	if s.goos == "darwin" {
		render = plist
	}
	if text == render(Options{Role: Node}) {
		return true
	}
	before, after, found := strings.Cut(render(Options{Role: Node, User: "@UID@"}), "@UID@")
	id, ok := strings.CutPrefix(text, before)
	if !found || !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, after)
	return ok && id != "" && validReader(id)
}

func validReader(id string) bool {
	n, err := strconv.ParseUint(id, 10, 32)
	return err == nil && n < 1<<32-1 && int(n) >= 0 && strconv.FormatUint(n, 10) == id
}
