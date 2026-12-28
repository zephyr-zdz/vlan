package main

import (
	"bytes"
	"context"
	"crypto/mldsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/release"
	"github.com/zephyr-zdz/vlan/internal/service"
)

// signer returns keys that an updater trusts, and a function that signs a list with them.
func signer(t *testing.T) (release.Keys, func(list string) string) {
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	return release.Keys{"test": key.PublicKey()}, func(list string) string {
		signature, err := release.Sign(key, []byte(list))
		if err != nil {
			t.Error(err)
		}
		return string(signature)
	}
}

func TestRecoveryByUser(t *testing.T) {
	previous := filepath.Join(t.TempDir(), "vlan-previous")
	if err := os.WriteFile(previous, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	u := updater{platform: "linux-amd64", previous: previous, byUser: true}
	if text := u.recovery(service.Node); strings.Contains(text, "sudo") || !strings.Contains(text, " -user\n") {
		t.Errorf("without root rights: %s", text)
	}
	u.byUser = false
	if text := u.recovery(service.Node); !strings.Contains(text, "sudo vlan update") || strings.Contains(text, "-user") {
		t.Errorf("with root rights: %s", text)
	}
}

func TestUpdate(t *testing.T) {
	keys, sign := signer(t)
	_, signOther := signer(t)
	at := time.Unix(1e9, 0)
	const old = "old program"
	latest := updateProgram("vlan", "linux-amd64", "v0.12.0", at)
	windows := updateProgram("vlan", "windows-amd64", "v0.12.0", at)
	good := map[string]string{
		"SHA256SUMS": release.Checksum([]byte("x")) + "  vlan-linux-arm64\n" + release.Checksum([]byte(latest)) + "  vlan-linux-amd64\n" +
			release.Checksum([]byte(windows)) + "  vlan-windows-amd64.exe\n",
		"vlan-linux-amd64": latest, "vlan-windows-amd64.exe": windows,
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
	ui := updateProgram("vlan-ui", "linux-amd64", "v0.12.0", at)
	withUI := with("vlan-ui-linux-amd64", ui)
	withUI["SHA256SUMS"] += release.Checksum([]byte(ui)) + "  vlan-ui-linux-amd64\n"
	brokenUI := with("vlan-ui-linux-amd64", "other")
	brokenUI["SHA256SUMS"] = withUI["SHA256SUMS"]
	for _, files := range []map[string]string{good, withUI, brokenUI} {
		files["SHA256SUMS.sig"] = sign(files["SHA256SUMS"])
	}
	ahead := updateProgram("vlan", "linux-amd64", "v0.13.0", at)
	aheadUI := updateProgram("vlan-ui", "linux-amd64", "v0.13.0", at)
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
		"equal time downgrade":  {installed: updateProgram("vlan", "linux-amd64", "v0.13.0", at), files: good, want: "Nothing was changed", ok: true},
		"later downgrade":       {installed: updateProgram("vlan", "linux-amd64", "v0.12.1", at.Add(-time.Hour)), files: good, want: "Nothing was changed", ok: true},
		"undated downgrade":     {installed: strings.Replace(updateProgram("vlan", "linux-amd64", "v0.13.0", at), "vcs.time", "xxx.time", 1), files: good, want: "Nothing was changed", ok: true},
		"newer pair":            {installed: ahead, ui: aheadUI, files: withUI, want: "Nothing was changed", ok: true},
		"check newer pair":      {installed: ahead, ui: aheadUI, files: withUI, check: true, want: "Nothing was changed", ok: true},
		"newer installed UI":    {installed: old, ui: updateProgram("vlan-ui", "linux-amd64", "v0.13.0", at), files: withUI, want: "older vlan-ui"},
		"numeric upgrade":       {installed: updateProgram("vlan", "linux-amd64", "v0.9.0", at), files: good, calls: "server node", want: "Updating the node", ok: true},
		"server fails":          {installed: old, files: good, fail: service.Server, calls: "server", want: "updating the server failed"},
		"wrong checksum":        {installed: old, files: with("vlan-linux-amd64", "other"), want: "checksum"},
		"no program":            {installed: old, files: with("vlan-linux-amd64", ""), want: "404"},
		"no checksums":          {installed: old, files: with("SHA256SUMS", ""), want: "404"},
		"not signed":            {installed: old, files: with("SHA256SUMS.sig", ""), want: "SHA256SUMS.sig; nothing was changed: 404"},
		"unknown key":           {installed: old, files: with("SHA256SUMS.sig", signOther(good["SHA256SUMS"])), want: "the signature is wrong"},
		"check unknown key":     {installed: old, files: with("SHA256SUMS.sig", signOther(good["SHA256SUMS"])), check: true, want: "the signature is wrong"},
		"newest, unknown key":   {installed: latest, files: with("SHA256SUMS.sig", signOther(good["SHA256SUMS"])), want: "the signature is wrong"},
		"changed list":          {installed: old, files: with("SHA256SUMS", good["SHA256SUMS"]+release.Checksum([]byte("other"))+"  vlan-linux-amd64\n"), want: "the signature is wrong"},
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
			if test.age != 0 {
				test.installed = updateProgram("vlan", "linux-amd64", "v0.11.0", at.Add(test.age))
			}
			target := latest
			if test.platform == "windows-amd64" {
				target = windows
			}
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
				url: server.URL + "/x", keys: keys, platform: test.platform, program: filepath.Join(dir, "vlan"), ui: uiFile, roles: both,
				state: filepath.Join(dir, "update.json"), previous: filepath.Join(dir, "vlan-previous"),
				install: func(_ context.Context, program string, role service.Role) error {
					calls = append(calls, string(role))
					data, err := os.ReadFile(program)
					library, libraryErr := os.ReadFile(filepath.Join(filepath.Dir(program), "wintun.dll"))
					if err != nil || libraryErr != nil || string(data) != target || string(library) != "library" {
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
			if _, err := os.Stat(u.state); (err == nil) != (test.fail != "") {
				t.Errorf("the update is noted as unfinished: %v", err == nil)
			}
			if len(calls) == 0 && (exists(u.previous) || exists(u.state)) {
				t.Fatal("modified recovery state without installation")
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

// The first role gets the new program, and then something goes wrong.
func TestUpdateIsFinishedLater(t *testing.T) {
	keys, sign := signer(t)
	files := map[string]string{}
	publish := func(program string) {
		files["/SHA256SUMS"] = release.Checksum([]byte(program)) + "  vlan-linux-amd64\n"
		files["/SHA256SUMS.sig"] = sign(files["/SHA256SUMS"])
		files["/vlan-linux-amd64"] = program
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(files[r.URL.Path]))
	}))
	defer server.Close()
	for name, test := range map[string]struct {
		interrupt bool   // instead of an error
		newer     bool   // another version is published before the second attempt
		calls     string // of the second attempt
	}{
		"error":         {calls: "node"},
		"interruption":  {interrupt: true, calls: "node"},
		"newer version": {newer: true, calls: "server node"},
	} {
		t.Run(name, func(t *testing.T) {
			at := time.Unix(1e9, 0)
			second := updateProgram("vlan", "linux-amd64", "v0.10.0", at)
			publish(second)
			dir := t.TempDir()
			read := func(name string) string {
				data, _ := os.ReadFile(filepath.Join(dir, name)) // empty if it does not exist
				return string(data)
			}
			var calls []string
			broken := true
			u := updater{
				url: server.URL, keys: keys, platform: "linux-amd64", program: filepath.Join(dir, "vlan"),
				state: filepath.Join(dir, "update.json"), previous: filepath.Join(dir, "vlan-previous"),
				roles: []service.Role{service.Server, service.Node},
				install: func(_ context.Context, program string, role service.Role) error {
					calls = append(calls, string(role))
					if role == service.Node && broken {
						if test.interrupt {
							panic("interrupted")
						}
						return errors.New("on purpose")
					}
					data, err := os.ReadFile(program)
					if err != nil {
						return err
					}
					return os.WriteFile(filepath.Join(dir, "vlan"), data, 0o700)
				},
			}
			if err := os.WriteFile(u.program, []byte("first"), 0o700); err != nil {
				t.Fatal(err)
			}
			run := func(check bool) (out string, err error) {
				calls = nil
				defer func() {
					if p := recover(); p != nil {
						err = errors.New("interrupted")
					}
				}()
				var buffer bytes.Buffer
				err = u.run(t.Context(), check, &buffer)
				return buffer.String(), err
			}
			_, err := run(false)
			if err == nil || !test.interrupt && (!strings.Contains(err.Error(), "sudo vlan update") || !strings.Contains(err.Error(), u.previous+"' service install node -config")) {
				t.Errorf("first attempt: %v", err)
			}
			if read("vlan") != second || read("vlan-previous") != "first" {
				t.Errorf("program %q, previous %q", read("vlan"), read("vlan-previous"))
			}
			want := second
			if test.newer {
				want = updateProgram("vlan", "linux-amd64", "v0.11.0", at)
				publish(want)
			} else if out, err := run(true); err != nil || !strings.Contains(out, "interrupted before the node") || calls != nil {
				t.Errorf("check: %q, %v, installed %q", out, err, calls)
			}
			// It does not work at once either. The program that worked must survive.
			if _, err := run(false); err == nil || read("vlan-previous") != "first" {
				t.Errorf("second attempt: %v, previous %q", err, read("vlan-previous"))
			}
			broken = false
			if test.newer {
				want = updateProgram("vlan", "linux-amd64", "v0.12.0", at)
				publish(want)
			}
			if out, err := run(false); err != nil || strings.Join(calls, " ") != test.calls {
				t.Errorf("third attempt: %q, %v, installed %q", out, err, calls)
			}
			if read("vlan") != want || exists(u.state) || exists(u.previous) {
				t.Errorf("program %q, left state %v and previous program %v", read("vlan"), exists(u.state), exists(u.previous))
			}
			if out, err := run(false); err != nil || !strings.Contains(out, "newest version") || calls != nil {
				t.Errorf("afterwards: %q, %v, installed %q", out, err, calls)
			}
		})
	}
}

// With Homebrew the service gets the programs that are installed there, and no download.
func TestUpdateFromHomebrew(t *testing.T) {
	keys, sign := signer(t)
	at := time.Unix(1e9, 0)
	latest := updateProgram("vlan", "darwin-arm64", "v0.12.0", at)
	uiProgram := updateProgram("vlan-ui", "darwin-arm64", "v0.12.0", at)
	ahead := updateProgram("vlan", "darwin-arm64", "v0.13.0", at)
	aheadUI := updateProgram("vlan-ui", "darwin-arm64", "v0.13.0", at)
	list := release.Checksum([]byte(latest)) + "  vlan-darwin-arm64\n" + release.Checksum([]byte(uiProgram)) + "  vlan-ui-darwin-arm64\n"
	for name, test := range map[string]struct {
		installed, ui string
		change        map[string]string // of the files of Homebrew
		age           time.Duration
		check         bool
		calls, want   string
	}{
		"new version":  {installed: "old", ui: "old", calls: "node", want: "Taking vlan-ui from Homebrew"},
		"newest":       {installed: latest, ui: uiProgram, want: "brew upgrade vlan"},
		"no front end": {installed: "old", calls: "node", want: "Taking vlan from Homebrew"},
		"not signed":   {installed: "old", change: map[string]string{"share/vlan/SHA256SUMS.sig": ""}, want: "the signature is wrong"},
		"other vlan":   {installed: "old", change: map[string]string{"bin/vlan": "other"}, want: "the checksum of vlan-darwin-arm64 is wrong"},
		"other ui":     {installed: "old", change: map[string]string{"bin/vlan-ui": "other"}, want: "the checksum of vlan-ui-darwin-arm64 is wrong"},
		"check":        {installed: "old", ui: "old", check: true, want: "There is a new version"},
		"newer pair":   {installed: ahead, ui: aheadUI, want: "brew upgrade vlan"},
		"check pair":   {installed: ahead, ui: aheadUI, check: true, want: "brew upgrade vlan"},
		"rollback":     {installed: updateProgram("vlan", "darwin-arm64", "v1.0.0", at.Add(-time.Hour)), ui: "old", want: "newer than the one of Homebrew"},
		"older":        {installed: "old", ui: "old", age: time.Hour, want: "newer than the one of Homebrew"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, brew := t.TempDir(), t.TempDir()
			if test.age != 0 {
				test.installed = updateProgram("vlan", "darwin-arm64", "v0.11.0", at.Add(test.age))
			}
			files := map[string]string{
				dir + "/vlan": test.installed, brew + "/bin/vlan": latest, brew + "/bin/vlan-ui": uiProgram,
				brew + "/share/vlan/SHA256SUMS": list, brew + "/share/vlan/SHA256SUMS.sig": sign(list),
			}
			if test.ui != "" {
				files[dir+"/vlan-ui"] = test.ui
			}
			for name, content := range test.change {
				files[brew+"/"+name] = content
			}
			for path, content := range files {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			u := updater{
				url: "http://127.0.0.1:1", homebrew: filepath.Join(brew, "bin"), keys: keys, platform: "darwin-arm64", program: filepath.Join(dir, "vlan"), ui: filepath.Join(dir, "vlan-ui"),
				roles: []service.Role{service.Node}, state: filepath.Join(dir, "update.json"), previous: filepath.Join(dir, "vlan-previous"),
				install: func(_ context.Context, program string, role service.Role) error {
					calls = append(calls, string(role))
					if strings.HasPrefix(program, brew) {
						t.Error("runs a program that an ordinary user can change")
					}
					data, _ := os.ReadFile(program)
					ui, _ := os.ReadFile(filepath.Join(filepath.Dir(program), "vlan-ui"))
					if string(data) != latest || string(ui) != uiProgram {
						t.Errorf("installs %q and %q", data, ui)
					}
					return nil
				},
			}
			var out bytes.Buffer
			err := u.run(t.Context(), test.check, &out)
			if err != nil {
				out.WriteString(err.Error())
			}
			if (err != nil) != (test.change != nil) || strings.Join(calls, " ") != test.calls || !strings.Contains(out.String(), test.want) {
				t.Errorf("installed %q, error %v, output:\n%s", calls, err, &out)
			}
		})
	}
}
