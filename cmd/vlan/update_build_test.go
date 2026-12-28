package main

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/binary"
	"io"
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

// A minimal ELF container for debug/buildinfo.Read. No machine code.
// Only the embedded Go settings model the different release platforms.
func updateProgram(cmd, platform, tag string, at time.Time) string {
	system, arch, _ := strings.Cut(platform, "-")
	const module = "github.com/zephyr-zdz/vlan"
	mod := "path\t" + module + "/cmd/" + cmd + "\nmod\t" + module + "\t" + tag + "\t\n" +
		"build\tGOOS=" + system + "\nbuild\tGOARCH=" + arch + "\nbuild\tvcs=git\n" +
		"build\tvcs.revision=" + strings.Repeat("a", 40) + "\nbuild\tvcs.modified=false\nbuild\tvcs.time=" + at.UTC().Format(time.RFC3339) + "\n"
	data := make([]byte, 32)
	copy(data, "\xff Go buildinf:")
	data[14], data[15] = 8, 2
	for _, s := range []string{"go1.27.3", strings.Repeat("X", 16) + mod + strings.Repeat("Y", 16)} {
		data = append(binary.AppendUvarint(data, uint64(len(s))), s...)
	}
	// ELF64 with a string table and a loadable .go.buildinfo section.
	names := "\x00.shstrtab\x00.go.buildinfo\x00"
	size := uint64(len(data))
	header := elf.Header64{Type: uint16(elf.ET_EXEC), Machine: uint16(elf.EM_X86_64), Version: 1,
		Ehsize: 64, Phoff: 64, Phentsize: 56, Phnum: 1, Shoff: 120, Shentsize: 64, Shnum: 3, Shstrndx: 1}
	copy(header.Ident[:], "\x7fELF\x02\x01\x01")
	const offset = 352
	prog := elf.Prog64{Type: uint32(elf.PT_LOAD), Flags: uint32(elf.PF_R | elf.PF_W), Off: offset, Vaddr: 4096, Filesz: size, Memsz: size}
	sections := []elf.Section64{{},
		{Name: 1, Type: uint32(elf.SHT_STRTAB), Off: 312, Size: uint64(len(names))},
		{Name: 11, Type: uint32(elf.SHT_PROGBITS), Flags: uint64(elf.SHF_ALLOC | elf.SHF_WRITE), Addr: 4096, Off: offset, Size: size}}
	var b bytes.Buffer
	for _, part := range []any{header, prog, sections} {
		if err := binary.Write(&b, binary.LittleEndian, part); err != nil {
			panic(err)
		}
	}
	b.WriteString(names)
	b.Write(make([]byte, offset-b.Len()))
	return string(append(b.Bytes(), data...))
}

