//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Exercise the same UID check without changing accounts or file ownership.
func TestPauseOwner(t *testing.T) {
	ledger, _ := pauseFixture(t)
	path := ledger + ".control"
	if err := os.Chmod(filepath.Dir(ledger), 0700); err != nil {
		t.Fatal(err)
	}
	if err := publishPause(path, pauseReply{Version: pauseVersion, Slot: freshNonce()}, true); err != nil {
		t.Fatal(err)
	}
	owner := uint32(os.Geteuid())
	if !privateFileFor(path, owner) || privateFileFor(path, owner+1) {
		t.Fatal("wrong control owner")
	}
}
