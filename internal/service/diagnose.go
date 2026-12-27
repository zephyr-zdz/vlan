package service

import (
	"errors"
	"os"
	"syscall"
)

// Problem is the reason why no node answers on this machine.
type Problem string

const (
	Unknown      Problem = "unknown" // the error itself says more
	NoAccess     Problem = "no-access"
	Stopped      Problem = "stopped"     // installed, but not running
	ServerOnly   Problem = "server-only" // this machine runs the server
	NotInstalled Problem = "not-installed"
)

// Diagnose finds out why the control socket of the node gave an error.
func Diagnose(err error) Problem {
	switch {
	case errors.Is(err, os.ErrPermission):
		if ByUser() {
			return Stopped // the one that answers is a node of the machine
		}
		return NoAccess
	case !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED):
		return Unknown
	case Installed(Node):
		return Stopped
	case Installed(Server):
		return ServerOnly
	}
	return NotInstalled
}
