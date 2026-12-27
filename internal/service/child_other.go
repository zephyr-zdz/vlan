//go:build !windows && !linux

package service

import "os/exec"

// Only tests run the supervisor on other Unix systems.
func runChild(cmd *exec.Cmd) error { return cmd.Run() }
