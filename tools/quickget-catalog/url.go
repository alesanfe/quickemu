// URL resolution for quickget-catalog: implements the get_<os> contract
// generically. Template-based OSes resolve purely in Go (URL + ISO + live
// checksum fetch); scraper OSes resolve live via scrape().
package main

import (
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"regexp"
	"sort"
	"strings"
)

// fetchString GETs a URL and returns the body (bounded). Mirrors web_pipe.
// A var so tests can serve fixture pages without network.
var fetchString = func(u string) (string, error) { return qelib.FetchString(u, 4<<20) }

// finalURL resolves the last redirect target (web_redirect parity).
var finalURL = qelib.FinalURL

// findLine greps the body for lines matching re and returns the first,
// extracting group `field` (1-indexed) or the whole match when field==0.
// The regex may come from the catalog (hash_re) — an invalid pattern is
// a miss, never a panic.
// hashTok matches a bare checksum token: md5/sha1/sha256/sha512
// lengths (check_hash parity).
var hashTok = regexp.MustCompile(`^([a-fA-F0-9]{32}|[a-fA-F0-9]{40}|[a-fA-F0-9]{64}|[a-fA-F0-9]{128})$`)

// findHash picks the checksum for iso out of a checksum file. Lines
// come in both orders — "hash  name" (Bash `cut -d' ' -f1`) and
// "name  hash" — so match the line containing the ISO name and take
// its hex token. A bare-hash file (no ISO mention anywhere) yields
// its first hex token.
func findHash(body, iso string) string {
	// isoField: the ISO name as a whole token — BSD sums wrap it as
	// "(name)" and GNU adds "*" for binary mode. A substring match
	// would accept "<iso>.xz" rows (Bash's grep -v .xz exclusion).
	isoField := func(f string) bool {
		f = strings.Trim(f, "()*")
		return f == iso
	}
	fallback := ""
	sawISO := false
	for _, line := range strings.Split(body, "\n") {
		var tok string
		isoLine := false
		for _, f := range strings.Fields(line) {
			if hashTok.MatchString(strings.ToLower(f)) {
				if tok == "" {
					tok = f
				}
				continue
			}
			if isoField(f) {
				sawISO = true
				isoLine = true
			}
		}
		if isoLine && tok != "" {
			return tok
		}
		if fallback == "" {
			fallback = tok
		}
	}
	// The ISO name appeared somewhere but never on a hash line → no
	// match (Bash grep returns nothing); the bare-token fallback only
	// covers checksum files that never name the ISO at all.
	if sawISO {
		return ""
	}
	return fallback
}

func findLine(body, re string, field int) string {
	r, err := regexp.Compile(re)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(body, "\n") {
		if m := r.FindStringSubmatch(line); m != nil {
			if field > 0 && len(m) > field {
				return m[field]
			}
			return strings.TrimSpace(m[0])
		}
	}
	return ""
}

// resolveURL produces "URL HASH" the way get_<os> does. Templates use
// %RELEASE%/%EDITION%/%ARCH% placeholders captured at dump time; hash_src
// is the checksum-file URL pattern.
func resolveURL(e *Entry, release, edition, arch string) (string, string) {
	full, hash, _ := resolveURLSrc(e, release, edition, arch)
	return full, hash
}

