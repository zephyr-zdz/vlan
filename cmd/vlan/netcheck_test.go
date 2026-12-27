package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/netcheck"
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
