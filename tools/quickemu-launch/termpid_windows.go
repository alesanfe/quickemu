//go:build windows

package main

import "github.com/alesanfe/quickemu/tools/qelib"

// termPid: no SIGTERM on Windows — TerminateProcess is the only
// forced exit, so graceful-then-kill collapses to the kill step.
func termPid(pid int) { _ = qelib.KillProcess(pid) }
