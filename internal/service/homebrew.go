package service

import (
	"path/filepath"
	"runtime"
	"strings"
)

// Homebrew returns the prefix of the Homebrew that installed the running program, such as
// /opt/homebrew, or nothing if it came another way. The service is never such a program: it
// runs with root rights, and an ordinary user can change what Homebrew installs.
func Homebrew() string {
	self, err := neighbour("")
	if err != nil {
		return ""
	}
	return homebrew(self)
}

func homebrew(program string) string {
	prefix, _, found := strings.Cut(filepath.ToSlash(program), "/Cellar/vlan/")
	if !found {
		return ""
	}
	return prefix
}

// UpdateCommand returns the command for a terminal that updates the service, and with
// Homebrew the running program as well.
func UpdateCommand() string { return updateCommand(runtime.GOOS, Homebrew(), ByUser()) }

func updateCommand(goos, homebrew string, byUser bool) string {
	switch {
	case goos == "windows", byUser && homebrew == "":
		return "vlan update"
	case byUser:
		return "brew upgrade vlan && " + homebrew + "/bin/vlan update"
	case homebrew == "":
		return "sudo vlan update"
	case goos == "darwin":
		return "brew upgrade vlan && sudo vlan update"
	}
	// On Linux, sudo does not look for commands in the directory of Homebrew.
	return "brew upgrade vlan && sudo " + homebrew + "/bin/vlan update"
}
