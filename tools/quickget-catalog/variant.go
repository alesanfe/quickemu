// variant.go — the ArtifactVariant contract: one typed value that
// carries availability (with a human reason), the resolved URL and
// its integrity state for a concrete release × edition × arch cell.
// Resolvers and the CLI keep their legacy (url, sha) surfaces; the
// variant wraps them so new consumers (check-json, quickgui) read a
// structured record instead of re-deriving rules from empty strings.

package main

import (
	"encoding/json"
	"fmt"
	"slices"
)

// IntegrityKind is the typed replacement for the "sha == ”"
// sentinel: an empty digest used to mean "unverified" AND mask
// resolver/parser failures. The kind now carries the distinction.
type IntegrityKind int

const (
	// IntegrityNone — no digest or signature is known for the
	// artifact; downloads grade D and need a trust-gate exception.
	IntegrityNone IntegrityKind = iota
	// IntegrityDigest — a checksum was obtained from the resolver or
	// the entry's hash_url template. Source records where it came
	// from so trust grading (same-origin A vs foreign B) is derived,
	// not re-parsed.
	IntegrityDigest
	// IntegritySigned — the checksum document itself carries a
	// detached signature that verified against the vendor's published
	// key (signify/Ed25519 for OpenBSD). Grades A+.
	IntegritySigned
)

func (k IntegrityKind) String() string {
	if k == IntegrityDigest {
		return "digest"
	}
	if k == IntegritySigned {
		return "signature"
	}
	return "none"
}

// MarshalJSON emits the kind as its contract string ("none"|"digest")
// — consumers must not decode bare integers.
func (k IntegrityKind) MarshalJSON() ([]byte, error) {
	return json.Marshal(k.String())
}

// Integrity describes how an artifact can be verified after download.
type Integrity struct {
	Kind   IntegrityKind `json:"kind"`
	Digest string        `json:"digest,omitempty"`
	Source string        `json:"source,omitempty"` // resolver | hash_url | <url>
}

// integrityOf builds the Integrity state where a checksum value
// materialises — the kind is decided at production time, never
// re-derived downstream from "sha == ”".
func integrityOf(digest, source string) Integrity {
	if digest == "" {
		return Integrity{Kind: IntegrityNone, Source: source}
	}
	return Integrity{Kind: IntegrityDigest, Digest: digest, Source: source}
}

// resolution is the resolver's native output: the artifact URL plus
// its typed integrity state. The leaf scrape cases stay (url, sha)
// primitives; the scrape orchestrator and the static-template resolver
// stamp provenance and kind here, so no consumer re-parses strings.
type resolution struct {
	URL       string
	Integrity Integrity
}

// resolveOS is the single resolution boundary: scrape entries resolve
// live through the resolver chain (provenance "resolver:<os>"), static
// entries through their URL/hash templates (provenance = the resolved
// checksum-source URL). Every consumer — Variant, cmdURL, probeCheck,
// trustOf — goes through this so resolution semantics cannot drift.
func resolveOS(e *Entry, release, edition, arch string) (resolution, error) {
	// Defaulting lives at the resolution boundary so callers that
	// probe the effective cell (gate passed "edition required"
	// upstream is unreachable here — an accepted "" means "first
	// effective edition", the legacy unbound-%EDITION% semantics).
	edition = effectiveEdition(e, release, edition)
	if e.Scrape {
		return scrape(e.OS, release, edition, arch)
	}
	return resolveEntry(e, release, edition, arch), nil
}

// ArtifactVariant is one concrete downloadable cell of an entry's
// availability matrix.
type ArtifactVariant struct {
	OS        string    `json:"os"`
	Release   string    `json:"release"`
	Edition   string    `json:"edition,omitempty"`
	Name      string    `json:"name,omitempty"`       // display name when the edition has one (vom machines)
	RelatedOS []string  `json:"related_os,omitempty"` // fork/rename/descendant lineage
	Arch      string    `json:"arch"`
	Available bool      `json:"available"`
	Reason    string    `json:"reason,omitempty"` // why unavailable — actionable text
	URL       string    `json:"url,omitempty"`
	Integrity Integrity `json:"integrity"`
	Tags      []string  `json:"tags,omitempty"`   // closed-vocabulary ids (facets)
	Detail    any       `json:"detail,omitempty"` // per-edition museum/curator metadata (vom)
}

