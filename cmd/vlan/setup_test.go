package main

import (
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/service"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// TestMain lets tests run this program as a process of its own.
func TestMain(m *testing.M) {
	switch os.Getenv("VLAN_TEST") {
	case "cli":
		main()
		return
	case "hold": // the lock, until someone ends the process
		if _, err := service.LockConfig(serverFile); err != nil {
			panic(err)
		}
		fmt.Println("ready")
		select {}
	}
	os.Exit(m.Run())
}

func process(kind string, args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "VLAN_TEST="+kind)
	return cmd
}

func newKey(t *testing.T) string {
	t.Helper()
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id.Public().String()
}

func TestConcurrentMemberChanges(t *testing.T) {
	t.Chdir(t.TempDir())
	if _, err := cli(t, "init", "server"); err != "" {
		t.Fatal(err)
	}
	const count = 12
	for i := range count {
		if _, err := cli(t, "member", "add", fmt.Sprint("old", i), newKey(t), "-config", serverFile); err != "" {
			t.Fatal(err)
		}
	}
	// A process that ends in the middle of a change must not block the others.
	holder := process("hold")
	out, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Read(make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	var running sync.WaitGroup
	for i := range count {
		for _, args := range [][]string{{"add", fmt.Sprint("new", i), newKey(t)}, {"remove", fmt.Sprint("old", i)}} {
			running.Go(func() {
				args := append([]string{"member"}, append(args, "-config", serverFile)...)
				if out, err := process("cli", args...).CombinedOutput(); err != nil {
					t.Errorf("%q: %v, %s", args, err, out)
				}
			})
		}
	}
	if err := holder.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = holder.Wait() // it was killed
	running.Wait()

	for _, file := range []string{serverFile, serverFile + ".bak"} {
		if err := checkConfig(service.Server, file); err != nil { // finds duplicate addresses too
			t.Errorf("%s: %v", file, err)
		}
	}
	var config serverConfig
	if err := loadConfig(serverFile, &config); err != nil {
		t.Fatal(err)
	}
	for _, n := range config.Nodes {
		if !strings.HasPrefix(n.Name, "new") {
			t.Errorf("%s was not removed", n.Name)
		}
	}
	if len(config.Nodes) != count {
		t.Errorf("%d devices are left of %d", len(config.Nodes), count)
	}
}

func TestListenAddressIsChecked(t *testing.T) {
	t.Chdir(t.TempDir())
	out, message := cli(t, "init", "server")
	if message != "" {
		t.Fatal(message)
	}
	_, join, _ := strings.Cut(out, "vlan init node ")
	if _, err := cli(t, "init", "node", strings.Replace(strings.TrimSpace(join), "ADDRESS", "192.0.2.1", 1)); err != "" {
		t.Fatal(err)
	}
	for role, file := range map[service.Role]string{service.Server: serverFile, service.Node: nodeFile} {
		original, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		usual := map[service.Role]string{service.Server: `"listen": ":47700"`, service.Node: `"listen": ":0"`}[role]
		for listen, ok := range map[string]bool{
			`"listen": ":0"`: true, `"listen": ":47700"`: true, `"listen": "127.0.0.1:1"`: true, `"listen": "[::1]:47700"`: true,
			`"listen": "127.0.0.1:99999"`: false, `"listen": ":-1"`: false, `"listen": "nonsense"`: false,
			`"listen": "::1:47700"`: false, `"listen": "[::1]"`: false,
		} {
			changed := strings.Replace(string(original), usual, listen, 1)
			path := filepath.Join(".", "changed.json")
			if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
				t.Fatal(err)
			}
			err := checkConfig(role, path)
			if ok != (err == nil) || !ok && (!strings.Contains(err.Error(), "listen") || !strings.Contains(err.Error(), path)) {
				t.Errorf("%s with %s: %v", role, listen, err)
			}
		}
		// Without the field there is a default.
		without := strings.Replace(string(original), usual+",", "", 1)
		if err := os.WriteFile("changed.json", []byte(without), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := checkConfig(role, "changed.json"); err != nil || without == string(original) {
			t.Errorf("%s without a listen address: %v", role, err)
		}
	}
}

// A server that has names like these already has to go on working.
func TestOldNamesThatDifferInCase(t *testing.T) {
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	_, err = coord.New(id, coord.Config{Network: netip.MustParsePrefix("10.77.0.0/24"), Nodes: []coord.NodeConfig{
		{Name: "NAS", PublicKey: wire.Key{9}, IP: netip.MustParseAddr("10.77.0.2")},
		{Name: "nas", PublicKey: wire.Key{8}, IP: netip.MustParseAddr("10.77.0.3")},
	}}, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil || !strings.Contains(log.String(), "differ only in case") {
		t.Errorf("%v, log: %s", err, &log)
	}
}

func TestServicesAreChecked(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := run(t.Context(), []string{"init", "node", newKey(t) + "@192.0.2.1"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(nodeFile)
	if err != nil {
		t.Fatal(err)
	}
	for services, want := range map[string]string{
		`"services": [{"name": "Photos", "port": 8080, "protocol": "https"}]`: "",
		`"services": []`: "",
		`"services": [{"name": "Photos", "port": 8080, "protocol": "ftp"}]`:                      "needs one of the protocols",
		`"services": [{"name": "Photos", "port": 80800, "protocol": "http"}]`:                    "changed.json",
		`"services": [{"name": "Photos", "port": 80, "protocol": "http"}], "no_interface": true`: "nobody can reach them",
	} {
		if err := os.WriteFile("changed.json", []byte(strings.Replace(string(original), "{", "{"+services+",", 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		err := checkConfig(service.Node, "changed.json")
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", services, err)
		}
	}
}

func TestServerAddressPreflight(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := keygen("node.key", io.Discard); err != nil {
		t.Fatal(err)
	}
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for address, valid := range map[string]bool{
		"offline.invalid:47700": true, "[2001:db8::1]:65535": true,
		":47700": false, "127.0.0.1:99999": false, "host:0": false,
		"host:ssh": false, "[:::]:123": false, "[::1:443": false, "bad host:80": false,
	} {
		_, _, err := parseServer(id.Public().String() + "@" + address)
		if (err == nil) != valid {
			t.Errorf("init %s: %v", address, err)
		}
		data := fmt.Sprintf(`{"private_key_file":"node.key","server":{"address":%q,"public_key":"%s"}}`, address, id.Public())
		if err := os.WriteFile(nodeFile, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		err = checkConfig(service.Node, nodeFile)
		if (err == nil) != valid || err != nil && !strings.Contains(err.Error(), "server.address") {
			t.Errorf("preflight %s: %v", address, err)
		}
	}
}

func TestInitRelayOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	server := newKey(t) + "@192.0.2.1"
	if _, message := cli(t, "init", "node", "-relay-only", "-userspace", server); !strings.Contains(message, "-relay-only and -userspace") {
		t.Fatalf("conflicting flags: %s", message)
	}
	// A rejected combination must leave both filenames free.
	out, message := cli(t, "init", "node", "-relay-only", server)
	if message != "" || !strings.Contains(out, "vlan member add ") || !strings.Contains(out, "vlan node ") || strings.Contains(out, "service install") {
		t.Fatal(out, message)
	}
	var config nodeConfig
	if err := loadConfig(nodeFile, &config); err != nil {
		t.Fatal(err)
	}
	if !config.NoInterface || !config.NoUPnP || config.NoRelay || config.Userspace || config.Listen != ":0" || len(config.Services) != 0 {
		t.Fatal("unexpected relay-only defaults")
	}
	if err := checkRights(nodeFile); err != nil {
		t.Fatal(err)
	}
	if err := checkConfig(service.Node, nodeFile); err != nil {
		t.Fatal(err)
	}
}

func TestRestartConfig(t *testing.T) {
	for _, role := range []service.Role{service.Node, service.Server} {
		t.Run(string(role), func(t *testing.T) {
			t.Chdir(t.TempDir())
			path := string(role) + ".json"
			reject := func(path, want string) {
				t.Helper()
				err := checkRestartConfig(role, path, false)
				if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private-value") {
					t.Fatalf("expected %q without configuration data, got %v", want, err)
				}
			}
			reject(path, "missing")
			reject(".", "regular file")

			reject("private-value\x00", "regular file")
			if err := keygen(string(role)+".key", io.Discard); err != nil {
				t.Fatal(err)
			}
			valid := `{"private_key_file":"server.key","network":"10.9.0.0/29"}`
			if role == service.Node {
				valid = fmt.Sprintf(`{"private_key_file":"node.key","server":{"address":"offline.invalid:47700","public_key":%q}}`, newKey(t))
			}
			write := func(data string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(`{"private-value":true}`)
			reject(path, "check the installed")
			write(strings.Replace(valid, string(role)+".key", "private-value", 1))
			reject(path, "key file")
			write(valid)
			if err := checkRestartConfig(role, path, false); err != nil {
				t.Fatal(err)
			}
			if role == service.Node {
				if err := checkRestartConfig(role, path, true); err == nil {
					t.Fatal("accepted a privileged interface for a user node")
				}
				write(strings.Replace(valid, "47700", "99999", 1))
				reject(path, "check the installed")
				write(strings.Replace(valid, "{", `{"userspace":true,`, 1))
				if err := checkRestartConfig(role, path, true); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
