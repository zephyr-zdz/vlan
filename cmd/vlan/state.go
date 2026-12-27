package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/zephyr-zdz/vlan/internal/node"
)

// stateFile returns where a node keeps what it remembers: beside its configuration, or
// where systemd wants it, because the service cannot write anywhere else.
func stateFile(config string) string {
	name := strings.TrimSuffix(filepath.Base(config), filepath.Ext(config)) + ".state.json"
	if dir := os.Getenv("STATE_DIRECTORY"); dir != "" {
		return filepath.Join(dir, name)
	}
	return beside(config, name)
}

// loadState returns nil if there is no usable state. It is only a fallback, so a
// problem with it must not keep the node from starting.
func loadState(path string, log *slog.Logger) *node.State {
	text, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	state := new(node.State)
	if err == nil {
		err = json.Unmarshal(text, state)
	}
	if err != nil {
		log.Warn("cannot read what this device remembers about the network", "file", path, "err", err)
		return nil
	}
	return state
}

// saveState returns a function that replaces the file as a whole. It reports only the
// first of several errors in a row.
func saveState(path string, log *slog.Logger) func(node.State) bool {
	failed := false
	return func(state node.State) bool {
		text, err := json.MarshalIndent(state, "", "  ")
		if err == nil {
			// It tells where the devices are, which is nobody else's business.
			err = os.WriteFile(path+".new", text, 0o600)
		}
		if err == nil {
			err = os.Rename(path+".new", path)
		}
		if err != nil && !failed {
			log.Warn("cannot save what this device should remember about the network", "err", err)
		}
		failed = err != nil
		return !failed
	}
}
