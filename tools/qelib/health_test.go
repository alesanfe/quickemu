package qelib

import "testing"

// health_test.go: QE-084 rollup contract — the mapping must cover the
// whole canonical lifecycle vocabulary deliberately, and unrecognized
// states must fall to unknown (never silently healthy).
func TestHealthForStateMapping(t *testing.T) {
	for state, want := range map[string]string{
		"running":  "ok",
		"paused":   "ok",
		"stopped":  "ok",
		"defined":  "ok",
		"archived": "ok",
		// suspended guests are coherent — the user asked for exactly that.
		"suspended":   "ok",
		"stale":       "broken",
		"crashed":     "broken",
		"error":       "broken",
		"starting":    "transitional",
		"stopping":    "transitional",
		"recovering":  "transitional",
		"saving":      "transitional",
		"unknown":     "unknown",
		"migrating":   "unknown", // future state words must not read healthy
		"":            "unknown",
		"not-a-state": "unknown",
	} {
		if got := HealthForState(state); got != want {
			t.Errorf("HealthForState(%q) = %q, want %q", state, got, want)
		}
	}
}
