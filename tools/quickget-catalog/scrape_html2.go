//lint:file-ignore ST1005 Bash parity error strings keep capitalization/punctuation.

// scrape_html2 — HTML/regex page-scrape resolvers, alphabetical band m–z
// (split of the original scrapeHTML dispatch). Package-private; the
// scrape() chain calls scrapeHTML, which fans out to both bands.
package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// htmlNZResolvers maps OS name → HTML/regex page-scrape resolver; the
// bodies are the original scrapeHTMLNZ switch cases, verbatim.
var htmlNZResolvers = map[string]osResolver{
	"reactos": func(release, edition, arch string) (string, string, error) {
		// get_reactos: sourceforge latest-download redirect, no hash.
		// Named releases resolve their stable bootcd from the versioned
		// files dir — ReactOS-<ver>-iso.zip sits alongside -live.zip and
		// RC build artefacts, so the pattern must end right after "iso".
		if release != "latest" {
			return sfISO("reactos", "ReactOS/"+release,
				`ReactOS-`+regexp.QuoteMeta(release)+`-(x86-iso|iso|i386)\.zip`)
		}
		u, err := finalURL("https://sourceforge.net/projects/reactos/files/latest/download")
		if err != nil {
			return "", "", err
		}
		return u, "", nil
	},
	"maboxlinux": func(release, edition, arch string) (string, string, error) {
		// get_maboxlinux: sourceforge /download redirect, strip ?query.
		u, err := finalURL("https://sourceforge.net/projects/mabox-linux/files/" + release + "/download")
		if err != nil {
			return "", "", err
		}
		return strings.SplitN(u, "?", 2)[0], "", nil
	},
	"maxlinux": func(release, edition, arch string) (string, string, error) {
		// get_maxlinux: MAX-<rel> dir on RedIRIS, first MAX-*.iso; .md5.
		// The mirror renamed MAX-interno → MaX-Linux/MaXdesktop.
		base := "https://ftp.rediris.es/mirror/MaX-Linux/MaXdesktop"
		u := fmt.Sprintf("%s/MAX-%s", base, release)
		body, err := fetchString(u + "/")
		if err != nil {
			return "", "", err
		}
		var iso string
		for _, m := range matchAll(body, `(MAX-[^"<> ]*\.iso)`) {
			if !strings.Contains(m, "md5") {
				iso = m
				break
			}
		}
		if iso == "" {
			return "", "", fmt.Errorf("maxlinux: no iso in MAX-%s", release)
		}
		sha := ""
		if b, err := fetchString(u + "/" + iso + ".md5"); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return u + "/" + iso, sha, nil
	},
	"pentoo": func(release, edition, arch string) (string, string, error) {
		// get_pentoo: upstream moved ISOs out of /isos/ root into
		// per-flavour dirs — latest-iso-symlinks/ carries the stable
		// pentoo-<edition>-daily-<arch>-hardened-latest.iso links and
		// versions.json maps each Daily flavour to its real dir, where
		// the .iso.sha256 sidecar carries the digest (probe 2026-12).
		a := arch
		if a == "" || a == "x86_64" {
			a = "amd64"
		}
		edFile, edName := "", ""
		switch edition {
		case "", "standard":
			// plain Pentoo <arch> hardened — no qualifier
		case "core":
			edFile, edName = "core-", "Core "
		case "full":
			edFile, edName = "full-", "Full "
		default:
			return "", "", fmt.Errorf("pentoo: unknown edition %q", edition)
		}
		isoURL, sha := "", ""
		if vj, err := fetchString("https://www.pentoo.ch/isos/latest-iso-symlinks/versions.json"); err == nil {
			var entries []struct {
				Name string `json:"name"`
				Type string `json:"type"`
				Path string `json:"path"`
			}
			if json.Unmarshal([]byte(vj), &entries) == nil {
				want := "Pentoo " + edName + a + " hardened"
				for _, e := range entries {
					if e.Type != "Daily" || e.Name != want || e.Path == "" {
						continue
					}
					dir := "https://www.pentoo.ch/" + strings.TrimSuffix(e.Path, "/") + "/"
					if b, err := fetchString(dir); err == nil {
						if iso := latestMatch(b, fmt.Sprintf(`pentoo-%s%s-hardened-[^"<> ]*\.iso`, edFile, a)); iso != "" {
							isoURL = dir + iso
							if s, err := fetchString(dir + iso + ".sha256"); err == nil {
								for _, ln := range strings.Split(s, "\n") {
									if f := strings.Fields(ln); len(f) > 0 && len(f[0]) == 64 {
										sha = f[0]
										break
									}
								}
							}
						}
					}
					break
				}
			}
		}
		if isoURL == "" {
			// Digest-less fallback: the stable symlink still resolves.
			body, err := fetchString("https://www.pentoo.ch/isos/latest-iso-symlinks/")
			if err != nil {
				return "", "", err
			}
			link := fmt.Sprintf("pentoo-%sdaily-%s-hardened-latest.iso", edFile, a)
			if !strings.Contains(body, link) {
				return "", "", fmt.Errorf("pentoo: no %s %s iso", edition, a)
			}
			isoURL = "https://www.pentoo.ch/isos/latest-iso-symlinks/" + link
		}
		return isoURL, sha, nil
	},
	"tsurugi": func(release, edition, arch string) (string, string, error) {
		// get_tsurugi: the public mirrors (nluug/gandi/ovh) stub out
		// the LAB dir listing with a "mirror sync OK" page — but
		// archive.org keeps an item per release whose metadata API
		// carries per-file sha1/md5 digests.
		item := "tsurugi_linux_" + release
		// The pinned release's item may not exist upstream (releases
		// lag the catalog); fall back to the newest tsurugi_linux_*
		// item on archive.org.
		if b, err := fetchString("https://archive.org/metadata/" + item); err != nil || !strings.Contains(b, item+".iso") {
			if q, err2 := fetchString("https://archive.org/advancedsearch.php?q=identifier%3Atsurugi_linux_*&fl%5B%5D=identifier&rows=50&output=json"); err2 == nil {
				best := ""
				for _, id := range matchAll(q, `"(tsurugi_linux_[0-9.]+)"`) {
					if best == "" || versionLess(best[13:], id[13:]) {
						best = id
					}
				}
				if best != "" {
					item = best
				}
			}
		}
		sha := ""
		if b, err := fetchString("https://archive.org/metadata/" + item); err == nil {
			recordSumSource("https://archive.org/metadata/" + item)
			if m := regexp.MustCompile(`"name": ?"` + regexp.QuoteMeta(item) + `\.iso"[^}]*?"sha1": ?"([0-9a-f]+)"`).FindStringSubmatch(b); len(m) > 1 {
				sha = m[1]
			}
		}
		return "https://archive.org/download/" + item + "/" + item + ".iso", sha, nil
	},
	"tuxedo-os": func(release, edition, arch string) (string, string, error) {
		// get_tuxedo-os: current.iso link on homepage → checksums/<iso>.sha256.
		body, err := fetchString("https://os.tuxedocomputers.com/")
		if err != nil {
			return "", "", err
		}
		iso := ""
		for _, m := range matchAll(body, `["'=]([^"'=]*current\.iso)"`) {
			iso = m
			break
		}
		if iso == "" {
			iso = findLine(body, `(TUXEDO-OS-[^"'=]*current\.iso)`, 1)
		}
		if iso == "" {
			return "", "", fmt.Errorf("tuxedo-os: no current.iso link")
		}
		sha := ""
		if b, err := fetchString("https://os.tuxedocomputers.com/checksums/" + iso + ".sha256"); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return "https://os.tuxedocomputers.com/" + iso, sha, nil
	},
	"vitalinux": func(release, edition, arch string) (string, string, error) {
		// get_vitalinux: educa.aragon.es index, vitalinux-<rel>*desktop-amd64.iso + .md5.
		u := "https://mirror.vitalinux.educa.aragon.es/isos"
		body, err := fetchString(u + "/")
		if err != nil {
			return "", "", err
		}
		iso := latestMatch(body, fmt.Sprintf(`vitalinux-%s[^"<> ]*desktop-amd64\.iso`, regexp.QuoteMeta(release)))
		if iso == "" {
			iso = "vitalinux-3.5-2026.05.12-desktop-amd64.iso"
		}
		sha := ""
		if b, err := fetchString(u + "/" + iso + ".md5"); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return u + "/" + iso, sha, nil
	},
	"siduction": func(release, edition, arch string) (string, string, error) {
		// get_siduction: folder name from princeton index, then parse the
		// dotsrc dir for version/date; hash from <iso>.md5.
		body, err := fetchString("https://mirror.math.princeton.edu/pub/siduction/iso/")
		if err != nil {
			return "", "", err
		}
		name := findLine(body, `folder" href="([^"]*)/"`, 1)
		if name == "" {
			name = findLine(body, `>([^<>/]+)/</a>`, 1)
		}
		u := fmt.Sprintf("https://mirrors.dotsrc.org/siduction/iso/%s/%s", name, edition)
		page, err := fetchString(u)
		if err != nil {
			return "", "", err
		}
		// Upstream renamed hash sidecars .iso.md5 → .iso.sha256 +
		// .manifest — reconstructing the filename from the md5 line
		// left version/date empty. The .iso href itself already
		// carries version/codename/edition/date: use it verbatim.
		iso := findLine(page, `siduction-[^"<>\s]+\.iso`, 0)
		if iso == "" {
			return "", "", fmt.Errorf("no siduction iso in %s", u)
		}
		sha := ""
		for _, suf := range []string{".sha256", ".md5"} {
			if b, err := fetchString(u + "/" + iso + suf); err == nil {
				if f := strings.Fields(b); len(f) > 0 {
					sha = f[0]
					break
				}
			}
		}
		return u + "/" + iso, sha, nil
	},
	"nitrux": func(release, edition, arch string) (string, string, error) {
		// get_nitrux: sourceforge RSS, latest .iso filename; .md5sum hash.
		body, err := fetchString("https://sourceforge.net/projects/nitruxos/rss?path=/Release/ISO")
		if err != nil {
			return "", "", err
		}
		iso := findLine(body, `/Release/ISO/([^\]<]*\.iso)`, 1)
		if iso == "" {
			return "", "", fmt.Errorf("nitrux: no iso in rss")
		}
		base := "https://sourceforge.net/projects/nitruxos/files/Release"
		sha := ""
		if b, err := fetchString(base + "/MD5/" + iso + ".md5sum"); err == nil {
			for _, l := range strings.Split(b, "\n") {
				if strings.Contains(l, iso) {
					if f := strings.Fields(l); len(f) > 0 {
						sha = f[0]
					}
					break
				}
			}
		}
		return base + "/ISO/" + iso, sha, nil
	},
	"nyarch": func(release, edition, arch string) (string, string, error) {
		// get_nyarch: nv-* prefix → Nv-; kde→KDE else Gnome.
		prefix, ed := "", edition
		if strings.HasPrefix(edition, "nv-") {
			prefix, ed = "Nv-", strings.TrimPrefix(edition, "nv-")
		}
		if ed == "kde" {
			ed = "KDE"
		} else {
			ed = "Gnome"
		}
		iso := fmt.Sprintf("Nyarch-%s%s-%s.iso", prefix, ed, release)
		return fmt.Sprintf("https://sourceforge.net/projects/nyarchlinux/files/%s/download", iso), "", nil
	},
	"openmandriva": func(release, edition, arch string) (string, string, error) {
		// get_openmandriva: edition→suffix; RSS feed, last -<suffix>.x86_64.iso;
		// %28/%29 unescape; hash from downloads.sf.net .sha256sum.
		suffix := map[string]string{
			"plasma": "plasma6x11", "plasma-wayland": "plasma6wayland",
			"gnome": "gnome3", "lxqt": "lxqt",
		}[edition]
		body, err := fetchString("https://sourceforge.net/projects/openmandriva/rss?path=/release/ROME")
		if err != nil {
			return "", "", err
		}
		var iso string
		for _, m := range matchAll(body, fmt.Sprintf(`(files/release/ROME/[^"<]*-%s\.x86_64\.iso)`, suffix)) {
			iso = m // sort -V | tail -1 → last match
		}
		if iso == "" {
			return "", "", fmt.Errorf("openmandriva: no %s iso", edition)
		}
		iso = strings.TrimPrefix(strings.NewReplacer("%28", "(", "%29", ")").Replace(iso), "files/")
		sha := ""
		if b, err := fetchString("https://downloads.sourceforge.net/project/openmandriva/" + iso + ".sha256sum"); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return "https://downloads.sourceforge.net/project/openmandriva/" + iso, sha, nil
	},
	"opensuse": func(release, edition, arch string) (string, string, error) {
		// get_opensuse: release→product URL/iso map; hash = .sha256 line 4.
		// arm64: Leap media names switch x86_64→aarch64 in the same
		// distribution/leap dirs; tumbleweed-family ISOs move under
		// ports/aarch64 (Aeon ships no aarch64 build).
		qarch := SpellArch("qemu", arch)
		var u, iso string
		switch release {
		case "tumbleweed":
			u = "https://download.opensuse.org/tumbleweed/iso"
			if arch == "arm64" {
				u = "https://download.opensuse.org/ports/aarch64/tumbleweed/iso"
			}
			iso = "openSUSE-Tumbleweed-DVD-" + qarch + "-Current.iso"
		case "microos":
			u = "https://download.opensuse.org/tumbleweed/iso"
			if arch == "arm64" {
				u = "https://download.opensuse.org/ports/aarch64/tumbleweed/iso"
			}
			iso = "openSUSE-MicroOS-DVD-" + qarch + "-Current.iso"
		case "aeon":
			// Aeon moved to a raw.xz appliance image and is covered by
			// the dedicated opensuse-aeon OS entry — the old
			// opensuse-aeon*.iso installers no longer exist upstream.
			return "", "", fmt.Errorf("opensuse: aeon is opensuse-aeon (raw appliance image)")
		case "15.0", "15.1":
			u = "https://download.opensuse.org/distribution/leap/" + release + "/iso"
			iso = fmt.Sprintf("openSUSE-Leap-%s-DVD-%s.iso", release, qarch)
		case "16.0":
			u = "https://download.opensuse.org/distribution/leap/" + release + "/offline"
			iso = fmt.Sprintf("Leap-%s-offline-installer-%s.install.iso", release, qarch)
		default:
			u = "https://download.opensuse.org/distribution/leap/" + release + "/iso"
			iso = fmt.Sprintf("openSUSE-Leap-%s-DVD-%s-Current.iso", release, qarch)
		}
		sha := ""
		if b, err := fetchString(u + "/" + iso + ".sha256"); err == nil {
			lines := strings.Split(b, "\n")
			if len(lines) >= 4 {
				if f := strings.Fields(lines[3]); len(f) > 0 {
					sha = f[0]
				}
			}
		}
		return u + "/" + iso, sha, nil
	},
	"os2warp": func(release, edition, arch string) (string, string, error) {
		// get_os2warp: archive.org per-release ISO map, warp4 default.
		switch release {
		case "3":
			return "https://archive.org/download/ibm-os2-warp-3.0-connect-max-german/CDINST/OS2_Warp3_Connect_Max_de_CD_ROM.iso", "", nil
		case "2.1":
			return "https://archive.org/download/ibm-os2-2.1-german/CD-Inst/OS2_CD_ROM.iso", "", nil
		case "2.0":
			return "https://archive.org/download/ibm-os2-2.0-max-cd-german/OS2Reg20Max/CDINST/OS2_CD_ROM_20_Max.iso", "", nil
		}
		return "https://archive.org/download/IBMOS2Warp4Collection/OS2WARP4-EN.iso", "", nil
	},
	"recreomatic": func(release, edition, arch string) (string, string, error) {
		// get_recreomatic: fixed archive.org ISO.
		return "https://archive.org/download/guadalinex-v9-32B/recreomatic.iso", "", nil
	},
	"pardus": func(release, edition, arch string) (string, string, error) {
		// get_pardus: ED_UPPER edition in iso; no hash.
		iso := fmt.Sprintf("Pardus-%s-%s-latest-amd64.iso", release, strings.ToUpper(edition))
		return "https://indir.pardus.org.tr/ISO/Parduslatest/" + iso, "", nil
	},
	"pureos": func(release, edition, arch string) (string, string, error) {
		// get_pureos: storage.puri.sm layout — the download page links
		// /pureos/images/<codename>/<YYYY.MM>/<edition>/pureos-<rel>-<ed>-live-<yyyymmdd>_amd64.iso
		// with a .checksums_sha256.txt sidecar per ISO.
		body, err := fetchString("https://www.pureos.net/download/")
		if err != nil {
			return "", "", err
		}
		ed := strings.ToLower(edition)
		var isoURL string
		for _, m := range matchAll(body, `(https://storage\.puri\.sm/[^"'<>\s]+\.iso)`) {
			if strings.Contains(m, "/"+ed+"/") &&
				strings.Contains(m, "pureos-"+release+"-"+ed+"-live-") {
				isoURL = m
				break
			}
		}
		if isoURL == "" {
			return "", "", fmt.Errorf("pureos: no %s iso for release %s", edition, release)
		}
		sha := ""
		sumURL := strings.TrimSuffix(isoURL, ".iso") + ".checksums_sha256.txt"
		if b, err := fetchString(sumURL); err == nil {
			name := isoURL[strings.LastIndex(isoURL, "/")+1:]
			for _, l := range strings.Split(b, "\n") {
				f := strings.Fields(l)
				if len(f) >= 2 && strings.Trim(f[1], "./*") == name {
					sha = f[0]
					break
				}
			}
		}
		return isoURL, sha, nil
	},
	"rosalinux": func(release, edition, arch string) (string, string, error) {
		// get_rosalinux: ED upper in iso; edition lower in path.
		ed := strings.ToUpper(edition)
		iso := fmt.Sprintf("ROSA.FRESH.%s.13.3.x86_64.iso", ed)
		return fmt.Sprintf("https://mirror.rosa.ru/rosa/rosa13/iso/ROSA.FRESH.13/%s/%s", edition, iso), "", nil
	},
	"slint": func(release, edition, arch string) (string, string, error) {
		// get_slint: upstream renamed slint-<rel>-x86_64.iso →
		// slint64-<rel>.iso; <iso>.sha256 is a standard hash file.
		u := "https://slackware.uk/slint/x86_64/slint-" + strings.SplitN(release, "-", 2)[0] + "/iso"
		iso := fmt.Sprintf("slint64-%s.iso", release)
		sha := ""
		if b, err := fetchString(u + "/" + iso + ".sha256"); err == nil {
			for _, l := range strings.Split(b, "\n") {
				f := strings.Fields(l)
				if len(f) >= 2 && f[1] == iso {
					sha = f[0]
					break
				}
			}
		}
		return u + "/" + iso, sha, nil
	},
	"truenas-scale": func(release, edition, arch string) (string, string, error) {
		// get_truenas-scale: version dir scrape (latest x.y.z) → iso scrape.
		if release == "" {
			return "", "", fmt.Errorf("truenas-scale: empty release")
		}
		base := "https://download.sys.truenas.net"
		dir := "TrueNAS-SCALE-" + strings.ToUpper(release[:1]) + release[1:]
		body, err := fetchString(base + "/" + dir + "/")
		if err != nil {
			return "", "", err
		}
		vdir := latestMatch(body, `([0-9]+\.[0-9]+\.[0-9]+)`)
		if vdir == "" {
			return "", "", fmt.Errorf("truenas-scale: no version dir")
		}
		body, err = fetchString(fmt.Sprintf("%s/%s/%s/", base, dir, vdir))
		if err != nil {
			return "", "", err
		}
		iso := ""
		for _, m := range matchAll(body, `(TrueNAS[^"<]*\.iso)`) {
			if !strings.Contains(m, "gpg") && !strings.Contains(m, "sha") && !strings.Contains(m, "mtree") && !strings.Contains(m, "wrap") {
				iso = m
				break
			}
		}
		if iso == "" {
			return "", "", fmt.Errorf("truenas-scale: no iso")
		}
		sha := ""
		if b, err := fetchString(fmt.Sprintf("%s/%s/%s/%s.sha256", base, dir, vdir, iso)); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return fmt.Sprintf("%s/%s/%s/%s", base, dir, vdir, iso), sha, nil
	},
	"vanillaos": func(release, edition, arch string) (string, string, error) {
		// expanded_assets HTML — the GH API rate-limits anonymous IPs.
		// 3.x assets: Vanilla-OS-3-stable-<amd64|arm64>.<date>.iso;
		// 22.10 line ships arch-agnostic VanillaOS-<rel>-all.<date>.iso.
		body, err := fetchString("https://github.com/Vanilla-OS/live-iso/releases/expanded_assets/" + release)
		if err != nil {
			return "", "", err
		}
		want := SpellArch("debian", arch)
		iso, fallback := "", ""
		dl := "releases/download/" + release + "/"
		for _, m := range matchAll(body, `href="([^"]+\.iso)"`) {
			if !strings.Contains(m, dl) {
				continue
			}
			if strings.Contains(m, want) {
				iso = m
				break
			}
			if fallback == "" {
				fallback = m
			}
		}
		// The -all asset is amd64-era (22.10); only arm64-pinned assets
		// satisfy an arm64 request — falling back would fake the arch.
		if iso == "" && want == "amd64" {
			iso = fallback
		}
		if iso == "" {
			return "", "", fmt.Errorf("vanillaos: no iso asset for %s", release)
		}
		if strings.HasPrefix(iso, "/") {
			iso = "https://github.com" + iso
		}
		sha := ""
		if b, err := fetchString(strings.TrimSuffix(iso, ".iso") + ".sha256.txt"); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return iso, sha, nil
	},
	"void": func(release, edition, arch string) (string, string, error) {
		// get_void: edition→iso variant under live/<release>/.
		// aarch64 ships only the 20250202 respin (base+xfce, no
		// enterprise) — catalog release_arches/edition_arches gate it.
		varch := SpellArch("qemu", arch)
		var iso string
		switch edition {
		case "glibc":
			iso = fmt.Sprintf("void-live-%s-%s-base.iso", varch, release)
		case "musl":
			iso = fmt.Sprintf("void-live-%s-musl-%s-base.iso", varch, release)
		case "xfce-glibc":
			iso = fmt.Sprintf("void-live-%s-%s-xfce.iso", varch, release)
		case "xfce-musl":
			iso = fmt.Sprintf("void-live-%s-musl-%s-xfce.iso", varch, release)
		case "enterprise-glibc":
			iso = fmt.Sprintf("void-live-%s-%s-enterprise.iso", varch, release)
		case "enterprise-musl":
			iso = fmt.Sprintf("void-live-%s-musl-%s-enterprise.iso", varch, release)
		}
		u := "https://repo-default.voidlinux.org/live/" + release
		sha := ""
		// sha256sums are per-release: live/<rel>/sha256sum.txt — the
		// live/ root has no such file (404 → unverifiable downloads).
		if b, err := fetchString(u + "/sha256sum.txt"); err == nil {
			for _, l := range strings.Split(b, "\n") {
				if strings.Contains(l, iso) {
					if f := strings.Fields(l); len(f) >= 4 {
						sha = f[3]
					}
					break
				}
			}
		}
		return u + "/" + iso, sha, nil
	},
	"whonix": func(release, edition, arch string) (string, string, error) {
		// get_whonix: pinned VER constant.
		ver := "18.2.4.2"
		iso := fmt.Sprintf("Whonix-LXQt-%s.Intel_AMD64.qcow2.libvirt.xz", ver)
		return "https://download.whonix.org/libvirt/" + ver + "/" + iso, "", nil
	},
	"zorin": func(release, edition, arch string) (string, string, error) {
		// get_zorin: edition→name map; index latest non-Beta iso; SHA256SUMS.txt.
		edName := map[string]string{
			"core64": "Core-64-bit", "lite64": "Lite-64-bit",
			"education64": "Education-64-bit",
		}[edition]
		u := "https://plug-mirror.rcac.purdue.edu/zorin-iso/" + release
		body, err := fetchString(u + "/")
		if err != nil {
			return "", "", err
		}
		iso := ""
		for _, m := range matchAll(body, fmt.Sprintf(`(Zorin-OS-[0-9.]*-%s[^"]*\.iso)`, edName)) {
			if !strings.Contains(m, "Beta") && versionLess(iso, m) {
				iso = m
			}
		}
		if iso == "" {
			return "", "", fmt.Errorf("zorin: no %s iso", edition)
		}
		sha := ""
		if b, err := fetchString(u + "/SHA256SUMS.txt"); err == nil {
			for _, l := range strings.Split(b, "\n") {
				if strings.Contains(l, iso) {
					if f := strings.Fields(l); len(f) > 0 {
						sha = f[0]
					}
					break
				}
			}
		}
		return u + "/" + iso, sha, nil
	},
	"mageia": func(release, edition, arch string) (string, string, error) {
		// get_mageia: downloads page 'click here' href → iso; .sha512 sidecar.
		// The DVD edition is the classic drakx installer (auto_inst) —
		// the Live media has its own installer and cannot automate.
		if edition == "DVD" {
			return indexISO(fmt.Sprintf(
				"https://mirrors.kernel.org/mageia/iso/%s/Mageia-%s-x86_64/",
				release, release),
				`Mageia-`+regexp.QuoteMeta(release)+`-x86_64\.iso`)
		}
		// Mirrors host Live ISOs in per-edition subdirs
		// (iso/<rel>/Mageia-<rel>-Live-<Edition>-x86_64/). Two-level
		// index first — survives the mageia.org get-page breaking —
		// then the page scrape as fallback.
		live := fmt.Sprintf("Mageia-%s-Live-%s-x86_64", release, edition)
		liveRe := regexp.QuoteMeta(live)
		for _, mirror := range []string{
			"https://mirrors.kernel.org/mageia",
			"https://mirror.math.princeton.edu/pub/mageia",
		} {
			base := fmt.Sprintf("%s/iso/%s/", mirror, release)
			sub, _, err := indexISO(base, liveRe+`/?`)
			if err != nil {
				continue
			}
			if u, sha, err := indexISOChain(
				[]string{sub}, liveRe+`\.iso`, ".sha512"); err == nil {
				return u, sha, nil
			}
		}
		body, err := fetchString("https://www.mageia.org/en/downloads/get/?q=" + live + ".iso")
		if err != nil {
			return "", "", err
		}
		iso := ""
		for _, m := range matchAll(body, `href="([^"]*\.iso)"`) {
			iso = m
			break
		}
		if iso == "" {
			return "", "", fmt.Errorf("mageia: no live iso for %s %s", release, edition)
		}
		sha := ""
		if b, err := fetchString(iso + ".sha512"); err == nil {
			if f := strings.Fields(b); len(f) > 0 {
				sha = f[0]
			}
		}
		return iso, sha, nil
	},
	"mangaka": func(release, edition, arch string) (string, string, error) {
		return "https://archive.org/download/linux-mangaka/linux-mangaka-" + release + "-v2.iso", "", nil
	},
	"metamorphose": func(release, edition, arch string) (string, string, error) {
		return "https://sourceforge.net/projects/metamorphose/files/MetamorphosePuma/Metamorphose_8.5.7-Panther-x64.iso/download", "", nil
	},
	"nova": func(release, edition, arch string) (string, string, error) {
		return "https://sourceforge.net/projects/archiveos/files/n/nova/nova-" + edition + "-" + release + "-amd64.iso/download", "", nil
	},
	"plan9": func(release, edition, arch string) (string, string, error) {
		// get_plan9: archive.org's plan9isosUS item mislabels the 3e
		// artifact — it is a POSIX tar of the source tree, not a
		// bootable ISO (verifyISO9660 rejects it). OSUOSL's history
		// mirror carries real ISO9660 payloads as .iso.bz2 plus a
		// sha256sum.txt manifest (quickget-vm decompresses .bz2).
		iso := "plan9-" + release + ".iso.bz2"
		if release == "4e" {
			iso = "plan9-4e-latest.iso.bz2"
		}
		u := "https://mirrors.osuosl.org/pub/plan9/history/" + iso
		sha := ""
		if b, err := fetchString("https://mirrors.osuosl.org/pub/plan9/history/sha256sum.txt"); err == nil {
			recordSumSource("https://mirrors.osuosl.org/pub/plan9/history/sha256sum.txt")
			sha = sumForISO(b, iso)
		}
		return u, sha, nil
	},
	"securityonion": func(release, edition, arch string) (string, string, error) {
		// get_securityonion: GH releases latest tag → download host ISO.
		body, err := fetchString("https://api.github.com/repos/Security-Onion-Solutions/securityonion/releases/latest")
		if err != nil {
			return "", "", err
		}
		ver := ""
		if m := regexp.MustCompile(`"tag_name": ?"([^"]+)"`).FindStringSubmatch(body); len(m) > 1 {
			ver = m[1]
		}
		if ver == "" {
			return "", "", fmt.Errorf("securityonion: no release tag")
		}
		return "https://download.securityonion.net/file/securityonion/securityonion-" + ver + ".iso", "", nil
	},
	"uwuntu": func(release, edition, arch string) (string, string, error) {
		return "https://archive.org/download/uw-untu-22.10-desktop-amd-64_202212/UwUntu-22.10-desktop-amd64.iso", "", nil
	},
	"wifislax": func(release, edition, arch string) (string, string, error) {
		// get_wifislax: archive.org items, per-release iso+item.
		iso, item := "wifislax-4-10-1-final.iso", "wifislax-4-10-1-final_202406"
		switch release {
		case "4.12":
			iso, item = "wifislax-4-12-final%20%5BPIXIESCRIPT%5D.iso", "wifislax-4-9-final"
		case "4.11.1":
			iso, item = "Wifislax-4.11.1.iso", "Wifislax4.11.1"
		case "4.9":
			iso, item = "wifislax-4-9-final.iso", "wifislax-4-9-final"
		case "4.7.2":
			iso, item = "wifislax-4-7-2-final.iso", "wifislax-4-9-final"
		case "4.3":
			iso, item = "wifislax-4-3-fin.iso", "wifislax-4-3-fin"
		}
		return "https://archive.org/download/" + item + "/" + iso, "", nil
	},
}

func scrapeHTMLNZ(osName, release, edition, arch string) (string, string, error) {
	if fn := htmlNZResolvers[osName]; fn != nil {
		return fn(release, edition, arch)
	}
	return "", "", errScrapeSkip
}
