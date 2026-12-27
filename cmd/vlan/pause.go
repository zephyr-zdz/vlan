package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/zephyr-zdz/vlan/internal/allowance"
	"github.com/zephyr-zdz/vlan/internal/node"
)

// The status socket may belong to a different, read-only user. Use only
// the ledger owner's private directory, never a path supplied in a message.
const (
	pauseDetails = "Requires a running node with relay_budget. Run as its owner with the same state directory.\n" +
		"Only forwarding for other members changes. Example: vlan relay pause 30m"
	pauseVersion = "vlan-relay-control-1"
	requestLife  = 5 * time.Second
)

var (
	errControl     = errors.New("relay control unavailable: check node version, owner, private state directory and relay budget")
	errUnconfirmed = errors.New("relay change not confirmed; check vlan status before retrying")
)

type nonce [16]byte

func freshNonce() (v nonce) {
	rand.Read(v[:])
	return v
}

type pauseRequest struct {
	Slot, ID nonce
	Issued   int64
	Action   string
	Duration time.Duration
}

type pauseReply struct {
	Version       string
	Slot, Receipt nonce
	Applied       bool
	Relay         *node.RelayStatus
}

func requestFile(ledger string, slot nonce) string {
	return fmt.Sprintf("%s.%x", ledger, slot)
}

func readPause(path string, value any) bool {
	if !privateBudgetFile(path) {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, value) != nil {
		return false
	}
	// Reject extra fields, duplicate keys and truncated or padded IDs.
	encoded, err := json.Marshal(value)
	return err == nil && bytes.Equal(encoded, data)
}

// Publish only a complete private file. The daemon alone replaces the
// reply. Racing clients cannot replace an already published request.
func publishPause(path string, value any, reply bool) error {
	dir := filepath.Dir(path)
	if !privateBudgetDir(dir) {
		return errControl
	}
	data, err := json.Marshal(value)
	if err != nil {
		return errControl
	}
	f, err := os.CreateTemp(dir, ".vlan-pause-")
	if err != nil {
		return errControl
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if f.Close() != nil || err != nil || !privateBudgetFile(f.Name()) {
		return errControl
	}
	if reply {
		var old pauseReply
		if _, err := os.Lstat(path); !os.IsNotExist(err) && (!readPause(path, &old) || old.Version != pauseVersion) {
			return errControl
		}
		// A Windows reader can briefly hold the old reply without delete
		// sharing. Retry replacement only, never the ledger operation.
		for attempt := 0; ; attempt++ {
			err = os.Rename(f.Name(), path)
			if err == nil || runtime.GOOS != "windows" || attempt == 4 {
				return err
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	return os.Link(f.Name(), path)
}

func applyPause(p *allowance.Policy, slot nonce, r pauseRequest, now time.Time) bool {
	age := now.Sub(time.Unix(0, r.Issued))
	if r.Slot != slot || r.ID == (nonce{}) || age < 0 || age > requestLife {
		return false
	}
	switch r.Action {
	case "pause":
		return p.Pause(r.Duration) == nil
	case "resume":
		return r.Duration == 0 && p.Resume() == nil
	}
	return false
}

// Only the daemon holding the ledger lock can start this loop. A fresh
// slot at startup and after each consumption makes old commands inert.
// This part is joined before Close, including a slow Sync in progress.
func servePause(ctx context.Context, ledger string, p *allowance.Policy, status func() node.Status) error {
	marker := ledger + ".control"
	original, err := os.Lstat(ledger)
	if err != nil {
		return errControl
	}
	reply := pauseReply{Version: pauseVersion, Slot: freshNonce()}
	if err := publishPause(marker, reply, true); err != nil {
		return errControl
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	defer func() {
		var last pauseReply
		if privateBudgetDir(filepath.Dir(ledger)) && readPause(marker, &last) && last.Slot == reply.Slot && last.Version == pauseVersion {
			os.Remove(marker)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		path := requestFile(ledger, reply.Slot)
		if _, err := os.Lstat(path); err != nil {
			continue
		}
		if !privateBudgetDir(filepath.Dir(ledger)) || !privateBudgetFile(ledger) {
			return errControl
		}
		if info, err := os.Lstat(ledger); err != nil || !os.SameFile(info, original) {
			return errControl
		}
		var req pauseRequest
		if !readPause(path, &req) || ctx.Err() != nil {
			continue
		}
		var current pauseReply
		if !readPause(marker, &current) || current.Version != pauseVersion || current.Slot != reply.Slot {
			return errControl
		}
		if ctx.Err() != nil {
			return nil
		}
		applied := applyPause(p, reply.Slot, req, time.Now())
		reply = pauseReply{Version: pauseVersion, Slot: freshNonce(), Receipt: req.ID, Applied: applied, Relay: status().Relay}
		if err := publishPause(marker, reply, true); err != nil {
			return errControl
		}
	}
}

func pauseCommand(f *flag.FlagSet) runner  { return relayChange(f, "pause") }
func resumeCommand(f *flag.FlagSet) runner { return relayChange(f, "resume") }

func relayChange(f *flag.FlagSet, action string) runner {
	config := f.String("config", nodeFile, "node configuration `FILE`")
	return func(ctx context.Context, args []string, out io.Writer) error {
		req := pauseRequest{Action: action, ID: freshNonce()}
		if action == "pause" {
			if len(args) != 1 {
				return errors.New("supply a duration, for example 30m")
			}
			d, err := time.ParseDuration(args[0])
			if err != nil || d < time.Second || d > 24*time.Hour {
				return errors.New("pause must last from 1s through 24h")
			}
			req.Duration = d
		}
		var c nodeConfig
		if loadConfig(*config, &c) != nil || c.NoRelay || c.RelayBudget.Bytes == 0 {
			return errControl
		}
		ledger, err := budgetPath(stateFile(*config), false)
		if err != nil {
			return errControl
		}
		marker := ledger + ".control"
		var start pauseReply
		if !readPause(marker, &start) || start.Version != pauseVersion || start.Slot == (nonce{}) || ctx.Err() != nil {
			return errControl
		}
		req.Slot, req.Issued = start.Slot, time.Now().UnixNano()
		path := requestFile(ledger, start.Slot)
		if publishPause(path, req, false) != nil {
			return errControl
		}
		defer func() {
			var own pauseRequest
			if privateBudgetDir(filepath.Dir(ledger)) && readPause(path, &own) && own == req {
				os.Remove(path)
			}
		}()
		ctx, cancel := context.WithTimeout(ctx, requestLife)
		defer cancel()
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return errUnconfirmed
			case <-tick.C:
			}
			var result pauseReply
			if !privateBudgetDir(filepath.Dir(ledger)) || !readPause(marker, &result) || result.Version != pauseVersion {
				return errUnconfirmed
			}
			if result.Slot == start.Slot {
				continue
			}
			if result.Receipt != req.ID || result.Relay == nil || result.Relay.Allowance == nil {
				return errUnconfirmed
			}
			writeRelayStatus(out, result.Relay)
			if !result.Applied {
				return errors.New("running node rejected the relay change")
			}
			if action == "pause" && result.Relay.Allowance.Until.IsZero() {
				return errors.New("pause was saved but no longer active at acknowledgement")
			}
			fmt.Fprintln(out, "Relay change saved.")
			return nil
		}
	}
}
