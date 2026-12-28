package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

type wakeLab struct {
	t            *testing.T
	dir          string
	self, server *wire.Identity
	channel      *wire.Channel
	rule         wakeRule
	boundary     wakeBoundary
	h            *wakeHelper
	now          time.Time
	calls        int
	frames       []wakeFrame
}

func wakeIdentity(t *testing.T) *wire.Identity {
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func newWakeLab(t *testing.T) *wakeLab {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("private wake state unsupported")
	}
	l := &wakeLab{t: t, dir: privateFixtureDir(t), self: wakeIdentity(t), server: wakeIdentity(t), now: time.Unix(1800000000, 0)}
	l.must(os.Chmod(l.dir, 0700))
	c, err := l.server.Channel(l.self.Public())
	l.must(err)
	l.channel = c
	l.rule = wakeRule{"desktop", wire.WakeParties{Requester: wakeIdentity(t).Public(), Helper: l.self.Public(), Target: wakeIdentity(t).Public()}, wakePort{7, wakeMAC{2, 1, 2, 3, 4, 5}}, wakeMAC{2, 6, 7, 8, 9, 10}}
	l.boundary = wakeBoundary{
		current:  func(wire.WakeParties) [32]byte { return [32]byte{42} },
		ethernet: func(port wakePort) bool { return port == l.rule.port },
		exchange: func(p []byte) []byte { return l.reply(p, wire.TypeWakePermit, nil) },
		write:    func(f wakeFrame, _ func() bool) bool { l.frames = append(l.frames, f); return true },
	}
	s, err := lockWake(l.dir, wakeScope(l.self.Public(), l.server.Public()), true)
	l.must(err)
	s.close()
	l.restart()
	t.Cleanup(func() { l.h.close() })
	return l
}

func (l *wakeLab) must(err error) {
	l.t.Helper()
	if err != nil {
		l.t.Fatal(err)
	}
}

func (l *wakeLab) restart() {
	l.t.Helper()
	if l.h != nil {
		l.h.close()
	}
	h, err := openWake(l.dir, l.self, l.server.Public(), []wakeRule{l.rule}, l.boundary)
	l.must(err)
	l.h = h
	h.now = func() time.Time { return l.now }
}

func (l *wakeLab) reply(p []byte, kind wire.Type, edit func(*wire.Wake)) []byte {
	l.calls++
	typ, b, err := l.channel.Open(p)
	w, ok := wire.ParseWake(b)
	if err != nil || typ != wire.TypeWakeRedeem || !ok || w.WakeParties != l.rule.parties ||
		w.Binding != [32]byte{42} || w.Nonce == [16]byte{} || w.Permit != [16]byte{} {
		l.t.Error("unexpected redemption")
	}
	w.Permit = [16]byte{9}
	if edit != nil {
		edit(&w)
	}
	return l.channel.Seal(kind, w.Body())
}

func (l *wakeLab) ask(i byte) wire.Wake {
	return wire.Wake{WakeParties: l.rule.parties, Request: [16]byte{i}, Ticket: [16]byte{i, 1}}
}

func (l *wakeLab) attempt(i byte) wakeOutcome {
	return l.h.attempt(l.rule.parties.Requester, l.rule.name, l.ask(i))
}

func TestWakeFrame(t *testing.T) {
	l := newWakeLab(t)
	if l.attempt(1) != wakeSent || len(l.frames) != 1 {
		t.Fatal("no local write")
	}
	f := l.frames[0]
	expected := append(bytes.Repeat([]byte{255}, 6), bytes.Repeat(l.rule.destination[:], 16)...)
	if f.port != l.rule.port || f.destination != l.rule.destination || !bytes.Equal(f.payload[:], expected) {
		t.Fatal("wrong unicast frame")
	}
	data, err := os.ReadFile(l.h.store.path)
	l.must(err)
	p := l.rule.parties
	for _, raw := range [][]byte{[]byte(l.rule.name), l.rule.destination[:], l.rule.port.local[:], p.Requester[:], p.Helper[:], p.Target[:]} {
		if bytes.Contains(data, raw) {
			t.Fatal("local mapping in state")
		}
	}
	if l.h.events[0] != (wakeEvent{l.now.Unix(), wakeSent}) {
		t.Fatal("missing audit")
	}
}

func TestWakeRules(t *testing.T) {
	l := newWakeLab(t)
	l.h.close()
	reject := func(rules ...wakeRule) {
		t.Helper()
		if h, err := openWake(l.dir, l.self, l.server.Public(), rules, l.boundary); err != errWake || h != nil {
			t.Fatal("unsafe rule accepted")
		}
	}
	reject()
	r := l.rule
	for _, mac := range []wakeMAC{{}, {255, 255, 255, 255, 255, 255}, {1, 2, 3, 4, 5, 6}, r.port.local} {
		bad := r
		bad.destination = mac
		reject(bad)
	}
	for _, edit := range []func(*wakeRule){
		func(r *wakeRule) { r.name = "../device" },
		func(r *wakeRule) { r.port.index++ },
		func(r *wakeRule) { r.port.local[5]++ },
		func(r *wakeRule) { r.parties.Helper = r.parties.Target },
		func(r *wakeRule) { r.parties.Requester = wire.Key{} },
		func(r *wakeRule) { r.parties.Target = r.parties.Requester },
	} {
		bad := r
		edit(&bad)
		reject(bad)
	}
	dup := r
	dup.destination[5]++
	dup.parties.Target = wakeIdentity(t).Public()
	reject(r, dup)
	dup.name = "other"
	dup.destination = r.destination
	reject(r, dup)
}

