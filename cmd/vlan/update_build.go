package main

import (
	"bytes"
	"debug/buildinfo"
	goversion "go/version"
	"regexp"
	"time"
)

type updateBuild struct {
	tag, revision string
	at            time.Time
}

var updateRevision = regexp.MustCompile("^[0-9a-f]{40}$")

// Use the three numeric release components accepted by the publisher.
// Go's decimal version comparison handles long components without overflow.
func releaseNumber(tag string) string {
	if released.MatchString(tag) {
		v := "go" + tag[1:]
		if goversion.IsValid(v) {
			return v
		}
	}
	return ""
}

// Only the installed baseline can predate release stamping. Keep any
// usable time and version for rollback checks even if other fields are absent.
// For a candidate require all fields after verifying its signed checksum.
func readUpdateBuild(data []byte, command, platform string) (updateBuild, bool) {
	info, err := buildinfo.Read(bytes.NewReader(data))
	if err != nil {
		return updateBuild{}, false
	}
	settings := make(map[string]string)
	unique := true
	for _, s := range info.Settings {
		if _, seen := settings[s.Key]; seen {
			unique = false
			continue
		}
		settings[s.Key] = s.Value
	}
	at, err := time.Parse(time.RFC3339, settings["vcs.time"])
	b := updateBuild{info.Main.Version, settings["vcs.revision"], at.UTC()}
	const module = "github.com/zephyr-zdz/vlan"
	return b, unique && info.Main.Path == module && info.Path == module+"/cmd/"+command &&
		settings["GOOS"]+"-"+settings["GOARCH"] == platform &&
		settings["vcs"] == "git" && settings["vcs.modified"] == "false" &&
		updateRevision.MatchString(b.revision) && releaseNumber(b.tag) != "" && err == nil && !at.IsZero()
}

func (b updateBuild) olderThan(old updateBuild) bool {
	return b.at.Before(old.at) || goversion.Compare(releaseNumber(b.tag), releaseNumber(old.tag)) < 0
}
