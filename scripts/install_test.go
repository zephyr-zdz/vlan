//go:build !windows

// Package scripts tests the installer with a local web server, a fake vlan and fake
// system tools. Nothing is installed.
package scripts

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const (
	serverKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	join      = serverKey + "@vps.example.com:47700"
	macDir    = "/Library/Application Support/vlan"
	addMember = "sudo vlan member add NAME DEVICE-KEY"
)

// fakeVlan logs how it was called and imitates the files and the output of vlan.
const fakeVlan = `#!/bin/sh
# PLATFORM
echo "vlan $* (umask $(umask), stdin '$(cat)')" >>"$TEST_LOG"
if [ "$1 $2" = "$TEST_HANG" ]; then
	echo ready >"$TEST_LOG.ready"
	exec sleep 60
fi
if [ "$1 $2" = "$TEST_FAIL" ]; then
	echo "vlan: failed on purpose" >&2
	exit 1
fi
case "$1 $2" in
"version ") echo "vlan v1.2.3, commit 123" ;;
"init node")
	echo secret >node.key
	echo config >node.json
	echo "Next: misleading"
	;;
"service install")
	[ -s "$5" ] || exit 1
	case $(uname -s) in
	Darwin) [ -x "${0%/*}/vlan-ui" ] || exit 1 ;;
	*) [ ! -e "${0%/*}/vlan-ui" ] || exit 1 ;;
	esac
	echo "` + addMember + `"
	;;
esac
`

const fakeSudo = `case "$1" in
-n|-l)
	if [ "$#" = 2 ] && [ "$1 $2" = "-n -l" ]; then
		printf '%s\n' '-n -l' >>"$TEST_LOG.policy"
		case $TEST_SUDO in
		policy-denied) echo "User guest is not allowed to run sudo on host." >&2; exit 1 ;;
		silent-cancel) exit 1 ;;
		policy-error) echo "sudo: authentication failure" >&2; exit 1 ;;
		esac
		: >"$TEST_LOG.listed"
		echo "private policy listing"
		exit 0
	fi
	printf '%s\n' "$1" >>"$TEST_LOG.policy"
	first=$1
	if [ "$1" = -n ]; then shift; fi
	[ "$1 $2" = "-l --" ] && [ "$4 $5 $6 $7" = "service install node -config" ] &&
		[ -x "$3" ] && [ "$8" = "${3%/*}/node.json" ] && [ "$#" = 8 ] || exit 2
	case $TEST_SUDO in
	silent-denial|silent-cancel|policy-denied|policy-error) exit 1 ;;
	retry-allowed|retry-error)
		[ -f "$TEST_LOG.listed" ] || exit 1
		if [ "$TEST_SUDO" = retry-error ]; then echo "sudo: unable to initialize policy" >&2; exit 1; fi ;;
	denied-first) echo "User guest is not allowed to run sudo on host." >&2; exit 1 ;;
	interrupted) echo "User guest is not allowed to run sudo on host." >&2; exit 130 ;;
	restricted) echo "Sorry, user guest is not allowed to execute 'vlan' as root on host." >&2; exit 1 ;;
	password|expired|cancel|no-tty|denied|after-password)
		if [ "$first" = -n ]; then echo "sudo: a password is required" >&2; exit 1; fi
		case $TEST_SUDO in
		cancel) echo "sudo: no password was provided" >&2; exit 1 ;;
		no-tty) echo "sudo: a terminal is required" >&2; exit 1 ;;
		denied) echo "User guest is not allowed to run sudo on host." >&2; exit 1 ;;
		after-password) echo "guest is not in the sudoers file." >&2; exit 1 ;;
		esac ;;
	error) echo "sudo: unable to initialize policy" >&2; exit 1 ;;
	esac
	exit 0 ;;
esac
echo "sudo $*" >>"$TEST_LOG"
if [ "$TEST_SUDO" = install-denied ]; then echo "permission denied" >&2; exit 1; fi
"$@"`

// machine is a fake computer. The script sees only its tools and its files.
type machine struct {
	t        *testing.T
	shell    string
	root     string
	bin      string
	tmp      string
	log      string
	env      []string
	files    map[string]string // on the web server
	requests []string
	template bool // run the script as it is in the repository
	fast     bool // with short time limits
	// special answers a request in a way of its own if it returns true.
	special func(name string, w http.ResponseWriter, r *http.Request) bool
	join    string // the default
	url     string
}

