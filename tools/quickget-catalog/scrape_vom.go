// scrape_vom.go — Virtual OS Museum machine-image resolver.
//
// The museum (virtualosmuseum.org) publishes each preinstalled guest
// installation as a Debian package os-museum-machine-<slug>-image on
// downloads.virtualosmuseum.org/apt. The .deb carries a plain
// qcow2/img/vmdk disk image plus a RUN_QEMU scriptlet — quickget-vm
// extracts the disk and wires it as the VM system disk.
//
// vom_index.json is a snapshot of the QEMU-compatible machine set
// (x86 PC guests — MAME/SIMH/GXEmul machines cannot boot under
// quickemu and are excluded). It maps edition slug → latest known
// .deb path+sha256 so resolution still works when the apt index is
// unreachable; a live Packages.gz fetch refreshes filename+digest.
package main

import (
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/alesanfe/quickemu/tools/qelib"
)

const vomAptBase = "https://downloads.virtualosmuseum.org/apt/"
const vomPackagesPath = "dists/bookworm/main/binary-amd64/Packages.gz"

//go:embed vom_index.json
var vomIndexJSON []byte

type vomMachine struct {
	Name   string `json:"name"`
	Deb    string `json:"deb"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`

	// InfoPath/InfoSHA256 address the machine's small -info deb
	// (INFO/info + bundled INFO/screenshots/*.png). Baked at index
	// build so `vom-info-ref` resolves offline; the live index is
	// consulted first when reachable since revisions move.
	InfoPath   string `json:"info_path,omitempty"`
	InfoSHA256 string `json:"info_sha256,omitempty"`
	BootScript string `json:"boot_script,omitempty"` // museum-designated launcher (qemu_*/86box/pcem/…); audit data, unused by resolution

	// Museum-curated metadata. MetaSource records provenance:
	// "info-image" fields come verbatim from the machine's INFO/info
	// record in the museum's guest disk image (the same files the
	// -info debs package); "info-deb" is the earlier tier extracted
	// straight from those debs; "site-table" fields were matched from
	// the museum's public installations table when neither was
	// reachable. Informational only — resolution uses
	// name/deb/path/sha256/size exclusively.
	MetaSource       string `json:"meta_source,omitempty"`
	Version          string `json:"version,omitempty"`
	ReleaseDate      string `json:"release_date,omitempty"`
	OrigReleaseDate  string `json:"orig_release_date,omitempty"`
	BuildDate        string `json:"build_date,omitempty"`
	ProvidedBy       string `json:"provided_by,omitempty"`
	BaseVariant      string `json:"base_variant,omitempty"`
	VariantName      string `json:"variant_name,omitempty"`
	ReleaseLevel     string `json:"release_level,omitempty"`
	UITypes          string `json:"ui_types,omitempty"`
	NetworkAddresses string `json:"network_addresses,omitempty"`
	EmulatorVersion  string `json:"emulator_version,omitempty"`
	OrigSourceURL    string `json:"orig_source_url,omitempty"`
	Platform         string `json:"platform,omitempty"`
	LongDescription  string `json:"long_description,omitempty"`
	ShortDescription string `json:"short_description,omitempty"`
	Developers       string `json:"developers,omitempty"`
	OtherNames       string `json:"other_names,omitempty"`

	// Relation-derived fields, resolved from the museum launcher
	// database (state/*.db in the guest image). These are the museum's
	// own effective sets — i.e. installation values with variant/family
	// inheritance already applied by the launcher's
	// Installation.set_from_relation logic. ui_types likewise stores
	// the DB-resolved effective set where the DB has a row (the
	// install's own value when declared, else the inherited one).
	Family             string `json:"family,omitempty"`
	FamilyName         string `json:"family_name,omitempty"`
	CPUTypes           string `json:"cpu_types,omitempty"`
	Countries          string `json:"countries,omitempty"`
	OSDevelopers       string `json:"os_developers,omitempty"`
	BasicArchitectures string `json:"basic_architectures,omitempty"`

	// Screenshots are the museum site's hosted preview images
	// (virtualosmuseum.org/images/more_screenshots/…) matched to this
	// installation by its curator title — they depict the primary
	// install and any INFO2.* secondaries. Informational only.
	Screenshots []string `json:"screenshots,omitempty"`

	// DebShots counts the screenshot PNGs bundled inside the
	// machine's -info deb (INFO/screenshots/). Unlike Screenshots
	// these are not web-hosted — `quickget vom-shots <slug>` extracts
	// them to a local cache for offline preview.
	DebShots int `json:"deb_shots,omitempty"`

	// Secondary carries the machine's INFO2.* records — additional
	// installations sharing the same config dir (typically the host
	// OS a guest runs on, e.g. MS-DOS under Grid OS). Same metadata
	// vocabulary as the primary record, plus LaunchInstructions.
	Secondary []vomSecondary `json:"secondary,omitempty"`
}