func TestWakeDeny(t *testing.T) {
	l := newWakeLab(t)
	for _, name := range []string{"Desktop", "desktop ", "", "10.0.0.1", "desktop;cmd"} {
		if l.h.attempt(l.rule.parties.Requester, name, l.ask(1)) != wakeDenied {
			t.Fatal("unknown alias")
		}
		l.now = l.now.Add(time.Second)
	}
	if l.h.attempt(l.rule.parties.Target, l.rule.name, l.ask(1)) != wakeDenied {
		t.Fatal("wrong sender")
	}
	for _, edit := range []func(*wire.Wake){
		func(w *wire.Wake) { w.Requester[31] ^= 1 },
		func(w *wire.Wake) { w.Helper[31] ^= 1 },
		func(w *wire.Wake) { w.Target[31] ^= 1 },
		func(w *wire.Wake) { w.Ticket = [16]byte{} },
		func(w *wire.Wake) { w.Request = [16]byte{} },
		func(w *wire.Wake) { w.Binding[0] = 1 },
		func(w *wire.Wake) { w.Permit[0] = 1 },
	} {
		l.now = l.now.Add(time.Second)
		w := l.ask(1)
		edit(&w)
		if l.h.attempt(l.rule.parties.Requester, l.rule.name, w) != wakeDenied {
			t.Fatal("malformed request")
		}
	}
	if l.calls != 0 {
		t.Fatal("contacted coordinator")
	}
	var replay []byte
	for _, exchange := range []func([]byte) []byte{
		func([]byte) []byte { return nil },
		func(p []byte) []byte { return l.reply(p, wire.TypeGatewayGrant, nil) },
		func(p []byte) []byte { return l.reply(p, wire.TypeWakePermit, func(w *wire.Wake) { w.Ticket[0]++ }) },
		func(p []byte) []byte { return l.reply(p, wire.TypeWakePermit, func(w *wire.Wake) { w.Binding[0]++ }) },
		func(p []byte) []byte { return l.reply(p, wire.TypeWakePermit, func(w *wire.Wake) { w.Target[31]++ }) },
		func(p []byte) []byte {
			replay = l.reply(p, wire.TypeWakePermit, nil)
			l.now = l.now.Add(2 * time.Second)
			return replay
		},
		func([]byte) []byte { return replay },
		func(p []byte) []byte { b := l.reply(p, wire.TypeWakePermit, nil); b[len(b)-1] ^= 1; return b },
	} {
		l.h.io.exchange = exchange
		l.now = l.now.Add(time.Second)
		if l.attempt(1) != wakeDenied {
			t.Fatal("accepted invalid permit")
		}
	}
	if len(l.frames) != 0 || l.h.store.state.Recent[0].At != 0 {
		t.Fatal("denial had side effects")
	}
}

func TestWakeRestart(t *testing.T) {
	l := newWakeLab(t)
	l.h.io.write = func(wakeFrame, func() bool) bool {
		state, ok := l.h.store.read()
		if !ok || state.Recent[0].At != l.now.UnixNano() {
			t.Fatal("not durable before write")
		}
		return false
	}
	if l.attempt(1) != wakeFailed || l.h.events[0].outcome != wakeFailed {
		t.Fatal("write failed")
	}
	l.restart()
	l.now = l.now.Add(-time.Second)
	if l.attempt(2) != wakeDenied {
		t.Fatal("rollback after restart")
	}
	l.now = l.now.Add(30 * time.Second)
	if l.attempt(2) != wakeDenied {
		t.Fatal("cooldown")
	}
	l.now = l.now.Add(time.Minute)
	if l.attempt(1) != wakeDenied || l.calls != 1 {
		t.Fatal("replayed")
	}
	for i := byte(2); i <= 6; i++ {
		l.now = l.now.Add(time.Minute)
		if l.attempt(i) != wakeSent {
			t.Fatal("under quota")
		}
	}
	l.restart()
	l.now = l.now.Add(time.Minute)
	if l.attempt(7) != wakeDenied {
		t.Fatal("actor quota")
	}
	l.now = l.now.Add(time.Hour)
	if l.attempt(7) != wakeSent {
		t.Fatal("expired charge")
	}
	l.now = l.now.Add(-time.Second)
	if l.attempt(8) != wakeDenied {
		t.Fatal("backwards clock")
	}
}

