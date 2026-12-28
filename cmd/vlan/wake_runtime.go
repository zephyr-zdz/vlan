package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

type wakeHome struct{ config, state string }

func (h wakeHome) directory() string { return filepath.Join(h.state, "wake-helper") }

// Only the fixed installed files can opt in. Check before reading them.
// A disabled or unsupported platform supplies the zero value.
type wakePlatform struct {
	wakeHome
	driver wakeDriver
	owner  func(context.Context, string, *node.Node) error
}

func (p wakePlatform) trusted(path, role string) bool {
	return p.owner != nil && os.Getuid() == os.Geteuid() && path == filepath.Join(p.config, role+".json") &&
		privateBudgetDir(p.config) && privateBudgetFile(path) && privateBudgetFile(filepath.Join(p.config, role+".key"))
}

func (c serverConfig) wakeCoordinator(enabled bool) coord.Config {
	cfg := c.coord()
	if enabled && c.PrivateKeyFile == "server.key" {
		for _, r := range c.WakeRules {
			cfg.WakeRules = append(cfg.WakeRules, wire.WakeParties(r))
		}
	}
	return cfg
}

type wakeRuntime struct {
	config  *node.WakeConfig
	control func(context.Context, *node.Node) error
	close   func()
}

func (w wakeRuntime) run(ctx context.Context, n *node.Node, log *slog.Logger) error {
	if w.control(ctx, n) != nil {
		log.Warn("local wake control unavailable")
	}
	// A control failure must not stop ordinary node service.
	<-ctx.Done()
	return nil
}

func (p wakePlatform) attach(ctx context.Context, c nodeConfig, id *wire.Identity) wakeRuntime {
	var off wakeRuntime
	if p.owner == nil || ctx.Err() != nil || c.PrivateKeyFile != "node.key" || (c.WakeHelper == nil && c.WakeRequester == nil) ||
		!wakePrivate(p.state) || c.checkWakeBindings() != nil || c.checkWakeIdentity(id) != nil {
		return off
	}
	w := &node.WakeConfig{Aliases: make(map[string]wire.WakeParties)}
	if c.WakeRequester != nil {
		dir := filepath.Join(p.state, "wake-requester")
		if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			return off
		}
		if !wakePrivate(dir) {
			return off
		}
		for _, r := range c.WakeRequester {
			w.Aliases[r.Alias] = wire.WakeParties{Requester: id.Public(), Helper: r.Helper, Target: r.Target}
		}
		return wakeRuntime{config: w, control: func(ctx context.Context, n *node.Node) error { return p.owner(ctx, dir, n) }}
	}

	h := c.WakeHelper
	local, _ := net.ParseMAC(h.LocalMAC)
	port, ok := p.driver.inspect(h.Interface)
	if !ok || port.local != wakeMAC(local) || port.index <= 0 {
		return off
	}
	var rules []wakeRule
	for _, t := range h.Targets {
		dst, _ := net.ParseMAC(t.TargetMAC)
		parties := wire.WakeParties{Requester: t.Requester, Helper: id.Public(), Target: t.Target}
		w.Aliases[t.Alias] = parties
		rules = append(rules, wakeRule{t.Alias, parties, port, wakeMAC(dst)})
	}
	link := wakeLink{driver: p.driver, name: h.Interface, port: port, rules: rules, fd: -1}
	helper, err := openWake(p.directory(), id, c.Server.PublicKey, rules, wakeBoundary{ethernet: link.present, write: link.send})
	if err != nil {
		return off
	}
	if ctx.Err() != nil || !link.open() {
		helper.close()
		return off
	}
	w.Deliver = helper.deliver
	// The caller joins Node.Run (including its helper worker) first.
	return wakeRuntime{config: w, close: func() { helper.close(); link.close() }}
}

// Only the Linux adapter constructs this table outside tests. The caller
// cannot supply an Ethernet header, payload, protocol or device index.
type wakeDriver struct {
	inspect func(string) (wakePort, bool)
	socket  func() (int, error)
	bind    func(int, int) error
	bound   func(int, wakePort) bool
	write   func(int, [116]byte) (int, error)
	close   func(int) error
}

type wakeLink struct {
	driver wakeDriver
	name   string
	port   wakePort
	rules  []wakeRule
	fd     int
}

func (l *wakeLink) present(p wakePort) bool {
	got, ok := l.driver.inspect(l.name)
	return ok && got == p && p == l.port && (l.fd < 0 || l.driver.bound(l.fd, p))
}

func (l *wakeLink) open() bool {
	if !l.present(l.port) {
		return false
	}
	fd, err := l.driver.socket()
	if err != nil {
		return false
	}
	l.fd = fd
	if l.driver.bind(fd, l.port.index) != nil || !l.ready() {
		l.close()
		return false
	}
	return true
}

func (l *wakeLink) close() {
	if l.fd >= 0 {
		l.driver.close(l.fd)
		l.fd = -1
	}
}

func (l *wakeLink) ready() bool {
	return l.fd >= 0 && l.present(l.port)
}

func (l *wakeLink) send(f wakeFrame, live func() bool) bool {
	for _, r := range l.rules {
		if f != r.frame() || r.port != l.port || !r.destination.individual() || r.destination == r.port.local {
			continue
		}
		var b [116]byte
		copy(b[:6], r.destination[:])
		copy(b[6:12], r.port.local[:])
		b[12], b[13] = 0x08, 0x42
		copy(b[14:], f.payload[:])
		if !l.ready() || !live() {
			return false
		}
		n, err := l.driver.write(l.fd, b)
		return err == nil && n == len(b)
	}
	return false
}
