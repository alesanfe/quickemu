// URL resolution for quickget-catalog: implements the get_<os> contract
// generically. Template-based OSes resolve purely in Go (URL + ISO + live
// checksum fetch); scraper OSes resolve live via scrape().
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// fetchString GETs a URL and returns the body (bounded). Mirrors web_pipe.
// A var so tests can serve fixture pages without network.
var fetchString = func(u string) (string, error) { return fetchStringCached(u) }

// fetchStringCached wraps FetchString with a two-tier cache: an
// in-process memo plus an on-disk copy under
// $XDG_CACHE_HOME/quickget-catalog/fetch/ keyed by url hash with a
// short TTL. Mirror index pages and checksum manifests are the hot
// path for sweeps (`check-json` re-probes every cell); caching them
// absorbs single-mirror outages like the turnkeylinux.org timeouts
// without changing freshness semantics beyond the TTL.
var fetchStringCached = newFetchCache(5 * time.Minute)

// fetchCacheTTL bounds how long a cached body stays authoritative.
func newFetchCache(ttl time.Duration) func(string) (string, error) {
	var mu sync.Mutex
	memo := map[string]string{}
	cacheDir := func() string {
		return filepath.Join(qelib.XDGCache(), "quickget-catalog", "fetch")
	}
	key := func(u string) string {
		sum := sha256.Sum256([]byte(u))
		return filepath.Join(cacheDir(), hex.EncodeToString(sum[:16])+".body")
	}
	return func(u string) (string, error) {
		mu.Lock()
		if body, ok := memo[u]; ok {
			mu.Unlock()
			return body, nil
		}
		mu.Unlock()

		if p := key(u); p != "" {
			if st, err := os.Stat(p); err == nil &&
				time.Since(st.ModTime()) < ttl {
				if b, err := os.ReadFile(p); err == nil {
					mu.Lock()
					memo[u] = string(b)
					mu.Unlock()
					return string(b), nil
				}
			}
		}

		body, err := qelib.FetchString(u, 4<<20)
		if err != nil {
			return "", err
		}
		mu.Lock()
		memo[u] = body
		mu.Unlock()
		if p := key(u); p != "" {
			if err := os.MkdirAll(filepath.Dir(p), 0700); err == nil {
				_ = os.WriteFile(p, []byte(body), 0600)
			}
		}
		return body, nil
	}
}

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

// archProfiles is the declarative spelling registry: each named
// profile maps canonical quickget arches (amd64/arm64) to the
// upstream naming scheme a mirror, API field or file path uses.
// Resolvers call SpellArch; templates consume the same data through
// the %TOKEN% aliases in archSpellings. A missing (profile,arch)
// pair falls back to the canonical name — the catalog gates arch
// support upstream, so a miss means "spell it like the token".
var archProfiles = map[string]map[string]string{
	// qemu/kernel naming (Fedora, Alpine, openSUSE appliances, Void…)
	"qemu": {"amd64": "x86_64", "arm64": "aarch64"},
	// Debian port naming — the canonical token itself (Kali, Gentoo,
	// Kairos, Talos, Ubuntu-touch…)
	"debian": {"amd64": "amd64", "arm64": "arm64"},
	// FreeBSD port directory name
	"port": {"amd64": "amd64", "arm64": "aarch64"},
	// FreeBSD ISO filename segment
	"bsd-iso": {"amd64": "amd64", "arm64": "arm64-aarch64"},
	// NetBSD port directory
	"netbsd": {"amd64": "amd64", "arm64": "evbarm-aarch64"},
	// OpenWrt target / subtarget
	"openwrt-dir": {"amd64": "x86", "arm64": "armsr"},
	"openwrt-sub": {"amd64": "64", "arm64": "armv8"},
	// Flatcar artifact name: live ISO | qemu UEFI image
	// (arm64-usr publishes no iso_image)
	"flatcar-art": {"amd64": "flatcar_production_iso_image.iso", "arm64": "flatcar_production_qemu_uefi_image.img"},
}

// SpellArch returns the upstream spelling of a canonical arch under
// a named profile. Non-canonical inputs (x86_64/aarch64) are
// normalised to amd64/arm64 first so call sites never need their
// own synonyms.
func SpellArch(profile, arch string) string {
	switch arch {
	case "x86_64":
		arch = "amd64"
	case "aarch64":
		arch = "arm64"
	}
	if p, ok := archProfiles[profile]; ok {
		if s, ok := p[arch]; ok {
			return s
		}
	}
	return arch
}

