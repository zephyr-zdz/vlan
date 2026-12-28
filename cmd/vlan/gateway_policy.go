package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

var errGateway = errors.New("invalid gateway configuration; check fields, identities and addresses")

type gatewayPolicy struct {
	Member wire.Key   `json:"member"`
	Allow  []wire.Key `json:"allow"`
}

// For a server, protect only the optional gateway field. For gateway
// objects every field is required, exact, non-null and unique.
func gatewayFields(data []byte, required ...string) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return errGateway
	}
	seen := map[string]bool{}
	for d.More() {
		tok, err := d.Token()
		var raw json.RawMessage
		if err != nil || d.Decode(&raw) != nil {
			return errGateway
		}
		name := tok.(string)
		if len(required) == 0 {
			if !strings.EqualFold(name, "gateway") {
				continue
			}
			if name != "gateway" {
				return errGateway
			}
		} else if !slices.Contains(required, name) {
			return errGateway
		}
		if seen[name] || string(raw) == "null" {
			return errGateway
		}
		seen[name] = true
	}
	if len(seen) < len(required) {
		return errGateway
	}
	return nil
}

func (c *serverConfig) UnmarshalJSON(data []byte) error {
	if err := gatewayFields(data); err != nil {
		return err
	}
	type plain serverConfig
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	c.Gateway = nil
	return d.Decode((*plain)(c))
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
