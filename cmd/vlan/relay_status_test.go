package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/node"
)

func TestRelayStatusCompatibility(t *testing.T) {
	var old node.Status
	if err := json.Unmarshal([]byte(`{"name":"nas","version":"dev"}`), &old); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	writeStatus(&out, old, statusStyle{})
	encoded, err := json.Marshal(old)
	if err != nil || old.Relay != nil || bytes.Contains(encoded, []byte(`"relay"`)) || strings.Contains(out.String(), "Relay:") {
		t.Fatal("invented relay metrics for an older daemon")
	}

	s := node.Status{Version: "dev-test", Relay: &node.RelayStatus{Reason: "no_membership"}}
	out.Reset()
	writeStatus(&out, s, statusStyle{})
	if !strings.Contains(out.String(), "dev-test") || !strings.Contains(out.String(), "not ready (no_membership)") {
		t.Fatal(out.String())
	}
	s.Name, s.Connected = "nas", true
	s.Relay = &node.RelayStatus{Ready: true, Reason: "registered", ActiveSessions: 2, ControlBytes: 22, TunnelBytes: 77}
	out.Reset()
	writeStatus(&out, s, statusStyle{})
	if !strings.Contains(out.String(), "ready (registered), 2 active sessions, forwarded 77 tunnel bytes and 22 control bytes") {
		t.Fatal(out.String())
	}
	encoded, err = json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	// A client built before the optional relay field still reads the node.
	var legacy struct{ Name, Version string }
	if err := json.Unmarshal(encoded, &legacy); err != nil || legacy.Name != "nas" || legacy.Version != "dev-test" {
		t.Fatal("legacy status decode failed")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	const want = `{"ready":true,"reason":"registered","control_bytes":22,"tunnel_bytes":77,"active_sessions":2}`
	if string(fields["relay"]) != want {
		t.Fatalf("unexpected public relay fields: %s", fields["relay"])
	}
}