// newMachine creates a machine with an operating system and a processor as uname
// calls them.
func newMachine(t *testing.T, shell, system, processor string) *machine {
	dir := t.TempDir()
	m := &machine{
		t: t, shell: shell, root: dir + "/root", bin: dir + "/bin", tmp: dir + "/tmp", log: dir + "/log",
		files: map[string]string{},
	}
	for _, d := range []string{m.root, m.bin, m.tmp} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m.env = []string{"PATH=" + m.bin, "HOME=" + m.root + "/home/test user", "TMPDIR=" + m.tmp, "TEST_LOG=" + m.log}

	// Only harmless tools are real. In particular there is no way to the real sudo.
	for _, tool := range []string{"awk", "cat", "chmod", "curl", "date", "mktemp", "mv", "rm", "sha256sum", "shasum", "sleep"} {
		if path, err := exec.LookPath(tool); err == nil {
			if err := os.Symlink(path, filepath.Join(m.bin, tool)); err != nil {
				t.Fatal(err)
			}
		}
	}
	m.tool("uname", `case $1 in -s) echo "`+system+`" ;; -m) echo "`+processor+`" ;; esac`)
	m.tool("id", "echo 501")
	m.tool("sudo", fakeSudo)
	if system == "Linux" {
		m.tool("systemctl", "exit 1") // the script only looks for it
		m.write("/run/systemd/system/x", "")
	}

	var sums strings.Builder
	for _, platform := range []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64"} {
		program := strings.Replace(fakeVlan, "PLATFORM", platform, 1)
		m.files["vlan-"+platform] = program
		fmt.Fprintf(&sums, "%x  vlan-%s\n", sha256.Sum256([]byte(program)), platform)
	}
	for _, platform := range []string{"darwin-amd64", "darwin-arm64"} {
		m.files["vlan-ui-"+platform] = "front end"
		fmt.Fprintf(&sums, "%x  vlan-ui-%s\n", sha256.Sum256([]byte("front end")), platform)
	}
	m.files["SHA256SUMS"] = sums.String()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/vlan/")
		m.requests = append(m.requests, name) // the script makes one request at a time
		if m.special != nil && m.special(name, w, r) {
			return
		}
		if content, ok := m.files[name]; ok {
			fmt.Fprint(w, content)
		} else {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	m.url = server.URL + "/vlan"
	return m
}

func (m *machine) tool(name, script string) {
	m.t.Helper()
	if err := os.WriteFile(filepath.Join(m.bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		m.t.Fatal(err)
	}
}

// write creates a file of the machine.
func (m *machine) write(path, content string) {
	m.t.Helper()
	path = m.root + path
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		m.t.Fatal(err)
	}
}

// script returns the installer, filled in as publish.sh does it.
func (m *machine) script() string {
	m.t.Helper()
	data, err := os.ReadFile("install.sh")
	if err != nil {
		m.t.Fatal(err)
	}
	text := string(data)
	values := [][2]string{{"BASE_URL", m.url}, {"JOIN", m.join}, {"ROOT", m.root}}
	if m.template {
		values = values[2:]
	}
	for _, v := range values {
		empty := "\n" + v[0] + "=''"
		if strings.Count(text, empty) != 1 {
			m.t.Fatalf("install.sh needs exactly one line %s=''", v[0])
		}
		text = strings.Replace(text, empty, "\n"+v[0]+"='"+v[1]+"'", 1)
	}
	if m.fast {
		for _, v := range [][2]string{{"SUMS_TIME=120", "SUMS_TIME=8"}, {"PROGRAM_TIME=900", "PROGRAM_TIME=8"},
			{"STALL_TIME=30", "STALL_TIME=1"}, {"RETRY_DELAY=2", "RETRY_DELAY=1"}} {
			if strings.Count(text, "\n"+v[0]+"\n") != 1 {
				m.t.Fatalf("install.sh needs exactly one line %s", v[0])
			}
			text = strings.Replace(text, "\n"+v[0]+"\n", "\n"+v[1]+"\n", 1)
		}
	}
	return text
}

// command passes a script to a shell like curl does.
func (m *machine) command(script string, args ...string) *exec.Cmd {
	cmd := exec.Command(m.shell, append([]string{"-s", "--"}, args...)...)
	cmd.Stdin = strings.NewReader(script)
	cmd.Env = m.env
	cmd.Dir = m.root
	return cmd
}

// run runs the installer and checks what has to hold in all cases.
func (m *machine) run(args ...string) (output string, ok bool) {
	m.t.Helper()
	// A program that reads stdin would get the comment, and log it.
	out, err := m.command(m.script()+"# rest of stdin\n", args...).CombinedOutput()
	m.checkClean()
	return string(out), err == nil
}

func (m *machine) checkClean() {
	m.t.Helper()
	left, err := os.ReadDir(m.tmp)
	if err != nil {
		m.t.Fatal(err)
	}
	if len(left) > 0 {
		m.t.Errorf("the temporary directory still holds %v", left)
	}
}

var temporary = regexp.MustCompile(`/[^ ]*/tmp/vlan-install\.\w+`)

