//go:build !windows

package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/hosts"
)

const launchdLabel = "io.github.zephyr-zdz.vlan"

func replaceFile(from, to string) error { return os.Rename(from, to) }

// system is the machine to install on. Tests replace its parts.
type system struct {
	goos string
	root string // prefix of all files
	// home is the home directory of the user who runs the service. It is
	// empty for a service of the machine.
	home string
	run  func(command string, args ...string) error
	// query is like run and returns the output.
	query func(command string, args ...string) (string, error)
	wait  time.Duration // between attempts to start
}

// current returns the machine with everything that a change needs.
func current(byUser bool) (*system, error) {
	s := &system{goos: runtime.GOOS, run: runCommand, query: queryCommand, wait: 500 * time.Millisecond}
	if byUser {
		return s, s.useHome()
	}
	if os.Geteuid() != 0 {
		return nil, errors.New("managing the service needs root rights; use sudo")
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("services are not supported on %s", runtime.GOOS)
	}
	return s, nil
}

// useHome changes s to the service of the user who runs this.
func (s *system) useHome() error {
	if s.goos != "linux" {
		return errors.New("a service of a user is supported on Linux only")
	}
	if os.Geteuid() == 0 {
		return errors.New("a service of a user is for ordinary users; run this without sudo")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	s.home = home
	dir := control.RuntimeDir()
	if dir == "" {
		return nil
	}
	return os.Setenv("XDG_RUNTIME_DIR", dir) // which is how systemctl finds it
}

// ByUser reports whether the node on this machine is a service of the user who runs this.
// It then comes before one of the machine.
func ByUser() bool {
	home, err := os.UserHomeDir()
	if err != nil || runtime.GOOS != "linux" || os.Geteuid() == 0 {
		return false
	}
	s := system{goos: runtime.GOOS, home: home}
	return s.installed(Node) && s.belongsHere()
}

// installation returns where the service for a role is, for looking only.
func installation(role Role) *system {
	s := &system{goos: runtime.GOOS}
	if role == Node && ByUser() {
		s.home, _ = os.UserHomeDir() // ByUser had it too
	}
	return s
}

const machineID = "/etc/machine-id"

// belongsHere is false if the service of the user is for another machine that has the same
// home directory.
func (s *system) belongsHere() bool {
	if s.daemon() {
		id, err := os.ReadFile(s.path(s.marker()))
		return err == nil && len(id) != 0 && string(id) == s.machine()
	}
	definition, err := os.ReadFile(s.path(s.definition(Node)))
	if err != nil {
		return true
	}
	for line := range strings.Lines(string(definition)) {
		if id, found := strings.CutPrefix(strings.TrimSpace(line), hostCondition); found {
			return id == s.machine()
		}
	}
	return true
}

// machine returns the ID of the machine, or nothing if it has none.
func (s *system) machine() string { return control.MachineID(s.path(machineID)) }

// Linger lets the service of the user run without a login, from the start of the machine.
// Whether users may allow that themselves is up to the machine.
func Linger() error {
	s, err := current(true)
	if err != nil {
		return err
	}
	return s.linger(strconv.Itoa(os.Geteuid()))
}

func (s *system) linger(user string) error {
	if state, err := s.query("loginctl", "show-user", user, "--property=Linger", "--value"); err == nil && strings.TrimSpace(state) == "yes" {
		return nil
	}
	return s.run("loginctl", "--no-ask-password", "enable-linger", user)
}

// systemctl talks to the systemd that runs the service.
func (s *system) systemctl(args ...string) error {
	if s.home != "" {
		args = append([]string{"--user"}, args...)
	}
	return s.run("systemctl", args...)
}

func runCommand(command string, args ...string) error {
	if out, err := exec.Command(command, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", command, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func queryCommand(command string, args ...string) (string, error) {
	out, err := exec.Command(command, args...).Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", command, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// Install installs or updates a service and starts it. The error is ErrNotReady if only
// the last part failed.
func Install(o Options) error {
	s, err := current(o.ByUser)
	if err != nil {
		return err
	}
	return s.install(o)
}

// Uninstall stops and removes a service. It keeps the configuration and the key and
// returns the directory that holds them.
func Uninstall(role Role) (string, error) {
	s, err := current(role == Node && ByUser())
	if err != nil {
		return "", err
	}
	return s.configDir(), s.uninstall(role)
}

// Restart restarts a service, for example to read a changed configuration.
func Restart(role Role, check func(Role, string, bool) error) error {
	s, err := current(role == Node && ByUser())
	if err != nil {
		return err
	}
	return s.restartInstalled(role, check)
}

func (s *system) restartInstalled(role Role, check func(Role, string, bool) error) error {
	if !s.installed(role) {
		return fmt.Errorf("the %s service is not installed", role)
	}
	path := s.configFile(role)
	if err := check(role, path, s.home != ""); err != nil {
		return err
	}
	if s.goos == "darwin" {
		return s.run("/bin/launchctl", "kickstart", "-k", "system/"+launchdLabel)
	}
	if role == Node && s.daemon() {
		return s.manageDaemon(false)
	}
	return s.restart(role)
}

const (
	readyChecks  = 30 // with s.wait in between, 15 seconds
	steadyChecks = 4
)

// restart restarts a service of systemd. For the server it waits until the new process
// has its port and its configuration, which the process reports itself. A node is
// looked after through its control socket instead.
func (s *system) restart(role Role) error {
	name := unitName(role)
	if role == Node {
		return s.systemctl("restart", name)
	}
	before, err := s.state(name)
	if err != nil {
		return err
	}
	// systemd would wait as well, but for how long depends on the reason of a failure.
	if err := s.run("systemctl", "restart", "--no-block", name); err != nil {
		return err
	}
	steady := 0
	var now map[string]string
	for range readyChecks {
		time.Sleep(s.wait)
		if now, err = s.state(name); err != nil {
			return err
		}
		if id := now["InvocationID"]; id == "" || id == before["InvocationID"] {
			continue // still the old process
		}
		switch {
		case now["ActiveState"] == "failed", strings.HasPrefix(now["SubState"], "auto-restart"):
			return fmt.Errorf("%w: it ended at once (%s)", ErrNotReady, now["Result"])
		case now["ActiveState"] != "active":
			steady = 0
		case now["Type"] == "notify":
			return nil
		default: // installed by a version that does not report anything
			if steady++; steady == steadyChecks {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: it did not get ready in time (%s, %s)", ErrNotReady, now["ActiveState"], now["SubState"])
}

// state returns what systemd knows about a unit.
func (s *system) state(unit string) (map[string]string, error) {
	out, err := s.query("systemctl", "show", "--property=Type,ActiveState,SubState,Result,InvocationID", unit)
	if err != nil {
		return nil, err
	}
	state := map[string]string{}
	for line := range strings.Lines(out) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		state[key] = value
	}
	return state, nil
}

// Installed reports whether the service is installed.
func Installed(role Role) bool { return installation(role).installed(role) }

func (s *system) installed(role Role) bool {
	// macOS has a single service, which is always a node.
	if role == Node && s.daemon() {
		return true
	}
	return (s.goos != "darwin" || role == Node) && exists(s.path(s.definition(role)))
}

// Program returns the installed program.
func Program() string { return installation(Node).program() }

// Administrator reports whether this process may manage services.
func Administrator() bool { return os.Geteuid() == 0 }

// ConfigFile returns the configuration file of an installed service.
func ConfigFile(role Role) string {
	return installation(role).configFile(role)
}

func (s *system) configFile(role Role) string {
	return s.path(s.configDir() + "/" + string(role) + ".json")
}

// LogCommand returns a program that shows the end of the log and, with follow,
// continues with new lines.
func LogCommand(role Role, follow bool) []string {
	command, option := []string{"journalctl", "--unit", unitName(role), "--lines", "50", "--no-pager"}, "--follow"
	if role == Node && ByUser() {
		s := installation(Node)
		if s.daemon() {
			return s.daemonLogs(follow)
		}
		command[1] = "--user-unit"
	}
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
	if s.home != "" {
		return s.home + "/.config/vlan"
	}
	return "/etc/vlan"
}

func (s *system) program() string {
	if s.goos == "darwin" {
		return darwinDir + "/vlan"
	}
	if s.home != "" {
		return s.home + "/.local/bin/vlan"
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
	if s.home != "" {
		return s.home + "/.config/systemd/user/" + unitName(role)
	}
	return "/etc/systemd/system/" + unitName(role)
}

func (s *system) install(o Options) error {
	if s.goos == "darwin" && o.Role != Node {
		return errors.New("the server service is supported on Linux only")
	}
	if s.home != "" && o.Role != Node {
		return errors.New("the server cannot be a service of a user; use sudo and leave out -user")
	}
	// Old updaters and the shell installer also use ordinary service install.
	// Keep the existing definition (including absence of a delegated reader).
	keepDefinition := false
	if o.Role == Node && s.home == "" {
		var err error
		keepDefinition, err = s.managedNode()
		if err != nil {
			return err
		}
		if !keepDefinition && o.User != "" && !validReader(o.User) {
			return errors.New("invalid status user ID; check the invoking user")
		}
	}
	// Check the configuration before anything changes.
	if _, _, err := convert(o.Config, "", ""); err != nil {
		return err
	}
	standalone := false
	var host string
	if s.home != "" { // where others could look into it
		if err := os.MkdirAll(s.path(s.configDir()), 0o700); err != nil {
			return err
		}
		release, err := LockConfig(s.path(s.marker()))
		if err != nil {
			return err
		}
		defer release()
		if !s.belongsHere() {
			if s.daemon() {
				return fmt.Errorf("%s belongs to another machine sharing this home directory", s.marker())
			}
			return fmt.Errorf("another machine with the same home directory runs a node with this key already.\n"+
				"Only one of them can be in the virtual LAN. If the other one is gone, remove %s first", s.path(s.definition(Node)))
		}
		standalone, err = s.useDaemon()
		if err != nil {
			return err
		}
		host = s.machine()
		if standalone && host == "" {
			return errors.New("the standalone user node requires a machine ID in /etc/machine-id; check with the administrator")
		}
	}
	dirs := []string{s.configDir(), filepath.Dir(s.program())}
	if !standalone {
		dirs = append(dirs, filepath.Dir(s.definition(o.Role)))
	}
	for _, dir := range dirs {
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
	if standalone {
		return s.installDaemon(host)
	}
	installed := s.installed(o.Role)
	if !keepDefinition {
		text := unit(o)
		switch {
		case s.goos == "darwin":
			text = plist(o)
		case s.home != "":
			text = userUnit(host)
		}
		if err := WriteFile(s.path(s.definition(o.Role)), []byte(text), 0o644); err != nil {
			return err
		}
	}
	if s.goos == "linux" {
		name := unitName(o.Role)
		if s.home != "" {
			// The systemd of the user may look elsewhere, if it has another XDG_CONFIG_HOME
			// than this process. With the path it links the file to where it looks.
			name = s.definition(o.Role)
		}
		return errors.Join(s.systemctl("daemon-reload"), s.systemctl("enable", name), s.restart(o.Role))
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

func (s *system) removeUI() error { return s.removeFile(s.ui()) }

// removePrevious removes what an update that failed has left.
func (s *system) removePrevious() error {
	return errors.Join(s.removeFile(beside(s.program(), "vlan-previous")), s.removeFile(filepath.Join(filepath.Dir(s.program()), updateState)))
}

func (s *system) removeFile(path string) error {
	if err := os.Remove(s.path(path)); !errors.Is(err, os.ErrNotExist) {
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
		return errors.Join(os.Remove(definition), os.Remove(s.path(s.program())), s.removeUI(), s.removePrevious(), s.forgetNames())
	}
	if role == Node && s.daemon() {
		return s.manageDaemon(true)
	}
	if err := s.systemctl("disable", "--now", unitName(role)); err != nil {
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
		if err := errors.Join(os.Remove(s.path(s.program())), s.removePrevious()); err != nil {
			return err
		}
	}
	return s.systemctl("daemon-reload")
}

// forgetNames removes the names of the devices from the hosts file, in case the node
// could not do that when it stopped.
func (s *system) forgetNames() error {
	if s.home != "" {
		return nil // such a node cannot write there
	}
	file := hosts.System()
	file.Path = s.path(file.Path)
	_, err := file.Update(nil)
	return err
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
Type=notify
TimeoutStartSec=30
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

const hostCondition = "ConditionHost="

// userUnit is for the systemd of a user, for which %h is the home directory. That may be
// shared with other machines, where the same node must not run too.
func userUnit(machine string) string {
	condition := ""
	if machine != "" {
		condition = hostCondition + machine + "\n"
	}
	return `[Unit]
Description=Virtual LAN node
` + condition + `StartLimitIntervalSec=0

[Service]
ExecStart=%h/.local/bin/vlan node -config %h/.config/vlan/node.json
Restart=always
RestartSec=5
NoNewPrivileges=yes

[Install]
WantedBy=default.target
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
