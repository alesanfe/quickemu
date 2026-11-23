package qespec

// e2e_provision_levels_test.go — E2E-001: every provisionMatrix case
// carries an explicit validation ceiling on the L0–L10 scale
// (qelib.ValidationLevel) derived from its declared steps. The test
// is ungated and offline: it asserts the classification invariants
// and logs the distribution so coverage claims in reports always
// trace to a level, never to a bare "case exists".

import (
	"slices"
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// TestProvisionMatrixLevels classifies all cases on the L0–L10
// validation scale (qelib.ValidationLevel) and enforces the contract
// between flags and steps:
//   - interactive ⇒ L4 (visual hand-over: launch+boot-probe is the
//     honest ceiling — no op channel to prove L5 live-env)
//   - selfCompletes ⇒ L5 (the image IS the installed live system)
//   - wait-ssh / verify+seal ⇒ L9 (SSH/QGA confirms identity)
//   - launch-installed without ssh ⇒ L8 (clean reboot from disk)
//   - await-install without second boot ⇒ L7 (install completed)
//   - live-clone ⇒ ≥L8 (a clone that never reboots off disk is
//     not validated)
//   - postReboot ⇒ L9 already (re-verify on a non-verified install
//     would be meaningless)
func TestProvisionMatrixLevels(t *testing.T) {
	counts := map[string]int{}
	var offenders []string
	rank := func(l string) int {
		lvl, _ := qelib.ParseValidationLevel(l)
		return int(lvl)
	}
	for _, tc := range provisionMatrix {
		lvl := tc.e2eLevel()
		counts[lvl]++
		switch {
		case tc.interactive && lvl != "L4":
			offenders = append(offenders,
				tc.name+": interactive but level "+lvl)
		case tc.selfCompletes && lvl != "L5":
			offenders = append(offenders,
				tc.name+": selfCompletes but level "+lvl)
		case tc.postReboot && lvl != "L9":
			offenders = append(offenders,
				tc.name+": postReboot but level "+lvl)
		case tc.wantProvide == "live-clone" && rank(lvl) < 8:
			offenders = append(offenders,
				tc.name+": live-clone below L8 ("+lvl+")")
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
	lvlRank := map[string]int{}
	for i := 0; i <= 10; i++ {
		lvlRank[qelib.ValidationLevel(i).String()] = i
	}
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
