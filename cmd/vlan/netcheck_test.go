package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/netcheck"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/underlay"
)

func TestWriteReportProxy(t *testing.T) {
	for _, test := range []struct{ proxy, bypass, want string }{
		{"", "", ""},
		{"utun7", "en0", "go past it through en0"},
		{"utun7", "", "also that of these checks"},
	} {
		var out bytes.Buffer
		writeReport(&out, netcheck.Report{Proxy: test.proxy, Bypass: test.bypass})
		if got := out.String(); strings.Contains(got, "Proxy:") != (test.proxy != "") || !strings.Contains(got, test.want) {
			t.Errorf("%+v:\n%s", test, got)
		}
	}
}

func TestDiagnosticRoute(t *testing.T) {
	for _, tc := range []struct {
		config  string
		allowed bool
	}{
		{"{}", false}, {`{"no_bypass":false}`, false}, {`{"no_bypass":true}`, false},
		{`{"allow_bypass":true}`, true}, {`{"allow_bypass":true,"no_bypass":true}`, false},
	} {
		var cfg nodeConfig
		if err := json.Unmarshal([]byte(tc.config), &cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.bypassAllowed() != tc.allowed {
			t.Errorf("unexpected consent for %s", tc.config)
		}
	}
	way := underlay.Way{Proxy: "utun1", Bypass: "en0"}
	for _, tc := range []struct {
		status node.Status
		want   string
	}{
		{node.Status{}, ""},
		{node.Status{Proxy: "utun1", Bypass: "en0"}, ""},
		{node.Status{Proxy: "utun1", BypassAllowed: true}, ""},
		{node.Status{Proxy: "utun1", Bypass: "en1", BypassAllowed: true}, ""},
		{node.Status{Proxy: "utun1", Bypass: "en0", BypassAllowed: true}, "en0"},
	} {
		if got := diagnosticRoute(way, tc.status); got.Bypass != tc.want || got.Proxy != way.Proxy {
			t.Errorf("%+v gave %+v", tc.status, got)
		}
	}
}
