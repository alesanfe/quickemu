package qelib

// health.go — QE-084: the unified per-VM health rollup. Consumers
// (dashboards, quickgui, CI gates) need one closed vocabulary answering
// "is everything in order" without tracking the growing lifecycle-state
// list. Lives in qelib for the same reason AllowedOps does: the CLI
// and the API daemon must not drift on the mapping.
//
// Vocabulary (closed enum — consumers switch on these four only):
//
//	ok           evidence coherent with the recorded state — nothing
//	             needs attention. Covers deliberately-inactive states
//	             (stopped/defined/archived) as much as live ones.
//	broken       contradictory evidence needing intervention: stale
//	             pidfile debris, crash landings, error records.
//	transitional mid-transition — health not yet decidable; the next
//	             poll decides (starting/stopping/recovering/saving).
//	unknown      unrecognized or undecidable state — forward-compatible
//	             default so a newer state word never reads as healthy.
func HealthForState(state string) string {
	switch state {
	case "running", "paused", "suspended", "stopped", "defined", "archived":
		return "ok"
	case "stale", "crashed", "error":
		return "broken"
	case "starting", "stopping", "recovering", "saving":
		return "transitional"
	}
	return "unknown"
}
