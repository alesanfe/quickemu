//go:build darwin

package main

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// procStartTimeJ: the process start-time fingerprint as sec.usec from
// the kern.proc.pid sysctl — darwin has no procfs. The token only ever
// feeds equality checks against the recorded fingerprint, so units are
// irrelevant; what matters is that it is stable for the life of one
// process and distinct across reincarnations of the same pid
// (microsecond resolution makes a reuse collision a non-event). Any
// sysctl failure degrades to "" — fingerprint checking silently drops
// back to bare liveness, exactly as before.
func procStartTimeJ(pid int) string {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d.%06d", kp.Proc.P_starttime.Sec, kp.Proc.P_starttime.Usec)
}