func TestWakeParallel(t *testing.T) {
	l := newWakeLab(t)
	var g sync.WaitGroup
	for i := range 64 {
		g.Go(func() { l.attempt(byte(i + 1)) })
	}
	g.Wait()
	if len(l.frames) != 1 || l.calls != 1 || l.h.cursor != 1 {
		t.Fatal("parallel admission")
	}
	l.now = l.now.Add(time.Minute)
	l.h.io.exchange = func([]byte) []byte { l.calls++; return nil }
	for range 100 {
		l.attempt(100) // distinct from every racing ticket
	}
	if l.calls != 2 || l.h.cursor != 2 {
		t.Fatal("unbounded rejected work")
	}
}

func TestWakeState(t *testing.T) {
	l := newWakeLab(t)
	s := l.h.store
	deny := func() {
		t.Helper()
		if again, err := lockWake(l.dir, s.state.Scope, false); err != errWake || again != nil {
			t.Fatal("unsafe state accepted")
		}
	}
	deny() // existing writer
	l.h.close()
	if _, err := lockWake(l.dir, [32]byte{3}, false); err != errWake {
		t.Fatal("wrong scope")
	}
	if _, err := lockWake(l.dir, s.state.Scope, true); err != errWake {
		t.Fatal("reinitialized")
	}
	l.must(os.Chmod(l.dir, 0755))
	deny()
	l.must(os.Chmod(l.dir, 0700))
	l.must(os.Chmod(s.path, 0644))
	deny()
	l.must(os.Chmod(s.path, 0600))
	other := filepath.Join(l.dir, "other")
	l.must(os.Link(s.path, other))
	deny()
	l.must(os.Remove(other))
	l.must(os.Rename(s.path, other))
	deny()
	l.must(os.Symlink(other, s.path))
	deny()
	l.must(os.Remove(s.path))
	l.must(os.Rename(other, s.path))
	link := filepath.Join(l.dir, "link")
	l.must(os.Symlink(l.dir, link))
	if _, err := lockWake(link, s.state.Scope, false); err != errWake {
		t.Fatal("directory link")
	}
	l.restart()
	l.must(os.WriteFile(s.path, []byte("damaged"), 0600))
	if l.attempt(1) != wakeDenied || len(l.frames) != 0 || !l.h.store.failed {
		t.Fatal("ignored storage failure")
	}
	l.h.close()
	deny()
	bad := s.state
	bad.Recent[1] = wakeCharge{1, [32]byte{1}, [32]byte{2}, [32]byte{3}}
	l.must(os.WriteFile(s.path, bad.encode(), 0600))
	deny()
	data := s.state.encode()
	data[len(data)-1] ^= 1
	l.must(os.WriteFile(s.path, data, 0600))
	deny()
}

func TestWakeFinalCheck(t *testing.T) {
	for _, cause := range []string{"revocation", "device", "expiry", "rollback"} {
		t.Run(cause, func(t *testing.T) {
			l := newWakeLab(t)
			l.h.io.ethernet = func(wakePort) bool {
				if l.h.store.state.Recent[0].At != 0 {
					switch cause {
					case "device":
						return false
					case "revocation":
						l.h.io.current = func(wire.WakeParties) [32]byte { return [32]byte{} }
					case "expiry":
						l.now = l.now.Add(2 * time.Second)
					case "rollback":
						l.now = l.now.Add(-time.Second)
					}
				}
				return true
			}
			if l.attempt(1) != wakeDenied || len(l.frames) != 0 {
				t.Fatal("late delivery")
			}
			l.restart()
			l.now = l.now.Add(time.Minute * 2)
			if l.attempt(1) != wakeDenied || l.calls != 1 {
				t.Fatal("lost consumption")
			}
		})
	}
}

func TestWakeGlobal(t *testing.T) {
	var s wakeState
	at := time.Unix(1800000000, 0)
	for i := range 21 {
		k := byte(i + 1)
		q := wakeCharge{At: at.Add(time.Second * time.Duration(i)).UnixNano(), Actor: [32]byte{k%4 + 1}, Target: [32]byte{k}, Ticket: [32]byte{k}}
		if s.allows(q) != (i < 20) {
			t.Fatal("wrong global quota", i)
		}
		if i == 20 {
			q.At = at.Add(time.Hour).UnixNano()
			if !s.allows(q) {
				t.Fatal("still charged at rollover")
			}
			return
		}
		copy(s.Recent[1:], s.Recent[:])
		s.Recent[0] = q
	}
}

func TestWakeGlobalRestart(t *testing.T) {
	l := newWakeLab(t)
	s := l.h.store
	for i := range 20 {
		k := byte(i + 1)
		if !s.consume(wakeCharge{At: l.now.UnixNano(), Actor: [32]byte{k%4 + 1}, Target: [32]byte{k}, Ticket: [32]byte{k}}) {
			t.Fatal("under quota", i)
		}
		l.now = l.now.Add(time.Second)
	}
	l.restart()
	if l.attempt(100) != wakeDenied || l.calls != 0 {
		t.Fatal("lost global limit")
	}
	l.now = l.now.Add(time.Hour)
	if l.attempt(100) != wakeSent {
		t.Fatal("no rollover")
	}
	l.restart()
	if l.h.store.state.Recent[19].Ticket != [32]byte{2} {
		t.Fatal("wrong eviction")
	}
}
