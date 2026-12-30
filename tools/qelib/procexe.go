package qelib

import (
	"fmt"
	"os"

	"github.com/shirou/gopsutil/v4/process"
)

// ProcExe returns the executable path backing pid. procfs is the
// primary source on Linux; gopsutil supplies the platform-native
// fallback on systems without procfs.
func ProcExe(pid int) (string, bool) {
	if pid <= 0 {
		return "", false
	}
	if ex, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil {
		return ex, true
	}
	if pr, err := process.NewProcess(int32(pid)); err == nil {
		if ex, err := pr.Exe(); err == nil && ex != "" {
			return ex, true
		}
	}
	return "", false
}