// vomSecondary mirrors one museum INFO2.<host>_<machine> record.
type vomSecondary struct {
	Name               string `json:"name"`
	Version            string `json:"version,omitempty"`
	ReleaseDate        string `json:"release_date,omitempty"`
	BuildDate          string `json:"build_date,omitempty"`
	ProvidedBy         string `json:"provided_by,omitempty"`
	BaseVariant        string `json:"base_variant,omitempty"`
	VariantName        string `json:"variant_name,omitempty"`
	ReleaseLevel       string `json:"release_level,omitempty"`
	UITypes            string `json:"ui_types,omitempty"`
	NetworkAddresses   string `json:"network_addresses,omitempty"`
	EmulatorVersion    string `json:"emulator_version,omitempty"`
	OrigSourceURL      string `json:"orig_source_url,omitempty"`
	Platform           string `json:"platform,omitempty"`
	LongDescription    string `json:"long_description,omitempty"`
	ShortDescription   string `json:"short_description,omitempty"`
	LaunchInstructions string `json:"launch_instructions,omitempty"`
	Developers         string `json:"developers,omitempty"`
	OtherNames         string `json:"other_names,omitempty"`
	BootScript         string `json:"boot_script,omitempty"`

	// Launcher-DB relation sets for the secondary install, same
	// semantics as the primary machine's (see vomMachine fields).
	Family             string `json:"family,omitempty"`
	FamilyName         string `json:"family_name,omitempty"`
	CPUTypes           string `json:"cpu_types,omitempty"`
	Countries          string `json:"countries,omitempty"`
	OSDevelopers       string `json:"os_developers,omitempty"`
	BasicArchitectures string `json:"basic_architectures,omitempty"`
}

var (
	vomIndexOnce sync.Once
	vomIndexMap  map[string]vomMachine
	vomIndexErr  error
)

func vomIndex() (map[string]vomMachine, error) {
	vomIndexOnce.Do(func() {
		vomIndexMap = map[string]vomMachine{}
		vomIndexErr = json.Unmarshal(vomIndexJSON, &vomIndexMap)
	})
	return vomIndexMap, vomIndexErr
}

//go:embed vom_variants.json
var vomVariantsJSON []byte

// vomVariant is the museum's OS/distribution taxonomy record — the
// info/variants/<path>/INFO file a machine's Base-Variant points at.
// It describes the OS family itself (introduced/discontinued years,
// developer company, UI types, architectures, countries), distinct
// from the per-installation INFO/info fields on vomMachine.
type vomVariant struct {
	Name               string `json:"name"`
	Path               string `json:"path"`
	Introduced         string `json:"introduced,omitempty"`
	Discontinued       string `json:"discontinued,omitempty"`
	Developers         string `json:"developers,omitempty"`
	Countries          string `json:"countries,omitempty"`
	BasicArchitectures string `json:"basic_architectures,omitempty"`
	UITypes            string `json:"ui_types,omitempty"`
	OtherNames         string `json:"other_names,omitempty"`
	Parent             string `json:"parent,omitempty"`
	IsOS               bool   `json:"is_os"`
}

var (
	vomVariantsOnce sync.Once
	vomVariantsMap  map[string]vomVariant
	vomVariantsErr  error
)

func vomVariants() (map[string]vomVariant, error) {
	vomVariantsOnce.Do(func() {
		vomVariantsMap = map[string]vomVariant{}
		vomVariantsErr = json.Unmarshal(vomVariantsJSON, &vomVariantsMap)
	})
	return vomVariantsMap, vomVariantsErr
}

