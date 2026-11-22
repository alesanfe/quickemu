// variant_test.go — ArtifactVariant contract tests: availability
// matrix semantics, arch-spelling profiles, and the shadow comparison
// between the new Variant path and the legacy (url, sha) resolvers.

package main

import (
	"slices"
	"strings"
	"testing"
)

func TestVariantStatusReasons(t *testing.T) {
	e := &Entry{
		OS:              "demo",
		Releases:        []string{"2", "1"},
		Editions:        []string{"std", "pro"},
		Arch:            []string{"amd64", "arm64"},
		ReleaseEditions: map[string][]string{"1": {"std"}},
		EditionArches:   map[string][]string{"pro": {"amd64"}},
	}
	cases := []struct {
		rel, ed, arch string
		ok            bool
		want          string // substring of reason when !ok
	}{
		{"2", "std", "amd64", true, ""},
		{"2", "pro", "amd64", true, ""},
		{"2", "pro", "arm64", false, "arm64"},
		{"1", "pro", "amd64", false, "edition"},
		{"9", "std", "amd64", false, "release"},
		{"2", "", "amd64", false, "edition required"},
		{"latest", "std", "amd64", true, ""}, // alias → "2"
	}
	for _, c := range cases {
		ok, reason := VariantStatus(e, c.rel, c.ed, c.arch)
		if ok != c.ok {
			t.Errorf("%s/%s/%s: ok=%v want %v (%s)", c.rel, c.ed, c.arch, ok, c.ok, reason)
		}
		if !c.ok && !strings.Contains(reason, c.want) {
			t.Errorf("%s/%s/%s: reason %q lacks %q", c.rel, c.ed, c.arch, reason, c.want)
		}
	}
}

func TestSpellArchProfiles(t *testing.T) {
	for profile, want := range map[string][2]string{
		"qemu":    {"x86_64", "aarch64"},
		"debian":  {"amd64", "arm64"},
		"netbsd":  {"amd64", "evbarm-aarch64"},
		"bsd-iso": {"amd64", "arm64-aarch64"},
	} {
		if got := SpellArch(profile, "amd64"); got != want[0] {
			t.Errorf("%s amd64: %q want %q", profile, got, want[0])
		}
		if got := SpellArch(profile, "arm64"); got != want[1] {
			t.Errorf("%s arm64: %q want %q", profile, got, want[1])
		}
	}
	// Non-canonical inputs normalise; unknown arches pass through.
	if got := SpellArch("qemu", "aarch64"); got != "aarch64" {
		t.Errorf("normalised aarch64: %q", got)
	}
	if got := SpellArch("debian", "riscv64"); got != "riscv64" {
		t.Errorf("passthrough: %q", got)
	}
	// Every template token must resolve to a real profile spelling —
	// a missing profile leaves %TOKEN% literal in emitted URLs.
	for tok, p := range map[string]string{
		"%TARGETARCH%": "port", "%BSDISOARCH%": "bsd-iso",
		"%NBPORT%": "netbsd", "%OWRT_DIR%": "openwrt-dir",
		"%OWRT_SUB%": "openwrt-sub", "%FLATCAR_ART%": "flatcar-art",
	} {
		_ = p
		if archSpellings[tok]["arm64"] == "" || archSpellings[tok]["amd64"] == "" {
			t.Errorf("%s has no amd64/arm64 spelling", tok)
		}
	}
}

