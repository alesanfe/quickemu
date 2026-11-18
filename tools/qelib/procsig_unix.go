//go:build unix

package qelib

import "syscall"

// KillProcess force-terminates pid — SIGKILL on unix.
func KillProcess(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }

// ProcessSignal sends sig to pid — unix-only semantics (SIGSTOP/
// SIGCONT job-control has no Windows analogue).
func ProcessSignal(pid int, sig syscall.Signal) error {
	return syscall.Kill(pid, sig)
}
