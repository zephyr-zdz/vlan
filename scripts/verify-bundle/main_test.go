package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/mldsa"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/release"
)

const commitTime = "build\tvcs.time=2026-01-02T03:04:05Z\n"

// A minimal ELF container for debug/buildinfo.Read. No machine code.
// Only the embedded Go settings model the different release platforms.
func testProgram(cmd, system, arch, stamp string) []byte {
	const module = "github.com/zephyr-zdz/vlan"
	mod := "path\t" + module + "/cmd/" + cmd + "\nmod\t" + module + "\tv0.12.0\t\n" +
		"build\tGOOS=" + system + "\nbuild\tGOARCH=" + arch + "\nbuild\tvcs=git\n" +
		"build\tvcs.revision=" + strings.Repeat("a", 40) + "\nbuild\tvcs.modified=false\n" + stamp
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
	return append(b.Bytes(), data...)
}

func testApp(t *testing.T, version, extra string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)
	add := func(name, content string) {
		t.Helper()
		if err := w.WriteHeader(&tar.Header{Name: name, Size: int64(len(content)), Mode: 0644}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	add("VLAN.app/Contents/Info.plist", `<?xml version="1.0"?><plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>io.github.zephyr-zdz.vlan-app</string>
<key>CFBundleShortVersionString</key><string>`+version+`</string>
<key>CFBundleExecutable</key><string>VLAN</string>
<key>CFBundleLocalizations</key><array><string>en</string></array></dict></plist>`)
	add("VLAN.app/Contents/MacOS/VLAN", "fixture")
	if extra != "" {
		add(extra, "extra")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBundle(t *testing.T) {
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	keys := release.Keys{"fixture": key.PublicKey()}
	const cli = "vlan-linux-amd64"
	const version = "v0.12.0"
	const other = "vlan-linux-arm64"
	for _, test := range []string{"valid", "binary marker", "bad version", "drift", "platform", "command", "revision", "modified", "bad executable",
		"absent time", "empty time", "zero time", "malformed time", "duplicate time", "UI mismatch", "arch mismatch", "same instant",
		"app version", "traversal", "duplicate app", "case alias", "file parent", "bad gzip", "extra member", "missing list", "oversize", "wrong version",
		"renamed", "missing", "extra", "directory", "symlink", "empty", "checksum", "missing signature", "bad signature", "untrusted", "tampered list",
		"duplicate", "unknown", "invalid path", "ambiguous", "uppercase", "malformed", "partial", "parent dir", "duplicate plist"} {
		t.Run(test, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string][]byte{"LICENSES.txt": []byte("licenses"), "install.sh": []byte("shell"), "install.ps1": []byte("powershell"), "vlan-app-darwin.tar.gz": testApp(t, "0.12.0", "")}
			for _, name := range strings.Fields(`vlan-linux-amd64 vlan-linux-arm64 vlan-darwin-amd64 vlan-darwin-arm64
vlan-windows-amd64.exe vlan-windows-arm64.exe vlan-ui-darwin-amd64 vlan-ui-darwin-arm64
vlan-ui-windows-amd64.exe vlan-ui-windows-arm64.exe`) {
				parts := strings.Split(strings.TrimSuffix(name, ".exe"), "-")
				n := len(parts)
				stamp := commitTime
				switch test {
				case "absent time":
					stamp = ""
				case "empty time":
					stamp = "build\tvcs.time=\n"
				case "zero time":
					stamp = "build\tvcs.time=0001-01-01T00:00:00Z\n"
				case "malformed time":
					stamp = "build\tvcs.time=2026-02-30T03:04:05Z\n"
				case "duplicate time":
					stamp += commitTime
				case "UI mismatch":
					if name == "vlan-ui-windows-arm64.exe" {
						stamp = "build\tvcs.time=2026-01-02T03:04:05.001Z\n"
					}
				case "arch mismatch":
					if parts[n-1] == "arm64" {
						stamp = "build\tvcs.time=2026-01-02T03:04:06Z\n"
					}
				case "same instant":
					if name == "vlan-ui-darwin-amd64" {
						stamp = "build\tvcs.time=2026-01-02T12:04:05+09:00\n"
					}
				}
				files[name] = testProgram(strings.Join(parts[:n-2], "-"), parts[n-2], parts[n-1], stamp)
			}
			v := version
			trust := keys
			switch test {
			case "bad version":
				v = "v0.012.0"
			case "drift":
				files[cli] = bytes.ReplaceAll(files[cli], []byte(version), []byte("v0.11.0"))
			case "platform":
				files[cli] = files[other]
			case "command":
				files[cli] = testProgram("vlan-ui", "linux", "amd64", commitTime)
			case "revision":
				files[cli] = bytes.ReplaceAll(files[cli], bytes.Repeat([]byte("a"), 40), bytes.Repeat([]byte("b"), 40))
			case "modified":
				files[cli] = bytes.ReplaceAll(files[cli], []byte("false"), []byte("true "))
			case "bad executable":
				files[cli] = []byte("invalid")
			case "app version":
				files[app] = testApp(t, "0.11.0", "")
			case "traversal":
				files[app] = testApp(t, "0.12.0", "VLAN.app/../escape")
			case "duplicate app":
				files[app] = testApp(t, "0.12.0", "VLAN.app/Contents/MacOS/VLAN")
			case "case alias":
				files[app] = testApp(t, "0.12.0", "VLAN.app/contents/info.plist")
			case "file parent":
				files[app] = testApp(t, "0.12.0", "VLAN.app/Contents")
			case "bad gzip":
				files[app][len(files[app])-1] ^= 1
			case "extra member":
				files[app] = append(files[app], files[app]...)
			case "wrong version":
				v = "v0.11.0"
			case "duplicate plist":
				files[app] = testApp(t, "0.12.0</string><key>CFBundleShortVersionString</key><string>0.12.0", "")
			case "empty":
				files["install.sh"] = nil
			case "untrusted":
				otherKey, err := mldsa.GenerateKey(mldsa.MLDSA87())
				if err != nil {
					t.Fatal(err)
				}
				trust = release.Keys{"fixture": otherKey.PublicKey()}
			}
			var list string
			for name, data := range files {
				list += fmt.Sprintf("%s  %s\n", release.Checksum(data), name)
			}
			switch test {
			case "binary marker":
				list = strings.ReplaceAll(list, "  ", " *")
			case "duplicate":
				list = strings.ReplaceAll(list, other, cli)
			case "unknown":
				list = strings.ReplaceAll(list, cli, "vlan-linux-386")
			case "invalid path":
				list = strings.ReplaceAll(list, cli, "../"+cli)
			case "ambiguous":
				list = strings.ReplaceAll(list, cli, cli+" ")
			case "uppercase":
				list = strings.ToUpper(list[:64]) + list[64:]
			case "malformed":
				list += "garbage\n"
			case "partial":
				_, list, _ = strings.Cut(list, "\n")
			}
			sig, err := release.Sign(key, []byte(list))
			if err != nil {
				t.Fatal(err)
			}
			files[release.List], files[release.Signature] = []byte(list), sig
			switch test {
			case "checksum":
				files["install.sh"] = []byte("changed")
			case "missing":
				delete(files, cli)
			case "extra":
				files["extra"] = []byte("extra")
			case "bad signature":
				sig[0] ^= 1
			case "oversize":
				files[release.List] = make([]byte, 65537)
			case "missing list":
				delete(files, release.List)
			case "renamed":
				files["install.SH"] = files["install.sh"]
				delete(files, "install.sh")
			case "missing signature":
				delete(files, release.Signature)
			case "tampered list":
				files[release.List] = []byte(strings.ReplaceAll(list, "  ", " *"))
			case "directory", "symlink":
				var target string
				if test == "symlink" {
					target = filepath.Join(t.TempDir(), "target")
					if err := os.WriteFile(target, files[cli], 0600); err != nil {
						t.Fatal(err)
					}
				}
				delete(files, cli)
				path := filepath.Join(dir, cli)
				if test == "directory" {
					err = os.Mkdir(path, 0700)
				} else {
					err = os.Symlink(target, path)
				}
				if err != nil {
					if test == "symlink" && runtime.GOOS == "windows" {
						t.Skipf("symlinks unavailable: %v", err)
					}
					t.Fatal(err)
				}
			}
			for name, data := range files {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if test == "parent dir" {
				dir = dir + "/../" + filepath.Base(dir)
			}
			err = verifyBundle(v, dir, trust)
			if test == "valid" || test == "same instant" || test == "binary marker" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("accepted invalid bundle")
			}
		})
	}
}
