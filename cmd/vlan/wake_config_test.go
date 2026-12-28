package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func wakeFixtureFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWakeConfigNode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "node.json")
	key := filepath.Join(dir, "node.key")
	if err := keygen(key, io.Discard); err != nil {
		t.Fatal(err)
	}
	self, err := loadIdentity(key)
	if err != nil {
		t.Fatal(err)
	}
	server, peer, target := newKey(t), newKey(t), newKey(t)
	base := fmt.Sprintf(`{"private_key_file":"node.key","no_interface":true,"server":{"address":"offline.invalid:47700","public_key":%q},`, server)
	request := fmt.Sprintf(`{"alias":"desktop","helper":%q,"target":%q}`, peer, target)
	entry := fmt.Sprintf(`{"alias":"desktop","requester":%q,"target":%q,"target_mac":"02:00:00:00:00:02"}`, peer, target)
	requester := `"wake_requester":[` + request + "]"
	helper := `"wake_helper":{"interface":"wired7","local_mac":"02:00:00:00:00:01","targets":[` + entry + "]}"
	for _, role := range []string{requester, helper} {
		data := []byte(base + role + "}")
		wakeFixtureFile(t, path, data)
		if checkRestartConfig(service.Node, path, true) != nil {
			t.Fatal("valid node failed restart preflight")
		}
		var n, copy nodeConfig
		if loadConfig(path, &n) != nil || (n.WakeHelper != nil) != (role == helper) || (n.WakeRequester != nil) != (role == requester) {
			t.Fatal("lost node role")
		}
		saved, err := json.Marshal(n)
		if err != nil || json.Unmarshal(saved, &copy) != nil || !reflect.DeepEqual(n, copy) {
			t.Fatal("node rewrite changed bindings")
		}
		if json.Unmarshal([]byte("{}"), &copy) != nil || copy.WakeRequester != nil || copy.WakeHelper != nil {
			t.Fatal("retained an omitted role")
		}
		for _, invalid := range []string{self.Public().String(), server, (wire.Key{1}).String()} {
			for _, pin := range []string{peer, target} {
				wakeFixtureFile(t, path, bytes.Replace(data, []byte(pin), []byte(invalid), 1))
				if checkConfig(service.Node, path) == nil || checkRestartConfig(service.Node, path, false) == nil {
					t.Fatal("accepted local, coordinator or unusable key")
				}
			}
		}
	}
	other := strings.Replace(entry, target, newKey(t), 1)
	pair := func(second string) string { return strings.Replace(helper, entry, entry+","+second, 1) }
	bad := []string{
		requester + "," + helper, `"wake_helper":null`, `"wake_requester":null`, `"wake_requester":[]`,
		strings.Replace(requester, "wake_requester", "WAKE_REQUESTER", 1),
		strings.Replace(requester, request, request+","+request, 1),
		strings.Replace(requester, "desktop", "Desktop", 1),
		strings.Replace(requester, "desktop", "../desktop", 1),
		strings.Replace(requester, "desktop", strings.Repeat("d", 33), 1),
		strings.Replace(requester, peer, "192.0.2.1", 1),
		strings.Replace(requester, peer, peer[:12], 1),
		strings.Replace(requester, peer, peer+`\n`, 1),
		strings.Replace(requester, peer, target, 1),
		strings.Replace(requester, request, entry, 1),
		strings.Replace(helper, entry, "", 1),
		strings.Replace(helper, entry, "null", 1),
		strings.Replace(helper, `"interface"`, `"Interface"`, 1),
		strings.Replace(helper, `"alias"`, `"alias":"alt","Alias"`, 1),
		strings.Replace(helper, `"alias"`, `"port":9,"alias"`, 1),
		strings.Replace(helper, `"target_mac"`, `"target_mac":null,"target_\u006dac"`, 1),
		pair(strings.Replace(other, ":02", ":03", 1)),
		pair(strings.Replace(other, "desktop", "other", 1)),
		pair(strings.NewReplacer("desktop", "other", ":02", ":03").Replace(entry)),
	}
	for _, iface := range []string{"", "lo", "eth0.1", "../wired", "eth0;id", "wired 7", strings.Repeat("e", 16)} {
		bad = append(bad, strings.Replace(helper, "wired7", iface, 1))
	}
	for _, mac := range []string{"00:00:00:00:00:00", "ff:ff:ff:ff:ff:ff", "01:00:00:00:00:01", "02-00-00-00-00-02", "02:00:00:00:00:01", "02:00:00:00:00:02:03:04"} {
		bad = append(bad, strings.Replace(helper, "02:00:00:00:00:02", mac, 1))
	}
	for i, fields := range bad {
		err := json.Unmarshal([]byte(base+fields+"}"), &nodeConfig{})
		if err == nil || strings.Contains(err.Error(), "wired7") || strings.Contains(err.Error(), "02:00") || strings.Contains(err.Error(), peer) || strings.Contains(err.Error(), "desktop") {
			t.Fatalf("accepted or disclosed node case %d", i)
		}
	}
}

