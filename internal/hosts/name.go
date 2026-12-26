package hosts

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"unicode"
)

// SuggestName returns the name of this machine in a form that suits a member.
func SuggestName() string {
	host, _ := os.Hostname()
	if runtime.GOOS == "darwin" {
		// Unless someone has set it, the host name of a Mac depends on the network. This
		// one is in the system settings, for the local network.
		if name, err := exec.Command("/usr/sbin/scutil", "--get", "LocalHostName").Output(); err == nil {
			host = string(name)
		}
	}
	return memberName(host)
}

func memberName(host string) string {
	host, _, _ = strings.Cut(host, ".")
	name := strings.Map(func(r rune) rune {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-') {
			return unicode.ToLower(r)
		}
		return -1
	}, host)
	name = strings.Trim(name[:min(len(name), 63)], "-")
	if name == "" {
		return "NAME"
	}
	return name
}
