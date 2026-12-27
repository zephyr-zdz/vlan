//go:build !windows

package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/filelock"
)

func (s *system) marker() string { return s.configDir() + "/daemon" }

func (s *system) daemon() bool {
	return s.home != "" && exists(s.path(s.marker()))
}

// Daemon reports whether this user's installed node has its own supervisor.
func Daemon() bool { return installation(Node).daemon() }

// Keep the backend on updates. A failed installation on older releases can
// leave a generated unit behind without ever enabling it.
func (s *system) useDaemon() (bool, error) {
	if s.daemon() {
		return true, nil
	}
	if _, err := s.query("systemctl", "--user", "show", "--property=Version"); err == nil {
		return false, nil
	}
	unit := s.path(s.definition(Node))
	if exists(unit) {
		data, err := os.ReadFile(unit)
		wants := filepath.Join(filepath.Dir(unit), "default.target.wants", unitName(Node))
		enabled := exists(wants)
		if dir := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(dir) {
			enabled = enabled || exists(s.path(filepath.Join(dir, "systemd/user/default.target.wants", unitName(Node))))
		}
		if err != nil || string(data) != userUnit(s.machine()) || enabled {
			return false, fmt.Errorf("cannot reach user systemd; refusing to replace the existing service %s", unit)
		}
	}
	// An earlier install may have left a unit while the user runs the
	// same configuration by hand. Do not start a second identity.
	socket, err := control.ListenSocket()
	if err != nil {
		return false, err
	}
	if conn, err := net.DialTimeout("unix", s.path(socket), time.Second); err == nil {
		conn.Close()
		return false, errors.New("a node is already running; stop it before installing the supervisor")
	}
	return true, nil
}

func (s *system) daemonLogs(follow bool) []string {
	args := []string{"tail", "-n", "50"}
	if follow {
		args = append(args, "-F")
	}
	return append(args, s.configDir()+"/vlan.log")
}

func (s *system) installDaemon(host string) error {
	if !s.daemon() {
		if err := WriteFile(s.path(s.marker()), []byte(host), 0o600); err != nil {
			return err
		}
		if err := s.removeFile(s.definition(Node)); err != nil {
			return errors.Join(err, s.removeFile(s.marker()))
		}
	}
	return s.restartDaemon()
}

func (s *system) manageDaemon(remove bool) error {
	release, err := LockConfig(s.path(s.marker()))
	if err != nil {
		return err
	}
	defer release()
	if !s.daemon() || !s.belongsHere() {
		return errors.New("no standalone node installed on this machine")
	}
	if !remove {
		return s.restartDaemon()
	}
	if err := s.removeReboot(); err != nil {
		return err
	}
	if err := s.stopDaemon(); err != nil {
		return err
	}
	return errors.Join(s.removeFile(s.marker()), s.removeFile(s.program()), s.removeUI(), s.removePrevious())
}

// Never signal a PID from disk. The supervisor watches its PID file and
// releases the lifetime lock only after its child has been reaped.
func (s *system) lifetime(wait time.Duration) (func(), error) {
	f, err := os.OpenFile(s.path(s.marker()+".run"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	unlock, err := filelock.Lock(f, wait)
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { unlock(); f.Close() }, nil
}

func (s *system) stopDaemon() error {
	if err := s.removeFile(s.marker() + ".pid"); err != nil {
		return err
	}
	release, err := s.lifetime(lockWait)
	if err != nil {
		return fmt.Errorf("waiting for the supervisor to stop: %w", err)
	}
	release()
	return nil
}

func (s *system) restartDaemon() error {
	if err := s.stopDaemon(); err != nil {
		return err
	}
	cmd := exec.Command(s.path(s.program()), "_supervise")
	cmd.Dir = s.path(s.configDir())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		select {
		case err := <-done:
			return fmt.Errorf("supervisor exited at startup (%v); check vlan logs", err)
		case <-time.After(50 * time.Millisecond):
		}
		if exists(s.path(s.marker() + ".pid")) {
			return nil
		}
	}
	_ = cmd.Process.Kill()
	<-done
	return errors.New("supervisor did not start; check permissions and vlan logs")
}

// Supervise runs inside a detached copy of vlan. Only a local, installed
// user service can start a child. The parent owns the rotating log.
func Supervise(ctx context.Context, log io.Writer) error {
	s, err := current(true)
	if err != nil {
		return err
	}
	return s.supervise(ctx, log, 5*time.Second)
}

func (s *system) supervise(ctx context.Context, log io.Writer, delay time.Duration) error {
	release, err := s.lifetime(0)
	if err != nil {
		return err
	}
	defer release()
	if !s.daemon() || !s.belongsHere() {
		return errors.New("no standalone node installed on this machine")
	}
	pid := s.path(s.marker() + ".pid")
	if err := WriteFile(pid, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(pid)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if _, err := os.Stat(pid); errors.Is(err, os.ErrNotExist) {
					cancel()
					return
				}
			}
		}
	}()
	for ctx.Err() == nil {
		child := exec.CommandContext(ctx, s.path(s.program()), "node", "-config", s.path(s.configDir()+"/node.json"))
		child.Stdout, child.Stderr = log, log
		child.Cancel = func() error { return child.Process.Signal(syscall.SIGTERM) }
		child.WaitDelay = 5 * time.Second
		err := runChild(child)
		if ctx.Err() != nil {
			break
		}
		fmt.Fprintf(log, "%s node exited (%v), restarting in %v\n", time.Now().Format(time.RFC3339), err, delay)
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
	return nil
}