// vomVariantFor resolves a machine's Base-Variant path to its
// taxonomy record. Empty/unresolvable paths return false.
func vomVariantFor(baseVariant string) (vomVariant, bool) {
	if baseVariant == "" {
		return vomVariant{}, false
	}
	vs, err := vomVariants()
	if err != nil {
		return vomVariant{}, false
	}
	v, ok := vs[baseVariant]
	return v, ok
}

// vomVariantEffective fills the fields the museum itself inherits
// from ancestor variants (ui_types, basic_architectures, developers —
// see Variant.set_from_relation in the museum launcher) so consumers
// see the same effective OS record the museum UI shows.
func vomVariantEffective(v vomVariant) vomVariant {
	vs, err := vomVariants()
	if err != nil {
		return v
	}
	seen := map[string]bool{v.Path: true}
	for p := v.Parent; p != "" && !seen[p]; {
		seen[p] = true
		parent, ok := vs[p]
		if !ok {
			break
		}
		if v.UITypes == "" {
			v.UITypes = parent.UITypes
		}
		if v.BasicArchitectures == "" {
			v.BasicArchitectures = parent.BasicArchitectures
		}
		if v.Developers == "" {
			v.Developers = parent.Developers
		}
		p = parent.Parent
	}
	return v
}

// vomUITypes returns the UI types the museum would report for a
// machine: the installation's own UI-Types, falling back to the
// base variant's (inherited) value — the same precedence the museum
// launcher's Installation.set_from_relation applies.
func vomUITypes(m vomMachine) string {
	if m.UITypes != "" {
		return m.UITypes
	}
	if v, ok := vomVariantFor(m.BaseVariant); ok {
		return vomVariantEffective(v).UITypes
	}
	return ""
}

// vomVariantDetail renders a variant record as a detail-map entry.
func vomVariantDetail(v vomVariant) map[string]any {
	d := map[string]any{"name": v.Name, "path": v.Path, "is_os": v.IsOS}
	for k, val := range map[string]string{
		"introduced": v.Introduced, "discontinued": v.Discontinued,
		"developers": v.Developers, "countries": v.Countries,
		"basic_architectures": v.BasicArchitectures,
		"ui_types":            v.UITypes, "other_names": v.OtherNames,
		"parent": v.Parent,
	} {
		if val != "" {
			d[k] = val
		}
	}
	return d
}

// vomSecondaryDetail renders one INFO2.* record as a detail-map
// entry, resolving its own Base-Variant to an "os" sub-record like
// the primary installation gets.
func vomSecondaryDetail(s vomSecondary) map[string]any {
	raw, err := json.Marshal(s)
	if err != nil {
		return nil
	}
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil
	}
	if v, ok := vomVariantFor(s.BaseVariant); ok {
		ev := vomVariantEffective(v)
		d["os"] = vomVariantDetail(ev)
		// Secondary ui_types follows the primary semantics: the
		// install's own set, else the variant-inherited one.
		if s.UITypes == "" && ev.UITypes != "" {
			d["ui_types"] = ev.UITypes
		}
	}
	// Merge the launcher-DB relation sets into the secondary's os
	// object — same resolution the primary gets via vomOSDetail.
	for k, v := range map[string]string{
		"family": s.Family, "family_name": s.FamilyName,
		"cpu_types": s.CPUTypes, "countries": s.Countries,
		"developers": s.OSDevelopers, "basic_architectures": s.BasicArchitectures,
	} {
		if v == "" {
			continue
		}
		osDet, _ := d["os"].(map[string]any)
		if osDet == nil {
			osDet = map[string]any{}
			d["os"] = osDet
		}
		osDet[k] = v
	}
	return d
}

type vomPkgRef struct {
	filename, sha256, version string
}

// vomLivePackages parses the live apt Packages index once per
// process, keeping the newest version of each -image package:
// slug → {filename, sha256, version}.
var (
	vomPkgOnce sync.Once
	vomPkgs    map[string]vomPkgRef
)

