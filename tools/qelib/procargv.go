package qelib

// procargv.go — portable process-argv identity. Linux procfs is the
// authoritative source; gopsutil supplies the native kernel/sysctl
// interface on platforms without procfs (notably Darwin). Callers use
// the argv vector to prove that a pid still belongs to the worker they
// recorded before signalling it.

import (
	"fmt"
	"os"
	"strings"

	"github.com/shirou/gopsutil/v4/process"
)

// ProcArgv returns pid's argument vector. The boolean is false when
// the platform cannot corroborate the process identity; callers must
// fail closed rather than treat an unknown process as a match.
func ProcArgv(pid int) ([]string, bool) {
	if pid <= 0 {
		return nil, false
	}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
		s := strings.TrimRight(string(b), "\x00")
		if s == "" {
			return nil, false
		}
		return strings.Split(s, "\x00"), true
	}
	pr, err := process.NewProcess(int32(pid))
	if err != nil {
		return nil, false
	}
	argv, err := pr.CmdlineSlice()
	if err != nil || len(argv) == 0 {
		return nil, false
	}
	return argv, true
}
