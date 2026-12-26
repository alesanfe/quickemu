// scrape_misc.go — batch-3 one-off resolvers (case tables, checksum
// manifests, session pages) that don't fit the index/mirror/api
// families; each mirrors its get_<os> case block 1:1.
package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// miscResolvers maps OS name → one-off resolver; the bodies are the
// original scrapeMisc switch cases, verbatim.
// osResolver resolves an OS download (isoURL, checksumURL-or-file)
// for a release/edition/arch tuple — the shared contract of every
// scrape_*Resolvers map.
type osResolver func(release, edition, arch string) (string, string, error)

var miscResolvers = map[string]osResolver{
	"bazzite": func(release, edition, arch string) (string, string, error) {
		// get_bazzite: edition→iso map (names aren't prefix-consistent:
		// plasma loses its suffix, deck-* keeps only -deck).
		iso := map[string]string{
			"gnome":       "bazzite-gnome-stable-amd64.iso",
			"plasma":      "bazzite-stable-amd64.iso",
			"deck-gnome":  "bazzite-deck-gnome-stable-amd64.iso",
			"deck-plasma": "bazzite-deck-stable-amd64.iso",
		}[edition]
		if iso == "" {
			return "", "", nil
		}
		u := "https://download.bazzite.gg/" + iso
		sha := ""
		if b, err := fetchString(u + "-CHECKSUM"); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return u, sha, nil
	},
	"bodhi": func(release, edition, arch string) (string, string, error) {
		// get_bodhi: standard has no edition suffix; every other edition
		// appends -<edition> before .iso.
		iso := fmt.Sprintf("bodhi-%s-64.iso", release)
		if edition != "standard" && edition != "" {
			iso = fmt.Sprintf("bodhi-%s-64-%s.iso", release, edition)
		}
		// downloads.sourceforge.net serves the payload directly —
		// sourceforge.net/projects/.../files/... returns an HTML
		// interstitial to non-browser clients.
		u := fmt.Sprintf("https://downloads.sourceforge.net/project/bodhilinux/%s/%s", release, iso)
		sha := ""
		if b, err := fetchString(u + ".sha256"); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return u, sha, nil
	},
	"gnomeos": func(release, edition, arch string) (string, string, error) {
		// get_gnomeos: nightly/3x live under a different host+name and
		// 46.0 drops the minor; the final URL comes from web_redirect.
		iso := fmt.Sprintf("gnome_os_installer_%s.iso", release)
		u := "https://download.gnome.org/gnomeos/" + release
		switch {
		case release == "nightly":
			iso, u = "gnome_os_installer.iso", "https://os.gnome.org/download/latest"
		case release == "46.0":
			iso = "gnome_os_installer_46.iso"
		case strings.HasPrefix(release, "3"):
			iso = "gnome_os_installer.iso"
		}
		fin, err := finalURL(u + "/" + iso)
		if err != nil {
			return "", "", err
		}
		// finalURL follows redirects but never fails on HTTP status —
		// verify the ISO exists; 50.0 renamed the artifact to
		// gnome_os_<ver>-x86_64.iso.
		if alt := fmt.Sprintf("gnome_os_%s-x86_64.iso", release); !webCheck(fin) && webCheck(u+"/"+alt) {
			fin, err = finalURL(u + "/" + alt)
			if err != nil {
				return "", "", err
			}
		}
		return fin, "", nil
	},
	"mxlinux": func(release, edition, arch string) (string, string, error) {
		// get_mxlinux: edition→iso map with mixed case (Fluxbox is
		// lowercase in the filename).
		iso := map[string]string{
			"Xfce":    fmt.Sprintf("MX-%s_Xfce_x64.iso", release),
			"KDE":     fmt.Sprintf("MX-%s_KDE_x64.iso", release),
			"Fluxbox": fmt.Sprintf("MX-%s_fluxbox_x64.iso", release),
		}[edition]
		if iso == "" {
			return "", "", nil
		}
		u := fmt.Sprintf("https://sourceforge.net/projects/mx-linux/files/Final/%s/%s", edition, iso)
		sha := ""
		if b, err := fetchString(u + ".sha256"); err == nil {
			// sourceforge answers hash probes with interstitial HTML
			// often enough that f[0] can be the literal '<!doctype' —
			// a non-hex 'digest' vacates checksum verification and
			// poisons downstream consumers (probe-verified 25.4).
			if f := strings.Fields(b); len(f) > 0 && hexRe.MatchString(f[0]) {
				sha = strings.ToLower(f[0])
			}
		}
		return u, sha, nil
	},
	"peppermint": func(release, edition, arch string) (string, string, error) {
		// isos/ now ships only XFCE spins renamed to
		// peppermint_<base>-amd64.iso with .sha512/.sig sidecars;
		// the Gnome_FlashBack dir is gone upstream.
		var iso string
		switch edition {
		case "devuan-xfce":
			iso = "peppermint_devuan-amd64.iso"
		case "debian-xfce":
			iso = "peppermint_debian-amd64.iso"
		default:
			return "", "", nil
		}
		u := "https://sourceforge.net/projects/peppermintos/files/isos/XFCE/" + iso
		sha := ""
		if b, err := fetchString(u + ".sha512"); err == nil {
			recordSumSource(u + ".sha512")
			sha = sumForISO(b, iso)
		}
		return u, sha, nil
	},
	"freedos": func(release, edition, arch string) (string, string, error) {
		// get_freedos: per-release url/iso table; 1.3/1.4 hashes live in
		// verify.txt's sha256sum section (grep -A8 sha256sum | grep ISO).
		base := "https://www.ibiblio.org/pub/micro/pc-stuff/freedos/files/distributions/" + release
		var u, iso, hashFile string
		switch release {
		case "1.2":
			u, iso, hashFile = base+"/official", "FD12CD.iso", base+"/official/FD12.sha"
		case "1.3":
			u, iso, hashFile = base+"/official", "FD13-LiveCD.zip", base+"/official/verify.txt"
		case "1.4":
			u, iso, hashFile = base, "FD14-LiveCD.zip", base+"/verify.txt"
		default:
			return "", "", nil
		}
		sha := ""
		if b, err := fetchString(hashFile); err == nil {
			recordSumSource(hashFile)
			if release == "1.2" {
				sha = sumForISO(b, iso)
			} else {
				// Only lines under a "sha256sum" header count.
				in256 := false
				left := 0
				for _, l := range strings.Split(b, "\n") {
					if strings.Contains(l, "sha256sum") {
						in256, left = true, 8
						continue
					}
					if in256 && left > 0 {
						left--
						if strings.Contains(l, iso) {
							if f := strings.Fields(l); len(f) > 0 {
								sha = f[0]
							}
							break
						}
					}
				}
			}
		}
		return u + "/" + iso, sha, nil
	},
	"tinycore": func(release, edition, _ string) (string, string, error) {
		// get_tinycore: arch derives from the EDITION (*Pure* → x86_64,
		// else x86) — not the guest arch; ISO is <ed>-<rel>.0.iso.
		arch := "x86"
		if strings.Contains(edition, "Pure") {
			arch = "x86_64"
		}
		iso := fmt.Sprintf("%s-%s.0.iso", edition, release)
		u := fmt.Sprintf("http://www.tinycorelinux.net/%s.x/%s/release", release, arch)
		sha := ""
		if b, err := fetchString(u + "/" + iso + ".md5.txt"); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return u + "/" + iso, sha, nil
	},
	"garuda": func(release, edition, arch string) (string, string, error) {
		// get_garuda: <edition>/latest.iso + sidecar .sha256 (hash-first).
		base := "https://iso.builds.garudalinux.org/iso/latest/garuda"
		iso := edition + "/latest.iso"
		sha := ""
		if b, err := fetchString(base + "/" + iso + ".sha256"); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return base + "/" + iso, sha, nil
	},
	"kdeneon": func(release, edition, arch string) (string, string, error) {
		// Neon renamed artifacts: current/ ships
		// neon-<channel>-<variant>-current.iso plus a .sha256sum
		// sidecar ("hash dated-iso" line; -current is the stable
		// alias of the dated build). Edition→variant is not
		// identity: bigscreen→big, desktop→desk.
		variant := map[string]string{
			"bigscreen": "big", "desktop": "desk", "dev": "dev",
			"ko": "ko", "mobile": "mobile",
		}[edition]
		if variant == "" {
			return "", "", nil
		}
		stem := fmt.Sprintf("neon-%s-%s-current", release, variant)
		base := fmt.Sprintf("https://files.kde.org/neon/images/%s/%s/current", edition, release)
		sha := ""
		if b, err := fetchString(base + "/" + stem + ".sha256sum"); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return base + "/" + stem + ".iso", sha, nil
	},
	"pclinuxos": func(release, edition, arch string) (string, string, error) {
		// get_pclinuxos: newest pclinuxos64-<ed>-<ver>.iso in the index;
		// hash is the first 32 chars of <iso>.md5sum.
		base := "https://ftp.fau.de/pclinuxos/iso"
		u, _, err := indexISO(base+"/", `(?i)pclinuxos64-`+regexp.QuoteMeta(edition)+`-[0-9.]+\.iso`)
		if err != nil || u == "" {
			return "", "", nil // Bash echoes " " when no ISO matches.
		}
		sha := ""
		if b, err := fetchString(u + ".md5sum"); err == nil && len(b) >= 32 {
			sha = b[:32]
		}
		return u, sha, nil
	},
	"redoxos": func(release, edition, arch string) (string, string, error) {
		// get_redoxos: SHA256SUM grep livedisk tail -1 → f1 hash,
		// redox_*_livedisk.iso[.zst] token is the ISO name. 0.9.0+
		// ships .iso.zst but ≤0.8.0 publishes plain .iso — requiring
		// the .zst suffix resolved 0.8.0 to the bare directory URL,
		// which --check then certified as PASS (VISTA-044 B-2).
		base := "https://static.redox-os.org/releases/" + release + "/x86_64"
		if _, err := fetchString(base + "/SHA256SUM"); err != nil {
			// 0.7.x predates the per-arch dirs — its artifacts sit at
			// releases/<rel>/ directly.
			alt := "https://static.redox-os.org/releases/" + release
			if _, aerr := fetchString(alt + "/SHA256SUM"); aerr == nil {
				base = alt
			} else if dir, derr := latestDir("https://static.redox-os.org/releases/", `[0-9]+(?:\.[0-9]+)+`); derr == nil {
				// "latest" has no upstream symlink and stale release
				// names 404 — fall back to the newest numeric dir.
				base = dir + "/x86_64"
			}
		}
		iso, sha := "", ""
		livedisk := func(s string) bool {
			s = strings.TrimSpace(s)
			s = strings.TrimSuffix(s, ".zst")
			s = strings.TrimSuffix(s, ".gz")
			return strings.HasSuffix(s, "livedisk.iso")
		}
		if b, err := fetchString(base + "/SHA256SUM"); err == nil {
			var last string
			for _, l := range strings.Split(b, "\n") {
				if strings.Contains(l, "redox_"+edition+"_") && livedisk(l) {
					last = l
				}
			}
			// ≤0.7.x predates per-edition artifacts — its livedisk is a
			// bare redox_<date>_<rev>_livedisk.iso.gz with no edition
			// token, so fall back to the unscoped match.
			if last == "" {
				for _, l := range strings.Split(b, "\n") {
					if livedisk(l) {
						last = l
					}
				}
			}
			if last != "" {
				f := strings.Fields(last)
				sha = f[0]
				for _, t := range f {
					// SHA256SUM marks binary entries `*name` — the
					// token carries the marker, strip it before the
					// redox_ prefix check and the URL join.
					name := strings.TrimPrefix(t, "*")
					if strings.HasPrefix(name, "redox_") && livedisk(name) {
						iso = name
					}
				}
			}
		}
		// Never emit the directory itself: an unresolved artifact must
		// fail loudly, not hand quickget an HTML listing to "download".
		if iso == "" {
			return "", "", fmt.Errorf("redoxos: no livedisk iso for %s/%s", release, edition)
		}
		return base + "/" + iso, sha, nil
	},
	"slax": func(release, edition, arch string) (string, string, error) {
		// get_slax: edition picks the Slax-1x.x dir; md5.txt 64bit-
		// rows give iso (f3) + md5 (f1), tail -1 each.
		dir := map[string]string{
			"debian":    "https://ftp.fi.muni.cz/pub/linux/slax/Slax-12.x",
			"slackware": "https://ftp.fi.muni.cz/pub/linux/slax/Slax-15.x",
		}[edition]
		if dir == "" {
			return "", "", nil
		}
		iso, sha := "", ""
		if b, err := fetchString(dir + "/md5.txt"); err == nil {
			for _, l := range strings.Split(b, "\n") {
				if !strings.Contains(l, "64bit-") {
					continue
				}
				if f := strings.Fields(l); len(f) >= 2 {
					sha, iso = f[0], f[len(f)-1]
				}
			}
		}
		if iso == "" {
			return "", "", fmt.Errorf("slax: no 64bit iso in md5.txt for %s", edition)
		}
		return dir + "/" + iso, sha, nil
	},
	"freenas": func(release, edition, arch string) (string, string, error) {
		// get_freenas: download.freenas.org keeps each 11.x line under
		// <rel>/STABLE/latest/x64/ — the ISO name carries the -U<n>
		// suffix of whatever release latest points at, so it must be
		// scraped; a .sha256 sidecar ships the digest.
		u := "https://download.freenas.org/" + release + "/STABLE/latest/x64/"
		return indexISOsum(u, `FreeNAS-[^"<>? ]+\.iso`, ".sha256")
	},
	"kdelinux": func(release, edition, arch string) (string, string, error) {
		// get_kdelinux: files.kde.org now redirects to a JS bucket
		// browser on kde-linux-images.s3.kde.org — ISOs moved under
		// the testing/ prefix as kde-linux_<12digit>.iso; the bucket
		// REST listing (?list-type=2&prefix=) serves the index and
		// testing/SHA256SUMS carries `hash  file` rows.
		base := "https://kde-linux-images.s3.kde.org"
		body, err := fetchString(base + "/?list-type=2&prefix=testing/kde-linux_&max-keys=500")
		if err != nil {
			return "", "", err
		}
		iso := latestMatch(body, `kde-linux_[0-9]{12}\.iso`)
		if iso == "" {
			return "", "", nil
		}
		sha := ""
		if b, err := fetchString(base + "/testing/SHA256SUMS"); err == nil {
			recordSumSource(base + "/testing/SHA256SUMS")
			sha = sumForISO(b, iso)
		}
		return base + "/testing/" + iso, sha, nil
	},
	"kali": func(release, edition, arch string) (string, string, error) {
		// get_kali: edition picks the installer suffix; newest
		// kali-linux-*-installer-<suffix> in the M-sorted index;
		// SHA256SUMS minus torrents, hash-first field.
		suffix := SpellArch("debian", arch) + ".iso"
		switch edition {
		case "purple":
			suffix = "purple-amd64.iso"
		case "netinst":
			if arch == "arm64" {
				suffix = "netinst-arm64.iso"
			} else {
				suffix = "netinst-amd64.iso"
			}
		}
		base := "https://cdimage.kali.org/" + release
		// [^"<>] keeps the match inside one quoted attribute — a
		// greedy [^>] would swallow `.iso.torrent" title="…` whole.
		u, _, err := indexISO(base+"/?C=M;O=D", `kali-linux-[^"<>]*-installer-`+regexp.QuoteMeta(suffix))
		if err != nil || u == "" {
			return "", "", nil
		}
		// indexISO joins the sorted-index URL verbatim — the ?C=M;O=D
		// query would end up inside the path and the download would be
		// the HTML index page. Rebuild the clean artifact URL.
		iso := u[strings.LastIndex(u, "/")+1:]
		u = base + "/" + iso
		sha := ""
		if b, err := fetchString(base + "/SHA256SUMS"); err == nil {
			for _, l := range strings.Split(b, "\n") {
				if strings.Contains(l, iso) && !strings.Contains(l, "torrent") {
					if f := strings.Fields(l); len(f) > 0 {
						sha = f[0]
					}
					break
				}
			}
		}
		return u, sha, nil
	},
	"blissos": func(release, edition, arch string) (string, string, error) {
		// get_blissos: newest Bliss-v<rel>-*.iso under the Official
		// Gapps/Generic path in the fosshub RSS feed; no checksum.
		body, err := fetchString("https://sourceforge.net/projects/blissos-x86/rss?path=/")
		if err != nil {
			return "", "", err
		}
		re := regexp.MustCompile(`Official/BlissOS[0-9]+/Gapps/Generic/Bliss-v` + regexp.QuoteMeta(release) + `-[^"<]*\.iso`)
		best := ""
		for _, m := range re.FindAllString(body, -1) {
			if versionLess(best, m) {
				best = m
			}
		}
		return "https://downloads.sourceforge.net/project/blissos-x86/" + best, "", nil
	},
	"nobara": func(release, edition, arch string) (string, string, error) {
		// newest Nobara-<rel>-<ed>-<date>.iso on the download page;
		// images live on the nobara-images host (canonical page is
		// /download.html on www since the 2026 site rework).
		body, err := fetchString("https://www.nobaraproject.org/download.html")
		if err != nil {
			return "", "", err
		}
		re := regexp.MustCompile(`Nobara-` + regexp.QuoteMeta(release) + `-` + regexp.QuoteMeta(edition) + `-[0-9-]+\.iso`)
		best := ""
		for _, m := range re.FindAllString(body, -1) {
			if versionLess(best, m) {
				best = m
			}
		}
		if best == "" {
			return "", "", fmt.Errorf("nobara: no %s %s iso on download page", release, edition)
		}
		u := "https://nobara-images.nobaraproject.org/" + best
		return u, sumAt(u + ".sha256"), nil
	},
	"q4os": func(release, edition, arch string) (string, string, error) {
		// get_q4os: edition picks the suffix; rss grep newest
		// files/stable/q4os-<rel>-<sfx><n>.iso; URL drops "files/".
		sfx := map[string]string{"kde": `x64\.r`, "trinity": `x64-tde\.r`}[edition]
		if sfx == "" {
			return "", "", nil
		}
		body, err := fetchString("https://sourceforge.net/projects/q4os/rss?path=/stable")
		if err != nil {
			return "", "", err
		}
		re := regexp.MustCompile(`files/stable/q4os-` + regexp.QuoteMeta(release) + `-` + sfx + `[0-9]+\.iso`)
		best := ""
		for _, m := range re.FindAllString(body, -1) {
			if versionLess(best, m) {
				best = m
			}
		}
		if best == "" {
			return "", "", fmt.Errorf("q4os: no %s-%s iso in rss", release, edition)
		}
		return "https://downloads.sourceforge.net/project/q4os/" + strings.TrimPrefix(best, "files/"), "", nil
	},
	"android": func(release, edition, arch string) (string, string, error) {
		// get_android: fosshub var settings JSON picks the iso+sha256
		// by name prefix android-<ed>-<rel>; the file itself is located
		// by walking OSDN 5-digit dirs newest-first.
		body, err := fetchString("https://www.fosshub.com/Android-x86-old.html")
		if err != nil {
			return "", "", err
		}
		iso, sha := "", ""
		if i := strings.Index(body, "var settings ="); i >= 0 {
			raw := body[i+len("var settings ="):]
			if j := strings.Index(raw, "</script>"); j >= 0 {
				raw = raw[:j]
			}
			raw = strings.TrimRight(strings.TrimSpace(raw), ";")
			var settings struct {
				Pool struct {
					F []struct {
						N    string `json:"n"`
						Hash struct {
							Sha256 string `json:"sha256"`
						} `json:"hash"`
					} `json:"f"`
				} `json:"pool"`
			}
			if json.Unmarshal([]byte(raw), &settings) == nil {
				want := "android-" + edition + "-" + release
				for _, f := range settings.Pool.F {
					if strings.HasPrefix(f.N, want) && strings.HasSuffix(f.N, ".iso") {
						iso, sha = f.N, f.Hash.Sha256
						break
					}
				}
			}
		}
		base := "https://mirrors.gigenet.com/OSDN/android-x86"
		dir, err := fetchString(base)
		if err != nil {
			return "", "", err
		}
		dirs := regexp.MustCompile(`[0-9]{5}`).FindAllString(dir, -1)
		sortDesc(dirs)
		for _, d := range dirs {
			if idx, err := fetchString(base + "/" + d); err == nil && strings.Contains(idx, iso) {
				return base + "/" + d + "/" + iso, sha, nil
			}
		}
		return base + "/" + iso, sha, nil
	},
	"gentoo": func(release, edition, arch string) (string, string, error) {
		// get_gentoo: the <release>-iso.txt manifest names the ISO,
		// then <ISO>.DIGESTS carries the sha512 (line after the SHA512
		// header, iso-named, skipping the CONTENTS entry).
		// Upstream dir layout is amd64/arm64 (no aarch64 spelling);
		// livegui is amd64-only (catalog edition_arches gates it).
		garch := SpellArch("debian", arch)
		base := "https://mirrors.kernel.org/gentoo/releases/" + garch + "/autobuilds"
		want := "install"
		if edition == "livegui" {
			want = "livegui"
		}
		body, err := fetchString(base + "/" + release + "-iso.txt")
		if err != nil {
			return "", "", err
		}
		iso := ""
		for _, l := range strings.Split(body, "\n") {
			if f := strings.Fields(l); len(f) > 0 && strings.Contains(l, want) {
				iso = f[0]
				break
			}
		}
		if iso == "" {
			return "", "", fmt.Errorf("gentoo: no iso in %s-iso.txt", release)
		}
		sha := ""
		if b, err := fetchString(base + "/" + iso + ".DIGESTS"); err == nil {
			lines := strings.Split(b, "\n")
			for i, l := range lines {
				if !strings.Contains(l, "SHA512") || i+1 >= len(lines) {
					continue
				}
				nx := lines[i+1]
				if strings.Contains(nx, "iso") && !strings.Contains(nx, "CONTENTS") {
					if f := strings.Fields(nx); len(f) > 0 {
						sha = f[0]
						break
					}
				}
			}
		}
		return base + "/" + iso, sha, nil
	},
}

func scrapeMisc(osName, release, edition, arch string) (string, string, error) {
	if fn := miscResolvers[osName]; fn != nil {
		return fn(release, edition, arch)
	}
	return "", "", errScrapeSkip
}
