//go:build windows

package main

import (
	"golang.org/x/sys/windows"
)

// hostFreeKB: GetDiskFreeSpaceExW is the honest Windows statfs
// analogue (free bytes available to the caller, quota-aware).
func hostFreeKB(dir string) int64 {
	var avail uint64
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0
	}
	if err := windows.GetDiskFreeSpaceEx(name, &avail, nil, nil); err != nil {
		return 0
	}
	return int64(avail / 1024)
}
