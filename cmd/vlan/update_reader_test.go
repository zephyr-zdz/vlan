package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/release"
	"github.com/zephyr-zdz/vlan/internal/service"
)

func TestUpdateReaderPreflight(t *testing.T) {
	keys, sign := signer(t)
	dir, brew := t.TempDir(), t.TempDir()
	build := updateProgram("vlan", "linux-amd64", "v0.12.0", time.Unix(1e9, 0))
	list := release.Checksum([]byte(build)) + "  vlan-linux-amd64\n"
	write := func(path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(brew+"/bin/vlan", build)
	write(brew+"/share/vlan/SHA256SUMS", list)
	write(brew+"/share/vlan/SHA256SUMS.sig", sign(list))
	blocked := errors.New("unrecognized definition")
	u := updater{
		keys: keys, platform: "linux-amd64", homebrew: brew + "/bin",
		program: dir + "/vlan", previous: dir + "/previous", state: dir + "/state",
		roles:     []service.Role{service.Server, service.Node},
		checkNode: func() error { return blocked },
		install: func(context.Context, string, service.Role) error {
			t.Fatal("changed a role before checking the node")
			return nil
		},
	}
	write(u.program, "old")
	if err := u.run(t.Context(), true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := u.run(t.Context(), false, io.Discard); err != blocked || exists(u.previous) || exists(u.state) {
		t.Fatalf("expected refusal before staging: %v", err)
	}
	write(u.program, build)
	write(u.previous, "old")
	write(u.state, `["node"]`)
	if err := u.run(t.Context(), false, io.Discard); err != blocked {
		t.Fatalf("interrupted update: %v", err)
	}
	for path, want := range map[string]string{u.program: build, u.previous: "old", u.state: `["node"]`} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatal("changed recovery data")
		}
	}
}
