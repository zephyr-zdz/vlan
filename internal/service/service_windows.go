package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/hosts"
)

const serviceName = "vlan"

// A reader that did not share delete access can briefly prevent a rename,
// even while we hold the separate configuration lock. Retry only the final
// rename, for 310 ms in all. Never remove the destination to make it work.
func replaceFile(from, to string) error {
	for delay := 10 * time.Millisecond; ; delay *= 2 {
		err := os.Rename(from, to)
		if delay > 160*time.Millisecond ||
			!errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return err
		}
		time.Sleep(delay)
	}
}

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
	if o.ByUser {
		return errNoUserService
	}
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
	program := Program()
	if err := copyProgram("", program); err != nil {
		return err
	}
	if err := copyUI(UI()); err != nil {
		return err
	}
	if err := changePath(withDir); err != nil {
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
	_, err = hosts.System().Update(nil)
	return configDir(), errors.Join(err, changePath(withoutDir),
		makeWay(Program()), makeWay(UI()), makeWay(PreviousProgram()), makeWay(UpdateState()), makeWay(filepath.Join(programDir(), "wintun.dll")))
}

// makeWay removes a program. Windows does not allow that while it runs, and it may be
// the very program that does this. Such a file is renamed and disappears later.
func makeWay(path string) error {
	const suffix = ".old-"
	old, _ := filepath.Glob(path + suffix + "*")
	for _, file := range old {
		_ = os.Remove(file) // fails if it still runs
	}
	if err := os.Remove(path); err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	aside := path + suffix + strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := os.Rename(path, aside); err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(aside)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(name, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
}

// changePath edits the directories in which the system looks for commands. It keeps
// references to variables in the other entries as they are.
func changePath(edit func(path, dir string) string) error {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	path, kind, err := key.GetStringValue("Path")
	if err != nil {
		return err
	}
	changed := edit(path, programDir())
	if changed == path {
		return nil
	}
	if kind == registry.EXPAND_SZ {
		err = key.SetExpandStringValue("Path", changed)
	} else {
		err = key.SetStringValue("Path", changed)
	}
	if err != nil {
		return err
	}
	// Tell the desktop, so that new terminals see the change.
	const broadcast, settingChange, abortIfHung = 0xffff, 0x1a, 2
	name, err := windows.UTF16PtrFromString("Environment")
	if err != nil {
		return err
	}
	send := windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")
	_, _, _ = send.Call(broadcast, settingChange, 0, uintptr(unsafe.Pointer(name)), abortIfHung, 1000, 0)
	return nil
}

// Restart restarts the service, for example to read a changed configuration.
func Restart(role Role, check func(Role, string, bool) error) error {
	m, s, err := open()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s == nil {
		return fmt.Errorf("the %s service is not installed", role)
	}
	defer s.Close()
	return restartInstalled(role, check, func() error {
		if err := stop(s); err != nil {
			return err
		}
		return s.Start()
	})
}

func restartInstalled(role Role, check func(Role, string, bool) error, restart func() error) error {
	if role != Node {
		return fmt.Errorf("the %s service is not installed", role)
	}
	if err := check(role, ConfigFile(role), false); err != nil {
		return err
	}
	return restart()
}

var errNoUserService = errors.New("a service of a user is supported on Linux only")

// CheckNodeUpdate is only needed for Unix system service definitions.
func CheckNodeUpdate() error { return nil }

// ByUser is about a kind of service that only Linux has.
func ByUser() bool { return false }

// Linger is for that kind of service too.
func Linger() error { return errNoUserService }

// Installed reports whether the service is installed.
func Installed(role Role) bool {
	return role == Node && exists(Program())
}

// Program returns the installed program.
func Program() string { return filepath.Join(programDir(), "vlan.exe") }

// Administrator reports whether this process may manage services.
func Administrator() bool { return windows.GetCurrentProcessToken().IsElevated() }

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

// Daemon and EnableReboot are only for Linux user services.
func Daemon() bool        { return false }
func EnableReboot() error { return errNoUserService }
