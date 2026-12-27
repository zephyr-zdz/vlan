package allowance

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

var start = time.Date(2026, 12, 31, 23, 59, 50, 0, time.UTC)

func open(t *testing.T, path string, now *time.Time, limit uint64) *Policy {
	t.Helper()
	var hourly *uint64
	if limit != 0 {
		hourly = &limit
	}
	p, err := Open(path, scope, hourly)
	must(t, err)
	p.now = func() time.Time { return *now }
	return p
}

func take(t *testing.T, p *Policy, size int) func(bool) {
	t.Helper()
	done, reason := p.Admit(true, size)
	if done == nil || reason != "ready" {
		t.Fatalf("denied %d: %s", size, reason)
	}
	return done
}

func deny(t *testing.T, p *Policy, size int, want string) {
	t.Helper()
	if done, reason := p.Admit(true, size); done != nil || reason != want {
		t.Fatalf("expected %s for %d, got %s", want, size, reason)
	}
}

func TestRestartAndCapChanges(t *testing.T) {
	path, now := fresh(t), start
	for _, cap := range []uint64{0, 1, 1023, maxLimit + 1} {
		if _, err := Open(path, scope, &cap); err != ErrInvalid {
			t.Fatal(cap, err)
		}
	}
	p := open(t, path, &now, 2048)
	deny(t, p, minFrame, "reserving")
	must(t, p.Refresh())
	deny(t, p, 2049, "limit")
	deny(t, p, -1, "size")
	deny(t, p, minFrame-1, "size")
	deny(t, p, wire.MaxPacket+1, "size")
	probe := take(t, p, 2048-minFrame+1)
	if s := p.Status(true); s.Reason != "limit" {
		t.Fatal("advertised an unusable remainder", s)
	}
	probe(false)
	take(t, p, 2048)(false)
	done := take(t, p, 1500)
	deny(t, p, 549, "limit")
	if s := p.Status(true); s.Charged != 0 || s.Pending != 1500 || s.Reserved != 2048 {
		t.Fatal(s)
	}
	done(true)
	done(true)
	must(t, p.Close())
	p = open(t, path, &now, 1024)
	must(t, p.Refresh())
	deny(t, p, minFrame, "limit")
	must(t, p.Close())
	p = open(t, path, &now, 4096)
	must(t, p.Refresh())
	take(t, p, 2596)(true)
	deny(t, p, minFrame, "limit")
	must(t, p.Close())
}

func TestConcurrentAdmissionAndDrain(t *testing.T) {
	now := start
	p := open(t, fresh(t), &now, 4096)
	must(t, p.Refresh())
	var group sync.WaitGroup
	granted := make(chan func(bool), 100)
	for range cap(granted) {
		group.Go(func() {
			if done, _ := p.Admit(true, 256); done != nil {
				granted <- done
			}
		})
	}
	group.Wait()
	close(granted)
	if len(granted) != 16 {
		t.Fatal(len(granted))
	}
	if p.Close() != ErrBusy {
		t.Fatal("released with writes in flight")
	}
	deny(t, p, minFrame, "closed")
	if p.Refresh() != ErrClosed || p.Pause(time.Minute) != ErrClosed {
		t.Fatal("shutdown must be distinguishable from storage failure")
	}
	for done := range granted {
		group.Go(func() { done(true) })
	}
	group.Wait()
	must(t, p.Close())
	if p.Status(true).Charged != 4096 {
		t.Fatal(p.Status(true))
	}
}

func TestUTCRolloverAndRollback(t *testing.T) {
	path, now := fresh(t), start.In(time.FixedZone("offset", 19800))
	p := open(t, path, &now, 1024)
	must(t, p.Refresh())
	done := take(t, p, 1024)
	now = now.Add(10 * time.Second)
	deny(t, p, minFrame, "reserving")
	select {
	case <-p.Requests():
	default:
		t.Fatal("missing refill request")
	}
	if p.Refresh() != ErrBusy {
		t.Fatal("rolled with pending writes")
	}
	done(true)
	select {
	case <-p.Requests():
	default:
		t.Fatal("lost rollover request")
	}
	must(t, p.Refresh())
	take(t, p, 1024)(true)
	now = now.Add(-time.Second)
	deny(t, p, minFrame, "clock")
	must(t, p.Close())
	p = open(t, path, &now, 1024)
	if p.Refresh() != ErrClock {
		t.Fatal("rollback across restart")
	}
	deny(t, p, minFrame, "clock")
	now = now.Add(time.Second)
	deny(t, p, minFrame, "limit")
	must(t, p.Close())
}

