// validate_latest_test.go — resolveLatest: literal "latest" release
// resolution against the catalog's releases list (BL quick win).
package main

import "testing"

func TestResolveLatest(t *testing.T) {
	setupCatalog(t)

	// Non-"latest" releases pass through untouched (no tool call).
	if got := resolveLatest("alpine", "3.20"); got != "3.20" {
		t.Fatalf("passthrough %q", got)
	}

	// Catalog list without a literal "latest" → first (newest) entry.
	// setupCatalog's stub defaults QC_REL to "3.19 3.20" — wait, that
	// puts 3.19 first; pin it explicitly.
	t.Setenv("QC_REL", "3.20 3.19")
	if got := resolveLatest("alpine", "latest"); got != "3.20" {
		t.Fatalf("latest → %q want 3.20", got)
	}

	// A catalog that literally ships a "latest" release keeps it.
	t.Setenv("QC_REL", "latest 3.20")
	if got := resolveLatest("alpine", "latest"); got != "latest" {
		t.Fatalf("literal latest → %q", got)
	}

	// Catalog can't answer (stub exits 1 for "nope") → keep "latest"
	// for the live resolver to handle.
	if got := resolveLatest("nope", "latest"); got != "latest" {
		t.Fatalf("tool error → %q", got)
	}
}
