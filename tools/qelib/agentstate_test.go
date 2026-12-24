package qelib

import "testing"

// QE-361/362: the closed agentState vocabulary — the off/absent
// distinction is the entire point, so pin every row of the matrix.
func TestAgentStateForProbe(t *testing.T) {
	cases := []struct {
		state       string
		sockPresent bool
		answered    bool
		want        string
	}{
		// Guest off — the agent question is meaningless.
		{"stopped", false, false, "off"},
		{"stopped", true, false, "off"}, // stale sock never flips off
		{"suspended", false, false, "off"},
		{"crashed", true, false, "off"},
		{"stale", true, false, "off"},
		{"defined", false, false, "off"},
		{"archived", false, false, "off"},
		// Running, agent answers.
		{"running", true, true, "active"},
		// Running, channel exists, no answer — actionable absence.
		{"running", true, false, "absent"},
		// Running without the channel — launch-time decision.
		{"running", false, false, "no-channel"},
		// Paused/frozen and transitional — undecidable, never absent.
		{"paused", true, false, "unknown"},
		{"paused", false, false, "unknown"},
		{"starting", true, false, "unknown"},
		{"stopping", true, false, "unknown"},
		{"recovering", true, false, "unknown"},
		{"saving", true, false, "unknown"},
	}
	for _, c := range cases {
		if got := AgentStateForProbe(c.state, c.sockPresent, c.answered); got != c.want {
			t.Errorf("AgentStateForProbe(%q,%v,%v) = %q, want %q",
				c.state, c.sockPresent, c.answered, got, c.want)
		}
	}
}

func TestAgentProbeWorthwhile(t *testing.T) {
	if !AgentProbeWorthwhile("running") {
		t.Fatal("running must be probe-worthy")
	}
	for _, st := range []string{"paused", "stopped", "starting", "stopping", "suspended", "crashed"} {
		if AgentProbeWorthwhile(st) {
			t.Fatalf("%s must not be probe-worthy — undecidable or meaningless", st)
		}
	}
}