// Supply matching signed checksums even for malformed candidates. No test
// program is executable. Leave a pending recovery in place on every refusal.
func TestUpdateBuildIdentity(t *testing.T) {
	keys, sign := signer(t)
	at := time.Unix(1700000000, 0).UTC()
	const platform = "darwin-arm64"
	cli := updateProgram("vlan", platform, "v0.12.0", at)
	ui := updateProgram("vlan-ui", platform, "v0.12.0", at)
	replace := func(in, old, new string) string { return strings.Replace(in, old, new, 1) }
	rev := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, program, frontend string
		cached, check, brew     bool
	}{
		{"no metadata", "invalid", ui, false, false, false},
		{"module", strings.ReplaceAll(cli, "zephyr-zdz", "other-name"), ui, false, false, false},
		{"command", ui, ui, false, false, false},
		{"wrong OS", updateProgram("vlan", "linux-arm64", "v0.12.0", at), ui, false, true, false},
		{"wrong arch", updateProgram("vlan", "darwin-amd64", "v0.12.0", at), ui, false, false, true},
		{"missing arch", replace(cli, "GOARCH", "NOARCH"), ui, false, false, false},
		{"duplicate setting", replace(cli, "GOARCH=arm64", "GOOS=darwin "), ui, false, false, false},
		{"dirty", replace(cli, "modified=false", "modified=true "), ui, false, false, false},
		{"missing revision", replace(cli, "vcs.revision", "xxx.revision"), ui, false, false, false},
		{"invalid revision", replace(cli, rev, strings.Repeat("x", 40)), ui, false, false, false},
		{"missing time", replace(cli, "vcs.time", "xxx.time"), ui, false, false, false},
		{"invalid time", replace(cli, at.Format(time.RFC3339), strings.Repeat("x", 20)), ui, false, false, false},
		{"invalid version", replace(cli, "v0.12.0", "v0.0x.0"), ui, false, false, false},
		{"noncanonical version", replace(cli, "v0.12.0", "v0.02.0"), ui, false, false, false},
		{"mixed version", cli, replace(ui, "v0.12.0", "v0.13.0"), false, false, false},
		{"cached mixed revision", cli, replace(ui, rev, strings.Repeat("b", 40)), true, false, false},
		{"wrong UI arch", cli, replace(ui, "arm64", "amd64"), false, false, true},
		{"wrong UI command", cli, cli, false, true, false},
		{"invalid newest", "invalid", ui, false, true, false},
		{"different time", cli, updateProgram("vlan-ui", platform, "v0.12.0", at.Add(time.Second)), false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			const name = "vlan-darwin-arm64"
			const front = "vlan-ui-darwin-arm64"
			list := release.Checksum([]byte(tc.program)) + "  " + name + "\n" + release.Checksum([]byte(tc.frontend)) + "  " + front + "\n"
			files := map[string]string{name: tc.program, front: tc.frontend, release.List: list, release.Signature: sign(list)}
			write := func(path, data string) {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			u := updater{
				keys: keys, platform: platform, roles: []service.Role{service.Node},
				program: filepath.Join(dir, "vlan"), ui: filepath.Join(dir, "vlan-ui"),
				state: filepath.Join(dir, "state"), previous: filepath.Join(dir, "previous"),
				install: func(_ context.Context, _ string, _ service.Role) error { t.Fatal("install called"); return nil }}
			if tc.brew {
				u.homebrew = filepath.Join(dir, "brew", "bin")
				write(filepath.Join(u.homebrew, "vlan"), tc.program)
				write(filepath.Join(u.homebrew, "vlan-ui"), tc.frontend)
				for _, file := range []string{release.List, release.Signature} {
					write(filepath.Join(dir, "brew", "share", "vlan", file), files[file])
				}
			} else {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					io.WriteString(w, files[strings.TrimPrefix(r.URL.Path, "/")])
				}))
				defer server.Close()
				u.url = server.URL
			}
			current := map[string]string{u.program: "legacy", u.ui: "legacy UI", u.state: `["node"]`, u.previous: "backup"}
			if tc.name == "invalid newest" {
				current[u.program] = tc.program
			}
			if tc.cached {
				current[u.ui] = tc.frontend
			}
			for p, b := range current {
				write(p, b)
			}
			if err := u.run(t.Context(), tc.check, io.Discard); err == nil || !strings.Contains(err.Error(), "build") {
				t.Fatalf("expected build refusal, got %v", err)
			}
			for p, b := range current {
				if got, err := os.ReadFile(p); err != nil || string(got) != b {
					t.Errorf("%s changed", filepath.Base(p))
				}
			}
		})
	}
}

func TestUpdateBuildTargets(t *testing.T) {
	for _, platform := range []string{"darwin-arm64", "darwin-amd64", "windows-amd64", "windows-arm64", "linux-amd64", "linux-arm64"} {
		for _, cmd := range []string{"vlan", "vlan-ui"} {
			b := updateProgram(cmd, platform, "v0.9.0", time.Unix(1e9, 0))
			if _, ok := readUpdateBuild([]byte(b), cmd, platform); !ok {
				t.Errorf("rejected %s %s", cmd, platform)
			}
		}
	}
}

func TestUpdateReadLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readUpdateFile(path, 3); err == nil {
		t.Fatal("accepted oversized file")
	}
	if b, err := readUpdateFile(path, 4); err != nil || string(b) != "data" {
		t.Fatal("failed at limit")
	}
}
