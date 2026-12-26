//go:build !windows

package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/hosts"
)

const launchdLabel = "io.github.zephyr-zdz.vlan"

// system is the machine to install on. Tests replace its parts.
type system struct {
	goos string
	root string // prefix of all files
	run  func(command string, args ...string) error
	wait time.Duration // between attempts to start
}

func current() (*system, error) {
	if os.Geteuid() != 0 {
		return nil, errors.New("managing the service needs root rights; use sudo")
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("services are not supported on %s", runtime.GOOS)
	}
	return &system{goos: runtime.GOOS, run: runCommand, wait: 500 * time.Millisecond}, nil
}

func runCommand(command string, args ...string) error {
	if out, err := exec.Command(command, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", command, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Install installs or updates a service and starts it.
func Install(o Options) error {
	s, err := current()
	if err != nil {
		return err
	}
	return s.install(o)
}

// Uninstall stops and removes a service. It keeps the configuration and the key and
// returns the directory that holds them.
func Uninstall(role Role) (string, error) {
	s, err := current()
	if err != nil {
		return "", err
	}
	return s.configDir(), s.uninstall(role)
}

// Restart restarts a service, for example to read a changed configuration.
func Restart(role Role) error {
	s, err := current()
	if err != nil {
		return err
	}
	if !s.installed(role) {
		return fmt.Errorf("the %s service is not installed", role)
	}
	if s.goos == "darwin" {
		return s.run("/bin/launchctl", "kickstart", "-k", "system/"+launchdLabel)
	}
	return s.run("systemctl", "restart", unitName(role))
}

// Installed reports whether the service is installed.
func Installed(role Role) bool {
	s := system{goos: runtime.GOOS}
	return s.installed(role)
}

func (s *system) installed(role Role) bool {
	// macOS has a single service, which is always a node.
	return (s.goos != "darwin" || role == Node) && exists(s.path(s.definition(role)))
}

// Program returns the installed program.
func Program() string {
	s := system{goos: runtime.GOOS}
	return s.program()
}

// Administrator reports whether this process may manage services.
func Administrator() bool { return os.Geteuid() == 0 }

// ConfigFile returns the configuration file of an installed service.
func ConfigFile(role Role) string {
	s := system{goos: runtime.GOOS}
	return s.configDir() + "/" + string(role) + ".json"
}

// LogCommand returns a program that shows the end of the log and, with follow,
// continues with new lines.
func LogCommand(role Role, follow bool) []string {
	command, option := []string{"journalctl", "--unit", unitName(role), "--lines", "50", "--no-pager"}, "--follow"
	if runtime.GOOS == "darwin" {
		command, option = []string{"/usr/bin/tail", "-n", "50"}, "-F"
	}
	if follow {
		command = append(command, option)
	}
	if runtime.GOOS == "darwin" {
		command = append(command, darwinLog)
	}
	return command
}

const (
	darwinDir = "/Library/Application Support/vlan"
	darwinLog = "/Library/Logs/vlan/vlan.log"
)

// makeWay has nothing to do here, because a running program can be replaced.
func makeWay(string) error { return nil }

func (s *system) path(p string) string { return filepath.Join(s.root, p) }

func (s *system) configDir() string {
	if s.goos == "darwin" {
		return darwinDir
	}
	return "/etc/vlan"
}

func (s *system) program() string {
	if s.goos == "darwin" {
		return darwinDir + "/vlan"
	}
	return "/usr/local/bin/vlan"
}

func (s *system) ui() string { return beside(s.program(), "vlan-ui") }

func unitName(role Role) string {
	if role == Server {
		return "vlan-server.service"
	}
	return "vlan.service"
}

func (s *system) definition(role Role) string {
	if s.goos == "darwin" {
		return "/Library/LaunchDaemons/" + launchdLabel + ".plist"
	}
	return "/etc/systemd/system/" + unitName(role)
}

func (s *system) install(o Options) error {
	if s.goos == "darwin" && o.Role != Node {
		return errors.New("the server service is supported on Linux only")
	}
	// Check the configuration before anything changes.
	if _, _, err := convert(o.Config, "", ""); err != nil {
		return err
	}
	for _, dir := range []string{s.configDir(), filepath.Dir(s.program()), filepath.Dir(s.definition(o.Role))} {
		if err := os.MkdirAll(s.path(dir), 0o755); err != nil {
			return err
		}
	}
	if err := copyConfig(o, s.path(s.configDir()), ""); err != nil {
		return err
	}
	if err := copyProgram("", s.path(s.program())); err != nil {
		return err
	}
	if o.Role == Node {
		if err := copyUI(s.path(s.ui())); err != nil {
			return err
		}
	}
	text := unit(o)
	if s.goos == "darwin" {
		text = plist(o)
	}
	installed := s.installed(o.Role)
	if err := writeFile(s.path(s.definition(o.Role)), []byte(text), 0o644); err != nil {
		return err
	}
	if s.goos == "linux" {
		name := unitName(o.Role)
		return errors.Join(s.run("systemctl", "daemon-reload"), s.run("systemctl", "enable", name), s.run("systemctl", "restart", name))
	}

	if err := os.MkdirAll(s.path(filepath.Dir(darwinLog)), 0o755); err != nil {
		return err
	}
	s.link()
	target := "system/" + launchdLabel
	if installed {
		_ = s.run("/bin/launchctl", "bootout", target) // fails if it is not loaded
	}
	if err := s.run("/bin/launchctl", "enable", target); err != nil {
		return err
	}
	// The old instance may still be shutting down, which makes this fail.
	var err error
	for range 20 {
		if err = s.run("/bin/launchctl", "bootstrap", "system", s.definition(o.Role)); err == nil {
			return nil
		}
		time.Sleep(s.wait)
	}
	return err
}

// linkDir is in the default search path on macOS, unlike the directory of the programs.
const linkDir = "/usr/local/bin"

// link never replaces a file it did not create. Without the links everything but
// this convenience works, so errors do not matter.
func (s *system) link() {
	for _, program := range []string{s.program(), s.ui()} {
		link := s.path(filepath.Join(linkDir, filepath.Base(program)))
		if exists(s.path(program)) && !exists(link) {
			_ = os.MkdirAll(filepath.Dir(link), 0o755)
			_ = os.Symlink(program, link)
		}
	}
}

func (s *system) unlink() error {
	for _, program := range []string{s.program(), s.ui()} {
		link := s.path(filepath.Join(linkDir, filepath.Base(program)))
		if target, err := os.Readlink(link); err == nil && target == program {
			if err := os.Remove(link); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *system) removeUI() error {
	if err := os.Remove(s.path(s.ui())); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *system) uninstall(role Role) error {
	definition := s.path(s.definition(role))
	if !s.installed(role) {
		return fmt.Errorf("the %s service is not installed", role)
	}
	if s.goos == "darwin" {
		_ = s.run("/bin/launchctl", "bootout", "system/"+launchdLabel) // fails if it is not loaded
		if err := s.unlink(); err != nil {
			return err
		}
		return errors.Join(os.Remove(definition), os.Remove(s.path(s.program())), s.removeUI(), s.forgetNames())
	}
	if err := s.run("systemctl", "disable", "--now", unitName(role)); err != nil {
		return err
	}
	if err := os.Remove(definition); err != nil {
		return err
	}
	if role == Node {
		if err := errors.Join(s.removeUI(), s.forgetNames()); err != nil {
			return err
		}
	}
	if !s.installed(Node) && !s.installed(Server) {
		if err := os.Remove(s.path(s.program())); err != nil {
			return err
		}
	}
	return s.run("systemctl", "daemon-reload")
}

// forgetNames removes the names of the devices from the hosts file, in case the node
// could not do that when it stopped.
func (s *system) forgetNames() error {
	file := hosts.System()
	file.Path = s.path(file.Path)
	return file.Update(nil)
}

func unit(o Options) string {
	if o.Role == Server {
		// The server faces the internet, so it runs as an unprivileged temporary
		// user. systemd hands it private copies of the configuration and the key.
		return `[Unit]
Description=Virtual LAN server
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
ExecStart=/usr/local/bin/vlan server -config ${CREDENTIALS_DIRECTORY}/server.json
LoadCredential=server.json:/etc/vlan/server.json
LoadCredential=server.key:/etc/vlan/server.key
Restart=always
RestartSec=5
DynamicUser=yes
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
PrivateDevices=yes
ProtectHome=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes

[Install]
WantedBy=multi-user.target
`
	}
	user := ""
	if o.User != "" {
		user = " -socket-user " + o.User
	}
	return `[Unit]
Description=Virtual LAN node
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
ExecStart=/usr/local/bin/vlan node -config /etc/vlan/node.json` + user + `
RuntimeDirectory=vlan
StateDirectory=vlan
StateDirectoryMode=0700
Restart=always
RestartSec=5
CapabilityBoundingSet=CAP_NET_ADMIN CAP_CHOWN CAP_DAC_OVERRIDE
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict
ReadWritePaths=-/etc/hosts

[Install]
WantedBy=multi-user.target
`
}

func plist(o Options) string {
	args := []string{darwinDir + "/vlan", "node", "-config", darwinDir + "/node.json", "-log", darwinLog}
	if o.User != "" {
		args = append(args, "-socket-user", o.User)
	}
	var list strings.Builder
	for _, a := range args { // none contains characters that XML reserves
		fmt.Fprintf(&list, "\t\t<string>%s</string>\n", a)
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + launchdLabel + `</string>
	<key>ProgramArguments</key>
	<array>
` + list.String() + `	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ProcessType</key>
	<string>Interactive</string>
</dict>
</plist>
`
}
