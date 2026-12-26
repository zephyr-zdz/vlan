package hosts

import (
	"strings"
	"testing"
)

func TestMemberName(t *testing.T) {
	for host, want := range map[string]string{
		"lab-pc": "lab-pc", "Zephyrs-MacBook-Pro\n": "zephyrs-macbook-pro", "DESKTOP-1A2B": "desktop-1a2b",
		"pc.example.com": "pc", "my_pc": "mypc", "-x-": "x", "书房": "NAME", "": "NAME",
		strings.Repeat("a", 62) + "-b": strings.Repeat("a", 62),
	} {
		if got := memberName(host); got != want {
			t.Errorf("%q becomes %q, want %q", host, got, want)
		}
	}
}
