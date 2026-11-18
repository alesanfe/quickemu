//go:build unix

package main

import "syscall"

// Job-control signals for the pause/resume fallback when the QEMU
// monitor channel is unavailable.
const (
	sigStop = syscall.SIGSTOP
	sigCont = syscall.SIGCONT
)
