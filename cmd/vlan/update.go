package main

import (
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/release"
	"github.com/zephyr-zdz/vlan/internal/service"
)

// updateURL is where the published files are. scripts/publish.sh sets it.
var updateURL string

const (
	updateTimeout = 10 * time.Minute
	maxProgram    = 200 << 20
	dateFormat    = "2006-01-02 15:04 UTC"
)

// updater replaces the installed program. Tests replace its parts.
type updater struct {
	url       string
	homebrew  string       // directory with the programs of Homebrew, to take these instead
	keys      release.Keys // that may sign a version
	platform  string       // as in the names of the published files
	byUser    bool         // the service belongs to the user who runs this
	program   string       // the installed one
	ui        string       // where the graphical front end belongs, if this machine should have it
	roles     []service.Role
	builtAt   func(program string) time.Time
	versionOf func(program string) string
	state     string // file that lists the roles which an update has not finished
	previous  string // where the program that worked before stays until then
	// install lets the new program install itself for a role.
	install func(ctx context.Context, program string, role service.Role) error
}

func updateCommand(flags *flag.FlagSet) runner {
	check := flags.Bool("check", false, "only say whether there is a new version")
	return func(ctx context.Context, _ []string, out io.Writer) error {
		homebrew := ""
		if service.Homebrew() != "" {
			self, err := os.Executable()
			if err == nil {
				self, err = filepath.EvalSymlinks(self)
			}
			if err != nil {
				return err
			}
			homebrew = filepath.Dir(self)
		}
		if updateURL == "" && homebrew == "" {
			return errors.New("this program was not published, but built from source, so it does not know\n" +
				"where new versions are. Install the new one with: vlan service install")
		}
		keys, err := release.Trusted()
		if err != nil {
			return err
		}
		u := updater{
			url: updateURL, homebrew: homebrew, keys: keys, platform: runtime.GOOS + "-" + runtime.GOARCH, program: service.Program(), builtAt: builtAt, versionOf: fileVersion, byUser: service.ByUser(),
			state: service.UpdateState(), previous: service.PreviousProgram(),
			install: func(ctx context.Context, program string, role service.Role) error {
				args := []string{"service", "install", string(role), "-config", service.ConfigFile(role)}
				if service.ByUser() {
					args = append(args, "-user")
				}
				cmd := exec.CommandContext(ctx, program, args...)
				cmd.Stdout, cmd.Stderr = out, os.Stderr
				return cmd.Run()
			},
		}
		// The server comes first, because the node needs it to connect.
		for _, role := range []service.Role{service.Server, service.Node} {
			// A server on the same machine belongs to root and has a program of its own.
			if service.Installed(role) && (role == service.Node || !u.byUser) {
				u.roles = append(u.roles, role)
			}
		}
		if service.Installed(service.Node) {
			u.ui = service.UI()
		}
		if u.roles == nil {
			return errors.New("no service is installed on this machine; install one with: vlan service install")
		}
		if !*check && !u.byUser && !service.Administrator() {
			if runtime.GOOS == "windows" {
				return errors.New("updating needs a terminal that runs as administrator")
			}
			return errors.New("updating needs root rights: " + service.UpdateCommand())
		}
		return u.run(ctx, *check, out)
	}
}