// resolveURLSrc additionally returns the substituted checksum-source
// URL ("" when the entry declares none) so trust grading can compare
// artifact and hash origins.
func resolveURLSrc(e *Entry, release, edition, arch string) (string, string, string) {
	if e.URL == "" {
		return "", "", ""
	}
	// %EDITION% carries the filename spelling: users pass lowercase
	// (solus budgie → Solus-Budgie-…), so substitute the canonical
	// catalog spelling before templating.
	edition = canonicalEdition(e, release, edition)
	archTok := arch
	if e.QArch {
		// ${QEMU_ARCH} parity: amd64→x86_64, arm64→aarch64.
		switch arch {
		case "amd64":
			archTok = "x86_64"
		case "arm64":
			archTok = "aarch64"
		}
	}
	sub := func(s string) string {
		s = strings.ReplaceAll(s, "%RELEASE%", release)
		s = strings.ReplaceAll(s, "%EDITION%", edition)
		s = strings.ReplaceAll(s, "%ARCH%", archTok)
		// Arch-derived upstream spellings that are neither amd64/arm64
		// (%ARCH%) nor x86_64/aarch64 (qarch):
		//   %TARGETARCH%   FreeBSD port:  amd64 | aarch64
		//   %BSDISOARCH%   FreeBSD ISO:   amd64 | arm64-aarch64
		//   %NBPORT%       NetBSD port:   amd64 | evbarm-aarch64
		//   %OWRT_DIR%     OpenWrt target: x86 | armsr
		//   %OWRT_SUB%     OpenWrt subtarget: 64 | armv8
		//   %FLATCAR_ART%  Flatcar artifact: live ISO | qemu UEFI image
		//                  (arm64-usr publishes no iso_image)
		tgt, bsd, nb, owdir, owsub := "amd64", "amd64", "amd64", "x86", "64"
		fcart := "flatcar_production_iso_image.iso"
		if arch == "arm64" {
			tgt, bsd, nb, owdir, owsub = "aarch64", "arm64-aarch64", "evbarm-aarch64", "armsr", "armv8"
			fcart = "flatcar_production_qemu_uefi_image.img"
		}
		s = strings.ReplaceAll(s, "%TARGETARCH%", tgt)
		s = strings.ReplaceAll(s, "%BSDISOARCH%", bsd)
		s = strings.ReplaceAll(s, "%NBPORT%", nb)
		s = strings.ReplaceAll(s, "%OWRT_DIR%", owdir)
		s = strings.ReplaceAll(s, "%OWRT_SUB%", owsub)
		s = strings.ReplaceAll(s, "%FLATCAR_ART%", fcart)
		return s
	}
	base := expandVars(sub(e.URL), "", "", release, edition)
	iso := ""
	if e.ISO != "" {
		iso = sub(e.ISO)
		// Expand ${RELEASE…}/${ISO…} parameter tokens before the hash
		// lookup — findHash matches lines by the resolved filename, so
		// a raw template silently falls through to the first-hex
		// fallback (e.g. OpenBSD's BOOTIA32.EFI row).
		iso = expandVars(iso, base, iso, release, edition)
	}
	// Per-artifact override: when the (release,edition) artifact pins an
	// "iso" filename it wins over the template — upstreams occasionally
	// rename their scheme for a subset of releases.
	if ov := artifactISO(e, release, edition); ov != "" {
		iso = ov
	}
	hash := ""
	hashSrc := ""
	if e.HashURL != "" {
		// %ISO% expands to the resolved ISO filename; ${URL}/${BASE} to
		// the resolved base (hash_url templates dumped with raw vars).
		src := strings.ReplaceAll(sub(e.HashURL), "%ISO%", iso)
		src = expandVars(src, base, iso, release, edition)
		hashSrc = src
		if body, err := fetchString(src); err == nil {
			if re := e.HashRE; re != "" {
				hash = findLine(body, re, 1)
			} else {
				hash = findHash(body, iso)
			}
		}
	}
	full := base
	if iso != "" && !strings.HasSuffix(base, "/") {
		full = base + "/" + iso
	} else if iso != "" {
		full = base + iso
	}
	return full, hash, hashSrc
}

// canonicalEdition maps a user-supplied edition to the catalog's
// canonical spelling: release_editions/Editions win, then artifact
// rows (their "edition" field is itself a filename token). Unknown
// spellings pass through unchanged so scrape entries keep working.
func canonicalEdition(e *Entry, release, edition string) string {
	if edition == "" {
		return edition
	}
	eds := e.ReleaseEditions[release]
	if len(eds) == 0 {
		eds = e.Editions
	}
	for _, ed := range eds {
		if strings.EqualFold(ed, edition) {
			return ed
		}
	}
	arts, _ := e.Metadata["artifacts"].([]any)
	for _, a := range arts {
		m, _ := a.(map[string]any)
		if ae, _ := m["edition"].(string); strings.EqualFold(ae, edition) {
			return ae
		}
	}
	return edition
}