// parseVomPackages parses Debian Packages index text, keeping the
// newest version of each -image package: slug → {filename, sha256,
// version}. Pure function — unit-testable without network.
func parseVomPackages(data string) map[string]vomPkgRef {
	pkgs := map[string]vomPkgRef{}
	var name, filename, sha256, version string
	flush := func() {
		if strings.HasPrefix(name, "os-museum-machine-") &&
			strings.HasSuffix(name, "-image") && filename != "" {
			slug := strings.TrimSuffix(
				strings.TrimPrefix(name, "os-museum-machine-"), "-image")
			if cur, ok := pkgs[slug]; !ok || versionLess(cur.version, version) {
				pkgs[slug] = vomPkgRef{filename, sha256, version}
			}
		}
		// The -info packages carry INFO/info + bundled screenshots —
		// captured under a reserved key so `vom-info-ref` can resolve
		// the freshest revision without a full index parse downstream.
		if strings.HasPrefix(name, "os-museum-machine-") &&
			strings.HasSuffix(name, "-info") && filename != "" {
			slug := strings.TrimSuffix(
				strings.TrimPrefix(name, "os-museum-machine-"), "-info")
			key := "@info/" + slug
			if cur, ok := pkgs[key]; !ok || versionLess(cur.version, version) {
				pkgs[key] = vomPkgRef{filename, sha256, version}
			}
		}
		// The shared STD-images package (dummy1440 floppy, fathd.img
		// FAT disk) every pcx86 machine Depends on — captured under a
		// reserved key so consumers can attach the aux media.
		if name == "os-museum-common-images-pcx86" && filename != "" {
			if cur, ok := pkgs["@common"]; !ok || versionLess(cur.version, version) {
				pkgs["@common"] = vomPkgRef{filename, sha256, version}
			}
		}
		name, filename, sha256, version = "", "", "", ""
	}
	for _, line := range strings.Split(data, "\n") {
		if line == "" {
			flush()
			continue
		}
		k, v, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		switch k {
		case "Package":
			name = v
		case "Filename":
			filename = v
		case "SHA256":
			sha256 = v
		case "Version":
			version = v
		}
	}
	flush()
	return pkgs
}

func vomLivePackages() map[string]vomPkgRef {
	vomPkgOnce.Do(func() {
		vomPkgs = map[string]vomPkgRef{}
		body, err := qelib.FetchString(vomAptBase+vomPackagesPath, 8<<20)
		if err != nil {
			return
		}
		gz, err := gzip.NewReader(strings.NewReader(body))
		if err != nil {
			return
		}
		defer gz.Close()
		data, err := io.ReadAll(gz)
		if err != nil {
			return
		}
		vomPkgs = parseVomPackages(string(data))
	})
	return vomPkgs
}

// vomLiveFn indirection lets tests stub the live index fetch.
var vomLiveFn = func() map[string]vomPkgRef { return vomLivePackages() }

// vomSlugs returns the sorted edition list (machine slugs).
// vomBaseToCatalog maps museum base_variant path segments to catalog
// OS slugs — the museum's curated lineage taxonomy. Segments walk
// most-specific-first; OSes with no living catalog descendant (QNX,
// sysv386, Coherent, AIX…) simply have no entry here.
var vomBaseToCatalog = map[string][]string{
	"os2": {"os2warp"}, "ecomstation": {"os2warp"},
	"ms-dos": {"freedos"}, "mt-ms-dos": {"freedos"},
	"mandrake": {"openmandriva"}, "red_hat": {"fedora"},
	"debian": {"debian"}, "kfreebsd": {"freebsd"},
	"gnu_hurd": {"gnu-hurd", "debian"},
	"sculpt":   {"sculpt-os"}, "solaris": {"openindiana"},
	"belenix": {"openindiana"}, "bsd_os": {"freebsd"},
	"9front": {"9front"}, "plan9": {"plan9"}, "aros": {"aros"},
	"haiku": {"haiku"}, "templeos": {"templeos"},
}

// vomSlugToCatalog maps machine-slug prefixes that are NOT catalog
// OS names onto the entry they descend from. Prefixes that ARE
// catalog names (windows, debian, plan9…) match catalogOSNames
// directly and need no entry.
var vomSlugToCatalog = map[string][]string{
	"microsoft": {"windows"}, "ms-dos": {"freedos"}, "msdos": {"freedos"},
	"pcdos": {"freedos"}, "dr-dos": {"freedos"}, "pts-dos": {"freedos"},
	"os2": {"os2warp"}, "ecomstation": {"os2warp"},
	"genode": {"sculpt-os"}, "sculpt": {"sculpt-os"},
	"solaris": {"openindiana"}, "belenix": {"openindiana"},
	"opensolaris": {"openindiana"},
	"red-hat":     {"fedora"}, "redhat": {"fedora"},
	"mandrake": {"openmandriva"}, "mandriva": {"openmandriva"},
	"atheos": {"syllable"},
}