func TestPauseAndEligibility(t *testing.T) {
	path, now := fresh(t), start
	p := open(t, path, &now, 0)
	take(t, p, wire.MaxPacket)(true)
	for _, d := range []time.Duration{-1, 0, time.Second - 1, 24*time.Hour + 1} {
		if p.Pause(d) != ErrInvalid {
			t.Fatal(d)
		}
	}
	must(t, p.Pause(time.Minute))
	until := now.Add(time.Minute)
	must(t, p.Close())
	p = open(t, path, &now, 0)
	now = until.Add(-time.Nanosecond)
	if s := p.Status(true); s.Reason != "paused" || !s.Until.Equal(until) {
		t.Fatal(s)
	}
	deny(t, p, 500, "paused")
	now = until
	if !p.Status(true).Until.IsZero() {
		t.Fatal("expired pause still shown")
	}
	if done, reason := p.Admit(false, 500); done != nil || reason != "ineligible" {
		t.Fatal(reason)
	}
	take(t, p, 500)(true)
	now = now.Add(-time.Second)
	deny(t, p, 500, "clock")
	must(t, p.Close())
}

func TestCrashBoundAndBatching(t *testing.T) {
	path, now := fresh(t), start
	p := open(t, path, &now, 16*chunk)
	writes := 0
	save := p.save
	p.save = func(r record) error { writes++; return save(r) }
	must(t, p.Refresh())
	for range 513 {
		take(t, p, 256)(true)
		select {
		case <-p.Requests():
			must(t, p.Refresh())
		default:
		}
	}
	s := p.Status(true)
	if writes != 3 || s.Charged != 513*256 || s.Reserved-s.Charged > 2*chunk {
		t.Fatal(writes, s)
	}
	take(t, p, 1000) // crash before completion, without Close
	must(t, p.release())
	p = open(t, path, &now, 16*chunk)
	if got := p.Status(true); got.Charged != s.Reserved || got.Pending != 0 || got.Remaining == nil || *got.Remaining != got.Limit-s.Reserved {
		t.Fatal(got)
	}
	must(t, p.Close())
}

func TestSlowAndFailedStorage(t *testing.T) {
	now := start
	p := open(t, fresh(t), &now, 4*chunk)
	must(t, p.Refresh())
	take(t, p, chunk/2)(true)
	take(t, p, chunk/2)(true)
	entered, resume := make(chan struct{}), make(chan struct{})
	p.save = func(record) error { close(entered); <-resume; return errors.New("private path") }
	result := make(chan error, 1)
	go func() { result <- p.Refresh() }()
	<-entered
	// Only previously synced credit remains available during a slow write.
	take(t, p, chunk/2)(true)
	deny(t, p, chunk/2+1, "reserving")
	close(resume)
	if <-result != ErrStorage {
		t.Fatal("lost storage error")
	}
	deny(t, p, minFrame, "storage")
	if p.Close() != ErrStorage {
		t.Fatal("overwrote uncertain state")
	}
}

// This fixture models the caller boundary. Own sends bypass admission.
func TestTransitOnly(t *testing.T) {
	now := start
	p := open(t, fresh(t), &now, 1024)
	must(t, p.Refresh())
	var own, transit int
	send := func(local bool, size int) {
		if local {
			own += size
			return
		}
		if done, _ := p.Admit(true, size); done != nil {
			transit += size
			done(true)
		}
	}
	send(true, 500)
	send(false, 1024)
	send(false, 200)
	send(true, 500)
	must(t, p.Pause(5*time.Second))
	send(true, 500)
	now = now.Add(5 * time.Second)
	deny(t, p, 200, "limit")
	if s := p.Status(true); own != 1500 || transit != 1024 || s.Charged != uint64(transit) {
		t.Fatal(own, transit, s)
	}
	must(t, p.Close())
}

func TestPauseWhileSaving(t *testing.T) {
	now := start
	p := open(t, fresh(t), &now, 1024)
	must(t, p.Refresh())
	entered, release := make(chan struct{}), make(chan struct{})
	p.save = func(record) error { close(entered); <-release; return ErrStorage }
	result := make(chan error, 1)
	go func() { result <- p.Pause(time.Minute) }()
	<-entered
	deny(t, p, 200, "pausing")
	close(release)
	if <-result != ErrStorage {
		t.Fatal("acknowledged failed pause")
	}
	deny(t, p, 200, "storage")
	if p.Close() != ErrStorage {
		t.Fatal("lost failure on close")
	}
}

