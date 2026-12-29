//go:build linux

package main

import (
	"fmt"
	"os"
	"strings"
)

// procStartTimeJ: /proc/<pid>/stat starttime (jiffies) — the field the
// launcher records into runtime.json "processStartTime".
func procStartTimeJ(pid int) string {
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
