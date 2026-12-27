package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/zephyr-zdz/vlan/internal/allowance"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

type relayBudget struct {
	Bytes   uint64       `json:"bytes_per_utc_hour"`
	Network netip.Prefix `json:"network"`
}

// Only absence means unlimited. In particular, don't let a null, duplicate
// field or a misspelled period turn the budget off.
func (b *relayBudget) UnmarshalJSON(data []byte) error {
	invalid := fmt.Errorf("relay_budget requires one private network and bytes_per_utc_hour from %d to %d", node.MinRelayBudget, int64(math.MaxInt64))
	d := json.NewDecoder(bytes.NewReader(data))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') || b.Bytes != 0 {
		return invalid
	}
	var budget relayBudget
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return invalid
		}
		switch key {
		case "bytes_per_utc_hour":
			if budget.Bytes != 0 || d.Decode(&budget.Bytes) != nil || budget.Bytes < node.MinRelayBudget || budget.Bytes > math.MaxInt64 {
				return invalid
			}
		case "network":
			if budget.Network.IsValid() || d.Decode(&budget.Network) != nil || wire.CheckNetwork(budget.Network) != nil {
				return invalid
			}
		default:
			return invalid
		}
	}
	if budget.Bytes == 0 || !budget.Network.IsValid() {
		return invalid
	}
	*b = budget
	return nil
}

func budgetScope(state string, key wire.Key, c nodeConfig) allowance.Scope {
	return allowance.Scope{Node: key, Server: c.Server.PublicKey, Network: c.RelayBudget.Network, Profile: filepath.Base(state)}
}

// The ledger and lock share an inode. Never accept a ledger path from JSON.
func budgetPath(state string, create bool) (string, error) {
	if dir := os.Getenv("STATE_DIRECTORY"); dir != "" && !filepath.IsAbs(dir) || strings.Contains(filepath.Base(state), ":") {
		return "", allowance.ErrStorage
	}
	path, err := filepath.Abs(state + ".relay")
	if err != nil || !privateBudgetDir(filepath.Dir(path)) || !create && !privateBudgetFile(path) {
		return "", allowance.ErrStorage
	}
	return path, nil
}

func initBudgetCommand(flags *flag.FlagSet) runner {
	path := flags.String("config", nodeFile, "node configuration `FILE`")
	return func(_ context.Context, _ []string, out io.Writer) error {
		c := nodeConfig{Listen: ":0"}
		if err := loadConfig(*path, &c); err != nil {
			return err
		}
		if err := c.check(); err != nil {
			return err
		}
		if c.NoRelay || c.RelayBudget.Bytes == 0 {
			return errors.New("set relay_budget and remove no_relay before initializing")
		}
		if _, _, err := node.ParseServerAddress(c.Server.Address); err != nil {
			return errors.New("invalid server.address")
		}
		listen := c.Listen
		if strings.HasPrefix(listen, ":") {
			listen = "0.0.0.0" + listen
		}
		if _, err := netip.ParseAddrPort(listen); err != nil {
			return errors.New("relay init requires a numeric listen address or :PORT")
		}
		state := stateFile(*path)
		file, err := budgetPath(state, true)
		if err != nil {
			return errors.New("relay init requires a private state directory")
		}
		id, err := loadIdentity(beside(*path, c.PrivateKeyFile))
		if err != nil {
			return errors.New("cannot load node identity")
		}
		if _, err := id.Channel(c.Server.PublicKey); err != nil {
			return errors.New("invalid server public key")
		}
		if err := allowance.Create(file, budgetScope(state, id.Public(), c)); err != nil {
			return errors.New("cannot initialize relay budget; check permissions and existing state, never replace a live ledger")
		}
		fmt.Fprintln(out, "Relay budget initialized. Restart the node to use it.")
		return nil
	}
}

// Open once for this run, including when the node has no interface.
// Never provision on startup. A failed open must still permit local traffic.
func attachBudget(cfg *node.Config, state string, c nodeConfig) (string, func()) {
	if c.NoRelay || c.RelayBudget.Bytes == 0 {
		return "", func() {}
	}
	scope := budgetScope(state, cfg.Identity.Public(), c)
	file, err := budgetPath(state, false)
	if err == nil {
		cfg.Allowance, err = allowance.Open(file, scope, &c.RelayBudget.Bytes)
	}
	if err != nil {
		cfg.Allowance = allowance.Unavailable(scope, c.RelayBudget.Bytes)
		cfg.Log.Warn("relay budget unavailable, refusing transit", "err", err)
		return "", func() {}
	}
	p, log := cfg.Allowance, cfg.Log
	return file, func() {
		if err := p.Close(); err != nil {
			log.Warn("cannot close relay budget", "err", err)
		}
	}
}
