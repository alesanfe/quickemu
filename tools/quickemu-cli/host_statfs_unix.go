//go:build unix

package main

import "syscall"

// hostFreeKB: free space in KB on the filesystem holding dir —
// statfs Bavail (unprivileged quota, matches df).
func hostFreeKB(dir string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize) / 1024
}
