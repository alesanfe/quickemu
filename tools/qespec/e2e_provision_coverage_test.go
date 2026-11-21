package qespec

// e2e_provision_coverage_test.go — catalog↔matrix coverage audit.
//
// TestProvisionRunE2E proves the cases provisionMatrix declares;
// TestProvisionPlanMatrix proves their plans offline. Neither answers
// the inverse question — which catalog os×edition cells have NO e2e
// case at all, and what provider would they resolve to. This test
// closes that loop WITHOUT launching anything: every catalog cell is
// matched against the matrix, and uncovered cells are probed through
// `quickprovision plan` so the report records the provider each would
// take (visual/manual included — an honest "no automation" is
// evidence too).
//
// Gate: QESPEC_PROVISION_COVERAGE=1 — ~250 plan invocations, still
// offline but too heavy for the default suite. Output lands in
// $QESPEC_PROVISION_DIR/coverage/ (or os.TempDir fallback):
//
//	coverage-report.json — machine-readable cells + totals + nextBatch
//	coverage-report.md   — per-os table + prioritized batch queue
//
// Coverage semantics (honest, not inflated):
//   - "exact": a matrix case pins this os+edition+release literally.
//   - "latest": a case with release ""/"latest" covers the whole
//     os×edition — the e2e exercised the current release; older
//     releases of the same family are NOT claimed.
//   - "none":   no case — the plan probe records provider/interactive
//     or the plan error verbatim.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// coverageCell is one catalog os×edition row in the report.
type coverageCell struct {
	OS           string   `json:"os"`
	Edition      string   `json:"edition"`
	Releases     []string `json:"releases"`
	ImageType    string   `json:"imageType"`
	SupportLevel string   `json:"supportLevel"`
	// Coverage: exact|latest|none — see file header.
	Coverage  string `json:"coverage"`
	CoveredBy string `json:"coveredBy,omitempty"`
	// CoveredLevel is the E2E-001 automation level of the covering
	// case (L4–L7); "L0" for uncovered cells — catalog metadata only.
	CoveredLevel string `json:"coveredLevel"`
	Provider     string `json:"provider,omitempty"`
	Interactive  bool   `json:"interactive,omitempty"`
	PlanError    string `json:"planError,omitempty"`
}

type coverageReport struct {
	GeneratedAt string         `json:"generatedAt"`
	Catalog     map[string]int `json:"catalog"`
	MatrixCases int            `json:"matrixCases"`
	Totals      map[string]int `json:"totals"`
	// Levels counts cells by achieved automation level (E2E-001) —
	// the honest answer to "how deep does catalog coverage go".
	Levels     map[string]int `json:"levels"`
	CaseLevels map[string]int `json:"caseLevels"`
	ByProvider map[string]int `json:"byProvider"`
	Cells      []coverageCell `json:"cells"`
	NextBatch  []batchRec     `json:"nextBatch"`
}

// batchRec is one actionable row of the next-batch queue: a provider
// family with uncovered cells, the representative cell a new matrix
// case should pin, and an honest cost estimate. Tiers order the work:
//
//	plan-error    — quickprovision cannot even plan the cell; likely a
//	                provider/catalog bug, investigate before batching
//	incremental   — provider already has e2e cases; adding a sibling
//	                edition is cheap, proven-path coverage
//	new-provider  — provider never exercised by the matrix; first case
//	                carries provider-maturity risk
//	manual        — visual/interactive bucket; evidence is
//	                download+launch only, install stays manual
type batchRec struct {
	Priority    int    `json:"priority"`
	Tier        string `json:"tier"`
	Provider    string `json:"provider"`
	Cells       int    `json:"cells"`
	OS          string `json:"os"`
	Edition     string `json:"edition"`
	Release     string `json:"release"`
	ImageType   string `json:"imageType,omitempty"`
	Interactive bool   `json:"interactive"`
	EstDownload string `json:"estDownload"`
	EstRuntime  string `json:"estRuntime"`
	Rationale   string `json:"rationale"`
}

// catalogEntry mirrors the fields the audit reads — releases and
// editions are lists; an empty editions list is the single "" cell.
type catalogEntry struct {
	OS           string   `json:"os"`
	Releases     []string `json:"releases"`
	Editions     []string `json:"editions"`
	ImageType    string   `json:"image_type"`
	SupportLevel string   `json:"support_level"`
	Status       string   `json:"status"`
}

