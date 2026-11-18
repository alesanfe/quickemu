//go:build windows

package qelib

import (
	"golang.org/x/sys/windows"
)

// Alive reports whether pid is a live process — Windows equivalent
// of kill(pid,0): OpenProcess with query-limited rights succeeds for
// a running process owned by anyone, fails for a dead/nonexistent
// one. Unlike unix there is no zombie concept — Windows reaps on
// last-handle close.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	windows.CloseHandle(h)
	return true
}