func (u updater) run(ctx context.Context, check bool, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()
	extension := ""
	if strings.HasPrefix(u.platform, "windows-") {
		extension = ".exe"
	}
	name, ui := "vlan-"+u.platform+extension, "vlan-ui-"+u.platform+extension
	list, err := u.fetch(ctx, release.List, 1<<20)
	if err != nil {
		return err
	}
	signature, err := u.fetch(ctx, release.Signature, 1<<20)
	if err != nil {
		return err
	}
	_, want, err := u.keys.Open(list, signature)
	if err != nil {
		return fmt.Errorf("%w, so the published files may come from someone else; nothing was changed.\n"+
			"If a new version is being published right now, try again in a moment", err)
	}
	if want[name] == "" {
		return fmt.Errorf("there is no published program for %s; nothing was changed", u.platform)
	}
	installed, err := os.ReadFile(u.program)
	if err != nil {
		return err
	}
	newest := release.Checksum(installed) == want[name]
	// The roles share the program. So if the last update did not get to all of them, one
	// may still run an old version although the program is new.
	unfinished, err := u.unfinished()
	if err != nil {
		return err
	}
	roles := u.roles
	if newest && len(unfinished) > 0 {
		newest, roles = false, unfinished
		if check {
			fmt.Fprintf(out, "The last update was interrupted before the %s was done. Finish it with: vlan update\n", unfinished[0])
			return nil
		}
		fmt.Fprintln(out, "Finishing the last update, which was interrupted.")
	}
	files := []string{name}
	if u.ui != "" && want[ui] != "" { // not published for every platform
		present, err := os.ReadFile(u.ui)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if release.Checksum(present) != want[ui] {
			files = append(files, ui)
		}
	}
	if newest && len(files) == 1 {
		if u.homebrew != "" {
			fmt.Fprintf(out, "The service runs the version that Homebrew has installed, %s.\n"+
				"To get a newer one, if there is any, run first: brew upgrade vlan\n", u.versionOf(u.program))
			return nil
		}
		fmt.Fprintln(out, "This is the newest version.")
		return nil
	}
	if newest && check {
		fmt.Fprintln(out, "This is the newest version, but its graphical front end vlan-ui is not installed.\n"+
			"An update adds it.")
		return nil
	}

	// Other users may not change the program before it runs.
	dir, err := os.MkdirTemp("", "vlan-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "vlan"+extension)
	targets := map[string]string{name: file, ui: filepath.Join(dir, "vlan-ui"+extension)}
	for _, name := range files {
		if u.homebrew != "" {
			fmt.Fprintf(out, "Taking %s from Homebrew\n", filepath.Base(targets[name]))
		} else {
			fmt.Fprintf(out, "Downloading %s from %s\n", name, u.url)
		}
		program, err := u.fetch(ctx, name, maxProgram)
		if err != nil {
			return err
		}
		if release.Checksum(program) != want[name] {
			return fmt.Errorf("the checksum of %s is wrong; nothing was changed.\n"+
				"If a new version is being published right now, try again in a moment", name)
		}
		if err := os.WriteFile(targets[name], program, 0o700); err != nil {
			return err
		}
	}
	from, to := u.builtAt(u.program), u.builtAt(file)
	describe := func(program string, built time.Time) string {
		return strings.TrimSpace(u.versionOf(program) + " of " + built.UTC().Format(dateFormat))
	}
	installedOne, published := describe(u.program, from), describe(file, to)
	if to.Before(from) && u.homebrew != "" {
		fmt.Fprintf(out, "The installed version, %s, is newer than the one of Homebrew, %s.\nNothing was changed. To update Homebrew's, run: brew upgrade vlan\n", installedOne, published)
		return nil
	}
	if to.Before(from) {
		fmt.Fprintf(out, "The installed version, %s, is newer than the published one, %s.\nNothing was changed.\n", installedOne, published)
		return nil
	}
	if check {
		fmt.Fprintf(out, "There is a new version, %s. The installed one is %s.\n", published, installedOne)
		return nil
	}
	// On Windows the program needs a library, which has to be beside it.
	const library = "wintun.dll"
	if data, err := os.ReadFile(filepath.Join(filepath.Dir(u.program), library)); err == nil {
		if err := os.WriteFile(filepath.Join(dir, library), data, 0o600); err != nil {
			return err
		}
	}
	if len(unfinished) == 0 { // otherwise it is there already, or never existed
		if err := service.WriteFile(u.previous, installed, 0o755); err != nil {
			return err
		}
	}
	for i, role := range roles {
		if err := u.note(roles[i:]); err != nil {
			return err
		}
		fmt.Fprintf(out, "Updating the %s.\n", role)
		if err := u.install(ctx, file, role); err != nil {
			return fmt.Errorf("updating the %s failed: %w\n%s", role, err, u.recovery(role))
		}
	}
	return errors.Join(remove(u.state), remove(u.previous))
}

// unfinished returns the installed roles that the last update did not complete.
func (u updater) unfinished() ([]service.Role, error) {
	data, err := os.ReadFile(u.state)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var noted []service.Role
	if json.Unmarshal(data, &noted) != nil {
		return u.roles, nil // doing too much is harmless
	}
	return slices.DeleteFunc(slices.Clone(u.roles), func(r service.Role) bool { return !slices.Contains(noted, r) }), nil
}

func (u updater) note(roles []service.Role) error {
	data, err := json.Marshal(roles)
	if err != nil {
		return err
	}
	return service.WriteFile(u.state, data, 0o644)
}

// recovery says what to do after an update has failed.
func (u updater) recovery(role service.Role) string {
	prefix, back := "sudo ", "sudo "
	if strings.HasPrefix(u.platform, "windows-") {
		prefix, back = "", "& "
	}
	option := ""
	if u.byUser {
		prefix, back, option = "", "", " -user"
	}
	text := "To try again, run: " + prefix + "vlan update"
	if u.homebrew != "" && strings.HasPrefix(u.platform, "linux-") { // sudo does not find it
		text = "To try again, run: " + prefix + filepath.Join(u.homebrew, "vlan") + " update"
	}
	if exists(u.previous) {
		text += fmt.Sprintf("\nTo go back to the version before, run:\n\n  %s'%s' service install %s -config '%s'%s\n",
			back, u.previous, role, service.ConfigFile(role), option)
	}
	return text
}

func remove(file string) error {
	if err := os.Remove(file); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// builtAt returns the time of the commit that a program was built from, or the zero
// time if that is unknown.
func builtAt(program string) time.Time {
	info, err := buildinfo.ReadFile(program)
	if err != nil {
		return time.Time{}
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.time" {
			t, _ := time.Parse(time.RFC3339, s.Value)
			return t
		}
	}
	return time.Time{}
}

func fileVersion(program string) string {
	info, err := buildinfo.ReadFile(program)
	if err != nil {
		return ""
	}
	return versionOf(info)
}

// fromHomebrew returns what fetch does, but from the files that Homebrew has installed. The
// signed list is among them, so they pass the same checks as a download.
func (u updater) fromHomebrew(name string) ([]byte, error) {
	files := map[string]string{
		"vlan-" + u.platform: "vlan", "vlan-ui-" + u.platform: "vlan-ui",
		release.List: "../share/vlan/" + release.List, release.Signature: "../share/vlan/" + release.Signature,
	}
	data, err := os.ReadFile(filepath.Join(u.homebrew, files[name]))
	if err != nil {
		return nil, fmt.Errorf("cannot read what Homebrew has installed; nothing was changed: %w", err)
	}
	return data, nil
}

// fetch downloads a published file. A redirect may not lead from https to http.
func (u updater) fetch(ctx context.Context, name string, limit int64) ([]byte, error) {
	if u.homebrew != "" {
		return u.fromHomebrew(name)
	}
	client := http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if r.URL.Scheme != via[0].URL.Scheme {
			return fmt.Errorf("refused a redirect to %s", r.URL.Scheme)
		}
		return nil
	}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.url+"/"+name, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("cannot download %s; nothing was changed: %w", name, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cannot download %s; nothing was changed: %s", request.URL, response.Status)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("cannot download %s; nothing was changed: %w", name, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is too large; nothing was changed", request.URL)
	}
	return data, nil
}
