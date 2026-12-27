package service

import (
	"os/exec"
	"runtime"
	"syscall"
)

// Linux delivers Pdeathsig when the creating thread exits. Keep that thread
// alive until Wait returns so a killed supervisor cannot orphan the node.
func runChild(cmd *exec.Cmd) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	return cmd.Run()
}
