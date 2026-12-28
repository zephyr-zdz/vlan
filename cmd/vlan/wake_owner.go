//go:build linux || darwin

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/zephyr-zdz/vlan/internal/filelock"
	"github.com/zephyr-zdz/vlan/internal/node"
)

var errWakeOwner = errors.New("wake requester control unavailable")

type wakeRequester interface {
	RequestWakeProgress(context.Context, string, chan<- node.WakeProgress) node.WakeProgress
}

// Run separately from node service, only for an activated requester.
// The directory is dedicated to this control. Never use the status path,
// helper ledger or a client-selected path. No production startup yet.
func serveWakeOwner(ctx context.Context, dir string, n wakeRequester) error {
	if !wakePrivate(dir) || n == nil || ctx.Err() != nil || os.Getuid() != os.Geteuid() {
		return errWakeOwner
	}
	d, err := os.Open(dir)
	if err != nil {
		return errWakeOwner
	}
	defer d.Close()
	unlock, err := filelock.Lock(d, 0)
	if err != nil {
		return errWakeOwner
	}
	defer unlock()
	info, err := d.Stat()
	if err != nil {
		return errWakeOwner
	}
	safe := func() bool {
		now, err := os.Lstat(dir)
		return err == nil && os.SameFile(info, now) && wakePrivate(dir)
	}
	path := filepath.Join(dir, "control")
	m := wakeMarker{Version: wakeVersion, Slot: freshNonce()}
	// Cleanup must match the last successful publication even when a
	// later write fails or shutdown interrupts a pending replacement.
	var published wakeMarker
	publish := func() bool {
		if !safe() || !publishWakeMarker(ctx, path, m) {
			return false
		}
		published = m
		return true
	}
	if !publish() {
		return errWakeOwner
	}
	current := func() bool {
		var got wakeMarker
		return safe() && wakeRead(dir, &got) && got == published
	}
	defer func() {
		if current() {
			removeControl(path)
		}
	}()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	var badSince time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		if ctx.Err() != nil {
			return nil
		}
		order := requestFile(filepath.Join(dir, "request"), m.Slot)
		if _, err := os.Lstat(order); os.IsNotExist(err) {
			badSince = time.Time{}
			continue
		}
		if !current() {
			return errWakeOwner
		}
		var q wakeOrder
		if !readPause(order, &q) {
			// Link publication briefly has two names. Retire a stuck
			// slot without acting on or deleting an untrusted file.
			if badSince.IsZero() {
				badSince = time.Now()
			}
			if time.Since(badSince) < requestLife {
				continue
			}
		} else {
			if q.valid(m.Slot) && ctx.Err() == nil {
				m.Active = q.ID
				if !publish() {
					if ctx.Err() != nil {
						return nil
					}
					return errWakeOwner
				}
				valid := func() bool {
					var live wakeOrder
					return current() && readPause(order, &live) && live == q
				}
				update := func(stage node.WakeProgress) bool {
					m.Stage = stage
					return publish()
				}
				stage := node.WakeUnconfirmed
				if valid() && q.valid(m.Slot) && ctx.Err() == nil {
					stage = trackWake(ctx, n, q.Alias, valid, update)
				}
				// A joined worker may return Written on cancellation. Do
				// not advertise a final receipt or a new slot on shutdown.
				if ctx.Err() != nil {
					withdrawWake(dir, order, q)
					return nil
				}
				if !current() {
					return errWakeOwner
				}
				m.Receipt, m.Last = q.ID, wakeCompletion{time.Now().Unix(), stage}
			}
			withdrawWake(dir, order, q)
		}
		badSince = time.Time{}
		m.Slot, m.Active, m.Stage = freshNonce(), nonce{}, 0
		if !publish() {
			if ctx.Err() != nil {
				return nil
			}
			return errWakeOwner
		}
	}
}

func (q wakeOrder) valid(slot nonce) bool {
	age := time.Since(time.Unix(0, q.Issued))
	return q.Slot == slot && q.ID != (nonce{}) && age >= 0 && age < requestLife && wakeName.MatchString(q.Alias)
}

// Only this directory's lock holder replaces the marker.
func publishWakeMarker(ctx context.Context, path string, m wakeMarker) bool {
	dir := filepath.Dir(path)
	var prior wakeMarker
	if !wakePrivate(dir) {
		return false
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) && !wakeRead(dir, &prior) {
		return false
	}
	data, err := json.Marshal(m)
	if err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".wake-")
	if err != nil {
		return false
	}
	_, err = f.Write(data)
	if f.Close() != nil || err != nil || !privateBudgetFile(f.Name()) || ctx.Err() != nil || os.Rename(f.Name(), path) != nil {
		removeControl(f.Name())
		return false
	}
	return true
}

// The sole worker runs the bounded Node call. Always join it before
// releasing the directory lock, including on shutdown or withdrawal.
func trackWake(ctx context.Context, n wakeRequester, alias string, valid func() bool, update func(node.WakeProgress) bool) node.WakeProgress {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	updates := make(chan node.WakeProgress, 2)
	done := make(chan node.WakeProgress, 1)
	go func() { done <- n.RequestWakeProgress(ctx, alias, updates) }()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case stage := <-done:
			return stage
		case <-ctx.Done():
			return <-done
		case <-tick.C:
			if !valid() {
				cancel()
				return <-done
			}
		case stage := <-updates:
			if !valid() || !update(stage) {
				cancel()
				return <-done
			}
		}
	}
}
