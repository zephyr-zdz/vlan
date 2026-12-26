package main

import (
	"runtime/debug"
	"testing"
)

func TestVersionOf(t *testing.T) {
	for _, test := range []struct{ module, revision, want string }{
		{"v0.7.0", "2cbd5d74832d", "v0.7.0"},
		{"v0.7.0+dirty", "2cbd5d74832d", "v0.7.0+changes"},
		{"v0.7.1-0.20261226124148-2cbd5d74832d", "2cbd5d74832d", "dev-2cbd5d7"},
		{"v0.0.0-20261226124148-2cbd5d74832d+dirty", "2cbd5d74832d", "dev-2cbd5d7+changes"},
		{"(devel)", "", "dev"},
	} {
		info := &debug.BuildInfo{Main: debug.Module{Version: test.module}}
		if test.revision != "" {
			info.Settings = []debug.BuildSetting{{Key: "vcs.revision", Value: test.revision}}
		}
		if got := versionOf(info); got != test.want {
			t.Errorf("%s: got %s, want %s", test.module, got, test.want)
		}
	}
}
