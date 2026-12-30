//go:build darwin

package qelib

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// ProcStartTime returns the process start-time fingerprint as sec.usec
// from the kern.proc.pid sysctl — Darwin has no procfs. Microsecond
// resolution makes a pid-reuse collision a non-event.
func ProcStartTime(pid int) string {
	if pid <= 0 {
		return ""
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d.%06d", kp.Proc.P_starttime.Sec, kp.Proc.P_starttime.Usec)
}
