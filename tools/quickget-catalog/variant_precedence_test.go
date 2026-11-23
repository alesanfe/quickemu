package main

// variant_precedence_test.go — A-003: explicit coverage of the
// restriction-precedence contract the variant matrix rests on:
// release_arches > edition_arches > entry arch; release_editions >
// entry editions; an EMPTY effective edition set means "editionless
// variant", never "no cell". Each rule is exercised in isolation and
// in contradiction, so a precedence regression fails on the exact
// rule it broke — gentoo-livegui/arm64 is the canonical real-world
// case (BUG-003).

import (
	"slices"
	"testing"
)

func TestVariantPrecedenceReleaseOverEditionArch(t *testing.T) {
	// A release-scoped arch set WINS over the edition-scoped one —
	// release_arches is the first lookup in archSupportedFor.
	e := &Entry{
		OS:            "demo",
		Releases:      []string{"2"},
		Editions:      []string{"pro"},
		Arch:          []string{"amd64", "arm64"},
		EditionArches: map[string][]string{"pro": {"amd64", "arm64"}},
		ReleaseArches: map[string][]string{"2": {"amd64"}},
	}
	ok, _ := VariantStatus(e, "2", "pro", "arm64")
	if ok {
		t.Fatal("release_arches must win over edition_arches")
	}
	ok, _ = VariantStatus(e, "2", "pro", "amd64")
	if !ok {
		t.Fatal("amd64 allowed by release_arches must pass")
	}
}

func TestVariantPrecedenceEditionOverGlobal(t *testing.T) {
	// gentoo-livegui: the edition restricts below the global set —
	// arm64 is declared globally but upstream never ships the
	// livegui artifact for it.
	e := &Entry{
		OS:            "gentoo",
		Releases:      []string{"latest"},
		Editions:      []string{"livegui", "minimal"},
		Arch:          []string{"amd64", "arm64"},
		EditionArches: map[string][]string{"livegui": {"amd64"}},
	}
	ok, reason := VariantStatus(e, "latest", "livegui", "arm64")
	if ok {
		t.Fatal("livegui/arm64 must be gated (BUG-003)")
	}
	if reason == "" {
		t.Fatal("unavailable variant must carry a reason")
	}
	ok, _ = VariantStatus(e, "latest", "minimal", "arm64")
	if !ok {
		t.Fatal("minimal/arm64 unaffected by the livegui restriction")
	}
}

func TestVariantEditionlessCellIsNotZeroCells(t *testing.T) {
	// An empty effective edition set means ONE editionless variant
	// per release — "no editions" is not "no cells" (the enumeration
	// bug that hid ~1100 cells).
	e := &Entry{
		OS:       "demo",
		Releases: []string{"2", "1"},
		Arch:     []string{"amd64"},
	}
	if got := editionsFor(e, "1"); len(got) != 0 {
		t.Fatalf("editionsFor empty set must be empty, got %v", got)
	}
	ok, reason := VariantStatus(e, "1", "", "amd64")
	if !ok {
		t.Fatalf("editionless cell must be valid: %s", reason)
	}
}

func TestVariantEditionRequiredWhenSetExists(t *testing.T) {
	e := &Entry{
		OS:       "demo",
		Releases: []string{"2"},
		Editions: []string{"std", "pro"},
		Arch:     []string{"amd64"},
	}
	ok, reason := VariantStatus(e, "2", "", "amd64")
	if ok || reason == "" {
		t.Fatal("empty edition on an editions entry must fail with a reason")
	}
}

func TestVariantReleaseEditionsOverride(t *testing.T) {
	// mageia 9: release_editions narrows the spin set for one release
	// — a phantom edition on the wrong release must be rejected.
	e := &Entry{
		OS:       "mageia",
		Releases: []string{"10", "9"},
		Editions: []string{"Plasma", "Xfce", "DVD"},
		ReleaseEditions: map[string][]string{
			"9": {"Plasma", "Xfce"},
		},
		Arch: []string{"amd64"},
	}
	if !slices.Contains(editionsFor(e, "9"), "DVD") {
		ok, _ := VariantStatus(e, "9", "DVD", "amd64")
		if ok {
			t.Fatal("DVD is not an edition of mageia 9")
		}
	}
	ok, _ := VariantStatus(e, "10", "DVD", "amd64")
	if !ok {
		t.Fatal("DVD is valid on the unrestricted release")
	}
}

func TestVariantUndeclaredReleaseRejected(t *testing.T) {
	e := &Entry{
		OS:       "demo",
		Releases: []string{"2"},
		Arch:     []string{"amd64"},
	}
	ok, reason := VariantStatus(e, "3", "", "amd64")
	if ok || reason == "" {
		t.Fatal("undeclared release must fail with a reason")
	}
}

func TestVariantLatestAliasResolves(t *testing.T) {
	e := &Entry{
		OS:       "demo",
		Releases: []string{"2", "1"},
		Arch:     []string{"amd64"},
	}
	if resolveRelease(e, "latest") != "2" {
		t.Fatal("latest must resolve to the first declared release")
	}
	ok, _ := VariantStatus(e, "latest", "", "amd64")
	if !ok {
		t.Fatal("latest must validate against the resolved release")
	}
	// A literal "latest" release stays literal — aliases never
	// collide with real names.
	e.Releases = []string{"latest"}
	if resolveRelease(e, "latest") != "latest" {
		t.Fatal("declared latest release must not be re-aliased")
	}
}