// calls returns the log with short paths.
func (m *machine) calls() []string {
	m.t.Helper()
	data, err := os.ReadFile(m.log)
	if err != nil && !os.IsNotExist(err) {
		m.t.Fatal(err)
	}
	text := strings.ReplaceAll(temporary.ReplaceAllString(string(data), "TMP"), m.root, "")
	return strings.FieldsFunc(text, func(r rune) bool { return r == '\n' })
}

func (m *machine) wantCalls(output string, want ...string) {
	m.t.Helper()
	if got := m.calls(); !slices.Equal(got, want) {
		m.t.Errorf("calls:\n%s\nwant:\n%s\noutput:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), output)
	}
}

const (
	callVersion = "vlan version (umask 0077, stdin '')"
	callInit    = "vlan init node " + join + " (umask 0077, stdin '')"
)

// callInstall is what an ordinary user causes by installing a service.
func callInstall(role, config string) []string {
	call := "service install " + role + " -config " + config
	return []string{"sudo TMP/vlan " + call, "vlan " + call + " (umask 0022, stdin '')"}
}

// eachShell runs a test with every kind of sh on this machine.
func eachShell(t *testing.T, test func(t *testing.T, shell string)) {
	for _, shell := range []string{"/bin/sh", "/bin/dash"} {
		if _, err := os.Stat(shell); err != nil {
			continue
		}
		t.Run(filepath.Base(shell), func(t *testing.T) { test(t, shell) })
	}
}

func TestFreshInstall(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for _, test := range []struct{ system, processor, translated, program string }{
			{"Linux", "x86_64", "", "vlan-linux-amd64"},
			{"Linux", "aarch64", "", "vlan-linux-arm64"},
			{"Darwin", "arm64", "0", "vlan-darwin-arm64"},
			{"Darwin", "x86_64", "", "vlan-darwin-amd64"},
			{"Darwin", "x86_64", "1", "vlan-darwin-arm64"},
		} {
			t.Run(test.system+"-"+test.processor+test.translated, func(t *testing.T) {
				m := newMachine(t, shell, test.system, test.processor)
				m.tool("sysctl", `[ "$2" = sysctl.proc_translated ] && [ -n "`+test.translated+`" ] && echo "`+test.translated+`"`)
				out, ok := m.run(join)
				if !ok {
					t.Error("failed")
				}
				m.wantCalls(out, append([]string{callVersion, callInit}, callInstall("node", "TMP/node.json")...)...)
				want := []string{"SHA256SUMS", test.program}
				if test.system == "Darwin" {
					want = append(want, strings.Replace(test.program, "vlan-", "vlan-ui-", 1))
				}
				if !slices.Equal(m.requests, want) {
					t.Errorf("requests %q, want %q", m.requests, want)
				}
				if strings.Contains(out, "Next") || strings.Count(out, "member add") != 1 || !strings.HasSuffix(out, addMember+"\n") {
					t.Errorf("output:\n%s", out)
				}
				if !strings.Contains(out, "sudo may ask") {
					t.Error("sudo comes without a warning")
				}
			})
		}
	})
}

func TestDefaultServer(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for name, args := range map[string][]string{"default": nil, "argument": {join}} {
			t.Run(name, func(t *testing.T) {
				m := newMachine(t, shell, "Linux", "x86_64")
				m.join = join
				if args != nil {
					m.join = serverKey + "@other.example.com"
				}
				out, ok := m.run(args...)
				if !ok {
					t.Error("failed")
				}
				m.wantCalls(out, append([]string{callVersion, callInit}, callInstall("node", "TMP/node.json")...)...)
			})
		}
	})
}

func TestRootNeedsNoSudo(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		m := newMachine(t, shell, "Linux", "x86_64")
		m.tool("id", "echo 0")
		if err := os.Remove(m.bin + "/sudo"); err != nil {
			t.Fatal(err)
		}
		out, ok := m.run(join)
		if !ok || strings.Contains(out, "sudo may ask") {
			t.Errorf("ok %v, output:\n%s", ok, out)
		}
		m.wantCalls(out, callVersion, callInit, callInstall("node", "TMP/node.json")[1])
	})
}

const (
	userConfig = "/home/test user/.config/vlan/node.json"
	userInit   = "vlan init node " + join + " -userspace (umask 0077, stdin '')"
)

func userInstall(config string) string {
	return "vlan service install node -config " + config + " -user (umask 0077, stdin '')"
}

