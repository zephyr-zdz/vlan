package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"github.com/zephyr-zdz/vlan/internal/service"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

var errGateway = errors.New("invalid gateway configuration; check fields, identities and addresses")

type gatewayPolicy struct {
	Member wire.Key   `json:"member"`
	Allow  []wire.Key `json:"allow"`
}

// Gateway objects require every field exactly once with a non-null value.
func gatewayFields(data []byte, required ...string) error {
	fields, err := service.ConfigFields(data, required...)
	if err != nil || len(fields) != len(required) {
		return errGateway
	}
	for _, name := range required {
		if fields[name] == nil {
			return errGateway
		}
	}
	return nil
}

func (c *serverConfig) UnmarshalJSON(data []byte) error {
	fields, err := service.ConfigFields(data, "gateway", "wake_rules")
	if err != nil {
		return err
	}
	type plain serverConfig
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	c.Gateway = nil
	c.WakeRules = nil
	hasWake := fields["wake_rules"] != nil
	if hasWake {
		// Do not resolve wake pins against an earlier decode.
		c.Nodes = nil
	}
	if err := d.Decode((*plain)(c)); err != nil {
		if hasWake {
			return errWakeConfig
		}
		return err
	}
	return c.checkWakeRules()
}

func gatewayKey(s string) (wire.Key, error) {
	var k wire.Key
	if k.UnmarshalText([]byte(s)) != nil || k.String() != s || k == (wire.Key{}) || k[31]&128 != 0 {
		return wire.Key{}, errGateway
	}
	return k, nil
}

func gatewayAllow(list []string, owner wire.Key) ([]wire.Key, error) {
	if len(list) == 0 || len(list) > wire.MaxGatewayKeys {
		return nil, errGateway
	}
	// Policy pins can outlive a roster entry. Never deduplicate by its short ID.
	keys := make([]wire.Key, 0, len(list))
	for _, s := range list {
		k, err := gatewayKey(s)
		if err != nil || k == owner || slices.Contains(keys, k) {
			return nil, errGateway
		}
		keys = append(keys, k)
	}
	return keys, nil
}

func (g *gatewayPolicy) UnmarshalJSON(data []byte) error {
	var fields struct {
		Member string
		Allow  []string
	}
	if gatewayFields(data, "member", "allow") != nil || json.Unmarshal(data, &fields) != nil {
		return errGateway
	}
	k, err := gatewayKey(fields.Member)
	if err != nil {
		return err
	}
	g.Member = k
	g.Allow, err = gatewayAllow(fields.Allow, k)
	return err
}

func (c *serverConfig) removeGatewayKey(k wire.Key) {
	if g := c.Gateway; g != nil {
		g.Allow = slices.DeleteFunc(g.Allow, func(a wire.Key) bool { return a == k })
		if g.Member == k || len(g.Allow) == 0 {
			c.Gateway = nil
		}
	}
}
