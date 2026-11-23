package qespec

// e2e_provision_variants_test.go — shared catalog-variant plumbing
// for the matrix↔catalog tests. `quickget --variants` is the DOMAIN
// API: it applies editionsFor + archSupportedFor precedence so tests
// never re-derive cell semantics by hand (A-001 forbids it).

import (
	"encoding/json"
	"testing"
)

// variantCell is one (release, edition, arch) availability cell as
// the catalog variants API emits it.
type variantCell struct {
	rel  string
	ed   string
	arch string
}

// variantRow mirrors the JSON row quickget emits per variant.
type variantRow struct {
	Release   string `json:"release"`
	Edition   string `json:"edition"`
	Arch      string `json:"arch"`
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
}

// variantsCache memoises --variants output per (os, release) probe:
// the matrix iterates ~2.8k cases but only ~400 catalog entries.
var variantsCache = map[string][]variantRow{}

// catalogVariants returns the variant rows `quickget --variants os
// [release]` emits for an entry — available AND unavailable alike.
func catalogVariants(t *testing.T, bin, os_, rel string) []variantRow {
	t.Helper()
	key := os_ + "/" + rel
	if rows, ok := variantsCache[key]; ok {
		return rows
	}
	args := []string{"--variants", os_}
	if rel != "" {
		args = append(args, rel)
	}
	r := RunArgv(t, bin, nil, args...)
	env := r.Envelope(t)
	if ok, _ := env["success"].(bool); !ok {
		t.Fatalf("quickget --variants %s: %s", os_, r.Stdout)
	}
	data, _ := env["data"].(map[string]any)
	raw, _ := data["variants"].([]any)
	rows := make([]variantRow, 0, len(raw))
	for _, rv := range raw {
		b, _ := json.Marshal(rv)
		var v variantRow
		if json.Unmarshal(b, &v) != nil {
			continue
		}
		rows = append(rows, v)
	}
	variantsCache[key] = rows
	return rows
}

// availableCells flattens rows into the set of available cells.
func availableCells(rows []variantRow) map[variantCell]bool {
	m := map[variantCell]bool{}
	for _, v := range rows {
		if v.Available {
			m[variantCell{v.Release, v.Edition, v.Arch}] = true
		}
	}
	return m
}
