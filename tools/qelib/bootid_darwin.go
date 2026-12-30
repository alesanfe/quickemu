//go:build darwin

package qelib

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// BootID returns the kernel boot identity. Darwin has no boot UUID in
// sysctl, but kern.boottime changes at every boot and has microsecond
// resolution — sufficient as an equality token for stale-op reaping.
func BootID() string {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d.%06d", tv.Sec, tv.Usec)
}
