//go:build darwin

package qelib

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// xnuSZOMB: XNU process state 5 (zombie) — a stable kernel ABI since
// the BSD heritage of the platform; x/sys/unix does not export it.
const xnuSZOMB = 5

// Alive reports whether pid is a live process. EPERM counts as alive:
// a process owned by another user exists even though we cannot signal
// it — treating it as dead would let locks be stolen. Darwin has no
// procfs, so the zombie check (kill(pid,0) still succeeds on a
// dead-but-unreaped child) goes through the kern.proc.pid sysctl,
// which keeps reporting the process table entry — including its
// SZOMB state — until the parent reaps it. Any sysctl failure falls
// back to the bare signal probe, matching the generic unix behavior.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid); err == nil {
		if kp.Proc.P_stat == xnuSZOMB {
			return false
		}
		return true
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
