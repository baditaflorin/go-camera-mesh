//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// killGroupOnCancel runs the command in its own process group and, on timeout or
// shutdown, kills the whole group so a stuck script's children do not linger.
func killGroupOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
