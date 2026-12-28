// Command verify-bundle checks a complete, local VLAN release without executing it.
package main

import (
	"crypto/sha256"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/release"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: verify-bundle VERSION DIRECTORY")
		os.Exit(2)
	}
	keys, err := release.Trusted()
	if err == nil {
		err = verifyBundle(os.Args[1], os.Args[2], keys)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "verify-bundle:", err)
		os.Exit(1)
	}
	fmt.Println("Verified complete bundle for", os.Args[1])
}

const app = "vlan-app-darwin.tar.gz"

type program struct{ command, goos, arch string }

type sourceCommit struct {
	revision string
	at       time.Time
}

// Mirror scripts/publish.sh. The list and its detached signature are separate.
func payloads() map[string]program {
	files := map[string]program{"LICENSES.txt": {}, "install.sh": {}, "install.ps1": {}, app: {}}
	for _, arch := range []string{"amd64", "arm64"} {
		for _, system := range []string{"darwin", "linux", "windows"} {
			for _, cmd := range []string{"vlan", "vlan-ui"} {
				if system == "linux" && cmd == "vlan-ui" {
					continue
				}
				name := cmd + "-" + system + "-" + arch
				if system == "windows" {
					name += ".exe"
				}
				files[name] = program{cmd, system, arch}
			}
		}
	}
	return files
}

var (
	versionPattern  = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	sumLine         = regexp.MustCompile(`^[0-9a-f]{64} [ *][a-zA-Z0-9.-]+$`)
	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func verifyBundle(version, dir string, keys release.Keys) error {
	if !versionPattern.MatchString(version) {
		return errors.New("expected a version like v0.12.0")
	}
	if dir == "" {
		return errors.New("missing bundle directory")
	}
	for _, component := range strings.Split(filepath.ToSlash(dir), "/") {
		if component == ".." {
			return errors.New("parent traversal in bundle directory")
		}
	}
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return errors.New("expected a local bundle directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	files := payloads()
	entries, err := root.Open(".")
	if err != nil {
		return err
	}
	defer entries.Close()
	names, err := entries.ReadDir(len(files) + 3)
	if err != nil && err != io.EOF {
		return err
	}
	if len(names) != len(files)+2 {
		return fmt.Errorf("expected exactly %d files", len(files)+2)
	}
	for _, entry := range names {
		name := entry.Name()
		if _, ok := files[name]; !ok && name != release.List && name != release.Signature {
			return errors.New("unexpected bundle entry")
		}
		stat, err := root.Lstat(name)
		if err != nil || !stat.Mode().IsRegular() || stat.Size() == 0 {
			return fmt.Errorf("%s: expected a nonempty regular file", name)
		}
		if (name == release.List || name == release.Signature) && stat.Size() > 64<<10 {
			return fmt.Errorf("%s is too large", name)
		}
	}
	list, err := root.ReadFile(release.List)
	if err != nil {
		return err
	}
	sig, err := root.ReadFile(release.Signature)
	if err != nil {
		return err
	}
	_, sums, err := keys.Open(list, sig)
	if err != nil {
		return err
	}

	// Open tolerates malformed lines and collapses duplicates for legacy users.
	// Check the original signed bytes before using the parsed checksums.
	lines := strings.Split(strings.TrimSuffix(string(list), "\n"), "\n")
	if len(lines) != len(files) || len(sums) != len(files) {
		return errors.New("incomplete or duplicate signed inventory")
	}
	for _, line := range lines {
		if !sumLine.MatchString(line) {
			return errors.New("invalid checksum line")
		}
	}
	var source sourceCommit
	for name, target := range files {
		if sums[name] == "" {
			return fmt.Errorf("%s missing from signed inventory", name)
		}
		if err := checkFile(root, name, sums[name], target, version, &source); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func checkFile(root *os.Root, name, want string, target program, version string, source *sourceCommit) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return err
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != want {
		return errors.New("checksum mismatch")
	}
	if name == app {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return checkApp(f, version)
	}
	if target.command == "" {
		return nil
	}
	info, err := buildinfo.Read(f)
	if err != nil {
		return err
	}
	const module = "github.com/zephyr-zdz/vlan"
	if info.Main.Path != module || info.Path != module+"/cmd/"+target.command || info.Main.Version != version {
		return errors.New("unexpected Go command, module or version")
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		if _, seen := settings[s.Key]; seen {
			return errors.New("duplicate build setting")
		}
		settings[s.Key] = s.Value
	}
	rev := settings["vcs.revision"]
	if settings["GOOS"] != target.goos || settings["GOARCH"] != target.arch ||
		settings["vcs"] != "git" || settings["vcs.modified"] != "false" ||
		!revisionPattern.MatchString(rev) || (source.revision != "" && source.revision != rev) {
		return errors.New("unexpected platform or inconsistent source revision")
	}
	// Match readUpdateBuild in cmd/vlan across the entire program inventory.
	at, err := time.Parse(time.RFC3339, settings["vcs.time"])
	if err != nil || at.IsZero() {
		return errors.New("missing or invalid vcs.time")
	}
	if source.revision != "" && !source.at.Equal(at) {
		return errors.New("inconsistent vcs.time")
	}
	*source = sourceCommit{rev, at.UTC()}
	return nil
}
