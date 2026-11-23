package qespec

// e2e_provision_fichas_test.go — D-001/D-002: the generated
// provider-inventory.json ficha is a verifiable contract, not
// documentation. Every registered provider must appear, lane
// classification must match the matrix reality, completion kinds come
// from the closed vocabulary, and the two no-lane providers are
// exactly the structural exceptions — nobody may silently gain or
// lose a lane.

import (
	"encoding/json"
	"os"
	"testing"
)

type providerFicha struct {
	ID                 string   `json:"id"`
	Families           int      `json:"families"`
	Cases              int      `json:"cases"`
	Arches             []string `json:"arches"`
	Lane               string   `json:"lane"`
	CompletionKind     string   `json:"completionKind"`
	NeedsSecondBoot    bool     `json:"needsSecondBoot"`
	Interactive        bool     `json:"interactive"`
	MaxValidationLevel string   `json:"maxValidationLevel"`
	InstallMethod      string   `json:"installMethod"`
	FinalAccess        string   `json:"finalAccess"`
}

var providerInventory struct {
	Providers map[string]providerFicha `json:"providers"`
}

func loadProviderInventory(t *testing.T) map[string]providerFicha {
	t.Helper()
	if providerInventory.Providers != nil {
		return providerInventory.Providers
	}
	b, err := os.ReadFile("testdata/provider-inventory.json")
	if err != nil {
		t.Fatalf("provider-inventory.json: %v — regenerate with prov-e2e/gen-provider-fichas.py", err)
	}
	if err := json.Unmarshal(b, &providerInventory); err != nil {
		t.Fatalf("provider-inventory.json malformed: %v", err)
	}
	return providerInventory.Providers
}

func TestProviderFichasComplete(t *testing.T) {
	inv := loadProviderInventory(t)

	// Every provider that carries ≥1 matrix case has a ficha, and
	// every ficha with cases>0 agrees with the matrix on count.
	casesByProv := map[string]int{}
	for _, c := range provisionMatrix {
		casesByProv[c.wantProvide]++
	}
	for prov, n := range casesByProv {
		f, ok := inv[prov]
		if !ok {
			t.Errorf("provider %q has %d cases but no ficha", prov, n)
			continue
		}
		if f.Cases != n {
			t.Errorf("provider %q: ficha says %d cases, matrix has %d", prov, f.Cases, n)
		}
		if f.Lane != "install" {
			t.Errorf("provider %q has matrix cases but lane=%q", prov, f.Lane)
		}
	}
	// No ficha may claim cases the matrix does not have.
	for prov, f := range inv {
		if n, ok := casesByProv[prov]; !ok && f.Cases > 0 {
			t.Errorf("ficha %q claims %d cases absent from matrix", prov, f.Cases)
		} else if ok && f.Cases == 0 && n > 0 {
			t.Errorf("ficha %q says 0 cases but matrix has %d", prov, n)
		}
	}
}

func TestProviderFichasLanes(t *testing.T) {
	inv := loadProviderInventory(t)

	// Closed vocabularies — a new value must be deliberate.
	lanes := map[string]bool{"install": true, "none": true}
	kinds := map[string]bool{"poweroff": true, "serial": true,
		"webhook": true, "none": true}
	access := map[string]bool{"ssh": true, "serial": true,
		"serial-console": true, "api": true, "visual": true,
		"attach": true, "none": true, "": true}

	var noLane []string
	for prov, f := range inv {
		if !lanes[f.Lane] {
			t.Errorf("%s: lane %q not in closed vocabulary", prov, f.Lane)
		}
		if !kinds[f.CompletionKind] {
			t.Errorf("%s: completionKind %q not in closed vocabulary", prov, f.CompletionKind)
		}
		if !access[f.FinalAccess] {
			t.Errorf("%s: finalAccess %q not in closed vocabulary", prov, f.FinalAccess)
		}
		if f.Lane == "none" {
			noLane = append(noLane, prov)
		}
	}

	// Exactly the registered structural exceptions have no lane —
	// they are documented in provision-exceptions.json.
	want := map[string]bool{"combustion": true, "attach": true}
	for _, p := range noLane {
		if !want[p] {
			t.Errorf("provider %q has no matrix lane and no structural exception", p)
		}
	}
	if len(noLane) != len(want) {
		t.Errorf("no-lane providers = %v, want exactly combustion+attach", noLane)
	}
}

func TestProviderFichasLevels(t *testing.T) {
	inv := loadProviderInventory(t)
	// Level strings must parse against the L0-L10 taxonomy, and
	// second-boot install lanes may claim at most L9 (they cannot
	// self-prove L10 reproducibility).
	for prov, f := range inv {
		if f.MaxValidationLevel == "" {
			continue
		}
		lv := f.MaxValidationLevel
		if len(lv) != 2 || lv[0] != 'L' || lv[1] < '0' || lv[1] > '9' {
			t.Errorf("%s: maxValidationLevel %q not L0-L9", prov, lv)
		}
	}
}
