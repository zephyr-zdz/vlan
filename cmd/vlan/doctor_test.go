package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
)

func TestDoctor(t *testing.T) {
	self, nas := netip.MustParseAddr("10.77.0.2"), netip.MustParseAddr("10.77.0.3")
	other := netip.MustParseAddr("192.168.1.5")
	for _, test := range []struct {
		name   string
		device string
		change func(s *node.Status, d *doctor, entries map[string][]netip.Addr)
		check  string // the one to look at
		state  examState
		code   string
		next   string // part of the advice
		dials  bool
	}{
		{"all is well", "nas", nil, "service", examOK, "open", "", true},
		{"other case", "NAS", nil, "device", examOK, "known", "", true},
		{"long name", "nas.vlan", nil, "device", examOK, "known", "", true},
		{"by address", "10.77.0.3", nil, "device", examOK, "known", "", true},
		{"no node", "nas", func(_ *node.Status, d *doctor, _ map[string][]netip.Addr) {
			d.status = func(context.Context) (node.Status, error) {
				return node.Status{}, errors.New("no node runs\nStart it with: x")
			}
		}, "node", examFailed, "not-running", "Start it with: x", false},
		{"not a member", "nas", func(s *node.Status, _ *doctor, _ map[string][]netip.Addr) { *s = node.Status{} },
			"membership", examFailed, "not-a-member", "member add", false},
		{"server offline", "nas", func(s *node.Status, _ *doctor, _ map[string][]netip.Addr) { s.Connected = false },
			"membership", examWarning, "server-offline", "logs server", true},
		{"remembered", "nas", func(s *node.Status, _ *doctor, _ map[string][]netip.Addr) {
			s.Connected, s.Remembered = false, time.Unix(1e9, 0)
		}, "membership", examWarning, "remembered", "logs server", true},
		{"unknown", "printer", nil, "device", examFailed, "unknown", "member list", false},
		{"itself", "laptop", nil, "device", examFailed, "this-device", "another device", false},
		{"two in different case", "Nas", func(s *node.Status, _ *doctor, _ map[string][]netip.Addr) {
			s.Peers = append(s.Peers, node.PeerStatus{Name: "NAS", IP: netip.MustParseAddr("10.77.0.4")})
		}, "device", examFailed, "ambiguous", "exact name", false},
		{"stale hosts entry", "nas", func(_ *node.Status, _ *doctor, e map[string][]netip.Addr) { e["nas.vlan"] = []netip.Addr{other} },
			"name", examFailed, "wrong-address", "10.77.0.3", true},
		{"no hosts entry", "nas", func(_ *node.Status, _ *doctor, e map[string][]netip.Addr) { clear(e) },
			"name", examWarning, "missing", "10.77.0.3", true},
		{"short name taken", "nas", func(_ *node.Status, _ *doctor, e map[string][]netip.Addr) { e["nas"] = []netip.Addr{other} },
			"name", examWarning, "short-elsewhere", "nas.vlan", true},
		{"other route", "nas", func(_ *node.Status, d *doctor, _ map[string][]netip.Addr) {
			d.source = func(netip.Addr) (netip.Addr, error) { return other, nil }
		}, "interface", examFailed, "other-interface", "another VPN", false},
		{"proxy before all routes", "nas", func(_ *node.Status, d *doctor, _ map[string][]netip.Addr) {
			d.source = func(netip.Addr) (netip.Addr, error) { return netip.MustParseAddr("198.18.0.1"), nil }
		}, "interface", examFailed, "other-interface", "Include All Networks", false},
		{"no interface", "nas", func(s *node.Status, _ *doctor, _ map[string][]netip.Addr) { s.Interface = "" },
			"interface", examFailed, "none", "no_interface", false},
		{"without an interface", "nas", func(s *node.Status, d *doctor, e map[string][]netip.Addr) {
			clear(e) // the node does not write there
			s.Interface, s.Userspace = "", true
			d.dial = func(context.Context, string) error { return errors.New("there is no such way") }
			d.connect = func(_ context.Context, to netip.AddrPort) error {
				if to != netip.MustParseAddrPort("10.77.0.3:8080") {
					return errors.New("wrong address")
				}
				return nil
			}
		}, "service", examOK, "open", "", false},
		{"offline peer", "nas", func(s *node.Status, _ *doctor, _ map[string][]netip.Addr) { s.Peers[0].Path = node.PathNone },
			"path", examFailed, "unreachable", "switched on", false},
		{"relayed", "nas", func(s *node.Status, _ *doctor, _ map[string][]netip.Addr) {
			s.Peers[0].Path, s.Peers[0].Via = node.PathRelay, "desktop"
		}, "path", examOK, "relay", "", true},
		{"lossy", "nas", func(s *node.Status, _ *doctor, _ map[string][]netip.Addr) { s.Peers[0].Loss = 0.4 },
			"path", examWarning, "lossy", "Wi-Fi", true},
		{"silent service", "nas", func(_ *node.Status, d *doctor, _ map[string][]netip.Addr) {
			d.dial = func(context.Context, string) error { return context.DeadlineExceeded }
		}, "service", examFailed, "timeout", "firewall", true},
		{"other error", "nas", func(_ *node.Status, d *doctor, _ map[string][]netip.Addr) {
			d.dial = func(context.Context, string) error { return errors.New("strange") }
		}, "service", examFailed, "unknown", "Try again", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			status := node.Status{Name: "laptop", IP: self, Network: netip.MustParsePrefix("10.77.0.0/24"), Interface: "vlan-net", Connected: true,
				Peers: []node.PeerStatus{{Name: "nas", IP: nas, Path: node.PathDirect, RTT: time.Millisecond}}}
			entries := map[string][]netip.Addr{"nas": {nas}, "nas.vlan": {nas}}
			d := doctor{
				status: func(context.Context) (node.Status, error) { return status, nil },
				find:   func(name string) ([]netip.Addr, error) { return entries[name], nil },
				source: func(netip.Addr) (netip.Addr, error) { return self, nil },
				dial:   func(context.Context, string) error { return nil },
			}
			if test.change != nil {
				test.change(&status, &d, entries)
			}
			dials, dial := 0, d.dial
			d.dial = func(ctx context.Context, address string) error {
				dials++
				if address != "10.77.0.3:8080" {
					t.Errorf("connects to %s", address)
				}
				return dial(ctx, address)
			}
			result := d.examine(t.Context(), test.device, 8080)
			var order []string
			failed := false
			for _, e := range result.Checks {
				order = append(order, e.Check)
				failed = failed || e.State == examFailed
				if e.Check == test.check && (e.State != test.state || e.Code != test.code) {
					t.Errorf("got %+v, want %s %s", e, test.state, test.code)
				}
			}
			if want := []string{"node", "membership", "device", "name", "interface", "path", "service"}; !slices.Equal(order, want) {
				t.Errorf("checks %v, want %v", order, want)
			}
			if result.OK == failed {
				t.Errorf("ok is %v", result.OK)
			}
			if !strings.Contains(result.Next, test.next) || test.next == "" && result.Next != "" {
				t.Errorf("next is %q, want %q", result.Next, test.next)
			}
			if (dials == 1) != test.dials || dials > 1 {
				t.Errorf("%d connections", dials)
			}
			// Without a port, nothing may connect to the device.
			dials = 0
			if d.examine(t.Context(), test.device, 0); dials != 0 {
				t.Error("connected without being asked")
			}
		})
	}
}

