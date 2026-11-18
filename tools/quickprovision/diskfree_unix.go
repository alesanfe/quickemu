//go:build unix

package main

import "syscall"

// workdirFree: bytes free on the workdir's filesystem (-1 on error —
// the caller skips the floor check rather than trusting a bogus 0).
func workdirFree(dir string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return -1
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
