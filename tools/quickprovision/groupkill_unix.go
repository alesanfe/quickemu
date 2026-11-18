//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// groupKill arms cmd so cancellation kills the process group, not
// just the direct child — exec.CommandContext's default Process.Kill
// leaves grandchildren holding inherited pipes.
func groupKill(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