func TestFailedCleanClose(t *testing.T) {
	now, path := start, fresh(t)
	p := open(t, path, &now, 4*chunk)
	must(t, p.Refresh())
	take(t, p, 500)(true)
	p.save = func(record) error { return ErrStorage }
	if p.Close() != ErrStorage {
		t.Fatal("lost close error")
	}
	p = open(t, path, &now, 4*chunk)
	if got := p.Status(true).Charged; got != 2*chunk {
		t.Fatal(got)
	}
	must(t, p.Close())
}

func TestWallClockOnly(t *testing.T) {
	// Start with a real time.Now sample, then control the clock locally.
	sample := time.Now()
	t.Logf("sample has a monotonic reading: %t", sample != sample.Round(0))
	p := Policy{now: func() time.Time { return sample }}
	got, _, ok := p.clock()
	if !ok || got != got.Round(0) || p.last != p.last.Round(0) {
		t.Fatal("retained monotonic time")
	}
	sample = sample.Add(-time.Nanosecond)
	if _, _, ok := p.clock(); ok {
		t.Fatal("accepted a backward wall clock step")
	}
}

func TestMinimumFrame(t *testing.T) {
	a, err := wire.NewIdentity()
	must(t, err)
	b, err := wire.NewIdentity()
	must(t, err)
	c, err := a.Channel(b.Public())
	must(t, err)
	keepalive := make([]byte, 32)
	keepalive[0] = 4
	tunnel := c.SealTunnel(wire.TypeRelayed, scope.Node, keepalive)
	control := c.Seal(wire.TypeRelayed, wire.RelayBody(scope.Node, c.Seal(wire.TypePing, nil)))
	t.Logf("empty transport %d bytes, wrapped empty control %d bytes", len(tunnel), len(control))
	if len(tunnel) != minFrame || len(control) < minFrame {
		t.Fatal("update the minimum outgoing relay payload size")
	}
}

func TestAdmissionFloor(t *testing.T) {
	now := start
	p := open(t, fresh(t), &now, 4096)
	must(t, p.Refresh())
	const floor = 2132
	finish, why := p.AdmitFor(true, 3096, floor)
	if finish == nil {
		t.Fatal(why)
	}
	check := func(reason string, charged, pending uint64) {
		t.Helper()
		s := p.StatusFor(true, floor)
		if reason == "clock" || reason == "reserving" {
			if s.Remaining != nil {
				t.Fatal("stale remaining bytes", s)
			}
		} else if s.Remaining == nil || *s.Remaining != 4096-charged-pending {
			t.Fatal("incorrect remaining bytes", s)
		}
		if s.Reason != reason || s.Charged != charged || s.Pending != pending {
			t.Fatalf("want %s, got %+v", reason, s)
		}
	}
	check("limit", 0, 3096)
	finish(false)
	check("ready", 0, 0)
	for _, size := range []int{1964, 1132} {
		done, why := p.AdmitFor(true, size, floor)
		if done == nil {
			t.Fatal(why)
		}
		done(true)
	}
	check("limit", 3096, 0)
	for _, size := range []int{1300, minFrame} {
		if done, why := p.AdmitFor(true, size, floor); done != nil || why != "limit" {
			t.Fatal(size, why)
		}
	}
	now = start.Add(-time.Second)
	check("clock", 3096, 0)
	now = start.Add(time.Minute)
	check("reserving", 3096, 0)
	must(t, p.Refresh())
	check("ready", 0, 0)
	must(t, p.Close())
}

func TestResume(t *testing.T) {
	path, now := fresh(t), start
	p := open(t, path, &now, 4096)
	must(t, p.Refresh())
	take(t, p, 4096)(true)
	must(t, p.Pause(time.Hour))
	must(t, p.Close())
	p = open(t, path, &now, 4096)
	deny(t, p, minFrame, "paused")
	now = now.Add(-time.Second)
	if p.Status(true).Reason != "clock" || p.Resume() != ErrClock {
		t.Fatal("clock rollback cleared pause")
	}
	now = start
	deny(t, p, minFrame, "paused")
	must(t, p.Resume())
	must(t, p.Close())
	p = open(t, path, &now, 4096)
	deny(t, p, minFrame, "limit")
	if s := p.Status(true); !s.Until.IsZero() || s.Charged != 4096 {
		t.Fatal(s)
	}
	now = now.Add(time.Hour)
	must(t, p.Refresh())
	denyIneligible, reason := p.Admit(false, minFrame)
	if denyIneligible != nil || reason != "ineligible" {
		t.Fatal(reason)
	}
	must(t, p.Pause(time.Hour))
	p.save = func(record) error { return ErrStorage }
	if p.Resume() != ErrStorage || p.Close() != ErrStorage {
		t.Fatal("lost resume failure")
	}
	p = open(t, path, &now, 4096)
	deny(t, p, minFrame, "paused")
	must(t, p.Close())
}
