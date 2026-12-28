package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestGatewayPolicy(t *testing.T) {
	a, b, c := newKey(t), newKey(t), newKey(t)
	policy := fmt.Sprintf(`{"member":%q,"allow":[%q,%q]}`, a, b, c)
	var cfg serverConfig
	if json.Unmarshal([]byte("{}"), &cfg) != nil || cfg.coord().GatewayTargets != nil {
		t.Fatal("gateway on by default")
	}
	data := []byte(`{"gateway":` + policy + `}`)
	if json.Unmarshal(data, &cfg) != nil || cfg.Gateway == nil {
		t.Fatal("policy rejected")
	}
	g := cfg.Gateway
	if got := cfg.coord().GatewayTargets[g.Member]; len(got) != 2 || got[0].String() != b || got[1].String() != c {
		t.Fatal("wrong targets")
	}
	saved, _ := json.Marshal(cfg)
	if json.Unmarshal(saved, &cfg) != nil || cfg.Gateway == nil {
		t.Fatal("lost policy on rewrite")
	}
	cfg.removeGatewayKey(g.Allow[0])
	if len(cfg.Gateway.Allow) != 1 || cfg.Gateway.Allow[0].String() != c {
		t.Fatal("wrong client removed")
	}
	cfg.removeGatewayKey(g.Allow[1])
	if cfg.Gateway != nil {
		t.Fatal("empty policy retained")
	}
	cfg.Gateway = g
	cfg.removeGatewayKey(g.Member)
	if cfg.Gateway != nil {
		t.Fatal("removed gateway retained")
	}
	for _, bad := range []string{
		`{"gateway":null}`, `{"gateway":false}`, `{"Gateway":` + policy + `}`,
		`{"gateway":` + policy + `,"gateway":` + policy + `}`,
		strings.Replace(string(data), `"allow"`, `"Allow"`, 1),
		strings.Replace(string(data), `"allow"`, `"allow":[],"allow"`, 1),
		strings.Replace(string(data), `"allow"`, `"extra":1,"allow"`, 1),
		strings.Replace(string(data), b, c, 1), strings.Replace(string(data), b, a, 1),
		strings.Replace(string(data), a, "sensitive", 1),
	} {
		if err := json.Unmarshal([]byte(bad), &cfg); err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatal("accepted or echoed invalid policy")
		}
	}
	var keys []string
	for range wire.MaxGatewayKeys {
		keys = append(keys, newKey(t))
	}
	for _, bad := range [][]string{nil, {}, append(keys, newKey(t)), {wire.Key{}.String()}, {b + "\n"}} {
		if _, err := gatewayAllow(bad, g.Member); err == nil {
			t.Fatal("invalid key list accepted")
		}
	}
	if _, err := gatewayAllow(keys, g.Member); err != nil {
		t.Fatal(err)
	}
}
