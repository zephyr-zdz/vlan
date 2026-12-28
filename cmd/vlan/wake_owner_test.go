//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
)

func TestWakeOwnerArgs(t *testing.T) {
	if out, err := cli(t, "help", "wake"); err != "" || !strings.Contains(out, "unavailable in this build") {
		t.Fatal("missing warning")
	}
	for _, args := range [][]string{{}, {"../private"}, {"private", "extra"}, {"-audit", "private"}, {"-audit=false", "private"}, {"-config=private"}, {"Private"}} {
		if out, err := cli(t, append([]string{"wake"}, args...)...); err != errWakeArgs.Error() || out != "" {
			t.Fatal("failed to reject or redact")
		}
	}
}

func ownerFixture(t *testing.T) string {
	t.Helper()
	dir := privateFixtureDir(t)
	if os.Chmod(dir, 0700) != nil || !wakePrivate(dir) {
		t.Fatal("fixture permissions")
	}
	return dir
}

// All callers run in virtual time. Join the daemon before leaving.
func ownerLoop(t *testing.T, dir string, n wakeRequester) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serveWakeOwner(ctx, dir, n) }()
	synctest.Wait()
	var m wakeMarker
	if !wakeRead(dir, &m) {
		cancel()
		t.Fatal("no marker")
	}
	return func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

func TestWakeOwnerTransport(t *testing.T) {
	for _, test := range []string{"return", "asleep", "failed", "no helper"} {
		t.Run(test, func(t *testing.T) {
			dir, l := ownerFixture(t), newWakeLab(t)
			synctest.Test(t, func(t *testing.T) {
				runWakeLab(t, l, test, func(n *node.Node, ctx context.Context, alias string) node.WakeProgress {
					defer ownerLoop(t, dir, n)()
					var out, audit bytes.Buffer
					err := runWakeOwner(ctx, dir, alias, &out, true)
					if runWakeOwner(ctx, dir, "", &audit, false) != nil {
						t.Error("missing audit")
					}
					for stage, name := range []string{"unconfirmed", "accepted", "written", "observed"} {
						if !strings.HasSuffix(out.String(), fmt.Sprintf("{\"status\":\"final\",\"stage\":%q}\n", name)) {
							continue
						}
						if (err == nil) != (stage >= 2) || !strings.Contains(audit.String(), "audit "+name+":") ||
							strings.Contains(out.String()+audit.String(), alias) || (stage >= 2 && !strings.Contains(out.String(), `"status":"progress","stage":"written"`)) {
							t.Error("wrong exit status, progress or redaction")
						}
						return node.WakeProgress(stage)
					}
					t.Error("no final stage")
					return 0
				})
			})
		})
	}
}

type ownerStub func(context.Context, string, chan<- node.WakeProgress) node.WakeProgress

func (s ownerStub) RequestWakeProgress(ctx context.Context, alias string, c chan<- node.WakeProgress) node.WakeProgress {
	return s(ctx, alias, c)
}

func TestWakeOwnerCancellation(t *testing.T) {
	for _, test := range []string{"cancel", "shutdown", "deadline"} {
		t.Run(test, func(t *testing.T) {
			dir := ownerFixture(t)
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				stop := ownerLoop(t, dir, ownerStub(func(ctx context.Context, name string, updates chan<- node.WakeProgress) node.WakeProgress {
					calls.Add(1)
					updates <- node.WakeAccepted
					<-ctx.Done()
					calls.Add(-1)
					return node.WakeAccepted
				}))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				var out bytes.Buffer
				go func() { done <- runWakeOwner(ctx, dir, "desktop", &out, false) }()
				time.Sleep(time.Second)
				synctest.Wait()
				if calls.Load() != 1 || serveWakeOwner(ctx, dir, &node.Node{}) != errWakeOwner || runWakeOwner(ctx, dir, "other", io.Discard, true) != errReported {
					t.Fatal("not exclusive")
				}
				want := "final accepted"
				switch test {
				case "cancel":
					cancel()
					want = "cancelled accepted"
				case "shutdown":
					stop()
					want = "interrupted accepted"
				}
				if <-done != errReported || !strings.Contains(out.String(), want) {
					t.Fatal("wrong terminal status")
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if calls.Load() != 0 {
					t.Fatal("worker leaked")
				}
				if test != "shutdown" {
					stop()
				}
			})
		})
	}
}

