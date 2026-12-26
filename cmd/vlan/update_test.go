package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/service"
)

func TestUpdate(t *testing.T) {
	const old, latest = "old program", "new program"
	good := map[string]string{
		"SHA256SUMS": checksum([]byte("x")) + "  vlan-linux-arm64\n" + checksum([]byte(latest)) + "  vlan-linux-amd64\n" +
			checksum([]byte(latest)) + "  vlan-windows-amd64.exe\n",
		"vlan-linux-amd64": latest, "vlan-windows-amd64.exe": latest,
	}
	with := func(name, content string) map[string]string {
		files := map[string]string{}
		for k, v := range good {
			files[k] = v
		}
		files[name] = content
		return files
	}
	// The front end is published for some platforms only.
	const ui = "front end"
	withUI := with("vlan-ui-linux-amd64", ui)
	withUI["SHA256SUMS"] += checksum([]byte(ui)) + "  vlan-ui-linux-amd64\n"
	brokenUI := with("vlan-ui-linux-amd64", "other")
	brokenUI["SHA256SUMS"] = withUI["SHA256SUMS"]
	both := []service.Role{service.Server, service.Node}
	for name, test := range map[string]struct {
		installed string
		ui        string // installed; "-" if this machine should not have it
		files     map[string]string
		platform  string
		age       time.Duration // how much older the published program is
		check     bool
		fail      service.Role
		calls     string // roles that were installed
		want      string // in the output or the error
		ok        bool
	}{
		"new version":           {installed: old, files: good, calls: "server node", want: "Updating the node", ok: true},
		"Windows":               {installed: old, files: good, platform: "windows-amd64", calls: "server node", want: "vlan-windows-amd64.exe", ok: true},
		"newest":                {installed: latest, files: good, want: "newest version", ok: true},
		"only check":            {installed: old, files: good, check: true, want: "There is a new version", ok: true},
		"check newest":          {installed: latest, files: good, check: true, want: "newest version", ok: true},
		"older":                 {installed: old, files: good, age: time.Hour, want: "Nothing was changed", ok: true},
		"check older":           {installed: old, files: good, age: time.Hour, check: true, want: "Nothing was changed", ok: true},
		"server fails":          {installed: old, files: good, fail: service.Server, calls: "server", want: "updating the server failed"},
		"wrong checksum":        {installed: old, files: with("vlan-linux-amd64", "other"), want: "checksum"},
		"no program":            {installed: old, files: with("vlan-linux-amd64", ""), want: "404"},
		"no checksums":          {installed: old, files: with("SHA256SUMS", ""), want: "404"},
		"other platform":        {installed: old, files: good, platform: "plan9-amd64", want: "no published program"},
		"with front end":        {installed: old, ui: "old", files: withUI, calls: "server node", want: "Downloading vlan-ui-linux-amd64", ok: true},
		"only front end":        {installed: latest, files: withUI, calls: "server node", want: "Downloading vlan-ui-linux-amd64", ok: true},
		"check front end":       {installed: latest, files: withUI, check: true, want: "An update adds it", ok: true},
		"all newest":            {installed: latest, ui: ui, files: withUI, want: "newest version.", ok: true},
		"no front end wanted":   {installed: latest, ui: "-", files: withUI, want: "newest version.", ok: true},
		"wrong checksum of end": {installed: old, files: brokenUI, want: "checksum of vlan-ui-linux-amd64"},
		"changes to http":       {installed: old, files: with("SHA256SUMS", "redirect"), want: "refused a redirect"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch content := test.files[strings.TrimPrefix(r.URL.Path, "/x/")]; content {
				case "":
					http.NotFound(w, r)
				case "redirect":
					http.Redirect(w, r, "https://127.0.0.1:1/", http.StatusFound)
				default:
					_, _ = w.Write([]byte(content))
				}
			}))
			defer server.Close()
			dir, temp := t.TempDir(), t.TempDir()
			t.Setenv("TMPDIR", temp)
			t.Setenv("TMP", temp)
			for file, content := range map[string]string{"vlan": test.installed, "wintun.dll": "library"} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			uiFile := filepath.Join(dir, "vlan-ui")
			if test.ui == "-" {
				uiFile = ""
			} else if test.ui != "" {
				if err := os.WriteFile(uiFile, []byte(test.ui), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			u := updater{
				url: server.URL + "/x", platform: test.platform, program: filepath.Join(dir, "vlan"), ui: uiFile, roles: both,
				builtAt: func(program string) time.Time {
					if program == filepath.Join(dir, "vlan") {
						return time.Unix(1e9, 0)
					}
					return time.Unix(1e9, 0).Add(-test.age)
				},
				versionOf: func(string) string { return "v1.2.3" },
				install: func(_ context.Context, program string, role service.Role) error {
					calls = append(calls, string(role))
					data, err := os.ReadFile(program)
					library, libraryErr := os.ReadFile(filepath.Join(filepath.Dir(program), "wintun.dll"))
					if err != nil || libraryErr != nil || string(data) != latest || string(library) != "library" {
						t.Errorf("%s: %q, %v, %q, %v", program, data, err, library, libraryErr)
					}
					_, uiErr := os.Stat(filepath.Join(filepath.Dir(program), "vlan-ui"))
					if wanted := test.files["vlan-ui-linux-amd64"] != ""; (uiErr == nil) != wanted {
						t.Errorf("the front end is beside the program: %v", uiErr == nil)
					}
					if role == test.fail {
						return errors.New("on purpose")
					}
					return nil
				},
			}
			if u.platform == "" {
				u.platform = "linux-amd64"
			}
			var out bytes.Buffer
			err := u.run(t.Context(), test.check, &out)
			if err != nil {
				out.WriteString(err.Error())
			}
			if (err == nil) != test.ok || !strings.Contains(out.String(), test.want) || strings.Join(calls, " ") != test.calls {
				t.Errorf("installed %q, error %v, output:\n%s", calls, err, &out)
			}
			if left, _ := os.ReadDir(temp); len(left) != 0 {
				t.Errorf("files remain: %v", left)
			}
		})
	}
}

func TestUpdateOfOwnBuild(t *testing.T) {
	if _, err := cli(t, "update"); !strings.Contains(err, "built from source") {
		t.Errorf("got %q", err)
	}
}
