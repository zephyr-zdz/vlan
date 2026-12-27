package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/upnp"
)

func TestRouterConfig(t *testing.T) {
	for _, raw := range []string{
		`{"no_upnp":true,"router_protocols":["upnp"]}`, `{"no_upnp":true,"router_protocols":["pcp"]}`,
		`{"router_protocols":["upnp","pcp"]}`, `{"router_protocols":["pcp","pcp"]}`,
		`{"router_protocols":["PCP"]}`, `{"router_protocols":["nat-pmp "]}`, `{"router_protocols":[null]}`,
		`{"router_protocols":"pcp"}`, `{"router_protocols":null}`, `{"no_upnp":null}`, `{"no_upnp":"true"}`,
		`{"no_upnp":true,"no_upnp":false}`, `{"no_upnp":true,"NO_UPNP":false}`,
		`{"router_protocols":[],"router_protocols":["pcp"]}`, `{"server":{"bogus":0}}`, `null`,
	} {
		var c nodeConfig
		if json.Unmarshal([]byte(raw), &c) == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for raw, want := range map[string]string{
		`{}`: "upnp", `{"no_upnp":false}`: "upnp", `{"no_upnp":true}`: "disabled",
		`{"router_protocols":[]}`: "disabled", `{"router_protocols":["upnp"]}`: "upnp",
		`{"router_protocols":["pcp","nat-pmp"]}`: "pcp,nat-pmp", `{"router_protocols":["nat-pmp","pcp"]}`: "nat-pmp,pcp",
	} {
		var c nodeConfig
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(c)
		if err != nil || strings.Contains(string(encoded), "router_protocols") != strings.Contains(raw, "router_protocols") {
			t.Fatal(string(encoded), err)
		}
		k, err := c.router(netip.MustParseAddrPort("0.0.0.0:6000"), func() []netip.AddrPort { return nil }, func() upnp.LAN { panic("unexpected interface read") }, func(netip.AddrPort) { panic("unexpected write") }, slog.Default())
		if err != nil || (k == nil) != (want == "disabled") {
			t.Fatal(raw, err)
		}
		var s node.Status
		c.describeRouter(&s, k)
		if k == nil {
			if s.Mapping.State != "disabled" || c.selectRouter([]string{"pcp"}) == nil {
				t.Fatal(raw)
			}
		} else if (k.Local != nil) != (want == "upnp") || s.Mapping.Order != want || s.Mapping.State != "no_lease" {
			t.Fatal(raw, s.Mapping)
		}
	}
}

func TestRouterFlags(t *testing.T) {
	for _, value := range []string{"", "upnp,pcp", "pcp,", "pcp,pcp", "nat-pmp, pcp", "off,pcp", "x"} {
		if _, err := cli(t, "node", "-router-protocols="+value); !strings.Contains(err, "router-protocols") {
			t.Fatal(value, err)
		}
	}
	if _, err := cli(t, "init", "node", "x", "-relay-only", "-router-protocols", "pcp"); !strings.Contains(err, "no_upnp") {
		t.Fatal(err)
	}
	if _, err := cli(t, "node", "-router-protocols", "off", "-router-protocols", "pcp"); !strings.Contains(err, "only once") {
		t.Fatal(err)
	}
	for _, value := range []string{"off", "upnp", "pcp", "nat-pmp", "pcp,nat-pmp", "nat-pmp,pcp"} {
		f := flag.NewFlagSet("", flag.ContinueOnError)
		p := routerFlag(f)
		if err := f.Parse([]string{"-router-protocols", value}); err != nil {
			t.Fatal(err)
		}
		c := nodeConfig{RouterProtocols: []string{"upnp"}}
		if err := c.selectRouter(*p); (err == nil) != (value == "off" || value == "upnp") {
			t.Fatal(value, err)
		}
	}
}

func TestRouterLAN(t *testing.T) {
	hex := func(a string) uint32 { ip := netip.MustParseAddr(a).As4(); return binary.NativeEndian.Uint32(ip[:]) }
	route := fmt.Sprintf("eth0 00000000 %08X 0003 0 0 100 00000000\n", hex("192.168.1.1"))
	link := fmt.Sprintf("eth0 %08X 00000000 0001 0 0 0 %08X\n", hex("192.168.1.0"), hex("255.255.255.0"))
	routes := route + link
	_, ip, _ := net.ParseCIDR("192.168.1.2/24")
	ip.IP = net.ParseIP("192.168.1.2")
	lookup := func(string) (net.Flags, []net.Addr, error) { return net.FlagUp, []net.Addr{ip}, nil }
	for _, v := range []struct {
		table, bind, own, overlay string
		ok                        bool
	}{
		{routes, "::", "", "", true}, {routes, "192.168.1.2", "", "", true},
		{routes, "127.0.0.1", "", "", false}, {routes, "::1", "", "", false}, {routes, "::", "eth0", "", false},
		{routes, "::", "", "192.168.1.0/24", false}, {route, "::", "", "", false},
		{routes + route, "::", "", "", false}, {routes + strings.ReplaceAll(link, "eth0", "wg0"), "::", "", "", false},
		{strings.ReplaceAll(routes, "eth0", "tun0"), "::", "", "", false},
	} {
		overlay, _ := netip.ParsePrefix(v.overlay)
		got := selectLAN(v.table, netip.MustParseAddr(v.bind), v.own, overlay, lookup)
		if got.Local.IsValid() != v.ok {
			t.Error(v, got)
		}
	}
}

func TestRouterReadOnly(t *testing.T) {
	// A synthetic daemon is the only source. No live mapper or diagnostics.
	t.Chdir(t.TempDir())
	path := filepath.Join(".", "router.sock")
	if got, err := cli(t, "status", "-socket", path, "-mapping-only", "-json"); err != "" || strings.TrimSpace(got) != `{"state":"unknown"}` {
		t.Fatal(got, err)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	var calls atomic.Int32
	var current atomic.Pointer[node.RouterMapping]
	done := make(chan error, 1)
	go func() {
		done <- control.Serve(ctx, l, control.Source{Status: func() node.Status {
			calls.Add(1)
			s := node.Status{Name: "private-name", Mapped: netip.MustParseAddrPort("192.168.1.2:1234")}
			if m := current.Load(); m != nil {
				s.Mapping = *m
			}
			return s
		}})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for _, cmd := range []string{"netcheck", "status"} {
		if got, err := cli(t, cmd, "-mapping-only", "-socket", path); err != "" || !strings.Contains(got, "unknown") {
			t.Fatal(got, err)
		}
	}
	current.Store(&node.RouterMapping{State: "candidate", Protocol: "pcp", Order: "pcp,nat-pmp", Expires: time.Now().Add(time.Hour), Reason: "private-name 192.168.1.2"})
	var wg sync.WaitGroup
	for range 4 {
		for _, cmd := range []string{"netcheck", "status"} {
			wg.Go(func() {
				got, err := cli(t, cmd, "-mapping-only", "-socket", path, "-json")
				var m node.RouterMapping
				if err != "" || json.Unmarshal([]byte(got), &m) != nil || m.Protocol != "pcp" || m.State != "candidate" || strings.Contains(got, "private") || strings.Contains(got, "192.") || strings.Contains(got, "key") {
					t.Error(got, err)
				}
			})
		}
	}
	wg.Wait()
	if calls.Load() != 10 {
		t.Fatal(calls.Load())
	}
}

func TestRouterStatus(t *testing.T) {
	for _, m := range []node.RouterMapping{
		{State: "candidate", Protocol: "nat-pmp", Order: "pcp,nat-pmp", Expires: time.Now().Add(-time.Second)},
		{State: "no_lease", Order: "pcp", Reason: "no public address"},
		{State: "candidate", Protocol: "secret", Order: "pcp", Expires: time.Now().Add(time.Hour)},
	} {
		var out bytes.Buffer
		writeMapping(&out, m, false)
		if strings.Contains(out.String(), "secret") || strings.Contains(out.String(), "candidate") || (m.Reason != "" && !strings.Contains(out.String(), m.Reason)) {
			t.Fatal(out.String())
		}
	}
}
