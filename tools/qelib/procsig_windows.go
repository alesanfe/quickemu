//go:build windows

package qelib

import (
	"os"
	"syscall"
)

// KillProcess force-terminates pid — TerminateProcess via
// os.Process.Kill is the honest Windows equivalent.
func KillProcess(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}

// ProcessSignal: POSIX job-control signals don't exist on Windows —
// refuse clearly rather than silently no-op.
func ProcessSignal(pid int, sig syscall.Signal) error {
	return errNoUnix("process signal " + sig.String())
}
