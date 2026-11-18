//go:build windows

package main

import "golang.org/x/sys/windows"

// workdirFree: GetDiskFreeSpaceExW — same quota-aware semantics.
func workdirFree(dir string) int64 {
	var avail uint64
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return -1
	}
	if err := windows.GetDiskFreeSpaceEx(name, &avail, nil, nil); err != nil {
		return -1
	}
	return int64(avail)
}