// editionsFor returns the effective edition list for a release —
// release_editions overrides the entry-level Editions (Void's
// enterprise editions exist only for 20250401+). Scrape entries with
// no declared editions fall back to embeddedEditions — edition sets
// baked into the binary (vom's 395 machine slugs) so the gate stays
// offline; live-scraped sets (blackarch) never belong here.
func editionsFor(e *Entry, release string) []string {
	if eds := e.ReleaseEditions[release]; len(eds) > 0 {
		return eds
	}
	if len(e.Editions) > 0 {
		return e.Editions
	}
	return embeddedEditions(e.OS)
}

// editionValidFor reports whether edition is a member of the
// effective edition set for release.
func editionValidFor(e *Entry, release, edition string) bool {
	return slices.Contains(editionsFor(e, release), edition)
}

// resolveRelease maps the "latest" alias onto the first declared
// release — the same convention quickget-cli's resolveLatest applies
// (when "latest" is itself a declared release name it stays literal;
// entries with an empty release list keep it for the live resolver).
func resolveRelease(e *Entry, release string) string {
	if release != "latest" || len(e.Releases) == 0 ||
		slices.Contains(e.Releases, "latest") {
		return release
	}
	return e.Releases[0]
}

// VariantStatus validates the release × edition × arch combination
// against the declared catalog contract — no network. Reason is the
// actionable explanation an incompatible UI row can display.
func VariantStatus(e *Entry, release, edition, arch string) (bool, string) {
	release = resolveRelease(e, release)
	if len(e.Releases) > 0 && !slices.Contains(e.Releases, release) {
		return false, "release " + release + " is not published for " + e.OS
	}
	eds := editionsFor(e, release)
	if len(eds) > 0 {
		if edition == "" {
			return false, "edition required (valid: " + joinComma(eds) + ")"
		}
		if !slices.Contains(eds, edition) {
			return false, "edition " + edition + " does not exist for " + e.OS + " " + release
		}
	}
	if !archSupportedFor(e, release, edition, arch) {
		// "not available for <arch>" stays the leading phrase — the
		// SKIP line carries it verbatim and consumers match on it.
		return false, "not available for " + arch + " (" + e.OS + "-" +
			release + editionSuffix(edition) + ")"
	}
	return true, ""
}

// effectiveRelease defaults an empty release to the first declared
// (the newest — the same alias resolveRelease maps for "latest").
// Direct catalog callers (url/check/trust) historically resolved
// with %RELEASE% empty; defaulting keeps them working while the
// gate stays meaningful.
func effectiveRelease(e *Entry, release string) string {
	if release == "" && len(e.Releases) > 0 {
		return resolveRelease(e, "latest")
	}
	return resolveRelease(e, release)
}

// effectiveEdition defaults an empty edition to the first effective
// edition for the release — the same default the legacy url/check
// path applied by leaving %EDITION% unbound (quickget-cli always
// sends an explicit edition; direct catalog callers rely on this).
func effectiveEdition(e *Entry, release, edition string) string {
	if edition == "" {
		if eds := editionsFor(e, resolveRelease(e, release)); len(eds) > 0 {
			return eds[0]
		}
	}
	return edition
}