// artifactISO looks up the metadata.artifacts row matching
// (release,edition) and returns its pinned "iso" filename, if any.
// The artifacts list is optional metadata; absent or malformed rows
// simply yield no override.
func artifactISO(e *Entry, release, edition string) string {
	arts, _ := e.Metadata["artifacts"].([]any)
	for _, a := range arts {
		m, _ := a.(map[string]any)
		ae, _ := m["edition"].(string)
		if m["release"] == release && strings.EqualFold(ae, edition) {
			if s, _ := m["iso"].(string); s != "" {
				return s
			}
		}
	}
	return ""
}

// tagTokenRe bounds catalog_tags values written into generated .conf
// files: tokens stay free of quotes, whitespace and TOML-hostile bytes.
var tagTokenRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// artifactTags collects the taxonomy tag ids declared on the
// metadata.artifacts rows matching (release,edition), deduplicated.
// A row field set to "" acts as a wildcard: static catalogs pin exact
// release+edition rows while scrape-resolved OSes declare edition- or
// OS-level rows that apply to every release. Rows or tag strings that
// do not survive tagTokenRe are dropped — the conf writer treats the
// joined value as already safe.
//
// When no row matches the edition exactly, a second pass matches by
// edition family — the id cut at its first '-' and stripped of a
// trailing "_preinstalled" (Budgie-Atomic→Budgie, cinnamon-openrc→
// cinnamon, Xfce_preinstalled→Xfce) — but only for families whose
// rows all declare the same tags. Families with disagreeing members
// (bazzite deck-*, peppermint devuan-*) stay exact-only so an
// ambiguous query cannot union contradictory tags.
func artifactTags(e *Entry, release, edition string) []string {
	arts, _ := e.Metadata["artifacts"].([]any)
	if tags := artifactRows(arts, release, edition, ""); len(tags) > 0 || edition == "" {
		return tags
	}
	return artifactRows(arts, release, edition, editionFamily(edition))
}

// artifactRows unions the tags of artifact rows matching release and
// edition. fam == "" means exact (case-insensitive) edition match —
// "" row editions are wildcards and always match. fam != "" is the
// family pass: only rows whose own family equals fam and whose family
// is tag-uniform across the entry may match.
func artifactRows(arts []any, release, edition, fam string) []string {
	var tags []string
	seen := map[string]bool{}
	var uniform map[string]bool
	if fam != "" {
		uniform = uniformArtifactFamilies(arts)
	}
	for _, a := range arts {
		m, _ := a.(map[string]any)
		ar, _ := m["release"].(string)
		ae, _ := m["edition"].(string)
		if ar != "" && ar != release {
			continue
		}
		var match bool
		if fam == "" {
			// Edition ids are matched case-insensitively: consumers
			// spell them differently (quickget_data uses MATE/XFCE,
			// the catalog mate/xfce) and the tags are descriptive,
			// not contractual.
			match = ae == "" || strings.EqualFold(ae, edition)
		} else {
			match = ae != "" && uniform[editionFamily(ae)] && editionFamily(ae) == fam
		}
		if !match {
			continue
		}
		raw, _ := m["tags"].([]any)
		for _, t := range raw {
			s, _ := t.(string)
			if tagTokenRe.MatchString(s) && !seen[s] {
				seen[s] = true
				tags = append(tags, s)
			}
		}
	}
	return tags
}

// editionFamily reduces an edition id to its taxonomy family: a
// trailing "_preinstalled" marker is dropped (preinstalled atomic
// images carry the same DE tags as the installer edition) and the id
// is cut at the first '-' so init-system/variant suffixes collapse
// (cinnamon-openrc→cinnamon, Budgie-Atomic→budgie).
func editionFamily(ed string) string {
	ed = strings.TrimSuffix(ed, "_preinstalled")
	if i := strings.IndexByte(ed, '-'); i >= 0 {
		ed = ed[:i]
	}
	return strings.ToLower(ed)
}

