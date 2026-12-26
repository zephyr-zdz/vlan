package webui

import "testing"

func TestOlder(t *testing.T) {
	for _, test := range []struct {
		service, frontEnd string
		want              bool
	}{
		{"v0.8.0", "v0.9.0", true},
		{"v0.9.0", "v0.10.0", true},
		{"v0.9.1", "v1.0.0", true},
		{"", "v0.9.0", true},
		{"v0.9.0", "v0.9.0", false},
		{"v0.10.0", "v0.9.0", false},
		{"v1.0.0", "v0.9.9", false},
		{"dev-1234567", "v0.9.0", false},
		{"v0.8.0+changes", "v0.9.0", false},
		{"v0.8.0", "(devel)", false},
		{"v0.8.0", "v0.8.1-0.20261226135309-9dd7855d7ac3", false},
		{"", "", false},
	} {
		if got := older(test.service, test.frontEnd); got != test.want {
			t.Errorf("older(%q, %q) is %v", test.service, test.frontEnd, got)
		}
	}
}