var (
	catOSOnce  sync.Once
	catOSNames map[string]bool
)

// catalogOSNames is the lazily-loaded set of catalog OS slugs — used
// to recognise machine-slug prefixes that name a catalog entry
// directly (windows-311 → windows).
func catalogOSNames() map[string]bool {
	catOSOnce.Do(func() {
		catOSNames = map[string]bool{}
		if cat, err := loadCatalog(catalogPath()); err == nil {
			for _, e := range cat.Entries {
				catOSNames[e.OS] = true
			}
		}
	})
	return catOSNames
}

// vomRelatedOS derives the catalog lineage for one museum machine:
// the curated base_variant segments first, then the longest slug
// prefix that names a catalog OS or a curated remap. Returns nil for
// machines with no living descendant.
func vomRelatedOS(slug string, m vomMachine) []string {
	seen := map[string]bool{}
	var out []string
	add := func(o string) {
		if o != "" && !seen[o] {
			seen[o] = true
			out = append(out, o)
		}
	}
	segs := strings.Split(m.BaseVariant, "/")
	for i := len(segs) - 1; i >= 0; i-- {
		for _, o := range vomBaseToCatalog[segs[i]] {
			add(o)
		}
	}
	for tok := slug; tok != ""; {
		for _, o := range vomSlugToCatalog[tok] {
			add(o)
		}
		if catalogOSNames()[tok] {
			add(tok)
		}
		i := strings.LastIndexAny(tok, "-_")
		if i < 0 {
			break
		}
		tok = tok[:i]
	}
	return out
}

func vomSlugs() []string {
	idx, err := vomIndex()
	if err != nil {
		return nil
	}
	slugs := make([]string, 0, len(idx))
	for s := range idx {
		slugs = append(slugs, s)
	}
	sort.Strings(slugs)
	return slugs
}

// cmdMachineInfo prints the museum metadata snapshot for one machine
// slug as JSON (name, version, release_date, provided_by, boot_script,
// ui_types, …). Resolution fields (deb/path/sha256/size) are included
// so consumers can verify what would be fetched. Exit 1 on unknown
// slug. Usage: quickget-catalog machine-info <slug>
func cmdMachineInfo(_ *Catalog, args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: quickget-catalog machine-info <slug>")
		return 2
	}
	idx, err := vomIndex()
	if err != nil {
		fmt.Fprintln(os.Stderr, "vom index:", err)
		return 1
	}
	m, ok := idx[args[1]]
	if !ok {
		fmt.Fprintf(os.Stderr, "vom: unknown machine %q\n", args[1])
		return 1
	}
	// related_os is derived, not stored — machine-info reports the
	// same lineage variants carry. os resolves Base-Variant to the
	// museum's OS/distribution taxonomy record.
	var record struct {
		vomMachine
		RelatedOS []string       `json:"related_os,omitempty"`
		OS        map[string]any `json:"os,omitempty"`
	}
	record.vomMachine = m
	record.RelatedOS = vomRelatedOS(args[1], m)
	record.OS = vomOSDetail(m)
	raw, err := json.Marshal(record)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vom info:", err)
		return 1
	}
	// Re-render secondary records through vomSecondaryDetail so the
	// dump carries each install's resolved os object — the raw struct
	// serialization would emit fields flat without taxonomy.
	var out map[string]any
	if json.Unmarshal(raw, &out) == nil && len(m.Secondary) > 0 {
		secs := make([]map[string]any, 0, len(m.Secondary))
		for _, s := range m.Secondary {
			if sd := vomSecondaryDetail(s); sd != nil {
				secs = append(secs, sd)
			}
		}
		out["secondary"] = secs
	}
	pretty, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "vom info:", err)
		return 1
	}
	fmt.Println(string(pretty))
	return 0
}

