//go:build !windows

package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// The shell expands HOME inside quotes. No user-provided text is interpolated.
const rebootLine = `@reboot "$HOME/.local/bin/vlan" _boot # vlan user node`

// EnableReboot is opt-in. A normal update leaves the user's schedule alone.
func EnableReboot() error {
	s, err := current(true)
	if err != nil {
		return err
	}
	release, err := LockConfig(s.marker())
	if err != nil {
		return err
	}
	defer release()
	if !s.daemon() || !s.belongsHere() {
		return errors.New("no standalone node installed on this machine")
	}
	return s.changeReboot(true)
}

// Boot starts only the supervisor associated with this machine's cron entry.
func Boot() error {
	s, err := current(true)
	if err != nil {
		return err
	}
	return s.boot()
}

func (s *system) boot() error {
	// A stale entry can run after uninstall or on a different host. Do not
	// create a lock there. Recheck after waiting for a concurrent uninstall.
	enabled := func() bool {
		return s.daemon() && s.belongsHere() && exists(s.path(s.marker()+".cron"))
	}
	if !enabled() {
		return nil
	}
	release, err := LockConfig(s.path(s.marker()))
	if err != nil {
		return err
	}
	defer release()
	if !enabled() {
		return nil
	}
	return s.restartDaemon()
}

func (s *system) removeReboot() error {
	if !exists(s.path(s.marker() + ".cron")) {
		return nil
	}
	return s.changeReboot(false)
}

func readCron() (string, error) {
	cmd := exec.Command("crontab", "-l")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 && len(out) == 0 && strings.HasPrefix(string(exit.Stderr), "no crontab for ") {
			return "", nil
		}
		return "", fmt.Errorf("cannot read user crontab: %w", err)
	}
	return string(out), nil
}

func (s *system) changeReboot(add bool) error {
	old, err := readCron()
	if err != nil {
		return err
	}
	marker := s.path(s.marker() + ".cron")
	var b strings.Builder
	found := false
	for line := range strings.Lines(old) {
		if strings.TrimSuffix(line, "\n") == rebootLine {
			found = true
			continue
		}
		b.WriteString(line)
	}
	if add {
		if found && !exists(marker) {
			return errors.New("matching crontab entry already exists; leaving it unmanaged")
		}
		if found {
			return nil
		}
		if old != "" && !strings.HasSuffix(old, "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(rebootLine + "\n")
	}
	if b.String() != old {
		if now, err := readCron(); err != nil || now != old {
			return errors.New("cannot confirm original crontab; no jobs changed")
		}
		if add {
			if err := WriteFile(marker, nil, 0o600); err != nil {
				return err
			}
		}
		cmd := exec.Command("crontab", "-")
		cmd.Stdin = strings.NewReader(b.String())
		if err := cmd.Run(); err != nil {
			if add {
				err = errors.Join(err, s.removeFile(s.marker()+".cron"))
			}
			return fmt.Errorf("cannot change user crontab: %w", err)
		}
	}
	if !add {
		return s.removeFile(s.marker() + ".cron")
	}
	return nil
}
