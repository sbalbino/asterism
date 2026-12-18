//go:build !windows

package web

import (
	"os/exec"
	"syscall"
)

// detach makes the child its own session, so it outlives the terminal.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
