package main

import (
	"regexp"
	"runtime/debug"
	"strings"
)

var released = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// version returns the version of this program, such as v0.7.0. Go takes it from the tag
// of the commit. Without one it is "dev" and the start of the commit, as for all versions
// before v0.7.0.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	return versionOf(info)
}

func versionOf(info *debug.BuildInfo) string {
	tag, changes, _ := strings.Cut(info.Main.Version, "+")
	if changes != "" {
		changes = "+changes"
	}
	if released.MatchString(tag) {
		return tag + changes
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return "dev-" + s.Value[:min(len(s.Value), 7)] + changes
		}
	}
	return "dev"
}
