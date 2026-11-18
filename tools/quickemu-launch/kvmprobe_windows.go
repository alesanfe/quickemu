//go:build windows

package main

// hostHasKVM: KVM is a Linux device — Windows acceleration would be
// WHPX (different device model, per windows-port-inventory.md).
func hostHasKVM() bool { return false }
