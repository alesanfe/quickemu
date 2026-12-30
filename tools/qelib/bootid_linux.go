//go:build linux

package qelib

import (
	"os"
	"strings"
)

// BootID returns the kernel boot identity. Linux exposes a random
// UUID minted at every boot; ops journals use it to distinguish a
// stale worker pid from one merely recycled within the same boot.
func BootID() string {
	if b, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		return strings.TrimSpace(string(b))
	}
	return ""
}
