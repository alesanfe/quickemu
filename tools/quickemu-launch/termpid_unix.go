//go:build unix

package main

import "syscall"

// termPid requests graceful termination before the SIGKILL fallback.
func termPid(pid int) { _ = syscall.Kill(pid, syscall.SIGTERM) }
