package qespec

// e2e_provision_family_coverage_test.go — the "one per family"
// contract. The bijection test already guarantees every AVAILABLE
// (os, release, edition) cell has a case; this test states the
// coarser guarantee a family sweep relies on: every catalog OS
// family has at least one matrix case, or a whole-family exception
// (scope names only `os` — release/edition-scoped exceptions exempt
// cells, never the family).
//
// QESPEC_PROVISION_FAMILY=1 in TestProvisionRunE2E executes this set:
// one deterministic representative per family (first case in stable
// matrix order), shardable with QESPEC_PROVISION_SHARD.

import (
	"testing"
)

// provisionFamilies returns the distinct OS families provisionMatrix
// covers — the set QESPEC_PROVISION_FAMILY=1 sweeps.
func provisionFamilies() map[string]bool {
	fams := map[string]bool{}
	for _, tc := range provisionMatrix {
		fams[tc.os] = true
	}
	return fams
}

// wholeFamilyExcepted collects OS families whose entire cell space is
// excepted — scope.os set with no release/edition/arch narrowing.
// A wildcard scope ("*") never counts: cross-cutting concerns explain
// per-cell gaps, they do not excuse an absent family.
func wholeFamilyExcepted(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, e := range loadExceptionsFull(t) {
		if e.Scope.OS == "" || e.Scope.OS == "*" {
			continue
		}
		if e.Scope.Release == "" && e.Scope.Edition == "" && e.Scope.Arch == "" {
			out[e.Scope.OS] = true
		}
	}
	return out
}

func TestProvisionFamilyCoverage(t *testing.T) {
	covered := provisionFamilies()
	excepted := wholeFamilyExcepted(t)
	var missing []string
	for _, fam := range catalogEntryNames(t) {
		if !covered[fam] && !excepted[fam] {
			missing = append(missing, fam)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("%d catalog families have no provision case and no "+
			"whole-family exception: %v", len(missing), missing)
	}
	t.Logf("families covered=%d excepted=%d", len(covered), len(excepted))
}
