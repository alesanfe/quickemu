package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// E5-T02/T03 — contractual drift fixtures. quickgui mirrors both
// files byte-identical under test/fixtures/ and its Dart tests assert
// the same expectations; the byte-identity guard there fails on any
// divergence when the sibling checkout exists.

type platformCase struct {
	OS   string `json:"os"`
	Want string `json:"want"`
}

func TestGuestPlatformFixtureParity(t *testing.T) {
	raw, err := os.ReadFile(
		filepath.Join("testdata", "guest_platform_cases.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fx struct {
		Cases []platformCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if len(fx.Cases) < 50 {
		t.Fatalf("fixture coverage suspiciously small: %d", len(fx.Cases))
	}
	for _, c := range fx.Cases {
		if got := guestPlatform(c.OS); got != c.Want {
			t.Errorf("guestPlatform(%q) = %q, want %q",
				c.OS, got, c.Want)
		}
	}
	// Every osFamilies key must be covered by the fixture — a new
	// family added engine-side without a fixture row is drift.
	covered := map[string]bool{}
	for _, c := range fx.Cases {
		covered[c.OS] = true
	}
	for k := range osFamilies {
		if !covered[k] {
			t.Errorf("osFamilies key %q missing from fixture", k)
		}
	}
}

type purposeRow struct {
	ID       string   `json:"id"`
	MinCPUs  int      `json:"minCpus"`
	MinGiB   int      `json:"minGiB"`
	NeedsEnv []string `json:"needsEnv"`
}

func TestPurposeCatalogueFixtureParity(t *testing.T) {
	raw, err := os.ReadFile(
		filepath.Join("testdata", "purpose_catalogue.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fx struct {
		Purposes []purposeRow `json:"purposes"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	seen := map[string]bool{}
	for _, row := range fx.Purposes {
		seen[row.ID] = true
		p, ok := purposes[row.ID]
		if !ok {
			t.Errorf("fixture purpose %q not in engine catalogue", row.ID)
			continue
		}
		if p.minCPUs != row.MinCPUs || p.minGiB != row.MinGiB {
			t.Errorf("purpose %q floors: engine %dC/%dGiB, fixture %dC/%dGiB",
				row.ID, p.minCPUs, p.minGiB, row.MinCPUs, row.MinGiB)
		}
		engineEnv := append([]string{}, p.needsEnv...)
		sort.Strings(engineEnv)
		fxEnv := append([]string{}, row.NeedsEnv...)
		sort.Strings(fxEnv)
		if len(engineEnv) != len(fxEnv) {
			t.Errorf("purpose %q needsEnv: engine %v, fixture %v",
				row.ID, engineEnv, fxEnv)
			continue
		}
		for i := range engineEnv {
			if engineEnv[i] != fxEnv[i] {
				t.Errorf("purpose %q needsEnv: engine %v, fixture %v",
					row.ID, engineEnv, fxEnv)
				break
			}
		}
	}
	for id := range purposes {
		if !seen[id] {
			t.Errorf("engine purpose %q missing from fixture", id)
		}
	}
}