func TestLinuxInstallMode(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for _, tc := range []struct{ sudo, mode, policy string }{
			{"missing", "user", ""}, {"denied", "user", "-n\n-l\n"},
			{"denied-first", "user", "-n\n"},
			{"silent-denial", "user", "-n\n-l\n-n -l\n-n\n"},
			{"silent-cancel", "stop", "-n\n-l\n-n -l\n"},
			{"policy-denied", "user", "-n\n-l\n-n -l\n"},
			{"policy-error", "stop", "-n\n-l\n-n -l\n"},
			{"retry-allowed", "system", "-n\n-l\n-n -l\n-n\n"},
			{"retry-error", "stop", "-n\n-l\n-n -l\n-n\n"},
			{"restricted", "user", "-n\n"}, {"after-password", "user", "-n\n-l\n"},
			{"passwordless", "system", "-n\n"}, {"password", "system", "-n\n-l\n"},
			{"expired", "system", "-n\n-l\n"}, {"cancel", "stop", "-n\n-l\n"},
			{"no-tty", "stop", "-n\n-l\n"}, {"error", "stop", "-n\n-l\n"},
			{"interrupted", "stop", "-n\n"},
			{"install-denied", "failed", "-n\n"},
		} {
			t.Run(tc.sudo, func(t *testing.T) {
				m := newMachine(t, shell, "Linux", "amd64")
				m.env = append(m.env, "TEST_SUDO="+tc.sudo)
				if tc.sudo == "missing" {
					if err := os.Remove(m.bin + "/sudo"); err != nil {
						t.Fatal(err)
					}
				}
				if tc.mode == "user" {
					if err := os.Remove(m.bin + "/systemctl"); err != nil {
						t.Fatal(err)
					}
				}
				out, ok := m.run(join)
				if strings.Contains(out, "private policy listing") {
					t.Fatal("sudo policy listing leaked")
				}
				policy, err := os.ReadFile(m.log + ".policy")
				if err != nil && !os.IsNotExist(err) || string(policy) != tc.policy {
					t.Fatalf("sudo checks %q (%v), want %q", policy, err, tc.policy)
				}
				if ok != (tc.mode == "user" || tc.mode == "system") {
					t.Fatalf("unexpected result: %s", out)
				}
				switch tc.mode {
				case "user":
					m.wantCalls(out, callVersion, userInit, userInstall("TMP/node.json"))
					if !strings.Contains(out, "vlan nc") || !strings.Contains(out, "supervisor") || !strings.HasSuffix(out, addMember+"\n") {
						t.Error(out)
					}
				case "system":
					m.wantCalls(out, append([]string{callVersion, callInit}, callInstall("node", "TMP/node.json")...)...)
				case "stop":
					m.wantCalls(out, callVersion)
				case "failed":
					m.wantCalls(out, callVersion, callInit, callInstall("node", "TMP/node.json")[0])
				}
			})
		}
	})
}

func TestLinuxUserUpdateAndRestore(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for _, marker := range []string{"systemd/user/vlan.service", "vlan/daemon", ""} {
			t.Run(marker, func(t *testing.T) {
				m := newMachine(t, shell, "Linux", "amd64")
				m.write(userConfig, "saved user config")
				arg := join
				if marker == "" {
					if out, ok := m.run(join); ok || !strings.Contains(out, "restore-node") || len(m.requests) > 0 {
						t.Fatal(out)
					}
					arg = "restore-node"
				} else {
					m.write("/home/test user/.config/"+marker, "installed")
				}
				out, ok := m.run(arg)
				if !ok {
					t.Fatal(out)
				}
				m.wantCalls(out, callVersion, userInstall(userConfig))
				if _, err := os.Stat(m.log + ".policy"); !os.IsNotExist(err) {
					t.Error("checked sudo for a user service")
				}
			})
		}
	})
}

func TestLinuxSystemStaysSystem(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for _, role := range []string{"node", "server"} {
			t.Run(role, func(t *testing.T) {
				m := newMachine(t, shell, "Linux", "amd64")
				m.env = append(m.env, "TEST_SUDO=install-denied")
				cfg := "/etc/vlan/" + role + ".json"
				m.write(cfg, "existing system configuration")
				out, ok := m.run("restore-" + role)
				if ok || strings.Contains(out, "userspace") {
					t.Fatal(out)
				}
				m.wantCalls(out, callVersion, callInstall(role, cfg)[0])
			})
		}
	})
}

// TestOneChecksumTool covers systems that have only one of the two.
func TestOneChecksumTool(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for _, tool := range []string{"sha256sum", "shasum"} {
			t.Run(tool, func(t *testing.T) {
				m := newMachine(t, shell, "Linux", "x86_64")
				if _, err := os.Stat(filepath.Join(m.bin, tool)); err != nil {
					t.Skip("this machine lacks " + tool)
				}
				other := map[string]string{"sha256sum": "shasum", "shasum": "sha256sum"}[tool]
				if err := os.Remove(filepath.Join(m.bin, other)); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				if out, ok := m.run(join); !ok {
					t.Errorf("failed:\n%s", out)
				}
			})
		}
	})
}

