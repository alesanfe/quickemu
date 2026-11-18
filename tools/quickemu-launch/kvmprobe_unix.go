//go:build unix

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func hostHasKVM() bool {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	// KVM_GET_API_VERSION takes no argument — the kernel returns
	// EINVAL when arg is non-NULL, so IoctlGetInt (which always
	// passes a pointer) can never succeed. QEMU calls
	// ioctl(fd, KVM_GET_API_VERSION, 0): do the same.
	v, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), 0xAE00, 0)
	return errno == 0 && v > 0
}
