//go:build !linux && !darwin

package qelib

// ProcStartTime has no platform source here; the empty token degrades
// fingerprint checking to bare liveness.
func ProcStartTime(pid int) string {
	return ""
}