func wakeRoster(t *testing.T) serverConfig {
	t.Helper()
	s := serverConfig{Listen: ":47700", Network: netip.MustParsePrefix("10.77.0.0/24"), PrivateKeyFile: "server.key"}
	for i, name := range []string{"a", "b", "c", "d"} {
		s.Nodes = append(s.Nodes, coord.NodeConfig{Name: name, IP: netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 2)}), PublicKey: wakeIdentity(t).Public()})
	}
	a, b, c, d := s.Nodes[0].PublicKey, s.Nodes[1].PublicKey, s.Nodes[2].PublicKey, s.Nodes[3].PublicKey
	s.WakeRules = []wakeServerRule{{a, b, c}, {b, a, c}, {b, c, a}, {b, c, d}}
	s.Gateway = &gatewayPolicy{Member: b, Allow: []wire.Key{c, d}}
	return s
}

func TestWakeConfigMembers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.json")
	if err := keygen(filepath.Join(dir, "server.key"), io.Discard); err != nil {
		t.Fatal(err)
	}
	want := wakeRoster(t)
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	wakeFixtureFile(t, path, data)
	if checkRestartConfig(service.Server, path, false) != nil || len(want.coord().WakeRules) != 0 {
		t.Fatal("invalid preflight or live wake authorization")
	}
	edit := func(args ...string) serverConfig {
		t.Helper()
		if err := run(t.Context(), append(append([]string{"member"}, args...), "-config", path), io.Discard); err != nil {
			t.Fatal("edit failed")
		}
		var got serverConfig
		if loadConfig(path, &got) != nil {
			t.Fatal("unreadable result")
		}
		return got
	}
	added := edit("add", "extra", newKey(t))
	if len(added.Nodes) != 5 || !reflect.DeepEqual(added.WakeRules, want.WakeRules) {
		t.Fatal("add changed rules")
	}
	edit("remove", "extra")
	want.Nodes[0].Name = "renamed"
	if got := edit("rename", "a", "renamed"); !reflect.DeepEqual(got, want) {
		t.Fatal("rename changed pins")
	}
	want.Nodes = want.Nodes[1:]
	want.WakeRules = want.WakeRules[3:]
	if got := edit("remove", "renamed"); !reflect.DeepEqual(got, want) {
		t.Fatal("did not prune all three roles atomically")
	}
	got := edit("remove", "d")
	if got.WakeRules != nil || got.Gateway == nil || len(got.Gateway.Allow) != 1 || got.Gateway.Allow[0] != want.Nodes[1].PublicKey {
		t.Fatal("last removal lost unrelated gateway client")
	}

	m := members{config: got, path: path, installed: true}
	m.config.Relay = true
	var out bytes.Buffer
	failed := errors.New("fixture restart failure")
	err = m.saveWithRestart(t.Context(), "applied", &out, func(context.Context, service.Role, io.Writer) error { return failed })
	if !errors.Is(err, failed) || !strings.Contains(err.Error(), "saved") || out.Len() != 0 || loadConfig(path, &got) != nil || !got.Relay {
		t.Fatal("restart failure misreported")
	}
}

