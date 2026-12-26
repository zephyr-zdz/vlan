package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestKeyCommands(t *testing.T) {
	file := filepath.Join(t.TempDir(), "node.key")
	var created, printed bytes.Buffer
	if err := run(context.Background(), []string{"keygen", "-out", file}, &created); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"pubkey", "-key", file}, &printed); err != nil {
		t.Fatal(err)
	}
	if created.Len() != 45 || created.String() != printed.String() {
		t.Fatalf("keygen printed %q, pubkey %q", &created, &printed)
	}
	if err := run(context.Background(), []string{"keygen", "-out", file}, &created); err == nil {
		t.Fatal("keygen overwrote an existing key")
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"pubkey", "-key", file}, &printed); err == nil {
		t.Fatal("accepted a key file that others can read")
	}
}

func TestConfigRejectsUnknownField(t *testing.T) {
	file := filepath.Join(t.TempDir(), "node.json")
	if err := os.WriteFile(file, []byte(`{"norelay": true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var config nodeConfig
	if err := loadConfig(file, &config); err == nil {
		t.Fatal("accepted a misspelled field")
	}
}

func TestConfigRejectsTrailingData(t *testing.T) {
	const config = `{"listen": ":47700", "private_key_file": "server.key", "network": "10.77.0.0/24"}`
	for name, test := range map[string]struct {
		after string
		ok    bool
	}{
		"nothing":       {"", true},
		"whitespace":    {" \r\n\t\n", true},
		"second value":  {"\n{}\n", false},
		"other values":  {" null", false},
		"garbage":       {"\ngarbage", false},
		"closing brace": {"}", false},
		"open string":   {`"`, false},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "server.json")
			content := []byte(config + test.after)
			if err := os.WriteFile(file, content, 0o600); err != nil {
				t.Fatal(err)
			}
			out, message := cli(t, "member", "list", "-config", file)
			if ok := message == ""; ok != test.ok {
				t.Fatalf("got output %q and error %q", out, message)
			}
			if test.ok {
				return
			}
			if !strings.Contains(message, file) || !strings.Contains(message, "after the end") {
				t.Errorf("unhelpful error %q", message)
			}
			// A change must not write the file without the rest.
			if _, message := cli(t, "member", "add", "x", wire.Key{1}.String(), "-config", file); !strings.Contains(message, "after the end") {
				t.Errorf("member add: got error %q", message)
			}
			if now, err := os.ReadFile(file); err != nil || !bytes.Equal(now, content) {
				t.Errorf("the file is now %q, %v", now, err)
			}
		})
	}
}

func TestKeyPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no permission bits")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "node.key")
	if err := run(t.Context(), []string{"keygen", "-out", path}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o440); err != nil {
		t.Fatal(err)
	}
	if _, err := loadIdentity(path); err == nil {
		t.Error("accepted a key that others can read")
	}
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	if _, err := loadIdentity(path); err != nil {
		t.Errorf("rejected a key from systemd: %v", err)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", t.TempDir())
	if _, err := loadIdentity(path); err == nil {
		t.Error("accepted a key from outside the credentials directory")
	}
}
