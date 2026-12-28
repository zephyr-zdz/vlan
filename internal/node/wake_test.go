package node

import (
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestWakeBinding(t *testing.T) {
	f := grants(t, 2)
	n := f.Node
	if n.wol != nil || n.RequestWake(t.Context(), "pc") != WakeUnconfirmed {
		t.Fatal("enabled by default")
	}
	r := wire.WakeParties{Requester: n.cfg.Identity.Public(), Helper: n.cfg.GatewayKeys[0], Target: n.cfg.GatewayKeys[1]}
	cfg := n.cfg
	cfg.Wake = &WakeConfig{Aliases: map[string]wire.WakeParties{"pc": r}}
	var err error
	n.wol, err = newWakeTransport(cfg)
	if err != nil {
		t.Fatal(err)
	}
	delete(cfg.Wake.Aliases, "pc")
	if n.wol.aliases["pc"] != r {
		t.Fatal("retained mutable rules")
	}
	if _, err := newWakeTransport(cfg); err == nil {
		t.Fatal("empty rules")
	}
	now := time.Now()
	n.self = f.r
	n.wol.binding = wakeBinding{[32]byte{1}, f.addr, now}
	p := &peer{info: wire.Peer{Key: r.Helper, IP: f.access[0].IP}, directAddr: f.r.Observed, direct: path{lastPong: now}}
	n.peers[r.Helper] = p
	c := wakeCall{n: n, run: t.Context(), b: n.wol.binding, local: n.self.IP, network: n.self.Network, peer: p, addr: p.directAddr, ip: p.info.IP, ask: wire.Wake{WakeParties: r}}
	if !c.valid(now) || c.valid(now.Add(32*time.Second)) || c.valid(now.Add(-time.Second)) {
		t.Fatal("clock bounds")
	}
	n.restored = true
	if c.valid(now) {
		t.Fatal("cache accepted")
	}
	n.restored = false
	n.peers[r.Target] = &peer{info: wire.Peer{Key: r.Target, IP: c.ip}}
	if c.valid(now) {
		t.Fatal("reused peer address")
	}
	delete(n.peers, r.Target)
	rotated := r.Helper
	rotated[31] ^= 1
	n.peers[rotated] = &peer{info: wire.Peer{Key: rotated, IP: f.access[1].IP}}
	if c.valid(now) {
		t.Fatal("short ID conflict")
	}
	delete(n.peers, rotated)
	n.resetRegistrationBindings()
	n.wol.binding = c.b
	if c.valid(now) {
		t.Fatal("reactivated retired operation")
	}
}