func TestWakeConfigRules(t *testing.T) {
	s := wakeRoster(t)
	data, _ := json.Marshal(s)
	rule, _ := json.Marshal(s.WakeRules[0])
	stale := newKey(t)
	bad := []string{
		`{"wake_rules":[]}`, `{"wake_rules":null}`, `{"Wake_Rules":[]}`,
		strings.Replace(string(data), `"wake_rules"`, `"WAKE_RULES":[],"wake_rules"`, 1),
		strings.Replace(string(data), string(rule), string(rule)+","+string(rule), 1),
		strings.Replace(string(data), `"target"`, `"Target"`, 1),
		strings.Replace(string(data), `"helper"`, `"mac":"secret","helper"`, 1),
		strings.Replace(string(data), s.Nodes[0].PublicKey.String(), s.Nodes[1].PublicKey.String(), 1),
		strings.Replace(string(data), s.Nodes[0].PublicKey.String(), stale, 1),
	}
	for i, raw := range bad {
		if err := json.Unmarshal([]byte(raw), &serverConfig{}); err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), stale) {
			t.Fatalf("accepted or exposed rule case %d", i)
		}
	}
	path := filepath.Join(t.TempDir(), "server.json")
	old := []byte(bad[len(bad)-1])
	wakeFixtureFile(t, path, old)
	if run(t.Context(), []string{"member", "add", "outsider", stale, "-config", path}, io.Discard) == nil {
		t.Fatal("revived stale rule")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, old) {
		t.Fatal("replaced invalid configuration")
	}
	for i := len(s.WakeRules); i < 33; i++ {
		k := wakeIdentity(t).Public()
		s.Nodes = append(s.Nodes, coord.NodeConfig{PublicKey: k})
		s.WakeRules = append(s.WakeRules, wakeServerRule{s.Nodes[0].PublicKey, s.Nodes[1].PublicKey, k})
		if (s.checkWakeRules() == nil) != (i < 32) {
			t.Fatal("rule count boundary")
		}
	}
	s.WakeRules = s.WakeRules[:32]
	s.Nodes = append(s.Nodes, make([]coord.NodeConfig, wire.MaxMembers+1-len(s.Nodes))...)
	if s.checkWakeRules() == nil {
		t.Fatal("incomplete roster")
	}
}

func TestWakeConfigBounds(t *testing.T) {
	id := wakeIdentity(t)
	peer := wakeIdentity(t).Public()
	var n nodeConfig
	n.Server.PublicKey = wakeIdentity(t).Public()
	h := &wakeHelperConfig{Interface: "wired7", LocalMAC: "02:00:00:00:00:01"}
	var requests []wakeRequesterRule
	for i := range 33 {
		alias := fmt.Sprintf("pc%d", i)
		target := wakeIdentity(t).Public()
		h.Targets = append(h.Targets, wakeHelperTarget{alias, peer, target, fmt.Sprintf("02:00:00:00:01:%02x", i)})
		requests = append(requests, wakeRequesterRule{alias, peer, target})
		if i < 31 {
			continue
		}
		for _, helper := range []bool{true, false} {
			n.WakeHelper, n.WakeRequester = nil, nil
			if helper {
				n.WakeHelper = h
			} else {
				n.WakeRequester = requests
			}
			data, err := json.Marshal(n)
			if err != nil {
				t.Fatal(err)
			}
			var got nodeConfig
			accepted := json.Unmarshal(data, &got) == nil && got.checkWakeIdentity(id) == nil
			if accepted != (i == 31) {
				t.Fatal("binding limit")
			}
		}
	}
	n.WakeRequester = requests[:1]
	n.WakeRequester[0].Target = peer
	n.WakeRequester[0].Target[30] ^= 1
	if n.checkWakeIdentity(id) == nil {
		t.Fatal("ambiguous compact roster")
	}
	if json.Unmarshal([]byte(`{"wake_requester":[`+string(mustWakeJSON(t, requests[0]))+`]}`), &n) == nil {
		t.Fatal("reused previous server")
	}
	s := wakeRoster(t)
	if json.Unmarshal([]byte(`{"wake_rules":`+string(mustWakeJSON(t, s.WakeRules))+`}`), &s) == nil {
		t.Fatal("reused previous roster")
	}
}

func mustWakeJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