// archSpellings registers every arch-derived template token whose
// upstream name is neither amd64/arm64 (%ARCH%) nor x86_64/aarch64
// (qarch) — each maps onto a profile so template and resolver
// spellings can never diverge. A token with no spelling for the
// requested arch stays literal so template validation surfaces the
// gap instead of a silently wrong URL:
//
//	%TARGETARCH%   FreeBSD port
//	%BSDISOARCH%   FreeBSD ISO filename
//	%NBPORT%       NetBSD port
//	%OWRT_DIR%     OpenWrt target
//	%OWRT_SUB%     OpenWrt subtarget
//	%FLATCAR_ART%  Flatcar artifact basename
var archSpellings = map[string]map[string]string{
	"%TARGETARCH%":  archProfiles["port"],
	"%BSDISOARCH%":  archProfiles["bsd-iso"],
	"%NBPORT%":      archProfiles["netbsd"],
	"%OWRT_DIR%":    archProfiles["openwrt-dir"],
	"%OWRT_SUB%":    archProfiles["openwrt-sub"],
	"%FLATCAR_ART%": archProfiles["flatcar-art"],
}

// resolveEntry produces the template entry's resolution natively:
// the artifact URL plus typed integrity whose Source is the resolved
// checksum-source URL ("" when the entry declares none) — the
// provenance trust grading compares artifact and hash origins on.
func resolveEntry(e *Entry, release, edition, arch string) resolution {
	if e.URL == "" {
		return resolution{}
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
		for tok, spelling := range archSpellings {
			if v := spelling[arch]; v != "" {
				s = strings.ReplaceAll(s, tok, v)
			}
		}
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
	signed := false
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
			signed = verifyChecksumSignature(e, body, base, iso, release, edition, sub)
		}
	}
	full := base
	if iso != "" && !strings.HasSuffix(base, "/") {
		full = base + "/" + iso
	} else if iso != "" {
		full = base + iso
	}
	res := resolution{URL: full, Integrity: integrityOf(hash, hashSrc)}
	if signed && res.Integrity.Kind == IntegrityDigest {
		res.Integrity.Kind = IntegritySigned
	}
	return res
}

// verifyChecksumSignature proves the checksum document itself: when
// the entry declares sig_url + sig_kind + sig_key_url (OpenBSD's
// signify scheme), fetch both, verify the signature over the sums
// body — a tampered or spoofed checksum doc no longer counts as
// authentic evidence. Failures degrade to plain digest, never upgrade.
func verifyChecksumSignature(e *Entry, body, base, iso, release, edition string, sub func(string) string) bool {
	if e.SigURL == "" || e.SigKeyURL == "" || e.SigKind != "signify" {
		return false
	}
	sigURL := expandVars(sub(e.SigURL), base, iso, release, edition)
	keyURL := expandVars(sub(e.SigKeyURL), base, iso, release, edition)
	sig, err1 := fetchString(sigURL)
	key, err2 := fetchString(keyURL)
	if err1 != nil || err2 != nil {
		return false
	}
	return qelib.VerifySignify([]byte(body), []byte(sig), []byte(key)) == nil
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

// knownArtifactTags is the CLOSED tag vocabulary v1 — the same ids
// catalog/schema/catalog-entry.schema.json declares as an enum.
// Quickgui validates catalog_tags against this list and drops unknown
// ids, so a tag that is not registered here never reaches the UI.
// Facets (kept in sync with the schema description):
//
//	desktop environment: kde-plasma xfce gnome mate cinnamon lxqt lxde
//	  budgie cosmic sway i3 hyprland openbox fluxbox trinity lumina
//	  pantheon deepin-desktop phosh sugar miracle-wm
//	category: desktop cli-only minimal lightweight security rescue
//	  installer offline-installer network-installer developer mobile
//	  beta (non-stable release — alpha/beta/pre-alpha/rc upstream)
//	designated launcher (museum machines): emulator-qemu emulator-86box
//	  emulator-pcem emulator-bochs emulator-pce emulator-mame emulator-other
//	language: english-only spanish russian
//	arch (transitional — real availability lives on arch/release_arches/
//	  edition_arches; these remain until quickgui filters by the
//	  structured fields): x86 x86_64
//
// Extending the vocabulary is a deliberate act: add the id here AND
// in the schema enum in the same commit.
var knownArtifactTags = map[string]bool{
	"kde-plasma": true, "xfce": true, "gnome": true, "mate": true,
	"cinnamon": true, "lxqt": true, "lxde": true, "budgie": true,
	"cosmic": true, "sway": true, "i3": true, "hyprland": true,
	"openbox": true, "fluxbox": true, "trinity": true, "lumina": true,
	"pantheon": true, "deepin-desktop": true, "phosh": true,
	"sugar": true, "miracle-wm": true,
	"desktop": true, "cli-only": true, "minimal": true,
	"lightweight": true, "security": true, "rescue": true,
	"installer": true, "offline-installer": true,
	"network-installer": true, "developer": true, "mobile": true,
	"beta":          true,
	"emulator-qemu": true, "emulator-86box": true, "emulator-pcem": true,
	"emulator-bochs": true, "emulator-pce": true, "emulator-mame": true,
	"emulator-other": true,
	"english-only":   true, "spanish": true, "russian": true,
	"x86": true, "x86_64": true,
}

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
	if e.OS == "vom" {
		// Per-machine tags derived from the embedded -info metadata
		// when present; otherwise the declared wildcard row applies.
		if tags := vomMachineTags(edition); len(tags) > 0 {
			return tags
		}
	}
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
