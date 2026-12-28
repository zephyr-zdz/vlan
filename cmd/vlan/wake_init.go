//go:build linux || darwin

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/zephyr-zdz/vlan/internal/node"
)

// Only an explicit command can reserve the single system helper slot.
// No flags, environment variables or configuration values select paths.
func initWakeCommand(*flag.FlagSet) runner {
	return func(ctx context.Context, _ []string, out io.Writer) error {
		if runtime.GOOS != "linux" || os.Getuid() != os.Geteuid() {
			return errWake
		}
		home := wakeHome{config: "/etc/vlan", state: "/var/lib/vlan"}
		if err := home.provision(ctx); err != nil {
			return errWake
		}
		fmt.Fprintln(out, "Helper state initialized. Wake authorization and delivery remain disabled.")
		return nil
	}
}

// Tests substitute two private temporary directories.
type wakeHome struct{ config, state string }

func (h wakeHome) directory() string { return filepath.Join(h.state, "wake-helper") }

func (h wakeHome) provision(ctx context.Context) error {
	for _, dir := range []string{h.config, h.state} {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
			return errWake
		}
	}
	if ctx.Err() != nil || !trustedDir(h.config, false) || !privateBudgetDir(h.state) {
		return errWake
	}
	config, key := filepath.Join(h.config, nodeFile), filepath.Join(h.config, "node.key")
	if !privateBudgetFile(config) || !privateBudgetFile(key) {
		return errWake
	}
	var c nodeConfig
	if loadConfig(config, &c) != nil || c.WakeHelper == nil || c.PrivateKeyFile != "node.key" || c.check() != nil {
		return errWake
	}
	if _, _, err := node.ParseServerAddress(c.Server.Address); err != nil {
		return errWake
	}
	id, err := loadIdentity(key)
	if err != nil || c.checkWakeIdentity(id) != nil {
		return errWake
	}

	parent, err := os.Open(h.state)
	if err != nil {
		return errWake
	}
	defer parent.Close()
	// An empty or incomplete directory is also a reservation. A crash
	// must never turn a missing snapshot into a fresh allowance.
	if ctx.Err() != nil || os.Mkdir(h.directory(), 0700) != nil || parent.Sync() != nil {
		return errWake
	}
	store, err := lockWake(h.directory(), wakeScope(id.Public(), c.Server.PublicKey), true)
	if err != nil {
		return errWake
	}
	store.close()
	return nil
}
