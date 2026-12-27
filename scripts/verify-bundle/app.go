package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"io"
	"path"
	"regexp"
	"strings"
)

var appPath = regexp.MustCompile(`^[ -~]+$`)

// Inspect the signed archive in memory. Never extract or run its contents.
func checkApp(r io.Reader, version string) error {
	input := bufio.NewReader(r)
	gz, err := gzip.NewReader(input)
	if err != nil {
		return err
	}
	defer gz.Close()
	gz.Multistream(false)
	limited := &io.LimitedReader{R: gz, N: 512 << 20}
	tr := tar.NewReader(limited)
	seen := map[string]bool{}
	aliases := map[string]string{}
	regular := map[string]bool{}
	const plist = "VLAN.app/Contents/Info.plist"
	const binary = "VLAN.app/Contents/MacOS/VLAN"
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := h.Name
		if h.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		} else if h.Typeflag != tar.TypeReg {
			return errors.New("unexpected app entry type")
		}
		if len(name) > 1024 || strings.Count(name, "/") > 32 || (name != "VLAN.app" && !strings.HasPrefix(name, "VLAN.app/")) ||
			path.Clean(name) != name || seen[name] || len(seen) >= 10000 {
			return errors.New("invalid or duplicate app path")
		}
		if !appPath.MatchString(name) || strings.ContainsAny(name, ":\\") ||
			strings.HasSuffix(name, ".") || strings.Contains(name, "./") ||
			strings.HasSuffix(name, " ") || strings.Contains(name, " /") {
			return errors.New("invalid app path")
		}
		// Reject case aliases and file/directory collisions even when a
		// parent directory has no explicit tar entry.
		for part := name; part != "."; part = path.Dir(part) {
			fold := strings.ToLower(part)
			if prev := aliases[fold]; prev != "" && (prev != part || regular[part] || part == name && h.Typeflag == tar.TypeReg) {
				return errors.New("ambiguous app path")
			}
			aliases[fold] = part
		}
		regular[name] = h.Typeflag == tar.TypeReg
		seen[name] = true
		if name == binary && (h.Typeflag != tar.TypeReg || h.Size == 0) {
			return errors.New("invalid app executable")
		}
		if name == plist {
			if h.Size > 1<<20 {
				return errors.New("oversized Info.plist")
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			if err := checkPlist(data, version); err != nil {
				return err
			}
		}
	}
	if !seen[binary] || !seen[plist] {
		return errors.New("incomplete app")
	}
	// tar writers can pad the end with zeroes. Consume through the gzip CRC.
	padding := bufio.NewReader(limited)
	for {
		b, err := padding.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if b != 0 {
			return errors.New("trailing tar data")
		}
	}
	if _, err := input.Peek(1); limited.N == 0 || err != io.EOF {
		return errors.New("oversized or trailing app data")
	}
	return nil
}

func checkPlist(data []byte, version string) error {
	var p struct {
		XMLName xml.Name `xml:"plist"`
		Dicts   []struct {
			XMLName xml.Name
			Items   []struct {
				XMLName xml.Name
				Value   string     `xml:",chardata"`
				Nested  []struct{} `xml:",any"`
			} `xml:",any"`
		} `xml:",any"`
	}
	decoder := xml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&p); err != nil {
		return err
	}
	if len(bytes.TrimSpace(data[decoder.InputOffset():])) != 0 {
		return errors.New("trailing plist data")
	}
	if len(p.Dicts) != 1 || p.Dicts[0].XMLName.Local != "dict" || len(p.Dicts[0].Items)%2 != 0 {
		return errors.New("invalid Info.plist")
	}
	want := map[string]string{
		"CFBundleIdentifier":         "io.github.zephyr-zdz.vlan-app",
		"CFBundleShortVersionString": version[1:],
		"CFBundleExecutable":         "VLAN",
	}
	items := p.Dicts[0].Items
	seen := map[string]bool{}
	for i := 0; i < len(items); i += 2 {
		key, value := items[i], items[i+1]
		if key.XMLName.Local != "key" || len(key.Nested) != 0 || seen[key.Value] {
			return errors.New("invalid or duplicate plist key")
		}
		seen[key.Value] = true
		if expected, ok := want[key.Value]; ok {
			if value.XMLName.Local != "string" || len(value.Nested) != 0 || value.Value != expected {
				return errors.New("unexpected app identity or version")
			}
			delete(want, key.Value)
		}
	}
	if len(want) != 0 {
		return errors.New("missing app identity or version")
	}
	return nil
}
