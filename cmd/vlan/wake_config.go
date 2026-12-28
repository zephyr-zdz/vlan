package main

import (
	"encoding/json"
	"errors"
	"net"
	"regexp"
	"slices"

	"github.com/zephyr-zdz/vlan/internal/service"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const maxWakeBindings = 32
const wakeInactive = "wake inactive: check opt-in, private installation, helper state and supported device"

var errWakeConfig = errors.New("invalid wake configuration; check roles, member keys and local bindings")

// Only the helper has link-layer settings. One interface serves all its targets.
// No value from these configuration types is advertised or copied into status.
type wakeServerRule struct {
	Requester wire.Key `json:"requester"`
	Helper    wire.Key `json:"helper"`
	Target    wire.Key `json:"target"`
}

type wakeRequesterRule struct {
	Alias  string   `json:"alias"`
	Helper wire.Key `json:"helper"`
	Target wire.Key `json:"target"`
}

type wakeHelperConfig struct {
	Interface string             `json:"interface"`
	LocalMAC  string             `json:"local_mac"`
	Targets   []wakeHelperTarget `json:"targets"`
}

type wakeHelperTarget struct {
	Alias     string   `json:"alias"`
	Requester wire.Key `json:"requester"`
	Target    wire.Key `json:"target"`
	TargetMAC string   `json:"target_mac"`
}

// Check exact field names and canonical key text before decoding. In
// particular, never propagate a decoder error containing a supplied value.
func wakeObject(data []byte, dst any, names ...string) error {
	fields, err := service.ConfigFields(data, names...)
	if err != nil || len(fields) != len(names) {
		return errWakeConfig
	}
	for _, name := range names {
		raw := fields[name]
		if raw == nil {
			return errWakeConfig
		}
		switch name {
		case "requester", "helper", "target":
			var text string
			if json.Unmarshal(raw, &text) != nil {
				return errWakeConfig
			}
			if _, err := gatewayKey(text); err != nil {
				return errWakeConfig
			}
		}
	}
	if json.Unmarshal(data, dst) != nil {
		return errWakeConfig
	}
	return nil
}

func (r *wakeServerRule) UnmarshalJSON(data []byte) error {
	type plain wakeServerRule
	return wakeObject(data, (*plain)(r), "requester", "helper", "target")
}

func (r *wakeRequesterRule) UnmarshalJSON(data []byte) error {
	type plain wakeRequesterRule
	return wakeObject(data, (*plain)(r), "alias", "helper", "target")
}

func (r *wakeHelperTarget) UnmarshalJSON(data []byte) error {
	type plain wakeHelperTarget
	return wakeObject(data, (*plain)(r), "alias", "requester", "target", "target_mac")
}

func (h *wakeHelperConfig) UnmarshalJSON(data []byte) error {
	type plain wakeHelperConfig
	return wakeObject(data, (*plain)(h), "interface", "local_mac", "targets")
}

// Check the roster on load, before even an add can revive a stale pin.
func (c serverConfig) checkWakeRules() error {
	if c.WakeRules == nil {
		return nil
	}
	if len(c.WakeRules) == 0 || len(c.WakeRules) > maxWakeBindings || len(c.Nodes) > wire.MaxMembers {
		return errWakeConfig
	}
	members := make(map[wire.Key]bool, len(c.Nodes))
	var roster wire.Members
	for _, n := range c.Nodes {
		if roster.Contains(n.PublicKey) {
			return errWakeConfig
		}
		roster = roster.With(n.PublicKey)
		members[n.PublicKey] = true
	}
	for i, r := range c.WakeRules {
		if !members[r.Requester] || !members[r.Helper] || !members[r.Target] ||
			r.Requester == r.Helper || r.Target == r.Helper || r.Target == r.Requester ||
			slices.Contains(c.WakeRules[:i], r) {
			return errWakeConfig
		}
	}
	return nil
}

func (c *serverConfig) removeWakeKey(k wire.Key) {
	c.WakeRules = slices.DeleteFunc(c.WakeRules, func(r wakeServerRule) bool {
		return k == r.Requester || k == r.Helper || k == r.Target
	})
	if len(c.WakeRules) == 0 {
		c.WakeRules = nil
	}
}

// A name is only a pin for later verification, never evidence of a physical NIC.
var wakeInterface = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,14}$`)

func individualMAC(text string) bool {
	m, err := net.ParseMAC(text)
	return err == nil && len(m) == 6 && m.String() == text && wakeMAC(m).individual()
}

func (c nodeConfig) checkWakeBindings() error {
	h, requests := c.WakeHelper, c.WakeRequester
	if h == nil && requests == nil {
		return nil
	}
	if _, err := gatewayKey(c.Server.PublicKey.String()); err != nil || h != nil && requests != nil {
		return errWakeConfig
	}
	aliases, targets := map[string]bool{}, map[wire.Key]bool{}
	add := func(alias string, peer, target wire.Key) bool {
		if !wakeName.MatchString(alias) || aliases[alias] || targets[target] ||
			peer == target || peer == c.Server.PublicKey || target == c.Server.PublicKey {
			return false
		}
		aliases[alias], targets[target] = true, true
		return true
	}
	if h == nil {
		if len(requests) == 0 || len(requests) > maxWakeBindings {
			return errWakeConfig
		}
		for _, r := range requests {
			if !add(r.Alias, r.Helper, r.Target) {
				return errWakeConfig
			}
		}
		return nil
	}
	if len(h.Targets) == 0 || len(h.Targets) > maxWakeBindings ||
		!wakeInterface.MatchString(h.Interface) || h.Interface == "lo" || !individualMAC(h.LocalMAC) {
		return errWakeConfig
	}
	used := map[string]bool{h.LocalMAC: true}
	for _, r := range h.Targets {
		if !add(r.Alias, r.Requester, r.Target) || !individualMAC(r.TargetMAC) || used[r.TargetMAC] {
			return errWakeConfig
		}
		used[r.TargetMAC] = true
	}
	return nil
}

// Validate pins using the node's existing identity. Only the coordinator
// can establish current remote membership. Never consult the node cache.
func (c nodeConfig) checkWakeIdentity(id *wire.Identity) error {
	if c.WakeHelper == nil && c.WakeRequester == nil {
		return nil
	}
	if id == nil {
		return errWakeConfig
	}
	seen := map[wire.Key]bool{}
	var members wire.Members
	members = members.With(id.Public())
	valid := func(k wire.Key) bool {
		if seen[k] {
			return true
		}
		if members.Contains(k) {
			return false
		}
		seen[k] = true
		members = members.With(k)
		_, err := id.Channel(k)
		return err == nil
	}
	if !valid(c.Server.PublicKey) {
		return errWakeConfig
	}
	for _, r := range c.WakeRequester {
		if !valid(r.Helper) || !valid(r.Target) {
			return errWakeConfig
		}
	}
	if h := c.WakeHelper; h != nil {
		for _, r := range h.Targets {
			if !valid(r.Requester) || !valid(r.Target) {
				return errWakeConfig
			}
		}
	}
	return nil
}
