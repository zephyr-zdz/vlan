package main

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/allowance"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func pauseFixture(t *testing.T) (string, *allowance.Policy) {
	t.Helper()
	dir := privateFixtureDir(t)
	path := filepath.Join(dir, "node.state.json.relay")
	scope := allowance.Scope{Node: wire.Key{1}, Server: wire.Key{2}, Network: netip.MustParsePrefix("10.77.0.0/24"), Profile: "node.state.json"}
	if err := allowance.Create(path, scope); err != nil {
		t.Fatal(err)
	}
	p, err := allowance.Open(path, scope, new(uint64(8192)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	return path, p
}

func TestPauseRequests(t *testing.T) {
	_, p := pauseFixture(t)
	now := time.Now()
	slot := freshNonce()
	valid := pauseRequest{Slot: slot, ID: freshNonce(), Issued: now.UnixNano(), Action: "pause", Duration: 24 * time.Hour}
	for _, change := range []func(*pauseRequest){
		func(r *pauseRequest) { r.Duration = 0 },
		func(r *pauseRequest) { r.Duration++ },
		func(r *pauseRequest) { r.Action = "resume" },
		func(r *pauseRequest) { r.Action = "other" },
		func(r *pauseRequest) { r.ID = nonce{} },
		func(r *pauseRequest) { r.Issued++ },
		func(r *pauseRequest) { r.Issued -= int64(requestLife + 1) },
		func(r *pauseRequest) { r.Slot = freshNonce() },
	} {
		r := valid
		change(&r)
		if applyPause(p, slot, r, now) || !p.Status(true).Until.IsZero() {
			t.Fatal("invalid request applied")
		}
	}
	if !applyPause(p, slot, valid, now) || p.Status(true).Reason != "paused" {
		t.Fatal("valid pause rejected")
	}
	valid.Action, valid.Duration = "resume", 0
	if applyPause(p, freshNonce(), valid, now) || p.Status(true).Reason != "paused" {
		t.Fatal("stale resume")
	}
	if !applyPause(p, slot, valid, now) || !p.Status(true).Until.IsZero() {
		t.Fatal("valid resume rejected")
	}
}

func TestPauseCLI(t *testing.T) {
	dir := privateFixtureDir(t)
	t.Chdir(dir)
	t.Setenv("STATE_DIRECTORY", "")
	for _, args := range [][]string{{"pause"}, {"pause", "0s"}, {"pause", "999ms"}, {"pause", "1"}, {"pause", "25h"}, {"resume", "1m"}} {
		if _, problem := cli(t, append([]string{"relay"}, args...)...); problem == "" || problem == errControl.Error() {
			t.Fatal(args, problem)
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) > 0 {
		t.Fatal(files, err)
	}
	for _, verb := range []string{"pause", "resume"} {
		if help, err := cli(t, "help", "relay", verb); err != "" || !strings.Contains(help, "owner") {
			t.Fatal(help, err)
		}
	}
}

func TestPausePrivateFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows control requires the installed service ACL")
	}
	ledger, p := pauseFixture(t)
	dir := filepath.Dir(ledger)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Chmod(dir, 0700))
	t.Setenv("STATE_DIRECTORY", dir)
	config := filepath.Join(dir, nodeFile)
	must(os.WriteFile(config, []byte(`{"relay_budget":{"network":"10.77.0.0/24","bytes_per_utc_hour":8192}}`), 0600))
	run := func() string { _, problem := cli(t, "relay", "pause", "1m", "-config", config); return problem }
	if run() != errControl.Error() {
		t.Fatal("old node accepted")
	}
	marker := ledger + ".control"
	old := pauseReply{Version: pauseVersion, Slot: freshNonce()}
	must(publishPause(marker, old, true))
	must(os.Chmod(marker, 0644))
	if run() != errControl.Error() {
		t.Fatal("shared reply accepted")
	}
	must(os.Chmod(marker, 0600))
	must(os.Chmod(dir, 0755))
	if run() != errControl.Error() {
		t.Fatal("shared directory accepted")
	}
	must(os.Chmod(dir, 0700))
	must(os.Rename(marker, marker+".orig"))
	must(os.Symlink(marker+".orig", marker))
	if run() != errControl.Error() || publishPause(marker, old, true) == nil {
		t.Fatal("symlink accepted")
	}
	must(os.Remove(marker))
	must(os.Rename(marker+".orig", marker))
	stale := pauseRequest{Slot: old.Slot, ID: freshNonce(), Issued: time.Now().UnixNano(), Action: "pause", Duration: time.Hour}
	must(publishPause(requestFile(ledger, old.Slot), stale, false))
	if run() != errControl.Error() {
		t.Fatal("overwrote a concurrent request")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	status := func() node.Status {
		a := p.Status(true)
		return node.Status{Relay: &node.RelayStatus{Reason: a.Reason, Allowance: &a}}
	}
	go func() { done <- servePause(ctx, ledger, p, status) }()
	defer func() { cancel(); must(<-done) }()
	var live pauseReply
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if readPause(marker, &live) && live.Slot != old.Slot {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing fresh slot")
		}
	}
	file := requestFile(ledger, live.Slot)
	must(os.Symlink(requestFile(ledger, old.Slot), file))
	time.Sleep(350 * time.Millisecond)
	if !p.Status(true).Until.IsZero() {
		t.Fatal("consumed stale or linked request")
	}
	must(os.Remove(file))
	must(publishPause(file, stale, false))
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var r pauseReply
		if readPause(marker, &r) && r.Receipt == stale.ID {
			if r.Applied || r.Slot == live.Slot || !p.Status(true).Until.IsZero() {
				t.Fatal("replayed request")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing rejection")
		}
	}
	if problem := run(); problem != "" {
		t.Fatal(problem)
	}
	if p.Status(true).Reason != "paused" {
		t.Fatal("missing pause")
	}
}