// cmdVomInfoRef prints the machine's -info deb ref as JSON
// ({url, sha256}) so quickget-vm can fetch the small metadata package —
// it bundles INFO/info and the museum's per-config screenshots. Live
// index first (freshest revision), baked index fields as offline
// fallback. Exit 1 on unknown slug or unreachable index with no baked
// ref. Usage: quickget-catalog vom-info-ref <slug>
func cmdVomInfoRef(_ *Catalog, args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: quickget-catalog vom-info-ref <slug>")
		return 2
	}
	slug := args[1]
	var path, sha string
	if ref, ok := vomLiveFn()["@info/"+slug]; ok && ref.filename != "" {
		path, sha = ref.filename, ref.sha256
	} else if idx, err := vomIndex(); err == nil {
		if m, ok := idx[slug]; ok {
			path, sha = m.InfoPath, m.InfoSHA256
		}
	}
	if path == "" {
		fmt.Fprintf(os.Stderr, "vom: no -info ref for %q\n", slug)
		return 1
	}
	out, err := json.Marshal(map[string]string{
		"url": vomAptBase + path, "sha256": sha,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "vom info-ref:", err)
		return 1
	}
	fmt.Println(string(out))
	return 0
}

// cmdVomCommon prints the shared STD-images package ref as JSON
// ({url, sha256, version}) so quickget-vm can fetch and attach the
// museum's common media (fathd.img FAT disk, dummy1440 floppy) when
// the live index is reachable. Exit 1 when the index is offline —
// the aux media are best-effort, never a gate.
func cmdVomCommon(_ *Catalog, _ []string) int {
	ref, ok := vomLiveFn()["@common"]
	if !ok || ref.filename == "" {
		fmt.Fprintln(os.Stderr, "vom: common-images package not in index")
		return 1
	}
	out, err := json.Marshal(map[string]string{
		"url":     vomAptBase + ref.filename,
		"sha256":  ref.sha256,
		"version": ref.version,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "vom common:", err)
		return 1
	}
	fmt.Println(string(out))
	return 0
}

// vomEmulatorTag maps the museum's Boot-Script launcher onto the
// closed-vocabulary emulator facet ids. qemu_* launchers collapse to
// emulator-qemu; period-accurate emulators keep their own facet so
// users can filter the ~1/3 of machines the museum designates for
// 86Box/PCem/Bochs/MAME/PCem-86 instead of QEMU.
func vomEmulatorTag(bs string) string {
	switch {
	case bs == "":
		return ""
	case strings.HasPrefix(bs, "qemu"):
		return "emulator-qemu"
	case strings.HasPrefix(bs, "86box"):
		return "emulator-86box"
	case strings.HasPrefix(bs, "pcem"):
		return "emulator-pcem"
	case strings.HasPrefix(bs, "bochs"):
		return "emulator-bochs"
	case strings.HasPrefix(bs, "pce"):
		return "emulator-pce"
	case strings.HasPrefix(bs, "mame"):
		return "emulator-mame"
	default:
		return "emulator-other"
	}
}

// vomMachineDetail returns the museum-curated metadata for one slug
// as a JSON-shaped map for variant cells — the fields a catalogue UI
// needs to describe the machine (name, version, release date, variant,
// curator, boot launcher, UI types, size). Resolution internals
// (deb/path/sha256) stay out; size stays in as download-size info.
// vomOSDetail renders the museum's OS-level taxonomy for a machine.
// The variant record (Base-Variant → info/variants/<path>) supplies
// identity fields; the launcher database's relation tables supply the
// resolved effective sets — countries/developers/architectures with
// family+variant inheritance applied — plus fields the variant record
// lacks (family, family_name, cpu_types). Machines without a
// base_variant still get an os object when the DB has them, so OS-level
// data is not gated on variant coverage.
func vomOSDetail(m vomMachine) map[string]any {
	osDet := map[string]any{}
	if v, ok := vomVariantFor(m.BaseVariant); ok {
		osDet = vomVariantDetail(vomVariantEffective(v))
	}
	for k, v := range map[string]string{
		"family": m.Family, "family_name": m.FamilyName,
		"cpu_types": m.CPUTypes,
	} {
		if v != "" {
			osDet[k] = v
		}
	}
	for k, v := range map[string]string{
		"countries": m.Countries, "developers": m.OSDevelopers,
		"basic_architectures": m.BasicArchitectures,
	} {
		if v != "" {
			osDet[k] = v
		}
	}
	return osDet
}

