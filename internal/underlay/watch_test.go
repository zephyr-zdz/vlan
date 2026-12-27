package underlay

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestNetworkSnapshots(t *testing.T) {
	const ip = "192.168.1.7/24"
	var s snapshot
	for i, tc := range []struct {
		links, routes []string
		want          NetworkChange
	}{
		{[]string{ip}, []string{"192.168.1.1", "fe80::1"}, ""},
		{[]string{ip}, []string{"fe80::1", "192.168.1.1"}, ""},
		{nil, nil, ""}, // temporary error, keep the last successful observations
		{[]string{ip}, []string{"fe80::1", "192.168.1.2"}, RouteChanged},
		{[]string{}, nil, LinkChanged},
		{[]string{}, []string{}, RouteChanged},
		{[]string{ip}, []string{}, LinkChanged},
	} {
		if got := s.update(snapshot{tc.links, tc.routes}); got != tc.want {
			t.Errorf("step %d: got %q, want %q", i, got, tc.want)
		}
	}
}

func TestMonitor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		m := NewMonitor()
		events := make(chan struct{}, 1)
		changes := make(chan NetworkChange, 10)
		var slept atomic.Int64
		now := func() time.Time { return time.Now().Add(time.Duration(slept.Load())) }
		var current atomic.Pointer[snapshot]
		current.Store(&snapshot{links: []string{"192.168.1.7/24"}, routes: []string{"192.168.1.1"}})
		read := func() snapshot { return *current.Load() }
		go m.watch(ctx, events, read, now, func(c NetworkChange) { changes <- c })
		synctest.Wait()
		check := func(want ...NetworkChange) {
			t.Helper()
			synctest.Wait()
			var got []NetworkChange
			for len(changes) > 0 {
				got = append(got, <-changes)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		}
		events <- struct{}{} // unrelated route
		time.Sleep(time.Second)
		check()
		current.Store(&snapshot{links: []string{"192.168.1.7/24"}, routes: []string{"192.168.1.2"}})
		events <- struct{}{} // same private address, different router
		time.Sleep(time.Second)
		check(RouteChanged)
		for range 100 {
			m.Moved()
		}
		time.Sleep(3 * time.Second)
		check(RouteChanged)
		slept.Store(int64(time.Hour)) // even when time spent asleep isn't on the monotonic clock
		time.Sleep(3 * time.Second)
		check(Woke)
		current.Store(&snapshot{links: []string{}, routes: []string{"192.168.1.2"}})
		time.Sleep(3 * time.Second) // no OS event, periodic check catches it
		check(LinkChanged)
		time.Sleep(3 * time.Second)
		check()
		for range 100 {
			m.Moved()
			time.Sleep(40 * time.Millisecond)
		}
		time.Sleep(3 * time.Second)
		check(RouteChanged, RouteChanged, RouteChanged)
		m.Moved()
		synctest.Wait()
		cancel()
		check()
	})
}

func TestMonitorStops(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewMonitor().Run(ctx, func(NetworkChange) {})
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("route listener did not stop")
	}
}