func TestWithoutServer(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		m := newMachine(t, shell, "Linux", "x86_64")
		out, ok := m.run()
		if ok || !strings.Contains(out, "install.sh | sh -s -- SERVER-KEY@ADDRESS") || !strings.Contains(out, "nothing was changed") {
			t.Errorf("ok %v, output:\n%s", ok, out)
		}
		m.wantCalls(out)
		if len(m.requests) > 0 {
			t.Errorf("downloaded %q", m.requests)
		}
	})
}

func TestUpdate(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for _, test := range []struct {
			name, system, dir string
			roles             []string // in the expected order
		}{
			{"node", "Linux", "/etc/vlan", []string{"node"}},
			{"server", "Linux", "/etc/vlan", []string{"server"}},
			{"both", "Linux", "/etc/vlan", []string{"server", "node"}},
			{"mac", "Darwin", macDir, []string{"node"}},
		} {
			t.Run(test.name, func(t *testing.T) {
				m := newMachine(t, shell, test.system, "arm64")
				m.join = join // has to be ignored
				if test.system == "Linux" {
					// Both configurations remain even if one role was removed.
					m.write("/etc/vlan/node.json", "saved")
					m.write("/etc/vlan/server.json", "saved")
				}
				want := []string{callVersion}
				for _, role := range test.roles {
					if test.system == "Darwin" {
						m.write("/Library/LaunchDaemons/io.github.zephyr-zdz.vlan.plist", "")
					} else if role == "server" {
						m.write("/etc/systemd/system/vlan-server.service", "")
					} else {
						m.write("/etc/systemd/system/vlan.service", "")
					}
					m.write(test.dir+"/"+role+".json", "installed")
					m.write(test.dir+"/"+role+".key", "identity")
					want = append(want, callInstall(role, test.dir+"/"+role+".json")...)
				}
				out, ok := m.run()
				if !ok {
					t.Error("failed")
				}
				m.wantCalls(out, want...)
				for _, role := range test.roles {
					for suffix, content := range map[string]string{".json": "installed", ".key": "identity"} {
						if data, err := os.ReadFile(m.root + test.dir + "/" + role + suffix); err != nil || string(data) != content {
							t.Errorf("%s%s changed: %q, %v", role, suffix, data, err)
						}
					}
				}
				if out, ok := m.run(join); !ok || !strings.Contains(out, "argument is not used") {
					t.Errorf("with an argument: ok %v, output:\n%s", ok, out)
				}
			})
		}
	})
}

func TestRestore(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for _, role := range []string{"node", "server"} {
			m := newMachine(t, shell, "Linux", "amd64")
			path := "/etc/vlan/" + role + ".json"
			m.write(path, "saved")
			if out, ok := m.run(); ok || len(m.requests) != 0 || !strings.Contains(out, "restore-"+role) {
				t.Fatalf("unexpected update: %s", out)
			}
			out, ok := m.run("restore-" + role)
			if !ok {
				t.Fatal(out)
			}
			m.wantCalls(out, append([]string{callVersion}, callInstall(role, path)...)...)
		}
	})
}

// TestRefusal covers everything that must end before the program runs.
func TestRefusal(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for _, test := range []struct {
			name    string
			prepare func(m *machine)
			want    string
		}{
			{"wrong checksum", func(m *machine) { m.files["vlan-linux-amd64"] += "# changed\n" }, "checksum of vlan-linux-amd64 is wrong"},
			{"no checksum", func(m *machine) {
				m.files["SHA256SUMS"] = strings.ReplaceAll(m.files["SHA256SUMS"], "linux-amd64", "linux-amd64.old")
			}, "has no entry"},
			{"two checksums", func(m *machine) { m.files["SHA256SUMS"] += "0000  vlan-linux-amd64\n" }, "is wrong"},
			{"empty checksums", func(m *machine) { m.files["SHA256SUMS"] = "" }, "has no entry"},
			{"no checksum file", func(m *machine) { delete(m.files, "SHA256SUMS") }, "cannot download"},
			{"no program", func(m *machine) { delete(m.files, "vlan-linux-amd64") }, "cannot download"},
			{"other system", func(m *machine) { m.tool("uname", "echo FreeBSD") }, "FreeBSD is not supported"},
			{"other processor", func(m *machine) { m.tool("uname", `[ $1 = -s ] && echo Linux || echo riscv64`) }, "riscv64 is not supported"},
			{"no systemctl", func(m *machine) { m.tool("id", "echo 0"); os.Remove(m.bin + "/systemctl") }, "runs systemd"},
			{"systemd not running", func(m *machine) { m.tool("id", "echo 0"); os.RemoveAll(m.root + "/run") }, "runs systemd"},
			{"no sudo for server", func(m *machine) {
				m.write("/etc/systemd/system/vlan-server.service", "")
				m.write("/etc/vlan/server.json", "saved")
				os.Remove(m.bin + "/sudo")
			}, "run this as root"},
			{"both nodes", func(m *machine) {
				m.write("/etc/systemd/system/vlan.service", "")
				m.write("/home/test user/.config/vlan/daemon", "")
				m.write(userConfig, "saved")
			}, "both user and system"},
			{"lost user config", func(m *machine) { m.write("/home/test user/.config/vlan/daemon", "") }, "missing"},
			{"orphaned user key", func(m *machine) { m.write("/home/test user/.config/vlan/node.key", "fixture") }, "missing"},
			{"orphaned system key", func(m *machine) { m.write("/etc/vlan/node.key", "fixture") }, "without a configuration"},
			{"no curl", func(m *machine) { os.Remove(m.bin + "/curl") }, "needs curl"},
			{"template", func(m *machine) { m.template = true }, "only the template"},
			{"closed directory", func(m *machine) {
				m.write("/etc/vlan/node.json", "installed")
				if err := os.Chmod(m.root+"/etc/vlan", 0); err != nil {
					m.t.Fatal(err)
				}
				m.t.Cleanup(func() { os.Chmod(m.root+"/etc/vlan", 0o755) })
				if os.Geteuid() == 0 {
					m.t.Skip("root can look into every directory")
				}
			}, "only root can look into"},
		} {
			t.Run(test.name, func(t *testing.T) {
				m := newMachine(t, shell, "Linux", "x86_64")
				test.prepare(m)
				out, ok := m.run(join)
				if ok || !strings.Contains(out, test.want) {
					t.Errorf("ok %v, want %q in the output:\n%s", ok, test.want, out)
				}
				m.wantCalls(out)
			})
		}
	})
}

