//go:build unix

package main

import "os/exec"

// setSessionAttr detaches the spawned QEMU into its own session so a
// killed launcher never orphans signals into the guest's group.
func setSessionAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr.Setsid = true
}