// Variant builds the full cell: availability first (validation-only,
// no network); when available it resolves through the same path cmdURL
// uses and attaches the typed integrity state. resolverErr is returned
// separately so a parse/network failure is never confused with "no
// digest" (the old sha="" ambiguity).
func Variant(e *Entry, release, edition, arch string) (ArtifactVariant, error) {
	// Gate/report on the effective release ("latest"→first declared)
	// but RESOLVE with the requested one — resolvers treat "latest"
	// as a live token (nixos-latest/, /latest/ indexes), not an
	// alias of releases[0]. Same split as requested-vs-effective
	// edition in cmdURL/probeCheck.
	effRel := effectiveRelease(e, release)
	edition = effectiveEdition(e, effRel, edition)
	v := ArtifactVariant{OS: e.OS, Release: effRel, Edition: edition,
		Name: editionName(e, edition), RelatedOS: relatedOSFor(e, edition),
		Arch: arch}
	if ok, reason := VariantStatus(e, effRel, edition, arch); !ok {
		v.Reason = reason
		return v, nil
	}
	v.Available = true
	if !e.Scrape && e.URL == "" {
		return v, nil // nothing to resolve (macos/windows flows)
	}
	r, err := resolveOS(e, release, edition, arch)
	if err != nil {
		return v, err
	}
	v.URL = r.URL
	v.Integrity = r.Integrity
	return v, nil
}

// editionName resolves an edition's display name — museum machines
// carry the human-readable "Plan 9" alongside the slug "plan9-4e".
// Returns "" when the edition has no display name (all static
// editions today).
func editionName(e *Entry, edition string) string {
	if e.OS == "vom" {
		if idx, err := vomIndex(); err == nil {
			if m, ok := idx[edition]; ok {
				return m.Name
			}
		}
	}
	return ""
}

// relatedOSFor resolves the lineage list for one cell — entry-level
// declared related_os normally, per-machine derivation for vom.
func relatedOSFor(e *Entry, edition string) []string {
	if e.OS == "vom" {
		if idx, err := vomIndex(); err == nil {
			if m, ok := idx[edition]; ok {
				return vomRelatedOS(edition, m)
			}
		}
		return nil
	}
	return e.RelatedOS
}

func joinComma(s []string) string {
	out := ""
	for i, v := range s {
		if i > 0 {
			out += ", "
		}
		out += v
	}
	return out
}

func editionSuffix(ed string) string {
	if ed == "" {
		return ""
	}
	return "-" + ed
}

// cmdVariants emits the declared availability matrix for an OS as a
// JSON array — one cell per release × edition × arch combination,
// each carrying the actionable Reason when unavailable. This is the
// structured metadata quickgui filters on ("real availability", not
// arch tags). Validation-only: no network. Usage:
//
//	quickget-catalog variants <os> [release]
//
// Scrape-resolved OSes with an empty declared Releases list emit an
// empty matrix for "all releases" — pass an explicit release to
// enumerate editions/arches for it.
func cmdVariants(cat *Catalog, args []string) int {
	e := find(cat, args[1])
	if e == nil {
		fmt.Println("[]")
		return 1
	}
	releases := e.Releases
	if len(args) > 2 && args[2] != "" {
		releases = []string{resolveRelease(e, args[2])}
	}
	if len(releases) == 0 {
		fmt.Println("[]")
		return 0
	}
	arches := e.Arch
	if len(arches) == 0 {
		arches = []string{"amd64"}
	}
	variants := []ArtifactVariant{}
	for _, rel := range releases {
		eds := editionsFor(e, rel)
		if len(eds) == 0 {
			eds = []string{""}
		}
		for _, ed := range eds {
			for _, arch := range arches {
				v := ArtifactVariant{OS: e.OS, Release: rel,
					Edition: ed, Name: editionName(e, ed),
					RelatedOS: relatedOSFor(e, ed), Arch: arch}
				if e.OS == "vom" {
					v.Detail = vomMachineDetail(ed)
				}
				ok, reason := VariantStatus(e, rel, ed, arch)
				v.Available, v.Reason = ok, reason
				if tags := artifactTags(e, rel, ed); len(tags) > 0 {
					// Tags ride along so a consumer can filter by
					// facet without a second call.
					v.Tags = tags
				}
				variants = append(variants, v)
			}
		}
	}
	b, _ := json.Marshal(variants)
	fmt.Println(string(b))
	return 0
}