func TestJoinIPv6(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		m := newMachine(t, shell, "Linux", "x86_64")
		address := serverKey + "@[2001:db8::1]:47700"
		out, ok := m.run(address)
		if !ok {
			t.Fatal(out)
		}
		init := strings.Replace(callInit, join, address, 1)
		m.wantCalls(out, append([]string{callVersion, init}, callInstall("node", "TMP/node.json")...)...)
	})
}

func TestArgumentIsNotEvaluated(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for _, args := range [][]string{
			{"$(touch pwned)@vps"},
			{"`touch pwned`@vps"},
			{"';touch pwned;'@vps"},
			{serverKey + "@vps;touch pwned"},
			{serverKey + "@vps\ntouch pwned"},
			{serverKey + "@vps -config x"},
			{serverKey + "@a b"},
			{serverKey + "@a\tb"},
			{serverKey + "@a\"b"},
			{serverKey + "@a'b"},
			{serverKey + "@a\rb"},
			{serverKey + "@*"},
			{"-config=x@vps"},
			{serverKey},
			{serverKey + "@"},
			{serverKey + "@a@b"},
			{join, "touch pwned"},
		} {
			m := newMachine(t, shell, "Linux", "x86_64")
			out, ok := m.run(args...)
			if ok || len(m.requests) != 0 {
				t.Errorf("accepted %q:\n%s", args, out)
			}
			m.wantCalls(out)
			if files, _ := os.ReadDir(m.root); len(files) != 1 { // only run
				t.Errorf("%q created files: %v", args, files)
			}
		}
	})
}

// TestFailure checks that no private key stays behind.
func TestFailure(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for step, want := range map[string]int{"version ": 1, "init node": 2, "service install": 4} {
			t.Run(step, func(t *testing.T) {
				m := newMachine(t, shell, "Linux", "x86_64")
				m.env = append(m.env, "TEST_FAIL="+step)
				out, ok := m.run(join)
				if ok || !strings.Contains(out, "failed on purpose") || !strings.Contains(out, "install.sh: ") {
					t.Errorf("ok %v, output:\n%s", ok, out)
				}
				if calls := m.calls(); len(calls) != want {
					t.Errorf("calls: %q", calls)
				}
			})
		}
	})
}

func TestInterrupt(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for _, signal := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
			m := newMachine(t, shell, "Linux", "x86_64")
			m.env = append(m.env, "TEST_HANG=service install")
			cmd := m.command(m.script(), join)
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			// Like Ctrl-C in a terminal, the signal reaches the whole group.
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(m.log + ".ready"); err == nil || time.Now().After(deadline) {
					break
				}
			}
			if keys, _ := filepath.Glob(m.tmp + "/*/node.key"); len(keys) != 1 {
				t.Errorf("found %d keys before the signal", len(keys))
			}
			if err := syscall.Kill(-cmd.Process.Pid, signal); err != nil {
				t.Error(err)
			}
			if err := cmd.Wait(); err == nil {
				t.Errorf("%v: succeeded:\n%s", signal, out.String())
			}
			m.checkClean()
		}
	})
}

