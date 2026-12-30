package qelib

// proccomm.go — portable process-command identity. Linux procfs is
// preferred because it is the authoritative comm(4) value; gopsutil
// supplies the equivalent kernel task name where procfs does not
// exist (notably Darwin).

import (
	"fmt"
	"os"
	"strings"

	"github.com/shirou/gopsutil/v4/process"
)

// ProcComm returns the kernel command name for pid. The boolean is
// false when the platform cannot corroborate the process identity;
// callers must not treat an empty answer as a successful match.
func ProcComm(pid int) (string, bool) {
	if pid <= 0 {
		return "", false
	}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); err == nil {
		return strings.TrimSpace(string(b)), true
	}
	pr, err := process.NewProcess(int32(pid))
	if err != nil {
		return "", false
	}
	name, err := pr.Name()
	if err != nil || name == "" {
		return "", false
	}
	return name, true
}
