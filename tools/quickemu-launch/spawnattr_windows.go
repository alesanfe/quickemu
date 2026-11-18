//go:build windows

package main

import "os/exec"

// setSessionAttr: no POSIX session semantics on Windows — the
// detached-process equivalent is CreationFlags, and the Windows host
// is gated upstream, so a no-op is honest here.
func setSessionAttr(cmd *exec.Cmd) {}
