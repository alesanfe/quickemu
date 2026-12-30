//go:build linux

package qelib

import (
	"fmt"
	"os"
	"strings"
)

// ProcStartTime returns the process start-time fingerprint — procfs
// jiffies on Linux. The token only feeds equality checks, so units are
// irrelevant; it must be stable for one process and distinct across
// reincarnations of the same pid.
func ProcStartTime(pid int) string {
	if pid <= 0 {
		return ""
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 || i+2 >= len(b) {
		return ""
	}
	f := strings.Fields(string(b[i+2:]))
	if len(f) <= 19 {
		return ""
	}
	return f[19]
}