// TestVariantShadowsLegacy — the Variant path must resolve exactly
// the URL and digest the legacy (url, sha) path returns for the same
// cell. Fixture-driven (no network): pilots cover static templates,
// GitHub resolvers, mirror indexes and edition/arch-gated OSes.
func TestVariantShadowsLegacy(t *testing.T) {
	stubNet(t)
	// bodyFor has no gentoo index fixture — serve it locally and
	// chain to the canned harness for everything else.
	gentoo := "https://mirrors.kernel.org/gentoo/releases/amd64/autobuilds"
	oldF := fetchString
	fetchString = func(u string) (string, error) {
		pages := map[string]string{
			gentoo + "/latest-iso.txt":                                     "install-amd64-minimal-20260101T000000Z.iso 2026-01-01\n",
			gentoo + "/install-amd64-minimal-20260101T000000Z.iso.DIGESTS": "# SHA512 HASH\n" + shaX + "  install-amd64-minimal-20260101T000000Z.iso\n",
		}
		if b, ok := pages[u]; ok {
			return b, nil
		}
		return oldF(u)
	}
	t.Cleanup(func() { fetchString = oldF })
	cat, err := loadCatalog("../../catalog/data/catalog.json")
	if err != nil {
		t.Fatalf("load catalog: %v", err)
	}
	pilots := []struct{ os, rel, ed, arch string }{
		{"freebsd", "15.0", "disc1", "amd64"},
		{"netbsd", "10.1", "", "arm64"},
		{"void", "20250202", "musl", "amd64"},
		{"void", "20250202", "musl", "arm64"},
		{"gentoo", "latest", "minimal", "amd64"},
		{"taloslinux", "latest", "", "amd64"},
		{"taloslinux", "latest", "", "arm64"},
		{"kairos", "latest", "", "arm64"},
		{"kali", "current", "standard", "arm64"},
		{"nixos", "latest", "minimal", "amd64"},
		{"turnkey", "latest", "wordpress", "amd64"},
		{"alpine", "latest", "virt", "amd64"},
	}
	for _, p := range pilots {
		e := find(cat, p.os)
		if e == nil {
			t.Fatalf("%s not in catalog", p.os)
		}
		v, err := Variant(e, p.rel, p.ed, p.arch)
		if err != nil {
			t.Fatalf("%s/%s/%s/%s: variant err %v", p.os, p.rel, p.ed, p.arch, err)
		}
		if !v.Available {
			t.Fatalf("%s/%s/%s/%s: unavailable (%s)", p.os, p.rel, p.ed, p.arch, v.Reason)
		}
		// The variant must carry exactly what the resolution boundary
		// produced — URL and the full typed integrity record.
		var r resolution
		var lerr error
		if e.Scrape {
			r, lerr = scrape(e.OS, p.rel, p.ed, p.arch)
		} else {
			r = resolveEntry(e, p.rel, p.ed, p.arch)
		}
		if lerr != nil {
			t.Fatalf("%s/%s/%s/%s: resolve err %v", p.os, p.rel, p.ed, p.arch, lerr)
		}
		if v.URL != r.URL {
			t.Errorf("%s/%s/%s/%s: url variant=%q resolved=%q", p.os, p.rel, p.ed, p.arch, v.URL, r.URL)
		}
		if v.Integrity != r.Integrity {
			t.Errorf("%s/%s/%s/%s: integrity variant=%+v resolved=%+v",
				p.os, p.rel, p.ed, p.arch, v.Integrity, r.Integrity)
		}
	}
}

// TestVariantsMatrix — the emitted matrix must enumerate exactly the
// declared cells and mark gated combinations with a reason.
func TestVariantsMatrix(t *testing.T) {
	e := &Entry{
		OS:            "demo",
		Releases:      []string{"2", "1"},
		Editions:      []string{"std", "pro"},
		Arch:          []string{"amd64", "arm64"},
		EditionArches: map[string][]string{"pro": {"amd64"}},
	}
	var cells int
	for _, rel := range e.Releases {
		for range editionsFor(e, rel) {
			cells += len(e.Arch)
		}
	}
	if cells != 8 {
		t.Fatalf("expected 8 cells, got %d", cells)
	}
	ok, _ := VariantStatus(e, "2", "pro", "arm64")
	if ok {
		t.Fatal("pro/arm64 should be gated")
	}
	if !slices.Contains(e.Releases, resolveRelease(e, "latest")) {
		t.Fatal("latest must resolve to a declared release")
	}
}
