package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// Match encoding/json's case-insensitive struct field lookup, including
// escaped names and Unicode simple folds such as long s and the Kelvin sign.
func foldField(name string) string {
	return strings.Map(func(r rune) rune {
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				return next
			}
			r = next
		}
	}, name)
}

// ConfigFields checks the object before decoding it as either a struct
// or a map. Keep single legacy spellings except where the caller already
// requires an exact, non-null field. Leave extension values opaque.
func ConfigFields(data []byte, exact ...string) (map[string]json.RawMessage, error) {
	if !json.Valid(data) {
		return nil, errors.New("invalid configuration JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("expected a configuration object")
	}
	fields := map[string]json.RawMessage{}
	seen := map[string]bool{}
	for d.More() {
		tok, err := d.Token()
		if err != nil {
			return nil, err
		}
		name := tok.(string)
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return nil, err
		}
		for _, k := range exact {
			if strings.EqualFold(name, k) && (name != k || string(raw) == "null") {
				return nil, fmt.Errorf("%s: use the exact field once with a non-null value", k)
			}
		}
		folded := foldField(name)
		if seen[folded] {
			// Keep the budget diagnostic without echoing arbitrary input.
			if folded == "RELAY_BUDGET" {
				return nil, errors.New("duplicate relay_budget field")
			}
			return nil, fmt.Errorf("duplicate configuration field ending at byte %d", d.InputOffset())
		}
		seen[folded] = true
		fields[name] = raw
		switch folded {
		case "SERVER", "NODES", "SERVICES", "GATEWAY", "RELAY_BUDGET", "WAKE_RULES", "WAKE_REQUESTER", "WAKE_HELPER":
			nested := json.NewDecoder(bytes.NewReader(raw))
			nested.UseNumber()
			if err := checkNested(nested); err != nil {
				return nil, fmt.Errorf("%s: %w", strings.ToLower(folded), err)
			}
		}
	}
	return fields, nil
}

// Each object has its own namespace, including each member or offer.
func checkNested(d *json.Decoder) error {
	tok, err := d.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		if tok == json.Delim('{') {
			key, err := d.Token()
			if err != nil {
				return err
			}
			k := foldField(key.(string))
			if seen[k] {
				return errors.New("duplicate configuration field")
			}
			seen[k] = true
		}
		if err := checkNested(d); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}
