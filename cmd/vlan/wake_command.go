package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
)

var errWakeArgs = errors.New("supply one wake alias or -audit, see vlan help wake")

const wakeVersion = "vlan-wake-owner-1"

type wakeOrder struct {
	Slot, ID nonce
	Issued   int64
	Alias    string
}

// Only the redacted last completion is available for audit. It is
// independent of the live operation and never includes a request ID.
type wakeCompletion struct {
	At    int64
	Stage node.WakeProgress
}

type wakeMarker struct {
	Version               string
	Slot, Active, Receipt nonce
	Stage                 node.WakeProgress
	Last                  wakeCompletion
}

func wakeCommand(f *flag.FlagSet) runner {
	audit := f.Bool("audit", false, "read the last requester completion only")
	structured := f.Bool("json", false, "print one JSON object per update")
	return func(ctx context.Context, args []string, out io.Writer) error {
		auditSet := false
		f.Visit(func(v *flag.Flag) {
			if v.Name == "audit" {
				auditSet = true
			}
		})
		if auditSet && !*audit || *audit && len(args) != 0 || !*audit && (len(args) != 1 || !wakeName.MatchString(args[0])) {
			return errWakeArgs
		}
		alias := ""
		if !*audit {
			alias = args[0]
		}
		dir := ""
		if runtime.GOOS == "linux" && os.Getuid() == os.Geteuid() {
			dir = "/var/lib/vlan/wake-requester"
		}
		return runWakeOwner(ctx, dir, alias, out, *structured)
	}
}

func wakePrivate(dir string) bool {
	return filepath.IsAbs(dir) && filepath.Clean(dir) == dir && privateBudgetDir(dir)
}

func wakeRead(dir string, m *wakeMarker) bool {
	return wakePrivate(dir) && readPause(filepath.Join(dir, "control"), m) &&
		m.Version == wakeVersion && m.Slot != (nonce{}) && m.Stage <= node.WakeWritten &&
		m.Last.Stage <= node.WakeObserved
}

func runWakeOwner(ctx context.Context, dir, alias string, out io.Writer, structured bool) error {
	report := func(stage node.WakeProgress, status string, at int64) error {
		names := [...]string{"unconfirmed", "accepted", "written", "observed"}
		details := [...]string{"unavailable, denied or no confirmation", "helper accepted, write unconfirmed", "helper queued the local packet, registration unconfirmed", "fresh authenticated registration observed after write"}
		stamp := ""
		if at > 0 {
			stamp = time.Unix(at, 0).UTC().Format(time.RFC3339)
		}
		var err error
		if structured {
			err = json.NewEncoder(out).Encode(struct {
				Status string `json:"status"`
				Stage  string `json:"stage"`
				At     string `json:"at,omitempty"`
			}{status, names[stage], stamp})
		} else {
			if stamp != "" {
				stamp += " "
			}
			_, err = fmt.Fprintf(out, "%s%s %s: %s. No boot guarantee.\n", stamp, status, names[stage], details[stage])
		}
		if err != nil || status != "progress" && status != "audit" && (status != "final" || stage < node.WakeWritten) {
			return errReported
		}
		return nil
	}
	var m wakeMarker
	if ctx.Err() != nil || !wakeRead(dir, &m) {
		return report(0, "unavailable", 0)
	}
	if alias == "" {
		if m.Last.At <= 0 {
			return report(0, "unavailable", 0)
		}
		return report(m.Last.Stage, "audit", m.Last.At)
	}
	start := time.Now()
	q := wakeOrder{m.Slot, freshNonce(), start.UnixNano(), alias}
	path := requestFile(filepath.Join(dir, "request"), q.Slot)
	if ctx.Err() != nil || m.Active != (nonce{}) || publishPause(path, q, false) != nil {
		return report(0, "unavailable", 0)
	}
	defer withdrawWake(dir, path, q)
	ctx, cancel := context.WithTimeout(ctx, 97*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var stage node.WakeProgress
	for {
		select {
		case <-ctx.Done():
			withdrawWake(dir, path, q)
			if errors.Is(ctx.Err(), context.Canceled) {
				return report(stage, "cancelled", 0)
			}
			return report(stage, "timeout", 0)
		case <-tick.C:
		}
		var r wakeMarker
		if !wakeRead(dir, &r) {
			return report(stage, "interrupted", 0)
		}
		switch {
		case r.Receipt == q.ID && r.Last.At > 0 && r.Last.Stage >= stage:
			return report(r.Last.Stage, "final", 0)
		case r.Active == q.ID && r.Slot == q.Slot:
			if r.Stage > stage {
				stage = r.Stage
				if err := report(stage, "progress", 0); err != nil {
					return err
				}
			}
		case r.Slot != q.Slot || r.Active != (nonce{}):
			return report(stage, "interrupted", 0)
		case time.Since(start) >= requestLife:
			return report(stage, "timeout", 0)
		}
	}
}

func withdrawWake(dir, path string, q wakeOrder) {
	var own wakeOrder
	if wakePrivate(dir) && readPause(path, &own) && own == q {
		removeControl(path)
	}
}
