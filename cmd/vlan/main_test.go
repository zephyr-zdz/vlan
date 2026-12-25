package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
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
