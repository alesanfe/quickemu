//go:build !linux && !darwin

package qelib

// BootID has no platform source here; the empty token degrades
// stale-op detection to same-boot liveness only.
func BootID() string {
	return ""
}
