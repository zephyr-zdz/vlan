package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/service"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestConfigAmbiguity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for role, cases := range map[service.Role][]string{
		service.Server: {
			`"relay":true,"Relay":false`, `"Relay":false,"relay":true`, `"relay":true,"relay":true`,
			`"relay":true,"relay":null`, `"mailbox":"fixture","Mailbox":""`,
			`"nodes":[{"name":"a","Name":"b"}]`, `"nodes":[],"Nodes":[]`,
			`"gateway":{"member":"fixture","allow":[],"Allow":[]}`,
		},
		service.Node: {
			`"no_relay":true,"NO_RELAY":false`, `"allow_bypass":false,"allow_ByPass":true`,
			`"userspace":true,"userſpace":false`, `"listen":":1","li\u0073ten":":2"`,
			`"server":{"address":"offline.invalid","Address":"other.invalid"}`,
			`"server":{"address":"offline.invalid"},"Server":{}`,
			`"server":{"public_key":null,"public_Key":null}`,
			`"services":[{"port":1,"port":2}]`, `"private_key_file":"a","Private_Key_File":"b"`,
		},
	} {
		for _, fields := range cases {
			data := []byte("{" + fields + "}")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := checkConfig(role, path); err == nil || !strings.Contains(err.Error(), "duplicate") || strings.Contains(err.Error(), "fixture") {
				t.Fatalf("%s preflight missed duplicate or disclosed value", role)
			}
			if role == service.Server {
				if err := run(t.Context(), []string{"member", "rename", "a", "b", "-config", path}, io.Discard); err == nil || !strings.Contains(err.Error(), "duplicate") {
					t.Fatal("edit did not reject ambiguity")
				}
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
					t.Fatal("edit overwrote input")
				}
				if _, err := os.Stat(path + ".bak"); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("edit created a backup")
				}
			}
		}
	}
	var n nodeConfig
	if json.Unmarshal([]byte(`{"Server":{"Address":"offline.invalid"},"NO_RELAY":true,"no_bypass":false,"services":[{"name":"a"},{"Name":"b"}]}`), &n) != nil || n.Server.Address != "offline.invalid" || !n.NoRelay || n.bypassAllowed() {
		t.Fatal("legacy node settings changed")
	}
	for _, raw := range []string{`{"relay":true}`, `{"server":{"unknown":true}}`, `{"NO_UPNP":true}`} {
		if json.Unmarshal([]byte(raw), &n) == nil {
			t.Fatal("accepted wrong role or unsupported spelling")
		}
	}
	var s serverConfig
	for _, raw := range []string{`{"userspace":true}`, `{"nodes":[{"unknown":true}]}`, `{"Gateway":{}}`} {
		if json.Unmarshal([]byte(raw), &s) == nil {
			t.Fatal("unexpected server field accepted")
		}
	}
}

func TestConfigMemberRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.json")
	if err := keygen(filepath.Join(dir, "server.key"), io.Discard); err != nil {
		t.Fatal(err)
	}
	owner, _ := gatewayKey(newKey(t))
	client, _ := gatewayKey(newKey(t))
	initial := serverConfig{
		Listen: ":47700", PrivateKeyFile: "server.key", Network: netip.MustParsePrefix("10.77.0.0/24"),
		Relay: true, Mailbox: "https://example.invalid/" + strings.Repeat("x", 24),
		Gateway: &gatewayPolicy{Member: owner, Allow: []wire.Key{client}},
		Nodes:   []coord.NodeConfig{{Name: "gateway", IP: netip.MustParseAddr("10.77.0.2"), PublicKey: owner}, {Name: "client", IP: netip.MustParseAddr("10.77.0.3"), PublicKey: client}},
	}
	data, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte(`"relay"`), []byte(`"Relay"`), 1)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for i, args := range [][]string{{"add", "third", newKey(t)}, {"rename", "third", "renamed"}, {"remove", "renamed"}} {
		if err := run(t.Context(), append(append([]string{"member"}, args...), "-config", path), io.Discard); err != nil {
			t.Fatal("member edit failed", i)
		}
		var got serverConfig
		if err := loadConfig(path, &got); err != nil {
			t.Fatal("re-read failed")
		}
		if i < 2 {
			if len(got.Nodes) != 3 || got.Nodes[2].Name != []string{"third", "renamed"}[i] {
				t.Fatal("member change missing")
			}
			got.Nodes = got.Nodes[:2]
		}
		if !reflect.DeepEqual(got, initial) {
			t.Fatal("unrelated configuration changed")
		}
	}
}