func TestPauseOffline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows control requires the installed service ACL")
	}
	ledger, _ := pauseFixture(t)
	dir := filepath.Dir(ledger)
	t.Chdir(dir)
	t.Setenv("STATE_DIRECTORY", dir)
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nodeFile, []byte(`{"relay_budget":{"network":"10.77.0.0/24","bytes_per_utc_hour":8192}}`), 0600); err != nil {
		t.Fatal(err)
	}
	stale := pauseReply{Version: pauseVersion, Slot: freshNonce()}
	if err := publishPause(ledger+".control", stale, true); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	err := run(t.Context(), []string{"relay", "resume"}, &output)
	if !errors.Is(err, errUnconfirmed) || output.Len() != 0 {
		t.Fatal(output.String(), err)
	}
	if _, err := os.Lstat(requestFile(ledger, stale.Slot)); !os.IsNotExist(err) {
		t.Fatal("request left behind")
	}
}

func TestPauseRecovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows control requires the installed service ACL")
	}
	ledger, p := pauseFixture(t)
	if err := os.Chmod(filepath.Dir(ledger), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	done := make(chan struct{})
	var result error
	go func() {
		defer close(done)
		result = servePause(ctx, ledger, p, func() node.Status {
			// Force reply publication to fail after a successful save.
			return node.Status{Relay: &node.RelayStatus{Reason: strings.Repeat("x", 4097)}}
		})
	}()
	defer func() { cancel(); <-done }()
	marker := ledger + ".control"
	wait := func(previous nonce) nonce {
		t.Helper()
		for ctx.Err() == nil {
			var reply pauseReply
			if readPause(marker, &reply) && reply.Slot != previous {
				return reply.Slot
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("no fresh slot")
		return nonce{}
	}
	slot := wait(nonce{})
	r := pauseRequest{Slot: slot, ID: freshNonce(), Issued: time.Now().UnixNano(), Action: "pause", Duration: time.Minute}
	// Simulate a client dying after link but before removing the first name.
	if err := publishPause(ledger+".temp", r, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(ledger+".temp", requestFile(ledger, slot)); err != nil {
		t.Fatal(err)
	}
	r.Slot = wait(slot)
	if !p.Status(true).Until.IsZero() {
		t.Fatal("accepted an unfinished request")
	}
	r.ID, r.Issued = freshNonce(), time.Now().UnixNano()
	if err := publishPause(requestFile(ledger, r.Slot), r, false); err != nil {
		t.Fatal(err)
	}
	<-done
	if result != errControl || p.Status(true).Reason != "paused" {
		t.Fatal("expected saved change with failed reply", result)
	}
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatal("stale marker after failed reply")
	}
}

func TestPauseSharing(t *testing.T) {
	calls := 0
	err := retrySharing(func() error {
		calls++
		if calls == 1 {
			return os.ErrPermission
		}
		return nil
	})
	if runtime.GOOS == "windows" {
		if calls != 2 || err != nil {
			t.Fatal(calls, err)
		}
	} else if calls != 1 || err != os.ErrPermission {
		t.Fatal(calls, err)
	}
}