func TestProvisionCatalogCoverage(t *testing.T) {
	if os.Getenv("QESPEC_PROVISION_COVERAGE") != "1" {
		t.Skip("coverage audit inert — set QESPEC_PROVISION_COVERAGE=1")
	}
	bin := Bin(t, "quickprovision")

	raw, err := os.ReadFile(filepath.Join(
		Root(), "catalog", "data", "catalog.json"))
	if err != nil {
		t.Fatalf("catalog unreadable: %v", err)
	}
	var cat struct {
		Entries []catalogEntry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &cat); err != nil {
		t.Fatalf("catalog parse: %v", err)
	}

	// Index matrix cases by os×edition → covered releases + case name.
	type covIdx struct {
		exact  map[string]string // "release|edition" → case name
		latest map[string]string // edition → case name (release ""/"latest")
		// anyEd indexes cases ignoring edition — for catalog entries
		// whose editions list is empty (single "" cell): the catalog
		// does not enumerate editions, so a case pinning e.g.
		// alpine/virt still evidences the family's image.
		anyEdExact  map[string]string // release → case name
		anyEdLatest map[string]string // "" → case name
	}
	idx := map[string]*covIdx{} // key: os
	for _, tc := range provisionMatrix {
		c := idx[tc.os]
		if c == nil {
			c = &covIdx{
				exact: map[string]string{}, latest: map[string]string{},
				anyEdExact: map[string]string{}, anyEdLatest: map[string]string{},
			}
			idx[tc.os] = c
		}
		ed := tc.edition
		if tc.release == "" || tc.release == "latest" {
			if _, dup := c.latest[ed]; !dup {
				c.latest[ed] = tc.name
			}
			if _, dup := c.anyEdLatest[""]; !dup {
				c.anyEdLatest[""] = tc.name
			}
			continue
		}
		key := tc.release + "|" + ed
		if _, dup := c.exact[key]; !dup {
			c.exact[key] = tc.name
		}
		if _, dup := c.anyEdExact[tc.release]; !dup {
			c.anyEdExact[tc.release] = tc.name
		}
	}

	// Expand catalog entries into os×edition cells.
	var cells []coverageCell
	for _, e := range cat.Entries {
		if e.Status != "" && e.Status != "active" {
			continue
		}
		rels := e.Releases
		if len(rels) == 0 {
			rels = []string{""}
		}
		eds := e.Editions
		catalogHasEditions := len(eds) > 0
		if !catalogHasEditions {
			eds = []string{""}
		}
		for _, ed := range eds {
			cell := coverageCell{
				OS: e.OS, Edition: ed, Releases: rels,
				ImageType: e.ImageType, SupportLevel: e.SupportLevel,
				Coverage: "none",
			}
			if c := idx[e.OS]; c != nil {
				// Exact: every release the entry lists that a case
				// pins literally. A cell counts "exact" when at
				// least one of its releases has a dedicated case.
				for _, r := range rels {
					var name string
					var ok bool
					if catalogHasEditions {
						name, ok = c.exact[r+"|"+ed]
					} else {
						name, ok = c.anyEdExact[r]
					}
					if ok {
						cell.Coverage, cell.CoveredBy = "exact", name
						break
					}
				}
				if cell.Coverage == "none" {
					var name string
					var ok bool
					if catalogHasEditions {
						name, ok = c.latest[ed]
					} else {
						name, ok = c.anyEdLatest[""]
					}
					if ok {
						cell.Coverage, cell.CoveredBy = "latest", name
					}
				}
			}
			cells = append(cells, cell)
		}
	}
	sort.Slice(cells, func(i, j int) bool {
		if cells[i].OS != cells[j].OS {
			return cells[i].OS < cells[j].OS
		}
		return cells[i].Edition < cells[j].Edition
	})

	// E2E-001: resolve each cell's achieved automation level from its
	// covering case; uncovered cells honestly report L0.
	caseLevel := map[string]string{}
	for _, tc := range provisionMatrix {
		caseLevel[tc.name] = tc.e2eLevel()
	}
	for i := range cells {
		if cells[i].Coverage == "none" {
			cells[i].CoveredLevel = "L0"
		} else {
			cells[i].CoveredLevel = caseLevel[cells[i].CoveredBy]
		}
	}

	// Probe uncovered cells through `plan` — provider + interactive
	// flag is the honest answer to "what would this VM get".
	tmp := t.TempDir()
	probed := 0
	for i := range cells {
		c := &cells[i]
		if c.Coverage != "none" {
			continue
		}
		probed++
		rel := "latest"
		for _, r := range c.Releases {
			if r == "latest" {
				rel = r
				break
			}
		}
		if rel == "latest" && len(c.Releases) > 0 && c.Releases[0] != "" {
			// Prefer a concrete release over the literal "latest".
			rel = c.Releases[0]
		}
		slug := strings.NewReplacer("/", "-", " ", "-").Replace(
			c.OS + "-" + c.Edition)
		var b strings.Builder
		fmt.Fprintf(&b, "[profile]\nname = %q\n", "cov-"+slug)
		fmt.Fprintf(&b, "[system]\nos = %q\n", c.OS)
		if rel != "" {
			fmt.Fprintf(&b, "release = %q\n", rel)
		}
		if c.Edition != "" {
			fmt.Fprintf(&b, "edition = %q\n", c.Edition)
		}
		b.WriteString("arch = \"amd64\"\n[machine]\ncpus = 2\nram = \"4G\"\ndisk_size = \"20G\"\n")
		fmt.Fprintf(&b, "[identity]\nhostname = %q\nusername = \"dev\"\n", "cov-"+slug)
		b.WriteString("[automation]\ninstall_timeout_min = 5\nssh_timeout_min = 5\n")
		pf := filepath.Join(tmp, slug+".toml")
		if err := os.WriteFile(pf, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		r := RunArgv(t, bin, nil, "plan", "--profile", pf)
		// Manual unmarshal — Envelope(t) would t.Fatal on a single
		// malformed reply and kill the whole audit; a coverage probe
		// must record the failure, not abort on it.
		var env map[string]any
		if err := json.Unmarshal([]byte(r.Stdout), &env); err == nil {
			if data, ok := env["data"].(map[string]any); ok {
				c.Provider, _ = data["provider"].(string)
				c.Interactive, _ = data["interactive"].(bool)
			}
			if ok, _ := env["success"].(bool); !ok {
				c.PlanError = fmt.Sprintf("%v", env["errors"])
			}
		} else {
			c.PlanError = fmt.Sprintf("rc=%d no-envelope: %s",
				r.Code, stdoutTail(r.Stdout, 3))
		}
	}

	rep := coverageReport{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Catalog: map[string]int{
			"entries": len(cat.Entries), "cells": len(cells),
		},
		MatrixCases: len(provisionMatrix),
		Totals:      map[string]int{},
		Levels:      map[string]int{},
		CaseLevels:  map[string]int{},
		ByProvider:  map[string]int{},
		Cells:       cells,
	}
	for _, tc := range provisionMatrix {
		rep.CaseLevels[tc.e2eLevel()]++
	}
	for _, c := range cells {
		rep.Totals[c.Coverage]++
		rep.Levels[c.CoveredLevel]++
		if c.Coverage == "none" {
			p := c.Provider
			if p == "" {
				p = "plan-error"
			}
			rep.ByProvider[p]++
		}
	}
	rep.NextBatch = buildNextBatch(cells, provisionMatrix)

	outDir := os.Getenv("QESPEC_PROVISION_DIR")
	if outDir == "" {
		outDir = filepath.Join(os.TempDir(), "qespec-coverage")
	}
	covDir := filepath.Join(outDir, "coverage")
	if err := os.MkdirAll(covDir, 0o755); err != nil {
		t.Fatal(err)
	}
	js, _ := json.MarshalIndent(rep, "", "  ")
	if err := os.WriteFile(filepath.Join(covDir, "coverage-report.json"),
		append(js, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	writeCoverageMarkdown(filepath.Join(covDir, "coverage-report.md"), rep)

	t.Logf("coverage: %d cells — exact=%d latest=%d none=%d (probed %d plans)",
		len(cells), rep.Totals["exact"], rep.Totals["latest"],
		rep.Totals["none"], probed)
	for p, n := range rep.ByProvider {
		t.Logf("  uncovered → %-28s %d", p, n)
	}
	t.Logf("report: %s", covDir)
}

// buildNextBatch groups uncovered cells by resolved provider and
// emits one recommended matrix case per group — the representative
// cell is the os holding the most uncovered cells in that provider
// (broadest family proof per case added). Tiers sort the queue:
// plan-error first (broken plans are bugs, not coverage debt), then
// incremental (proven provider, cheap sibling), new-provider (first
// case carries maturity risk), manual last (visual bucket — its
// honest ceiling is download+launch evidence).
func buildNextBatch(cells []coverageCell, matrix []provisionCase) []batchRec {
	matrixProviders := map[string]bool{}
	for _, tc := range matrix {
		matrixProviders[tc.wantProvide] = true
	}

	type grp struct {
		provider string
		idx      []int
	}
	groups := map[string]*grp{}
	var planErr []int
	for i := range cells {
		c := &cells[i]
		if c.Coverage != "none" {
			continue
		}
		if c.PlanError != "" {
			planErr = append(planErr, i)
			continue
		}
		g := groups[c.Provider]
		if g == nil {
			g = &grp{provider: c.Provider}
			groups[c.Provider] = g
		}
		g.idx = append(g.idx, i)
	}

	var recs []batchRec
	add := func(tier, provider string, idx []int) {
		if len(idx) == 0 {
			return
		}
		// Representative: os with the most uncovered cells in the
		// group; ties break alphabetically for determinism.
		perOS := map[string]int{}
		for _, i := range idx {
			perOS[cells[i].OS]++
		}
		bestOS, bestN := "", -1
		var oss []string
		for os := range perOS {
			oss = append(oss, os)
		}
		sort.Strings(oss)
		for _, os := range oss {
			if perOS[os] > bestN {
				bestOS, bestN = os, perOS[os]
			}
		}
		var cell *coverageCell
		for i := range idx {
			if cells[idx[i]].OS == bestOS {
				cell = &cells[idx[i]]
				break
			}
		}
		rec := batchRec{
			Tier: tier, Provider: provider, Cells: len(idx),
			OS: cell.OS, Edition: cell.Edition,
			Release:   firstRelease(cell.Releases),
			ImageType: cell.ImageType, Interactive: cell.Interactive,
			EstDownload: estDownload(cell.ImageType),
			EstRuntime:  estRuntime(provider, cell.Interactive),
		}
		switch tier {
		case "plan-error":
			rec.Rationale = "quickprovision plan fails — provider/catalog bug, not coverage debt"
		case "incremental":
			rec.Rationale = fmt.Sprintf("%d cells ≈ %d cases at os×edition granularity; provider proven by %d matrix case(s)",
				len(idx), len(idx), countProviderCases(matrix, provider))
		case "new-provider":
			rec.Rationale = fmt.Sprintf("%d cells ≈ %d cases; provider never exercised — first case carries maturity risk",
				len(idx), len(idx))
		case "manual":
			rec.Rationale = fmt.Sprintf("%d cells ≈ %d launch-only cases; honest ceiling is download+launch — install needs a new provider or manual pass",
				len(idx), len(idx))
		}
		recs = append(recs, rec)
	}

	// plan-error pseudo-group (provider is per-cell empty).
	add("plan-error", "plan-error", planErr)
	var providers []string
	for p := range groups {
		providers = append(providers, p)
	}
	sort.Strings(providers)
	for _, p := range providers {
		g := groups[p]
		tier := "new-provider"
		if matrixProviders[p] {
			tier = "incremental"
		}
		allInteractive := true
		for _, i := range g.idx {
			if !cells[i].Interactive {
				allInteractive = false
				break
			}
		}
		if allInteractive {
			tier = "manual"
		}
		add(tier, p, g.idx)
	}

	tierRank := map[string]int{
		"plan-error": 0, "incremental": 1, "new-provider": 2, "manual": 3,
	}
	sort.SliceStable(recs, func(i, j int) bool {
		if tierRank[recs[i].Tier] != tierRank[recs[j].Tier] {
			return tierRank[recs[i].Tier] < tierRank[recs[j].Tier]
		}
		if recs[i].Cells != recs[j].Cells {
			return recs[i].Cells > recs[j].Cells
		}
		return recs[i].Provider < recs[j].Provider
	})
	for i := range recs {
		recs[i].Priority = i + 1
	}
	return recs
}

// firstRelease picks the release a suggested case should pin — the
// first concrete catalog release, or "latest" when the entry only
// lists the literal/latest-style values or nothing.
func firstRelease(rels []string) string {
	for _, r := range rels {
		if r != "" && r != "latest" {
			return r
		}
	}
	if len(rels) > 0 && rels[0] != "" {
		return "latest"
	}
	return "latest"
}

// estDownload is a coarse honest label, not a byte count — catalog
// image types map to their real download class.
func estDownload(imageType string) string {
	switch imageType {
	case "iso":
		return "multi-GB ISO"
	case "ova":
		return "OVA image"
	case "qcow2", "raw", "img":
		return "disk image"
	default:
		return "installer media"
	}
}

// estRuntime reflects the run shape the provider implies: launch-ended
// providers (visual, appliance-image) stop at boot; everything else
// pays the full install+verify budget.
func estRuntime(provider string, interactive bool) string {
	if interactive || provider == "appliance-image" {
		return "launch-only (~15min)"
	}
	return "install+verify (~1h)"
}

func countProviderCases(matrix []provisionCase, provider string) int {
	n := 0
	for _, tc := range matrix {
		if tc.wantProvide == provider {
			n++
		}
	}
	return n
}

// writeCoverageMarkdown renders the per-os table — one row per cell,
// uncovered cells sorted first so the gap list reads top-down.
func writeCoverageMarkdown(path string, rep coverageReport) {
	var b strings.Builder
	fmt.Fprintf(&b, "# Provision coverage — %s\n\n", rep.GeneratedAt)
	fmt.Fprintf(&b, "catalog cells: %d · matrix cases: %d\n\n",
		rep.Catalog["cells"], rep.MatrixCases)
	fmt.Fprintf(&b, "| coverage | count |\n|---|---|\n")
	for _, k := range []string{"exact", "latest", "none"} {
		fmt.Fprintf(&b, "| %s | %d |\n", k, rep.Totals[k])
	}
	b.WriteString("\nAutomation level reached per cell (E2E-001):\n\n")
	b.WriteString("| level | cells | cases |\n|---|---|---|\n")
	for _, l := range []string{"L0", "L4", "L5", "L6", "L7"} {
		fmt.Fprintf(&b, "| %s | %d | %d |\n",
			l, rep.Levels[l], rep.CaseLevels[l])
	}
	b.WriteString("\n## Uncovered cells (plan-probed provider)\n\n")
	b.WriteString("| os | edition | releases | provider | interactive | plan error |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, c := range rep.Cells {
		if c.Coverage != "none" {
			continue
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %v | %s |\n",
			c.OS, c.Edition, strings.Join(c.Releases, ","),
			c.Provider, c.Interactive, c.PlanError)
	}
	b.WriteString("\n## Recommended next batch\n\n")
	b.WriteString("One suggested matrix case per provider family, ordered by " +
		"tier: plan-error (broken plans — bugs) → incremental (proven " +
		"provider, cheap sibling) → new-provider (first case, maturity " +
		"risk) → manual (visual bucket, launch-only ceiling).\n\n")
	b.WriteString("| # | tier | provider | cells | representative os/edition | release | est. download | est. runtime | rationale |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range rep.NextBatch {
		fmt.Fprintf(&b, "| %d | %s | %s | %d | %s/%s | %s | %s | %s | %s |\n",
			r.Priority, r.Tier, r.Provider, r.Cells,
			r.OS, r.Edition, r.Release, r.EstDownload, r.EstRuntime, r.Rationale)
	}
	b.WriteString("\n## Covered cells\n\n")
	b.WriteString("| os | edition | coverage | level | case |\n|---|---|---|---|---|\n")
	for _, c := range rep.Cells {
		if c.Coverage == "none" {
			continue
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n",
			c.OS, c.Edition, c.Coverage, c.CoveredLevel, c.CoveredBy)
	}
	_ = os.WriteFile(path, []byte(b.String()), 0o644)
}
