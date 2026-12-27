// Package scripts tests the installer with a local web server and a fake vlan. Nothing is
// installed.
package scripts

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// fakeVlan logs how it was called.
const fakeVlan = `package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	file, err := os.OpenFile(os.Getenv("TEST_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	fmt.Fprintln(file, strings.Join(os.Args[1:], " "))
	file.Close()
}
`

// TestPowerShellUpdate updates a device that is set up already, in directories of the
// test. The installer insists on administrator rights, so the test needs them too.
func TestPowerShellUpdate(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("this needs administrator rights")
	}
	source, program := filepath.Join(t.TempDir(), "main.go"), filepath.Join(t.TempDir(), "vlan.exe")
	if err := os.WriteFile(source, []byte(fakeVlan), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", program, source).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	vlan, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	template, err := os.ReadFile("install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	name := "vlan-windows-" + runtime.GOARCH + ".exe"
	stall := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(vlan)))
		_, _ = w.Write(vlan[:1000])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	for _, test := range []struct {
		name     string
		failures int32 // of the first requests for the program
		fail     http.HandlerFunc
		want     string // in the output, or empty if it works in the end
	}{
		{"success", 0, nil, ""},
		{"saved", 0, nil, "restore-node"},
		{"restore", 0, nil, ""},
		{"stalled", 100, stall, "it took too long"},
		{"stalled once", 1, stall, ""},
		{"partial", 100, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(len(vlan)))
			_, _ = w.Write(vlan[:1000]) // and then the connection ends
		}, "Cannot download"},
		{"missing", 100, http.NotFound, "status 404"},
		{"wrong checksum", 100, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "other") }, "checksum"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			installed, temp, log := filepath.Join(dir, "vlan"), filepath.Join(dir, "temp"), filepath.Join(dir, "log")
			for _, d := range []string{filepath.Join(installed, "config"), temp} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			// With the driver in place, nothing comes from the internet.
			for _, file := range []string{filepath.Join(installed, "wintun.dll"), filepath.Join(installed, "config", "node.json")} {
				if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch file := strings.TrimPrefix(r.URL.Path, "/"); {
				case file == "SHA256SUMS":
					sum := sha256.Sum256(vlan)
					fmt.Fprintf(w, "%x  %s\n%x  %s\n", sum, name, sum, strings.Replace(name, "vlan-", "vlan-ui-", 1))
				case file == name && requests.Add(1) <= test.failures:
					test.fail(w, r)
				default:
					_, _ = w.Write(vlan)
				}
			}))
			defer server.Close()
			script := string(template)
			registered := "$true"
			if test.name == "saved" || test.name == "restore" {
				registered = "$false"
			}
			for _, v := range [][2]string{
				{`Test-Path -LiteralPath 'HKLM:\SYSTEM\CurrentControlSet\Services\vlan'`, registered},
				{"$BaseUrl = ''", "$BaseUrl = '" + server.URL + "'"}, {"$ProgramTime = 900", "$ProgramTime = 8"},
				{"$StallTime = 30", "$StallTime = 1"}, {"$RetryDelay = 2", "$RetryDelay = 1"},
			} {
				if strings.Count(script, v[0]) != 1 {
					t.Fatalf("install.ps1 needs %s exactly once", v[0])
				}
				script = strings.Replace(script, v[0], v[1], 1)
			}
			file := filepath.Join(dir, "install.ps1")
			if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", file)
			if test.name == "restore" {
				cmd.Args = append(cmd.Args, "restore-node")
			}
			cmd.Env = append(os.Environ(), "ProgramFiles="+dir, "ProgramW6432="+dir, "TEMP="+temp, "TMP="+temp, "TEST_LOG="+log)
			began := time.Now()
			out, err := cmd.CombinedOutput()
			if took := time.Since(began); took > time.Minute {
				t.Errorf("it took %v", took)
			}
			// PowerShell breaks long messages into lines.
			text := strings.Join(strings.Fields(string(out)), " ")
			if (err == nil) != (test.want == "") || !strings.Contains(text, test.want) {
				t.Errorf("%v, want %q in the output:\n%s", err, test.want, out)
			}
			calls, _ := os.ReadFile(log) // missing if the program never ran
			if ran := strings.Contains(string(calls), "service install node -config"); ran != (test.want == "") {
				t.Errorf("calls:\n%s", calls)
			}
			if left, _ := os.ReadDir(temp); len(left) != 0 {
				t.Errorf("files remain: %v", left)
			}
		})
	}
}
