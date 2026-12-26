package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/hosts"
)

const serviceName = "vlan"

// Everything lives below Program Files, where only administrators can create files.
func programDir() string { return filepath.Join(os.Getenv("ProgramFiles"), "vlan") }
func configDir() string  { return filepath.Join(programDir(), "config") }
func logFile() string    { return filepath.Join(programDir(), "logs", "vlan.log") }

func command(name string, args ...string) error {
	path := filepath.Join(os.Getenv("SystemRoot"), "System32", name)
	if out, err := exec.Command(path, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// open connects to the service manager and opens the service, which is nil if it is
// not installed.
func open() (*mgr.Mgr, *mgr.Service, error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, nil, fmt.Errorf("managing the service needs administrator rights: %w", err)
	}
	s, err := m.OpenService(serviceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return m, nil, nil
	}
	if err != nil {
		m.Disconnect()
		return nil, nil, err
	}
	return m, s, nil
}

func stop(s *mgr.Service) error {
	if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return err
	}
	for range 100 {
		status, err := s.Query()
		if err != nil {
			return err
		}
		if status.State == svc.Stopped {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("the service does not stop")
}

// Install installs or updates the service and starts it.
func Install(o Options) error {
	if o.Role != Node {
		return errors.New("the server service is supported on Linux only")
	}
	if _, _, err := convert(o.Config, "", ""); err != nil {
		return err
	}
	// Check this before a working service is stopped.
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if !exists(filepath.Join(filepath.Dir(self), "wintun.dll")) {
		return errors.New("wintun.dll has to be in the same directory as this program")
	}
	m, s, err := open()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s != nil {
		defer s.Close()
		if err := stop(s); err != nil {
			return err
		}
	}

	socket, err := control.SystemSocket()
	if err != nil {
		return err
	}
	for _, dir := range []string{configDir(), filepath.Dir(logFile()), filepath.Dir(socket)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	// Only the system and administrators may read the key. This has to come before
	// the key is written.
	const system, administrators = "*S-1-5-18", "*S-1-5-32-544"
	if err := command("icacls.exe", configDir(), "/inheritance:r",
		"/grant:r", system+":(OI)(CI)F", "/grant:r", administrators+":(OI)(CI)F"); err != nil {
		return err
	}
	if o.User != "" {
		// Using a socket takes read and write access to its file, but nobody else
		// may create or replace files beside it.
		if err := command("icacls.exe", filepath.Dir(socket), "/grant", "*"+o.User+":(OI)(IO)(GR,GW)"); err != nil {
			return err
		}
	}
	if err := copyConfig(o, configDir(), socket); err != nil {
		return err
	}
	program := filepath.Join(programDir(), "vlan.exe")
	if err := copyProgram("", program); err != nil {
		return err
	}
	if err := copyProgram("wintun.dll", filepath.Join(programDir(), "wintun.dll")); err != nil {
		return err
	}

	if s == nil {
		s, err = m.CreateService(serviceName, program, mgr.Config{
			DisplayName: "Virtual LAN node",
			Description: "Connects this computer to its virtual LAN.",
			StartType:   mgr.StartAutomatic,
		}, "node", "-config", filepath.Join(configDir(), "node.json"), "-log", logFile())
		if err != nil {
			return err
		}
		defer s.Close()
		restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 5 * time.Second}
		if err := s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, 60); err != nil {
			return err
		}
		if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
			return err
		}
	}
	return s.Start()
}

// Uninstall stops and removes the service. It keeps the configuration and the key
// and returns the directory that holds them.
func Uninstall(role Role) (string, error) {
	m, s, err := open()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	if s == nil || role != Node {
		return "", fmt.Errorf("the %s service is not installed", role)
	}
	defer s.Close()
	if err := stop(s); err != nil {
		return "", err
	}
	if err := s.Delete(); err != nil {
		return "", err
	}
	return configDir(), errors.Join(hosts.System().Update(nil),
		os.Remove(filepath.Join(programDir(), "vlan.exe")), os.Remove(filepath.Join(programDir(), "wintun.dll")))
}

// Restart restarts the service, for example to read a changed configuration.
func Restart(role Role) error {
	m, s, err := open()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s == nil || role != Node {
		return fmt.Errorf("the %s service is not installed", role)
	}
	defer s.Close()
	if err := stop(s); err != nil {
		return err
	}
	return s.Start()
}

// Installed reports whether the service is installed.
func Installed(role Role) bool {
	return role == Node && exists(filepath.Join(programDir(), "vlan.exe"))
}

// ConfigFile returns the configuration file of the installed service.
func ConfigFile(role Role) string { return filepath.Join(configDir(), string(role)+".json") }

// LogCommand returns a program that shows the end of the log and, with follow,
// continues with new lines.
func LogCommand(_ Role, follow bool) []string {
	script := "Get-Content -Tail 50 -LiteralPath '" + strings.ReplaceAll(logFile(), "'", "''") + "'"
	if follow {
		script += " -Wait"
	}
	return []string{filepath.Join(os.Getenv("SystemRoot"), `System32\WindowsPowerShell\v1.0\powershell.exe`), "-NoProfile", "-Command", script}
}