// TestSlowDownloads covers servers that stop answering, for a while or for good.
func TestSlowDownloads(t *testing.T) {
	const program = "vlan-linux-amd64"
	hang := func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	for _, test := range []struct {
		name     string
		file     string
		failures int // of the first requests for the file
		fail     func(w http.ResponseWriter, r *http.Request)
		want     string // in the output, or empty if it works in the end
		requests int    // for the file
	}{
		{"no answer", "SHA256SUMS", 100, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, "took too long", 0},
		{"stalled program", program, 100, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000000")
			fmt.Fprint(w, "#!/bin/sh")
			hang(w, r)
		}, "took too long", 0},
		{"stalled once", program, 1, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000000")
			fmt.Fprint(w, "#!/bin/sh")
			hang(w, r)
		}, "", 2},
		{"busy once", "SHA256SUMS", 1, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }, "", 2},
		{"missing", program, 100, http.NotFound, "cannot download", 1},
		{"partial", program, 100, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000000")
			fmt.Fprint(w, "#!/bin/sh") // and then the connection ends
		}, "cannot download", 4},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t, "/bin/sh", "Linux", "x86_64")
			m.fast = true
			var requests atomic.Int32
			m.special = func(name string, w http.ResponseWriter, r *http.Request) bool {
				if name != test.file || int(requests.Add(1)) > test.failures {
					return false
				}
				test.fail(w, r)
				return true
			}
			began := time.Now()
			out, ok := m.run(join)
			if took := time.Since(began); took > 20*time.Second {
				t.Errorf("it took %v", took)
			}
			if ok != (test.want == "") || !strings.Contains(out, test.want) {
				t.Errorf("ok %v, want %q in the output:\n%s", ok, test.want, out)
			}
			if n := int(requests.Load()); test.requests > 0 && n != test.requests {
				t.Errorf("%d requests, want %d", n, test.requests)
			}
			if !ok {
				m.wantCalls(out) // nothing may run after a failed download
			}
		})
	}
}

// TestTruncated cuts the download off at many places, and at every place in the
// last lines, where the call is.
func TestTruncated(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		m := newMachine(t, shell, "Linux", "x86_64")
		m.join = join
		script := strings.TrimRight(m.script(), "\n")
		step := 101
		if os.Getenv("VLAN_EVERY_LENGTH") != "" {
			step = 1
		}
		for n := 0; n < len(script); n++ {
			if n%step != 0 && n < len(script)-60 {
				continue
			}
			out, _ := m.command(script[:n]).Output() // without the complaint about the syntax
			if len(out) > 0 || len(m.requests) > 0 || len(m.calls()) > 0 {
				t.Fatalf("the first %d bytes do something: %q, %q, %s", n, m.requests, m.calls(), out)
			}
			m.checkClean()
		}
		if out, err := m.command(script).CombinedOutput(); err != nil || len(m.calls()) == 0 {
			t.Errorf("the whole script does not work: %v\n%s", err, out)
		}
	})
}