// uniformArtifactFamilies marks each edition family whose artifact
// rows all declare the same tag set — only those families may be
// matched by editionFamily fallback.
func uniformArtifactFamilies(arts []any) map[string]bool {
	sig := map[string]string{}
	ok := map[string]bool{}
	for _, a := range arts {
		m, _ := a.(map[string]any)
		ae, _ := m["edition"].(string)
		if ae == "" {
			continue
		}
		fam := editionFamily(ae)
		var ts []string
		if raw, is := m["tags"].([]any); is {
			for _, t := range raw {
				if s, is := t.(string); is && tagTokenRe.MatchString(s) {
					ts = append(ts, s)
				}
			}
		}
		sort.Strings(ts)
		s := strings.Join(ts, ",")
		if prev, seen := sig[fam]; seen {
			if prev != s {
				ok[fam] = false
			}
		} else {
			sig[fam] = s
			ok[fam] = true
		}
	}
	return ok
}

// expandVars resolves the residual ${VAR}/parameter-expansion tokens
// left in dumped templates that map to already-known values (Bash
// forms supported: ${RELEASE#prefix}, ${RELEASE:off:len},
// ${RELEASE//pat/}, ${ISO//old/new}, ${ED_UPPER}, ${VER_MAJ},
// ${VER_MIN}, ${edition}, ${ED}, ${URL}, ${BASE}, ${ISONAME}, ${ISO},
// ${README}).
func expandVars(s, base, iso, release, edition string) string {
	if !strings.Contains(s, "${") {
		return s
	}
	re := regexp.MustCompile(`\$\{([^}]+)\}`)
	return re.ReplaceAllStringFunc(s, func(tok string) string {
		inner := re.FindStringSubmatch(tok)[1]
		if v, ok := varToks(base, iso, release, edition)[inner]; ok {
			return v
		}
		// ${RELEASE#prefix} — strip prefix
		if strings.HasPrefix(inner, "RELEASE#") {
			return strings.TrimPrefix(release, inner[8:])
		}
		// ${RELEASE:off:len} — substring
		if strings.HasPrefix(inner, "RELEASE:") {
			return releaseSub(release, inner[8:])
		}
		// ${NAME//old/new} — replace-all (\ escapes are literal chars)
		if i := strings.Index(inner, "//"); i > 0 {
			name, rest := inner[:i], inner[i+2:]
			old, new_ := rest, ""
			if j := strings.Index(rest, "/"); j >= 0 {
				old, new_ = rest[:j], rest[j+1:]
			}
			old = strings.ReplaceAll(old, `\`, "")
			src := release
			if name == "ISO" {
				src = iso
			}
			return strings.ReplaceAll(src, old, new_)
		}
		return tok
	})
}

// varToks maps ${NAME} tokens to their values for one expansion.
// VER_MIN only exists when the release carries a minor component —
// a single-token release must leave ${VER_MIN} unexpanded.
func varToks(base, iso, release, edition string) map[string]string {
	m := map[string]string{
		"URL": base, "BASE": base, "URLBASE": base,
		"ISO": iso, "ISONAME": iso,
		"edition": edition, "ED": edition,
		"ED_UPPER": strings.ToUpper(edition),
		"README":   "README",
		"VER_MAJ":  strings.SplitN(release, ".", 2)[0],
	}
	if f := strings.SplitN(release, ".", 3); len(f) > 1 {
		m["VER_MIN"] = f[1]
	}
	return m
}

// releaseSub implements ${RELEASE:off[:len]} substring semantics.
func releaseSub(release, spec string) string {
	parts := strings.Split(spec, ":")
	off := 0
	if len(parts) > 0 {
		fmt.Sscanf(parts[0], "%d", &off)
	}
	if off < 0 || off >= len(release) {
		return ""
	}
	if len(parts) > 1 {
		l := 0
		if _, err := fmt.Sscanf(parts[1], "%d", &l); err == nil && l >= 0 {
			if off+l <= len(release) {
				return release[off : off+l]
			}
			return release[off:]
		}
	}
	return release[off:]
}
