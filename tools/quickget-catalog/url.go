// URL resolution for quickget-catalog: implements the get_<os> contract
// generically. Template-based OSes resolve purely in Go (URL + ISO + live
// checksum fetch); scraper OSes resolve live via scrape().
package main

import (
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"regexp"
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
	if e.URL == "" {
		return "", ""
	}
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
		return s
	}
	base := sub(e.URL)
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
	if e.HashURL != "" {
		// %ISO% expands to the resolved ISO filename; ${URL}/${BASE} to
		// the resolved base (hash_url templates dumped with raw vars).
		src := strings.ReplaceAll(sub(e.HashURL), "%ISO%", iso)
		src = expandVars(src, base, iso, release, edition)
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
	return full, hash
}

// artifactISO looks up the metadata.artifacts row matching
// (release,edition) and returns its pinned "iso" filename, if any.
// The artifacts list is optional metadata; absent or malformed rows
// simply yield no override.
func artifactISO(e *Entry, release, edition string) string {
	arts, _ := e.Metadata["artifacts"].([]any)
	for _, a := range arts {
		m, _ := a.(map[string]any)
		if m["release"] == release && m["edition"] == edition {
			if s, _ := m["iso"].(string); s != "" {
				return s
			}
		}
	}
	return ""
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
