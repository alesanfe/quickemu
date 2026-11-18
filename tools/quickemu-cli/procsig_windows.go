//go:build windows

package main

import "syscall"

// Placeholder values — ProcessSignal refuses on Windows anyway; the
// constants exist so shared call sites compile.
const (
	sigStop = syscall.Signal(0)
	sigCont = syscall.Signal(0)
)