func TestFormula(t *testing.T) {
	data, err := os.ReadFile("formula.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	sums := ""
	for i, name := range []string{"vlan-darwin-amd64", "vlan-darwin-arm64", "vlan-linux-amd64", "vlan-linux-arm64", "vlan-ui-darwin-amd64", "vlan-ui-darwin-arm64", "vlan-app-darwin.tar.gz"} {
		sums += fmt.Sprintf("%064x  %s\n", i+1, name)
	}
	for path, content := range map[string]string{"/scripts/formula.sh": string(data), "/dist/SHA256SUMS": sums, "/dist/SHA256SUMS.sig": "signature"} {
		if err := os.MkdirAll(filepath.Dir(dir+path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	eachShell(t, func(t *testing.T, shell string) {
		out, err := exec.Command(shell, dir+"/scripts/formula.sh", "v1.2.3").Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"version \"1.2.3\"\n",
			"/download/v1.2.3/vlan-linux-arm64\"\n      sha256 \"" + fmt.Sprintf("%064x", 4) + "\"\n",
			"/download/v1.2.3/vlan-ui-darwin-arm64\"\n        sha256 \"" + fmt.Sprintf("%064x", 6) + "\"\n",
			"/download/v1.2.3/SHA256SUMS\"\n    sha256 \"" + fmt.Sprintf("%x", sha256.Sum256([]byte(sums))) + "\"\n",
			"/download/v1.2.3/SHA256SUMS.sig\"\n    sha256 \"" + fmt.Sprintf("%x", sha256.Sum256([]byte("signature"))) + "\"\n",
			"/download/v1.2.3/vlan-app-darwin.tar.gz\"\n      sha256 \"" + fmt.Sprintf("%064x", 7) + "\"\n",
			"#{bin}/vlan version",
		} {
			if !strings.Contains(string(out), want) {
				t.Errorf("the formula lacks %q:\n%s", want, out)
			}
		}
		for _, args := range [][]string{nil, {"1.2.3"}, {"v1.2"}, {"v1.2.3\"; system \"x"}} {
			if out, err := exec.Command(shell, append([]string{dir + "/scripts/formula.sh"}, args...)...).Output(); err == nil || len(out) > 0 {
				t.Errorf("%q: %v, %s", args, err, out)
			}
		}
	})
	if err := os.Rename(dir+"/dist/SHA256SUMS.sig", dir+"/signature"); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/sh", dir+"/scripts/formula.sh", "v1.2.3").Output(); err == nil || len(out) > 0 {
		t.Errorf("without a signature: %v, %s", err, out)
	}
	if err := os.Rename(dir+"/signature", dir+"/dist/SHA256SUMS.sig"); err != nil {
		t.Fatal(err)
	}
	// A missing program must not leave an empty checksum behind.
	if err := os.WriteFile(dir+"/dist/SHA256SUMS", []byte(strings.Replace(sums, "vlan-linux-arm64", "other", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/sh", dir+"/scripts/formula.sh", "v1.2.3").Output(); err == nil || len(out) > 0 {
		t.Errorf("without a checksum: %v, %s", err, out)
	}
}

// TestPowerShell checks the installer for Windows as far as that works elsewhere.
func TestPowerShell(t *testing.T) {
	data, err := os.ReadFile("install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	// Windows PowerShell would misread anything else, as the download has no encoding.
	if i := bytes.IndexFunc(data, func(r rune) bool { return r > 126 || r < 32 && r != '\n' }); i >= 0 {
		t.Errorf("byte %d is not plain ASCII", i)
	}
	shell, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("there is no PowerShell to check the syntax")
	}
	out, err := exec.Command(shell, "-NoProfile", "-Command", "[void][scriptblock]::Create((Get-Content -Raw install.ps1))").CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Errorf("%v: %s", err, out)
	}
}

// TestPublishArguments runs a copy outside of any repository, so that it cannot
// build anything even if it accepts an argument.
func TestPublishArguments(t *testing.T) {
	data, err := os.ReadFile("publish.sh")
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://host.tailnet.ts.net/vlan"
	eachShell(t, func(t *testing.T, shell string) {
		dir := t.TempDir()
		if err := os.Mkdir(dir+"/scripts", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/scripts/publish.sh", data, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			args []string
			want string // in the output
		}{
			{[]string{url}, "not a git repository"},
			{[]string{url + "/"}, "not a git repository"},
			{[]string{"http://127.0.0.1:8000"}, "not a git repository"},
			{[]string{url, join}, "not a git repository"},
			{[]string{url, serverKey + "@203.0.113.7"}, "not a git repository"},
			{[]string{url, serverKey + "@2001:db8::1"}, "not a git repository"},
			{[]string{url, serverKey + "@[::1]:47700"}, "not a git repository"},
			{nil, "usage"},
			{[]string{url, join, "x"}, "usage"},
			{[]string{""}, "base URL"},
			{[]string{"ftp://host/vlan"}, "base URL"},
			{[]string{"https://host/$(touch pwned)"}, "base URL"},
			{[]string{"https://host/'"}, "base URL"},
			{[]string{"https://host/a|b"}, "base URL"},
			{[]string{"https://host/../x"}, "base URL"},
			{[]string{"https://user@host/x"}, "base URL"},
			{[]string{url + "\n" + url}, "base URL"},
			{[]string{url, ""}, "SERVER-KEY@ADDRESS"},
			{[]string{url, "short=@vps"}, "SERVER-KEY@ADDRESS"},
			{[]string{url, serverKey + "@"}, "SERVER-KEY@ADDRESS"},
			{[]string{url, serverKey + "@vps:port"}, "SERVER-KEY@ADDRESS"},
			{[]string{url, serverKey + "@vps'; touch pwned"}, "SERVER-KEY@ADDRESS"},
			{[]string{url, join + "\n" + join}, "SERVER-KEY@ADDRESS"},
		} {
			cmd := exec.Command(shell, append([]string{dir + "/scripts/publish.sh"}, test.args...)...)
			cmd.Dir = dir
			// The directory for temporary files could be inside a repository.
			cmd.Env = append(os.Environ(), "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir), "LC_ALL=C")
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), test.want) {
				t.Errorf("%q: %v, want %q in the output:\n%s", test.args, err, test.want, out)
			}
			if files, _ := os.ReadDir(dir); len(files) != 1 {
				t.Errorf("%q created files: %v", test.args, files)
			}
		}
	})
}

// Both privileged commands need the same Homebrew path, including on the first
// install when sudo may have no vlan in its search path.
func TestFormulaCommands(t *testing.T) {
	data, err := os.ReadFile("formula.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"service install", "update"} {
		if !strings.Contains(string(data), "sudo #{command} "+action) {
			t.Errorf("formula must use the platform-specific command for %s", action)
		}
	}
}
