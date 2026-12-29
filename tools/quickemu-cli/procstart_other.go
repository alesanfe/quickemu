//go:build !linux && !darwin

package main

// procStartTimeJ: no start-time source on this platform — the empty
// token degrades fingerprint checking to bare liveness, the same
// behavior the platforms here always had.
func procStartTimeJ(pid int) string {
	return ""
}
