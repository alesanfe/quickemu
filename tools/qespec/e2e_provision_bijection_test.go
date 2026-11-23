package qespec

// e2e_provision_bijection_test.go — A-001: the catalog↔matrix
// contract as a CI gate. Proves a bijection between the catalog's
// AVAILABLE variant cells (domain API: `quickget --variants`,
// which applies editionsFor/archSupportedFor precedence) and the
// provisionMatrix cases:
//
//   - every available cell has ≥1 case pinning its canonical key
//     (no coverage hole);
//   - every case pins an available cell or a resolvable "latest"
//     alias (no phantom);
//   - canonical keys are unique (no double-coverage);
//   - a machine-readable diff lands in $QESPEC_ARTIFACT_DIR for CI.
//
// The test holds NO totals — 2785/2834 appear nowhere here. Adding
// a release breaks it until the case exists; removing an edition
// breaks it while the orphan remains.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// catalogEntryNames reads catalog/data/catalog.json for the entry
// list — the variant API is per-OS, so entries enumerate themselves.
func catalogEntryNames(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(
		Root(), "catalog", "data", "catalog.json"))
	if err != nil {
		t.Fatalf("catalog read: %v", err)
	}
	var cat struct {
		Entries []struct {
			OS       string   `json:"os"`
			Releases []string `json:"releases"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(b, &cat); err != nil {
		t.Fatalf("catalog parse: %v", err)
	}
	var names []string
	for _, e := range cat.Entries {
		names = append(names, e.OS)
	}
	sort.Strings(names)
	return names
}

// canonRel normalizes a release pin: the empty pin and the literal
// "latest" both denote the resolvable-default release cell.
func canonRel(rel string) string {
	if rel == "" {
		return "latest"
	}
	return rel
}

// provException is one register row; scope fields absent means "*".
type provException struct {
	ID    string `json:"id"`
	Scope struct {
		OS      string `json:"os"`
		Release string `json:"release"`
		Edition string `json:"edition"`
		Arch    string `json:"arch"`
	} `json:"scope"`
	Type    string `json:"type"`
	Expires string `json:"expiresAt"`
}

// loadExceptions parses tools/qespec/testdata/provision-exceptions.json.
func loadExceptions(t *testing.T) []provException {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(Root(),
		"tools", "qespec", "testdata", "provision-exceptions.json"))
	if err != nil {
		t.Fatalf("exceptions read: %v", err)
	}
	var reg struct {
		Schema     string          `json:"schema"`
		Exceptions []provException `json:"exceptions"`
	}
	if err := json.Unmarshal(b, &reg); err != nil {
		t.Fatalf("exceptions parse: %v", err)
	}
	return reg.Exceptions
}

// matchCell reports whether the exception scope covers this cell key.
func (e provException) matchCell(os_, rel, ed, arch string) bool {
	match := func(scoped, v string) bool {
		return scoped == "" || scoped == "*" || scoped == v
	}
	return match(e.Scope.OS, os_) && match(e.Scope.Release, rel) &&
		match(e.Scope.Edition, ed) && match(e.Scope.Arch, arch)
}

func TestCatalogMatrixBijection(t *testing.T) {
	bin := Bin(t, "quickget")
	entries := catalogEntryNames(t)
	exceptions := loadExceptions(t)

	// ---- 1. catalog cells via the domain API ----
	// cells: canonical "os|rel|ed|arch" → available.
	// editionlessOS: entries WITH rows whose matrix is entirely ed="".
	// dynamicOS: entries whose cells only materialise on a live probe
	// (scrape) — their concrete releases churn upstream.
	cells := map[string]bool{}
	editionlessOS := map[string]bool{}
	dynamicOS := map[string]bool{}
	for _, os_ := range entries {
		rows := catalogVariants(t, bin, os_, "")
		if len(rows) == 0 {
			dynamicOS[os_] = true
			// Materialise what the scrape resolves "latest" to —
			// artix/pureos emit their concrete week here.
			rows = catalogVariants(t, bin, os_, "latest")
		}
		haveEd := false
		for _, v := range rows {
			if v.Edition != "" {
				haveEd = true
			}
			key := strings.Join([]string{os_, canonRel(v.Release),
				v.Edition, v.Arch}, "|")
			cells[key] = v.Available
		}
		editionlessOS[os_] = len(rows) > 0 && !haveEd
	}

	// ---- 2. matrix case keys ----
	seen := map[string]string{} // canon → first case name
	var dup, phantom, unavail, exceptedCases []string
	caseKeys := map[string]bool{}
	// aliasPins: "os|ed|arch" prefixes pinned by a latest-alias case —
	// the alias resolves to whatever concrete release upstream serves,
	// so it covers the dynamic cell it materialises into.
	aliasPins := map[string]bool{}
	for _, tc := range provisionMatrix {
		arch := tc.arch
		if arch == "" {
			arch = "amd64"
		}
		ed := tc.edition
		if editionlessOS[tc.os] {
			ed = ""
		}
		rel := canonRel(tc.release)
		canon := strings.Join([]string{tc.os, rel, ed, arch}, "|")
		caseKeys[canon] = true
		if rel == "latest" {
			aliasPins[strings.Join([]string{tc.os, ed, arch}, "|")] = true
		}
		if first, ok := seen[canon]; ok {
			dup = append(dup, fmt.Sprintf("%s ≡ %s (%s)",
				tc.name, first, canon))
		}
		seen[canon] = tc.name
		if avail, ok := cells[canon]; ok {
			if !avail {
				unavail = append(unavail,
					fmt.Sprintf("%s (%s)", tc.name, canon))
			}
			continue
		}
		// Unknown to the variant matrix: a "latest" alias pin is
		// legitimate when the entry exposes ANY available cell for
		// this (edition, arch) — it resolves to a concrete release
		// at plan time. Dynamic (scrape) entries resolve aliases live.
		if rel == "latest" || dynamicOS[tc.os] {
			alias := false
			for k, avail := range cells {
				if !avail {
					continue
				}
				p := strings.SplitN(k, "|", 4)
				if p[0] == tc.os && p[2] == ed && p[3] == arch {
					alias = true
					break
				}
			}
			if alias {
				continue
			}
		}
		// A case inside an excepted scope is the declared
		// representative sample of that exception — counted
		// separately, never a phantom.
		exc := false
		for _, e := range exceptions {
			if e.matchCell(tc.os, rel, ed, arch) {
				exceptedCases = append(exceptedCases,
					tc.name+" ← "+e.ID)
				exc = true
				break
			}
		}
		if !exc {
			phantom = append(phantom,
				fmt.Sprintf("%s (%s)", tc.name, canon))
		}
	}

	// ---- 3. coverage: every AVAILABLE cell needs a case ----
	var missing, excepted []string
	for canon, avail := range cells {
		if !avail {
			continue
		}
		p := strings.SplitN(canon, "|", 4)
		if caseKeys[canon] {
			continue
		}
		// Dynamic-entry cells are covered by the latest-alias pin
		// that materialises into them.
		if dynamicOS[p[0]] &&
			aliasPins[strings.Join([]string{p[0], p[2], p[3]}, "|")] {
			continue
		}
		// Scoped structural exceptions count separately — never as
		// covered, never as missing (O-003: honest reporting).
		exc := false
		for _, e := range exceptions {
			if e.matchCell(p[0], p[1], p[2], p[3]) {
				excepted = append(excepted, canon+" ← "+e.ID)
				exc = true
				break
			}
		}
		if !exc {
			missing = append(missing, canon)
		}
	}
	sort.Strings(missing)
	sort.Strings(excepted)
	sort.Strings(exceptedCases)
	sort.Strings(dup)
	sort.Strings(phantom)
	sort.Strings(unavail)

	// ---- 4. CI artifact: machine-readable diff ----
	if dir := os.Getenv("QESPEC_ARTIFACT_DIR"); dir != "" {
		diff := map[string]any{
			"catalogCells":    len(cells),
			"cases":           len(provisionMatrix),
			"dynamicEntries":  len(dynamicOS),
			"missingCells":    missing,
			"exceptedCells":   excepted,
			"exceptedCases":   exceptedCases,
			"phantomCases":    phantom,
			"duplicateKeys":   dup,
			"unavailablePins": unavail,
		}
		b, _ := json.MarshalIndent(diff, "", "  ")
		p := filepath.Join(dir, "catalog-matrix-bijection.json")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatalf("artifact write: %v", err)
		}
	}

	t.Logf("catalog cells %d (dynamic: %d), cases %d, excepted cells %d cases %d",
		len(cells), len(dynamicOS), len(provisionMatrix), len(excepted), len(exceptedCases))
	var problems []string
	report := func(what string, xs []string) {
		for _, x := range xs {
			problems = append(problems, what+": "+x)
		}
	}
	report("cell-without-case", missing)
	report("case-without-variant", phantom)
	report("duplicate-key", dup)
	report("unavailable-pin", unavail)
	if len(problems) > 0 {
		if len(problems) > 40 {
			problems = append(problems[:40],
				fmt.Sprintf("…and %d more", len(problems)-40))
		}
		t.Fatalf("catalog↔matrix bijection broken:\n%s",
			strings.Join(problems, "\n"))
	}
}
