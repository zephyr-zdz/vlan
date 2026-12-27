package node

import (
	"io"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestRelayReadiness(t *testing.T) {
	n, _, _, _ := relayFixture(t)
	now := time.Now()
	check := func(reason string) {
		t.Helper()
		if s := n.relayStatus(now); s.Reason != reason || s.Ready != (reason == "registered") {
			t.Fatalf("want %s, got %+v", reason, s)
		}
	}
	check("not_running")
	n.running = true
	check("no_membership")
	n.self.Time, n.lastAck = 1, now
	check("registered")
	n.cfg.NoRelay = true
	check("disabled")
	n.cfg.NoRelay = false
	now = now.Add(serverTimeout)
	check("unconfirmed")
	n.restored, n.confirmed = true, now
	check("cached_membership")
	now = now.Add(keepFor + time.Second)
	check("no_membership")
	n.expire()
	check("no_membership")
}

type relayWriter struct {
	Conn
	write func([]byte) (int, error)
}

func (w relayWriter) WriteToUDPAddrPort(packet []byte, _ netip.AddrPort) (int, error) {
	return w.write(packet)
}

func TestRelayAccounting(t *testing.T) {
	n, a, b, c := relayFixture(t)
	body := wire.RelayBody(b.info.Key, c.Seal(wire.TypePing, nil))
	control := func() { n.forward(a, body, time.Now()) }
	message := make([]byte, 64)
	message[0] = 4
	tunnel := func(m []byte) { n.handleTunnelFrame(a.info.Key, c.SealTunnel(wire.TypeRelay, b.info.Key, m)) }
	var size uint64
	n.conn = relayWriter{write: func(p []byte) (int, error) {
		size = uint64(len(p))
		return len(p), nil
	}}
	check := func(control, tunnel uint64, active int) {
		t.Helper()
		s := n.relayStatus(time.Now())
		if s.ControlBytes != control || s.TunnelBytes != tunnel || s.ActiveSessions != active {
			t.Fatalf("want control=%d tunnel=%d active=%d, got %+v", control, tunnel, active, s)
		}
	}
	n.cfg.NoRelay = true
	control()
	tunnel(message)
	n.cfg.NoRelay = false
	n.SendTunnel(b.info.Key, [][]byte{message})
	n.handleTunnelFrame(a.info.Key, c.SealTunnel(wire.TypeRelayed, b.info.Key, message))
	bad := c.SealTunnel(wire.TypeRelay, b.info.Key, message)
	bad[len(bad)-1] ^= 1
	n.handleTunnelFrame(a.info.Key, bad)
	check(0, 0, 0)
	control()
	controlBytes := size
	if controlBytes == 0 {
		t.Fatal("no forwarded control datagram")
	}
	check(controlBytes, 0, 0)
	tunnel(message[:32]) // empty transport keepalive
	tunnelBytes := size
	message[0] = 1 // handshake
	tunnel(message)
	tunnelBytes += size
	check(controlBytes, tunnelBytes, 0)
	message[0] = 4
	tunnel(message)
	tunnelBytes += size
	check(controlBytes, tunnelBytes, 1)
	n.remove(a.info.Key)
	check(controlBytes, tunnelBytes, 0)
}

func TestRelayFailedWrites(t *testing.T) {
	for _, write := range []func([]byte) (int, error){
		func(p []byte) (int, error) { return len(p), io.ErrClosedPipe },
		func(p []byte) (int, error) { return len(p) - 1, nil },
	} {
		n, a, b, c := relayFixture(t)
		n.conn = relayWriter{write: write}
		n.forward(a, wire.RelayBody(b.info.Key, c.Seal(wire.TypePing, nil)), time.Now())
		message := make([]byte, 64)
		message[0] = 4
		n.handleTunnelFrame(a.info.Key, c.SealTunnel(wire.TypeRelay, b.info.Key, message))
		if s := n.relayStatus(time.Now()); s.ControlBytes != 0 || s.TunnelBytes != 0 || s.ActiveSessions != 0 {
			t.Fatalf("counted a failed write: %+v", s)
		}
	}
}

func TestRelaySessionLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var r relayStats
		a, b := wire.Key{1}, wire.Key{2}
		data := make([]byte, 64)
		data[0] = 4
		r.forwarded(0, a, b, 148, data)
		time.Sleep(relayIdle / 2)
		r.forwarded(0, b, a, 148, data)
		time.Sleep(relayIdle / 2)
		if size, active := r.snapshot(time.Now()); size != 296 || active != 1 {
			t.Fatalf("reverse traffic: %d bytes, %d pairs", size, active)
		}
		time.Sleep(relayIdle / 2)
		if size, active := r.snapshot(time.Now()); size != 296 || active != 0 {
			t.Fatalf("idle: %d bytes, %d pairs", size, active)
		}
		for i := range maxRelaySessions + 1 {
			r.forwarded(0, a, wire.Key{2, byte(i), byte(i >> 8)}, 148, data)
		}
		if _, active := r.snapshot(time.Now()); active != maxRelaySessions || r.sessions[relayPair{a, b}] != nil {
			t.Fatal("did not evict the oldest pair")
		}
		r.remove(a)
		r.forwarded(0, a, b, 148, data) // successful in-flight write after removal
		if size, active := r.snapshot(time.Now()); size != 148*(maxRelaySessions+4) || active != 0 {
			t.Fatalf("late completion: %d bytes, %d pairs", size, active)
		}
	})
}

func TestRelayRemovalDuringWrite(t *testing.T) {
	n, a, b, c := relayFixture(t)
	n.conn = relayWriter{write: func(packet []byte) (int, error) {
		// Membership changes after authentication but before accounting.
		n.mu.Lock()
		n.remove(a.info.Key)
		n.mu.Unlock()
		return len(packet), nil
	}}
	message := make([]byte, 64)
	message[0] = 4
	frame := c.SealTunnel(wire.TypeRelay, b.info.Key, message)
	n.handleTunnelFrame(a.info.Key, frame)
	if s := n.relayStatus(time.Now()); s.TunnelBytes != uint64(len(frame)) || s.ActiveSessions != 0 {
		t.Fatalf("completed write recreated a revoked pair or lost bytes: %+v", s)
	}
}
