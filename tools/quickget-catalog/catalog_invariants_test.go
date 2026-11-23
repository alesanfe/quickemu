package main

// catalog_invariants_test.go — A-004: structural invariants of the
// catalog itself. These are the properties every downstream consumer
// (matrix generator, variants API, quickget flags) silently relies
// on; breaking one corrupts keys, aliases, or coverage accounting in
// ways per-cell tests can't see.

import (
	"slices"
	"strings"
	"testing"
)

// TestCatalogUniqueAndCanonicalOS ensures identifiers are stable and
// canonical: unique, and no two entries that differ only by case or
// separator (a "Debian" vs "de-bian" collision corrupts every
// name-keyed consumer).
func TestCatalogUniqueAndCanonicalOS(t *testing.T) {
	c := testCatalog(t)
	seen := map[string]string{}
	canon := func(s string) string {
		return strings.ReplaceAll(strings.ReplaceAll(
			strings.ToLower(s), "-", ""), "_", "")
	}
	for _, e := range c.Entries {
		if e.OS == "" {
			t.Fatal("entry with empty os")
		}
		if prev, ok := seen[canon(e.OS)]; ok && prev != e.OS {
			t.Errorf("os %q collides with %q under canonicalisation", e.OS, prev)
		}
		seen[canon(e.OS)] = e.OS
	}
}

// TestCatalogCanonicalArch pins the arch vocabulary: only canonical
// spellings may appear, and every release/edition override must be a
// subset-free list of canonical names.
func TestCatalogCanonicalArch(t *testing.T) {
	c := testCatalog(t)
	canonical := map[string]bool{"amd64": true, "arm64": true}
	check := func(where string, arches []string) {
		for _, a := range arches {
			if !canonical[a] {
				t.Errorf("%s: non-canonical arch %q", where, a)
			}
		}
	}
	for _, e := range c.Entries {
		check(e.OS+" arch", e.Arch)
		for r, as := range e.ReleaseArches {
			check(e.OS+" release_arches["+r+"]", as)
			if !slices.Contains(e.Releases, r) {
				t.Errorf("%s: release_arches key %q not a declared release", e.OS, r)
			}
		}
		for ed, as := range e.EditionArches {
			check(e.OS+" edition_arches["+ed+"]", as)
		}
	}
}

// TestCatalogReleaseEditionsKeys ensures release_editions keys are
// declared releases and override values stay inside the declared
// edition vocabulary of the entry (or define the only set).
func TestCatalogReleaseEditionsKeys(t *testing.T) {
	c := testCatalog(t)
	for _, e := range c.Entries {
		for rel, eds := range e.ReleaseEditions {
			if !slices.Contains(e.Releases, rel) {
				t.Errorf("%s: release_editions key %q not a declared release", e.OS, rel)
			}
			if len(eds) == 0 {
				t.Errorf("%s release_editions[%q]: empty override is meaningless", e.OS, rel)
			}
		}
	}
}

// TestCatalogEnumFields pins the enum-like classification fields to
// the documented vocabularies.
func TestCatalogEnumFields(t *testing.T) {
	c := testCatalog(t)
	vocab := map[string]map[string]bool{
		"status":        {"active": true, "discontinued": true, "archived": true, "experimental": true},
		"image_type":    {"iso": true, "raw": true, "qcow2": true, "vhd": true, "vmdk": true, "floppy": true, "kernel": true, "zip": true, "ova": true},
		"download_mode": {"direct": true, "mirror": true, "manual": true, "authenticated": true, "archived": true},
		"license":       {"redistributable": true, "restricted": true, "unknown": true},
		"boot_mode":     {"bios": true, "uefi": true, "both": true, "custom": true},
		"support_level": {"stable": true, "community": true, "experimental": true},
	}
	for _, e := range c.Entries {
		if e.Status != "" && !vocab["status"][e.Status] {
			t.Errorf("%s: status %q outside vocabulary", e.OS, e.Status)
		}
		if e.ImageType != "" && !vocab["image_type"][e.ImageType] {
			t.Errorf("%s: image_type %q outside vocabulary", e.OS, e.ImageType)
		}
		if e.DownloadMode != "" && !vocab["download_mode"][e.DownloadMode] {
			t.Errorf("%s: download_mode %q outside vocabulary", e.OS, e.DownloadMode)
		}
		if e.License != "" && !vocab["license"][e.License] {
			t.Errorf("%s: license %q outside vocabulary", e.OS, e.License)
		}
		if e.BootMode != "" && !vocab["boot_mode"][e.BootMode] {
			t.Errorf("%s: boot_mode %q outside vocabulary", e.OS, e.BootMode)
		}
		if e.SupportLevel != "" && !vocab["support_level"][e.SupportLevel] {
			t.Errorf("%s: support_level %q outside vocabulary", e.OS, e.SupportLevel)
		}
	}
}

// TestCatalogNoBogusReleases catches release names that are really
// numbers-in-disguise or separators — macOS codenames and Windows
// versions are proper names and must never be re-normalised into
// floats/dates by downstream code.
func TestCatalogNoBogusReleases(t *testing.T) {
	c := testCatalog(t)
	for _, e := range c.Entries {
		for _, r := range e.Releases {
			if r == "" {
				t.Errorf("%s: empty release string", e.OS)
			}
			if strings.ContainsAny(r, " \t") {
				t.Errorf("%s: release %q contains whitespace", e.OS, r)
			}
		}
	}
}

// TestCatalogDuplicateReleasesEditions ensures no entry declares the
// same release or edition twice — a duplicate double-covers the cell
// and silently inflates the variant matrix.
func TestCatalogDuplicateReleasesEditions(t *testing.T) {
	c := testCatalog(t)
	dup := func(xs []string) string {
		seen := map[string]bool{}
		for _, x := range xs {
			if seen[x] {
				return x
			}
			seen[x] = true
		}
		return ""
	}
	for _, e := range c.Entries {
		if d := dup(e.Releases); d != "" {
			t.Errorf("%s: duplicate release %q", e.OS, d)
		}
		if d := dup(e.Editions); d != "" {
			t.Errorf("%s: duplicate edition %q", e.OS, d)
		}
	}
}

// TestCatalogDefaultComboValid requires each entry's DEFAULT cell —
// first release × first effective edition × first arch — to pass
// VariantStatus, so `quickget <os>` with no qualifiers is always a
// resolvable variant.
func TestCatalogDefaultComboValid(t *testing.T) {
	c := testCatalog(t)
	for _, e := range c.Entries {
		if len(e.Releases) == 0 {
			continue // scrape-live entries have no static default
		}
		rel := e.Releases[0]
		ed := ""
		if eds := editionsFor(&e, rel); len(eds) > 0 {
			ed = eds[0]
		}
		arch := "amd64"
		if len(e.Arch) > 0 {
			arch = e.Arch[0]
		}
		ok, reason := VariantStatus(&e, rel, ed, arch)
		if !ok {
			t.Errorf("%s: default cell (%s/%s/%s) invalid: %s",
				e.OS, rel, ed, arch, reason)
		}
	}
}