func vomMachineDetail(edition string) map[string]any {
	idx, err := vomIndex()
	if err != nil {
		return nil
	}
	m, ok := idx[edition]
	if !ok {
		return nil
	}
	d := map[string]any{"name": m.Name, "size": m.Size}
	for k, v := range map[string]string{
		"meta_source": m.MetaSource,
		"boot_script": m.BootScript,
		"version":     m.Version, "release_date": m.ReleaseDate,
		"build_date": m.BuildDate, "orig_release_date": m.OrigReleaseDate,
		"provided_by": m.ProvidedBy, "base_variant": m.BaseVariant,
		"variant_name": m.VariantName, "release_level": m.ReleaseLevel,
		// ui_types reports the museum-effective value (see
		// vomUITypes). family/cpu_types/countries/os_developers/
		// basic_architectures are the launcher-DB resolved sets.
		"platform": m.Platform, "orig_source_url": m.OrigSourceURL,
		"ui_types": vomUITypes(m), "network_addresses": m.NetworkAddresses,
		"emulator_version": m.EmulatorVersion,
		"long_description": m.LongDescription, "short_description": m.ShortDescription,
		"developers": m.Developers, "other_names": m.OtherNames,
	} {
		if v != "" {
			d[k] = v
		}
	}
	if os := vomOSDetail(m); len(os) > 0 {
		d["os"] = os
	}
	if len(m.Screenshots) > 0 {
		d["screenshots"] = m.Screenshots
	}
	if m.DebShots > 0 {
		d["deb_shots"] = m.DebShots
	}
	if len(m.Secondary) > 0 {
		secs := make([]map[string]any, 0, len(m.Secondary))
		for _, s := range m.Secondary {
			if sd := vomSecondaryDetail(s); sd != nil {
				secs = append(secs, sd)
			}
		}
		if len(secs) > 0 {
			d["secondary"] = secs
		}
	}
	return d
}

// vomMachineTags derives the closed-vocabulary tags for one museum
// machine from its metadata. ui_types decides cli-only vs desktop —
// the declared wildcard row stamps cli-only on all 395 machines,
// which is wrong for the GUI guests (Plan 9, BeOS, the Windows
// fleet). Machines whose index row carries no ui_types get no
// interface claim at all: site-table entries (meta_source) have no
// -info fields, so they return just "minimal" rather than falling
// back to the wildcard's cli-only.
func vomMachineTags(edition string) []string {
	idx, err := vomIndex()
	if err != nil {
		return nil
	}
	m, ok := idx[edition]
	if !ok {
		return nil
	}
	tags := []string{"minimal"}
	uiTypes := vomUITypes(m)
	if uiTypes == "" && m.ReleaseLevel == "" && m.BootScript == "" {
		return tags
	}
	if uiTypes != "" {
		if strings.Contains(uiTypes, "gui") {
			tags = append([]string{"desktop"}, tags...)
		} else {
			tags = append([]string{"cli-only"}, tags...)
		}
	}
	// release_level carries the museum's maturity note — alpha/beta/
	// pre-alpha/rc all map onto the single "beta" taxonomy id.
	if m.ReleaseLevel != "" && m.ReleaseLevel != "stable" {
		tags = append(tags, "beta")
	}
	if t := vomEmulatorTag(m.BootScript); t != "" {
		tags = append(tags, t)
	}
	return tags
}

// scrapeVOM resolves "vom <release> <machine-slug>" to the .deb URL
// plus its sha256 digest. Release is a museum snapshot label — any
// value resolves to the newest package version in the index.
func scrapeVOM(osName, release, edition, arch string) (string, string, error) {
	if osName != "vom" {
		return "", "", errScrapeSkip
	}
	slug := edition
	if slug == "" {
		return "", "", fmt.Errorf("vom: machine slug required as edition")
	}
	idx, err := vomIndex()
	if err != nil {
		return "", "", err
	}
	m, ok := idx[slug]
	if !ok {
		return "", "", fmt.Errorf("vom: unknown machine %q", slug)
	}
	// Live index first (freshest filename+digest); embedded snapshot
	// is the offline fallback. vomLiveFn is a seam for tests.
	if live, ok := vomLiveFn()[slug]; ok && live.filename != "" {
		return vomAptBase + live.filename, live.sha256, nil
	}
	return vomAptBase + m.Path, m.SHA256, nil
}
