package webui

import (
	"os/exec"
	"testing"
)

func TestTimeline(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is not installed")
	}
	if exec.Command(node, "-e", "require('node:test')").Run() != nil {
		t.Skip("this version of Node.js is too old")
	}
	if output, err := exec.Command(node, "--test", "timeline_test.js").CombinedOutput(); err != nil {
		t.Fatalf("timeline fixtures: %v\n%s", err, output)
	}
}
