package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// The daemon always supplies its own state path. No request selects a file.
// Never pass a path, JSON decoder error or untrusted text to the report.
func readinessFile(path string, dst any) string {
	const limit = 2 << 20
	if strings.HasPrefix(filepath.ToSlash(path), "//") {
		return "unreadable"
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "missing"
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return "unreadable"
	}
	f, err := os.Open(path)
	if err != nil {
		return "unreadable"
	}
	defer f.Close()
	// A save can atomically replace the file between Lstat and Open.
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return "unreadable"
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return "unreadable"
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF || !uniqueFields(json.NewDecoder(bytes.NewReader(data)), 0) {
		return "invalid"
	}
	return ""
}

// Encoding/json otherwise accepts repeated object fields, including case aliases.
func uniqueFields(d *json.Decoder, depth int) bool {
	if depth > 16 {
		return false
	}
	tok, err := d.Token()
	if err != nil {
		return false
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return true
	}
	seen := map[string]bool{}
	for d.More() {
		if tok == json.Delim('{') {
			k, err := d.Token()
			name, ok := k.(string)
			// Both schemas have only ASCII field names. Reject Unicode
			// aliases before folding, without restricting string values.
			if err != nil || !ok || utf8.RuneCountInString(name) != len(name) {
				return false
			}
			name = strings.ToLower(name)
			if seen[name] {
				return false
			}
			seen[name] = true
		}
		if !uniqueFields(d, depth+1) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}

func unknownEvidence(reason string) node.Evidence {
	return node.Evidence{State: reason, Mailbox: "unknown"}
}

func localReadiness(n *node.Node, state, name string) node.Readiness {
	var saved node.State
	if reason := readinessFile(state, &saved); reason != "" {
		r := n.Readiness(nil, name)
		r.Snapshot = unknownEvidence(reason)
		return r
	}
	return n.Readiness(&saved, name)
}

func fileReadiness(path, name string) node.Readiness {
	r := node.Readiness{Memory: unknownEvidence("unknown"), Snapshot: unknownEvidence("config_unavailable")}
	var cfg nodeConfig
	if readinessFile(path, &cfg) != "" || cfg.check() != nil || cfg.Server.PublicKey == (wire.Key{}) || cfg.PrivateKeyFile == "" || cfg.Server.Address == "" {
		return r
	}
	var saved node.State
	if reason := readinessFile(stateFile(path), &saved); reason != "" {
		r.Snapshot = unknownEvidence(reason)
	} else {
		r.Snapshot = node.InspectSnapshot(&saved, cfg.Server.PublicKey, time.Now(), name)
	}
	return r
}

func queryReadiness(ctx context.Context, socket, config, name string) node.Readiness {
	if config != "" {
		return fileReadiness(config, name)
	}
	r := node.Readiness{Memory: unknownEvidence("offline"), Snapshot: unknownEvidence("unknown")}
	if socket == "" {
		var err error
		socket, err = control.ClientSocket()
		if err != nil {
			return r
		}
	}
	report, err := control.Readiness(ctx, socket, name)
	if errors.Is(err, control.ErrTooOld) {
		r.Memory = unknownEvidence("old_daemon")
	}
	if err != nil {
		return r
	}
	return report
}

// Rebuild aliases and restrict every string received over the socket.
func safeEvidence(e node.Evidence, selecting bool) node.Evidence {
	switch e.State {
	case "confirmed", "restored", "unconfirmed", "offline", "old_daemon", "config_unavailable", "missing", "unreadable", "invalid", "key_mismatch", "network_mismatch", "roster_mismatch", "revoked", "boundary", "expired", "clock_skew", "legacy", "unverified_node", "unverified_roster", "compatible":
	default:
		e = unknownEvidence("unknown")
	}
	if e.Mailbox != "configured" && e.Mailbox != "missing" {
		e.Mailbox = "unknown"
	}
	e.Confirmed = e.Confirmed.UTC()
	if selecting {
		e.Peers = nil
		switch e.Selected {
		case "remembered", "no_endpoint", "not_listed":
		default:
			e.Selected = "unknown"
		}
	} else {
		e.Selected = ""
	}
	for i := range e.Peers {
		e.Peers[i].Alias = fmt.Sprintf("device-%d", i+1)
	}
	return e
}

func offlineDoctor(ctx context.Context, socket, config, name string, asJSON bool, out io.Writer) error {
	r := queryReadiness(ctx, socket, config, name)
	r.Memory = safeEvidence(r.Memory, name != "")
	r.Snapshot = safeEvidence(r.Snapshot, name != "")
	action := "Reconnect to the server, check cache write permissions and recheck after the next save."
	switch r.Snapshot.State {
	case "unknown", "config_unavailable":
		action = "Check the local daemon or use -config FILE with the matching node configuration and state directory."
	case "clock_skew":
		action = "Check the local clock, reconnect to the server and refresh the cache."
	case "unverified_node", "unverified_roster", "legacy":
		action = "Run the matching node and reconnect to the server to verify identity and membership."
	case "compatible":
		action = "Recheck before departure and test access while the server is available."
		if r.Memory.Confirmed.After(r.Snapshot.Confirmed) {
			action = "Memory is newer. Recheck after the next save and check write permissions if the cache stays stale."
		}
	}
	if r.Snapshot.Mailbox == "missing" {
		action += " No mailbox is configured in the snapshot. Ask the network owner about a fallback."
	}
	const caveat = "Local evidence cannot predict connectivity on another network."
	if asJSON {
		return json.NewEncoder(out).Encode(struct {
			node.Readiness
			Action string `json:"action"`
			Note   string `json:"note"`
		}{r, action, caveat})
	}
	var text strings.Builder
	write := func(label string, e node.Evidence) {
		fmt.Fprintf(&text, "%s  %s, mailbox %s\n", label, e.State, e.Mailbox)
		if e.Selected != "" {
			fmt.Fprintln(&text, "  Selected peer ", e.Selected)
		}
		if !e.Confirmed.IsZero() {
			fmt.Fprintf(&text, "  Confirmed %s, age %ds, remaining %ds\n", e.Confirmed.Format(time.RFC3339Nano), e.Age, e.Remaining)
			for _, p := range e.Peers {
				fmt.Fprintf(&text, "  %s  remembered endpoint %t\n", p.Alias, p.Endpoint)
			}
		}
	}
	write("Memory", r.Memory)
	write("Snapshot", r.Snapshot)
	fmt.Fprintln(&text, action)
	fmt.Fprintln(&text, caveat)
	_, err := io.WriteString(out, text.String())
	return err
}
