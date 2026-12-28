package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestartInstalled(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ProgramFiles", dir)
	checks, calls := 0, 0
	check := func(role Role, path string, user bool) error {
		checks++
		if role != Node || path != filepath.Join(dir, "vlan", "config", "node.json") || user {
			t.Fatal("wrong restart target")
		}
		_, err := os.Stat(path)
		return err
	}
	restart := func() error { calls++; return nil }
	if err := restartInstalled(Server, check, restart); err == nil || !strings.Contains(err.Error(), "not installed") || checks != 0 || calls != 0 {
		t.Fatal("attempted a server restart")
	}
	if err := restartInstalled(Node, check, restart); !errors.Is(err, os.ErrNotExist) || calls != 0 {
		t.Fatal("restarted without a config")
	}
	path := ConfigFile(Node)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := restartInstalled(Node, check, restart); err != nil || calls != 1 || checks != 2 {
		t.Fatal("expected one restart after repair")
	}
}