func TestWakeOwnerReplay(t *testing.T) {
	dir := ownerFixture(t)
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		n := ownerStub(func(context.Context, string, chan<- node.WakeProgress) node.WakeProgress { calls.Add(1); return 0 })
		stop := ownerLoop(t, dir, n)
		slot := func() nonce {
			var m wakeMarker
			if !wakeRead(dir, &m) {
				t.Fatal("marker")
			}
			return m.Slot
		}
		q := wakeOrder{slot(), freshNonce(), time.Now().UnixNano(), "desktop"}
		try := func(order wakeOrder) {
			before := slot()
			if publishPause(requestFile(filepath.Join(dir, "request"), before), order, false) != nil {
				t.Fatal("publish")
			}
			time.Sleep(300 * time.Millisecond)
			synctest.Wait()
			if slot() == before {
				t.Fatal("slot reused")
			}
		}
		try(q)
		try(q)
		stop()
		defer ownerLoop(t, dir, n)()
		try(q)
		for _, age := range []time.Duration{-time.Minute, requestLife} {
			try(wakeOrder{slot(), freshNonce(), time.Now().Add(-age).UnixNano(), "desktop"})
		}
		if calls.Load() != 1 {
			t.Fatal("stale or replayed request")
		}
	})
}

func TestWakeOwnerPrivacy(t *testing.T) {
	for _, test := range []string{"mode", "directory", "symlink", "hardlink", "parent", "corrupt", "foreign", "timeout", "wrong receipt"} {
		t.Run(test, func(t *testing.T) {
			dir := ownerFixture(t)
			path := filepath.Join(dir, "control")
			m := wakeMarker{Version: wakeVersion, Slot: freshNonce()}
			if !publishWakeMarker(t.Context(), path, m) {
				t.Fatal("marker")
			}
			must := func(err error) {
				if err != nil {
					t.Fatal(err)
				}
			}
			switch test {
			case "mode":
				must(os.Chmod(path, 0644))
			case "directory":
				must(os.Chmod(dir, 0755))
			case "symlink":
				must(os.Rename(path, path+".saved"))
				must(os.Symlink(path+".saved", path))
			case "hardlink":
				must(os.Link(path, path+".saved"))
			case "parent":
				link := filepath.Join(ownerFixture(t), "link")
				must(os.Symlink(dir, link))
				dir = link
			case "corrupt":
				must(os.WriteFile(path, []byte("private"), 0600))
			case "foreign":
				if privateFileFor(path, uint32(os.Geteuid())+1) {
					t.Fatal("wrong owner accepted")
				}
				return
			}
			synctest.Test(t, func(t *testing.T) {
				want := "unavailable"
				switch test {
				case "timeout":
					want = "timeout"
				case "wrong receipt":
					want = "interrupted"
					go func() {
						time.Sleep(time.Second)
						m.Slot, m.Receipt, m.Last = freshNonce(), freshNonce(), wakeCompletion{time.Now().Unix(), node.WakeObserved}
						if !publishWakeMarker(t.Context(), path, m) {
							t.Error("replace")
						}
					}()
				default:
					if serveWakeOwner(t.Context(), dir, &node.Node{}) != errWakeOwner {
						t.Fatal("unsafe daemon")
					}
				}
				var out bytes.Buffer
				if runWakeOwner(t.Context(), dir, "private", &out, true) != errReported || out.String() != fmt.Sprintf("{\"status\":%q,\"stage\":\"unconfirmed\"}\n", want) {
					t.Fatal("unsafe or unredacted result")
				}
			})
		})
	}
}

func TestWakeOwnerNoShutdownReceipt(t *testing.T) {
	dir := ownerFixture(t)
	path := filepath.Join(dir, "control")
	active := wakeMarker{Version: wakeVersion, Slot: freshNonce(), Active: freshNonce(), Stage: node.WakeWritten}
	if !publishWakeMarker(t.Context(), path, active) {
		t.Fatal("marker")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	final := wakeMarker{Version: wakeVersion, Slot: freshNonce(), Receipt: active.Active, Last: wakeCompletion{time.Now().Unix(), node.WakeWritten}}
	var got wakeMarker
	if publishWakeMarker(ctx, path, final) || !wakeRead(dir, &got) || got != active {
		t.Fatal("shutdown published a receipt or new slot")
	}
}
