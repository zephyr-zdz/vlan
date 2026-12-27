package main

import (
	"bytes"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestStateFile(t *testing.T) {
	t.Setenv("STATE_DIRECTORY", "")
	dir := t.TempDir()
	if got := stateFile(filepath.Join(dir, "node.json")); got != filepath.Join(dir, "node.state.json") {
		t.Errorf("got %s", got)
	}
	t.Setenv("STATE_DIRECTORY", filepath.Join(dir, "state"))
	if got := stateFile("/etc/vlan/node.json"); got != filepath.Join(dir, "state", "node.state.json") {
		t.Errorf("got %s", got)
	}
}

func TestStateSurvives(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	path := filepath.Join(t.TempDir(), "node.state.json")
	if loadState(path, log) != nil || out.Len() > 0 {
		t.Errorf("a missing file is normal: %s", &out)
	}
	state := node.State{
		Node: wire.Key{1}, Server: wire.Key{2}, Time: time.Now().Round(0).UTC(),
		Self:  wire.Registered{Name: "a", IP: netip.MustParseAddr("10.77.0.2"), Network: netip.MustParsePrefix("10.77.0.0/24"), Members: wire.Members{}.With(wire.Key{1})},
		Peers: []wire.Peer{{Key: wire.Key{3}, Name: "b", IP: netip.MustParseAddr("10.77.0.3"), Endpoints: []netip.AddrPort{netip.MustParseAddrPort("[2001:db8::1]:5")}}},
	}
	save := saveState(path, log)
	save(node.State{})
	save(state)
	if got := loadState(path, log); got == nil || !reflect.DeepEqual(*got, state) {
		t.Errorf("got %+v, want %+v", got, state)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Error(info, err)
	}
	if err := os.WriteFile(path, []byte(`{"node": `), 0o600); err != nil {
		t.Fatal(err)
	}
	if out.Len() > 0 || loadState(path, log) != nil || !strings.Contains(out.String(), path) {
		t.Errorf("log: %s", &out)
	}
	out.Reset()
	save = saveState(filepath.Join(path, "impossible"), log)
	save(state)
	save(state)
	if strings.Count(out.String(), "\n") != 1 {
		t.Errorf("log: %s", &out)
	}
}

func TestSaveRenameRetry(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	path := filepath.Join(t.TempDir(), "node.state.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	save := saveState(path, log)
	state := node.State{Node: wire.Key{1}}
	if save(state) {
		t.Fatal("reported successful rename onto directory")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if !save(state) {
		t.Fatal("save failed after recovery")
	}
	if got := loadState(path, log); got == nil || got.Node != state.Node {
		t.Fatalf("got %v", got)
	}
}
