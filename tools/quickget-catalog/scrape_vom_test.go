// scrape_vom_test.go — Virtual OS Museum resolver tests.
package main

import (
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestParseVomPackages(t *testing.T) {
	idx := `Package: os-museum-machine-templeos-5.03-image
Version: 0
Filename: pool/a/templeos-image_0_all.deb
SHA256: aaa
Size: 1

Package: os-museum-machine-templeos-5.03-image
Version: 1
Filename: pool/a/templeos-image_1_all.deb
SHA256: bbb
Size: 2

Package: os-museum-machine-other-image
Version: 3
Filename: pool/b/other_3_all.deb
SHA256: ccc

Package: os-museum-common-info
Version: 9
Filename: pool/c/common_9_all.deb
SHA256: ddd

Package: os-museum-machine-nohash-image
Version: 1
Filename: pool/d/nohash_1_all.deb
`
	got := parseVomPackages(idx)
	if len(got) != 3 {
		t.Fatalf("want 3 machine pkgs, got %d: %v", len(got), got)
	}
	tm := got["templeos-5.03"]
	if tm.filename != "pool/a/templeos-image_1_all.deb" || tm.sha256 != "bbb" || tm.version != "1" {
		t.Fatalf("newest version not kept: %+v", tm)
	}
	if _, ok := got["os-museum-common-info"]; ok {
		t.Fatal("non-machine package leaked into index")
	}
}

func TestScrapeVOM(t *testing.T) {
	old := vomLiveFn
	vomLiveFn = func() map[string]vomPkgRef { return nil }
	t.Cleanup(func() { vomLiveFn = old })
	u, h, err := scrapeVOM("vom", "latest", "templeos-5.03", "amd64")
	if err != nil {
		t.Fatalf("scrapeVOM: %v", err)
	}
	if !strings.HasPrefix(u, vomAptBase) || !strings.HasSuffix(u, "_all.deb") {
		t.Fatalf("bad url: %s", u)
	}
	if len(h) != 64 {
		t.Fatalf("bad sha256: %q", h)
	}
}

func TestScrapeVOMUnknown(t *testing.T) {
	if _, _, err := scrapeVOM("vom", "latest", "no-such-machine", "amd64"); err == nil {
		t.Fatal("expected error for unknown slug")
	}
}

func TestScrapeVOMNeedsEdition(t *testing.T) {
	if _, _, err := scrapeVOM("vom", "latest", "", "amd64"); err == nil {
		t.Fatal("expected error for empty edition")
	}
}

func TestScrapeVOMSkipsOthers(t *testing.T) {
	if _, _, err := scrapeVOM("alpine", "latest", "x", "amd64"); err == nil {
		t.Fatal("expected errScrapeSkip for non-vom")
	}
}

func TestVomSlugs(t *testing.T) {
	slugs := vomSlugs()
	if len(slugs) < 300 {
		t.Fatalf("expected hundreds of machine slugs, got %d", len(slugs))
	}
	for i := 1; i < len(slugs); i++ {
		if slugs[i] < slugs[i-1] {
			t.Fatal("slugs not sorted")
		}
	}
	found := false
	for _, s := range slugs {
		if s == "templeos-5.03" {
			found = true
		}
	}
	if !found {
		t.Fatal("templeos-5.03 missing from edition list")
	}
}

// vomEntry loads the real catalog row once per test that needs it —
// the museum tests below exercise the shipped entry, not a fixture.
func vomEntry(t *testing.T) *Entry {
	t.Helper()
	cat, err := loadCatalog("../../catalog/data/catalog.json")
	if err != nil {
		t.Fatalf("load catalog: %v", err)
	}
	e := find(cat, "vom")
	if e == nil {
		t.Fatal("vom not in catalog")
	}
	return e
}

func stubVomOffline(t *testing.T) {
	t.Helper()
	old := vomLiveFn
	vomLiveFn = func() map[string]vomPkgRef { return nil }
	t.Cleanup(func() { vomLiveFn = old })
}

func TestEmbeddedEditionsVOM(t *testing.T) {
	e := vomEntry(t)
	eds := editionsFor(e, "latest")
	if len(eds) < 300 {
		t.Fatalf("embedded museum slugs missing from editionsFor: %d", len(eds))
	}
	if embeddedEditions("alpine") != nil {
		t.Fatal("embeddedEditions leaked to a declared-edition OS")
	}
}

func TestVariantStatusVOMGate(t *testing.T) {
	e := vomEntry(t)
	if ok, _ := VariantStatus(e, "latest", "plan9-4e", "amd64"); !ok {
		t.Fatal("known machine slug gated out")
	}
	if ok, reason := VariantStatus(e, "latest", "no-such-machine", "amd64"); ok ||
		!strings.Contains(reason, "does not exist") {
		t.Fatalf("bogus slug not gated: ok=%v reason=%q", ok, reason)
	}
	if ok, reason := VariantStatus(e, "latest", "", "amd64"); ok ||
		!strings.Contains(reason, "edition required") {
		t.Fatalf("empty edition not gated: ok=%v reason=%q", ok, reason)
	}
}

// resolveOS defaults an accepted empty edition to the first effective
// edition — the museum machine "" resolves to slug index [0].
func TestResolveOSVOMDefaultsEdition(t *testing.T) {
	stubVomOffline(t)
	e := vomEntry(t)
	r, err := resolveOS(e, "latest", "", "amd64")
	if err != nil {
		t.Fatalf("resolveOS: %v", err)
	}
	first := vomSlugs()[0]
	if !strings.Contains(r.URL, "machine-"+first+"-image") {
		t.Fatalf("empty edition did not default to %s: %s", first, r.URL)
	}
	if r.Integrity.Source != vomAptBase+vomPackagesPath {
		t.Fatalf("checksum source not the apt index: %q", r.Integrity.Source)
	}
}

// The museum's sha256 comes from the apt Packages index on the same
// host as the .deb — a same-origin https checksum document grades A,
// not resolver-opaque C.
func TestTrustVOM(t *testing.T) {
	stubVomOffline(t)
	e := vomEntry(t)
	if g := trustOf(e, "latest", "plan9-4e", "amd64"); g != "A" {
		t.Fatalf("vom trust grade = %s, want A", g)
	}
}

// GUI machines must surface "desktop" — the declared wildcard row
// stamps cli-only on every edition, which is wrong for Plan 9, BeOS
// and the Windows fleet.
func TestVOMMachineTags(t *testing.T) {
	e := vomEntry(t)
	gui, cli := 0, 0
	for _, slug := range vomSlugs() {
		switch tags := artifactTags(e, "latest", slug); {
		case slices.Contains(tags, "desktop"):
			gui++
		case slices.Contains(tags, "cli-only"):
			cli++
		}
	}
	if gui == 0 {
		t.Fatal("no machine derived desktop tags from ui_types")
	}
	if cli == 0 {
		t.Fatal("no machine kept cli-only tags")
	}
	// Unknown slugs defer to the declared wildcard row.
	if tags := vomMachineTags("no-such-machine"); tags != nil {
		t.Fatalf("unknown slug should defer to declared row, got %v", tags)
	}
	// Entries without installation-level ui_types inherit the base
	// variant's UI types (museum set_from_relation semantics) — an
	// interface tag is only allowed when vomUITypes resolves one, and
	// must never fall back to the wildcard's cli-only claim.
	idx, err := vomIndex()
	if err != nil {
		t.Fatalf("index: %v", err)
	}
	seen := 0
	for slug, m := range idx {
		if m.UITypes != "" {
			continue
		}
		seen++
		eff := vomUITypes(m)
		for _, tag := range vomMachineTags(slug) {
			switch tag {
			case "desktop":
				if !strings.Contains(eff, "gui") {
					t.Fatalf("%s desktop tag without gui ui_types (eff %q)", slug, eff)
				}
			case "cli-only":
				if eff == "" || strings.Contains(eff, "gui") {
					t.Fatalf("%s cli-only tag inconsistent with eff ui_types %q", slug, eff)
				}
			}
		}
	}
	if seen == 0 {
		// All catalog machines now declare ui_types, so the loop
		// above is vacuous — exercise the inheritance branch
		// synthetically: a machine with no installation-level
		// ui_types must resolve its base variant's effective
		// UI types (direct or inherited from an ancestor).
		vs, err := vomVariants()
		if err != nil {
			t.Fatalf("variants: %v", err)
		}
		picked := ""
		for path, v := range vs {
			if vomVariantEffective(v).UITypes != "" {
				picked = path
				break
			}
		}
		if picked == "" {
			t.Fatal("no variant carries ui_types for inheritance check")
		}
		if got := vomUITypes(vomMachine{BaseVariant: picked}); got == "" {
			t.Fatalf("vomUITypes did not inherit variant ui_types for %q", picked)
		}
	}
}

// Emulator facet: boot_script collapses onto emulator-* ids — qemu_*
// launchers share emulator-qemu, period-accurate emulators keep their
// own facet, unknown launchers land on emulator-other.
func TestVOMEmulatorTags(t *testing.T) {
	cases := map[string]string{
		"qemu_hd":        "emulator-qemu",
		"qemu_cd":        "emulator-qemu",
		"qemu_generic":   "emulator-qemu",
		"86box":          "emulator-86box",
		"pcem_linux":     "emulator-pcem",
		"bochs":          "emulator-bochs",
		"pce_5160_mda":   "emulator-pce",
		"mame_ct486":     "emulator-mame",
		"weird_emulator": "emulator-other",
		"":               "",
	}
	for bs, want := range cases {
		if got := vomEmulatorTag(bs); got != want {
			t.Fatalf("vomEmulatorTag(%q) = %q, want %q", bs, got, want)
		}
	}
	// A boot_script-only machine (no ui_types/release_level) still
	// earns its per-machine tags instead of the wildcard row.
	idx, err := vomIndex()
	if err != nil {
		t.Fatalf("index: %v", err)
	}
	for slug, m := range idx {
		if m.BootScript == "" || m.UITypes != "" || m.ReleaseLevel != "" {
			continue
		}
		tags := vomMachineTags(slug)
		if !slices.Contains(tags, "minimal") ||
			!slices.Contains(tags, vomEmulatorTag(m.BootScript)) {
			t.Fatalf("%s tags %v missing emulator facet", slug, tags)
		}
		break // one representative is enough — the loop finds any
	}
}

// Detail payload: museum fields ride the variant cell minus the
// resolution internals (deb/path/sha256 stay server-side).
func TestVOMMachineDetail(t *testing.T) {
	d := vomMachineDetail("gnuppix")
	if d == nil {
		t.Fatal("gnuppix detail nil")
	}
	if d["name"] != "Gnuppix (Hurd/L4)" || d["boot_script"] != "qemu_cd" {
		t.Fatalf("detail %v", d)
	}
	for _, internal := range []string{"deb", "path", "sha256"} {
		if _, ok := d[internal]; ok {
			t.Fatalf("detail leaks resolution field %q", internal)
		}
	}
	if _, ok := d["size"]; !ok {
		t.Fatal("detail missing download size")
	}
	if vomMachineDetail("no-such-machine") != nil {
		t.Fatal("unknown slug should have no detail")
	}
}

// OS/distribution taxonomy: machines with a Base-Variant resolve it
// to the museum's variant record (name, introduced/discontinued,
// developers, inherited ui_types) under detail["os"], and ui_types
// reports the museum-effective value when the installation lacks its
// own.
func TestVOMVariantDetail(t *testing.T) {
	d := vomMachineDetail("windows-nt-4-beta-1130")
	if d == nil {
		t.Fatal("detail nil")
	}
	osRec, ok := d["os"].(map[string]any)
	if !ok {
		t.Fatalf("detail missing os record: %v", d["os"])
	}
	if osRec["name"] != "NT-based Windows" || osRec["path"] != "windows_nt" {
		t.Fatalf("os record %v", osRec)
	}
	// Install-level ui_types is empty; the variant's gui/desktop
	// must surface as the effective value (DB-resolved set order).
	ui, _ := d["ui_types"].(string)
	if !strings.Contains(ui, "gui/desktop") || !strings.Contains(ui, "cli") {
		t.Fatalf("effective ui_types = %v", d["ui_types"])
	}
	// Machines whose INFO lacks Base-Variant get it from the launcher
	// DB — grid-os now resolves to the GRiD-OS variant taxonomy…
	if d2 := vomMachineDetail("grid-os-3.3.1"); d2 != nil {
		os2, has := d2["os"].(map[string]any)
		if !has {
			t.Fatalf("grid-os DB relations should yield os: %v", d2)
		}
		if os2["name"] != "GRiD-OS" || os2["path"] != "grid-os" {
			t.Fatalf("grid-os os identity = %v", os2)
		}
		// …and its INFO2 host install must appear under secondary.
		secs, ok := d2["secondary"].([]map[string]any)
		if !ok || len(secs) == 0 {
			t.Fatalf("grid-os secondary missing: %v", d2["secondary"])
		}
		if secs[0]["name"] != "MS-DOS" {
			t.Fatalf("secondary[0] = %v", secs[0])
		}
	}
	// astral is the only machine still variantless: its os record
	// carries just the package-path family, no variant identity.
	if d2 := vomMachineDetail("astral-2026-10-05"); d2 != nil {
		os2, has := d2["os"].(map[string]any)
		if !has {
			t.Fatalf("astral package-path family should yield os: %v", d2)
		}
		if os2["name"] != nil || os2["path"] != nil {
			t.Fatalf("os without variant must lack identity: %v", os2)
		}
		if os2["family_name"] != "Other conventional functional Unices" {
			t.Fatalf("astral os family = %v", os2)
		}
	}
	// Secondary installs resolve their own os object — variant
	// taxonomy merged with the launcher-DB relation sets, just like
	// the primary record gets.
	d3 := vomMachineDetail("windows-95-osr2")
	if d3 == nil {
		t.Fatal("windows-95-osr2 detail nil")
	}
	secs, ok := d3["secondary"].([]map[string]any)
	if !ok || len(secs) != 2 {
		t.Fatalf("windows-95-osr2 secondaries = %v", d3["secondary"])
	}
	bow, pilot := secs[0]["os"].(map[string]any), secs[1]["os"].(map[string]any)
	if bow["name"] != "BOW (BSD on Windows)" || bow["family_name"] != "BSD" {
		t.Fatalf("BOW os = %v", bow)
	}
	if pilot["developers"] != "Xerox" || pilot["family_name"] == "" {
		t.Fatalf("Pilot os = %v", pilot)
	}
}

func TestVariantVOMName(t *testing.T) {
	e := vomEntry(t)
	v, err := Variant(e, "latest", "plan9-4e", "amd64")
	if err != nil {
		t.Fatalf("variant: %v", err)
	}
	if v.Name != "Plan 9" {
		t.Fatalf("variant name = %q, want %q", v.Name, "Plan 9")
	}
}

// Museum lineage: curated base_variant segments and slug prefixes
// both map onto catalog OSes.
func TestVomRelatedOS(t *testing.T) {
	// Slug-prefix matching needs the real catalog OS set — point the
	// lazy loader at it and reset the cached result.
	catOSOnce = sync.Once{}
	t.Setenv("QUICKEMU_CATALOG", "../../catalog/data/catalog.json")
	idx, err := vomIndex()
	if err != nil {
		t.Fatalf("index: %v", err)
	}
	if rel := vomRelatedOS("ibm-os2-3.0", idx["ibm-os2-3.0"]); !slices.Contains(rel, "os2warp") {
		t.Fatalf("os2/ibm should map to os2warp, got %v", rel)
	}
	if rel := vomRelatedOS("plan9-4e", idx["plan9-4e"]); !slices.Contains(rel, "plan9") {
		t.Fatalf("plan9-4e should map to plan9, got %v", rel)
	}
	// A machine with no living descendant derives nothing.
	if rel := vomRelatedOS("qnx-1.0", idx["qnx-1.0"]); len(rel) != 0 {
		t.Fatalf("qnx has no catalog descendant, got %v", rel)
	}
}
