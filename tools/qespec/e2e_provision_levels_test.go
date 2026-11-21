package qespec

// e2e_provision_levels_test.go — E2E-001: every provisionMatrix case
// carries an explicit automation level (L0–L7) derived from its
// declared steps. The test is ungated and offline: it asserts the
// classification invariants and logs the distribution so coverage
// claims in reports always trace to a level, never to a bare "case
// exists".

import (
	"slices"
	"testing"
)

// TestProvisionMatrixLevels classifies all cases and enforces the
// contract between flags and steps:
//   - interactive ⇒ L5 (visual hand-over can never claim install)
//   - selfCompletes ⇒ L5 (the image IS the installed system, but the
//     run still ends at launch — evidence is download+boot, not
//     functional verification; appliance ≠ verified)
//   - verify+seal ⇒ L7; wait-ssh without them ⇒ L6
//   - postReboot cases must already be L7 (a reboot re-verify on a
//     non-verified install would be meaningless)
func TestProvisionMatrixLevels(t *testing.T) {
	counts := map[string]int{}
	var offenders []string
	for _, tc := range provisionMatrix {
		lvl := tc.e2eLevel()
		counts[lvl]++
		switch {
		case tc.interactive && lvl != "L5":
			offenders = append(offenders,
				tc.name+": interactive but level "+lvl)
		case tc.selfCompletes && lvl != "L5":
			offenders = append(offenders,
				tc.name+": selfCompletes but level "+lvl)
		case tc.postReboot && lvl != "L7":
			offenders = append(offenders,
				tc.name+": postReboot but level "+lvl)
		}
	}
	if len(offenders) > 0 {
		t.Fatalf("level/flag contract violations:\n%s",
			joinLines(offenders))
	}
	// Distribution is evidence, not a gate — log it for the record.
	var lvls []string
	for l := range counts {
		lvls = append(lvls, l)
	}
	slices.Sort(lvls)
	for _, l := range lvls {
		t.Logf("level %s: %d cases", l, counts[l])
	}
	t.Logf("total cases: %d", len(provisionMatrix))

	// Provider rollup: a provider's level is the MAX its cases
	// reach — "nivel real a cada provider" (E2E-001). interactive
	// providers cap at L5 by construction.
	lvlRank := map[string]int{"L0": 0, "L4": 4, "L5": 5, "L6": 6, "L7": 7}
	provBest := map[string]string{}
	provCases := map[string]int{}
	for _, tc := range provisionMatrix {
		p := tc.wantProvide
		if p == "" {
			p = "(unresolved)"
		}
		provCases[p]++
		if lvlRank[tc.e2eLevel()] > lvlRank[provBest[p]] {
			provBest[p] = tc.e2eLevel()
		}
	}
	var provs []string
	for p := range provBest {
		provs = append(provs, p)
	}
	slices.Sort(provs)
	for _, p := range provs {
		t.Logf("provider %-28s best=%s cases=%d", p, provBest[p], provCases[p])
	}
}

func joinLines(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += "\n"
		}
		out += "  " + s
	}
	return out
}