func TestDoctorProxy(t *testing.T) {
	for _, test := range []struct {
		proxy, bypass string
		state         examState // empty if there is no such check
	}{{"", "", ""}, {"utun7", "en0", examOK}, {"utun7", "", examWarning}} {
		d := doctor{status: func(context.Context) (node.Status, error) {
			return node.Status{Proxy: test.proxy, Bypass: test.bypass}, nil
		}}
		// It has to show even if the server cannot be reached, perhaps because of the proxy.
		checks := d.examine(t.Context(), "nas", 0).Checks
		i := slices.IndexFunc(checks, func(e exam) bool { return e.Check == "proxy" })
		if test.state == "" {
			if i >= 0 {
				t.Errorf("found a proxy: %+v", checks[i])
			}
		} else if i < 0 || checks[i].State != test.state || !strings.Contains(checks[i].Message, "utun7") {
			t.Errorf("%+v: got %+v", test, checks)
		}
	}
}

// TestDoctorDial uses real connections on this machine.
func TestDoctorDial(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().(*net.TCPAddr).AddrPort()
	d, peer := doctor{dial: dialTCP}, node.PeerStatus{Name: "nas", IP: address.Addr()}
	if e := d.examineService(t.Context(), peer, address.Port()); e.Code != "open" {
		t.Errorf("a service that runs: %+v", e)
	}
	listener.Close()
	if e := d.examineService(t.Context(), peer, address.Port()); e.Code != "refused" {
		t.Errorf("a service that was stopped: %+v", e)
	}
	if ip, err := sourceAddress(address.Addr()); err != nil || ip != address.Addr() {
		t.Errorf("the source address is %v, %v", ip, err)
	}
}

func TestDoctorOutput(t *testing.T) {
	var out bytes.Buffer
	// No node listens there.
	err := run(t.Context(), []string{"doctor", "nas", "-json", "-socket", t.TempDir() + "/no.sock"}, &out)
	if !errors.Is(err, errReported) {
		t.Errorf("got %v", err)
	}
	var result struct {
		Device string
		OK     bool
		Next   string
		Checks []map[string]string
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("%v: %s", err, &out)
	}
	if result.Device != "nas" || result.OK || result.Next == "" || len(result.Checks) != 6 ||
		result.Checks[0]["code"] != "not-running" || result.Checks[5]["state"] != "skipped" {
		t.Errorf("got %s", &out)
	}
	for _, port := range []string{"0", "65536", "http"} {
		if err := run(t.Context(), []string{"doctor", "nas", "-tcp", port}, &out); err == nil || !strings.Contains(err.Error(), "not a port") {
			t.Errorf("port %s: %v", port, err)
		}
	}
	out.Reset()
	writeDiagnosis(&out, diagnosis{Device: "nas", OK: true, Checks: []exam{{"node", examOK, "running", "it runs", ""}}}, statusStyle{})
	if text := out.String(); !strings.Contains(text, "it runs") || !strings.Contains(text, "-tcp PORT") {
		t.Errorf("got %s", text)
	}
}
