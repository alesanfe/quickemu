// scrape_resolvers_test.go — per-OS resolver tests, get_* ports (split of scrape_table_test.go)
package main

import (
	"strings"
	"testing"
)

// --- Batch-2 resolver tests (get_* ports) ---

func TestScrapeGaruda(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://iso.builds.garudalinux.org/iso/latest/garuda/dr460nized/latest.iso.sha256": "deadbeefcafe  garuda-dr460nized-linux-zen-240101.iso",
	})
	r1, err := scrape("garuda", "", "dr460nized", "x86_64")
	u := r1.URL
	h := r1.Integrity.Digest
	if err != nil || u != "https://iso.builds.garudalinux.org/iso/latest/garuda/dr460nized/latest.iso" {
		t.Fatalf("garuda url=%q err=%v", u, err)
	}
	if h != "deadbeefcafe" {
		t.Fatalf("garuda hash=%q", h)
	}
}

func TestScrapeKdeneon(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://files.kde.org/neon/images/bigscreen/user/current/neon-user-big-current.sha256sum": "aaaabbbb  neon-user-big-20261025-0729.iso",
	})
	r2, err := scrape("kdeneon", "user", "bigscreen", "x86_64")
	u := r2.URL
	h := r2.Integrity.Digest
	if err != nil || u != "https://files.kde.org/neon/images/bigscreen/user/current/neon-user-big-current.iso" {
		t.Fatalf("kdeneon url=%q err=%v", u, err)
	}
	if h != "aaaabbbb" {
		t.Fatalf("kdeneon hash=%q", h)
	}
}

func TestScrapePclinuxos(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://ftp.fau.de/pclinuxos/iso/":                                    `<a href="pclinuxos64-kde5-2024.01.iso">x</a><a href="pclinuxos64-kde5-2024.05.iso">y</a>`,
		"https://ftp.fau.de/pclinuxos/iso/pclinuxos64-kde5-2024.05.iso.md5sum": "0123456789abcdef0123456789abcdef  pclinuxos64-kde5-2024.05.iso",
	})
	r3, err := scrape("pclinuxos", "", "kde5", "x86_64")
	u := r3.URL
	h := r3.Integrity.Digest
	if err != nil || !strings.HasSuffix(u, "pclinuxos64-kde5-2024.05.iso") {
		t.Fatalf("pclinuxos url=%q err=%v", u, err)
	}
	if h != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("pclinuxos hash=%q", h)
	}
}

func TestScrapeRedoxos(t *testing.T) {
	fakeFetch(t, map[string]string{
		// Real SHA256SUM marks entries `hash *name` (binary mode).
		"https://static.redox-os.org/releases/0.9.0/x86_64/SHA256SUM": "hash111 *redox_desktop_0.9.0_a_livedisk.iso.zst\nhash222 *redox_desktop_0.9.0_b_livedisk.iso.zst",
		// ≤0.8.0 ships plain .iso (no .zst) — VISTA-044 B-2.
		"https://static.redox-os.org/releases/0.8.0/x86_64/SHA256SUM": "hash333 *redox_desktop_x86_64_2022-11-23_638_harddrive.img\nhash444 *redox_desktop_x86_64_2022-11-23_638_livedisk.iso",
		// 0.7.0 predates the livedisk layout entirely (and its dir
		// carries no x86_64/ level — the alt-base path applies).
		"https://static.redox-os.org/releases/0.7.0/SHA256SUM": "hash555 *redox_desktop_x86_64_harddrive.img",
		// No "latest" symlink upstream — the releases index lists dirs.
		"https://static.redox-os.org/releases/": `<a href="0.7.0/">a</a><a href="0.9.0/">b</a>`,
	})
	r4, err := scrape("redoxos", "0.9.0", "desktop", "x86_64")
	u := r4.URL
	h := r4.Integrity.Digest
	// tail -1 picks the LAST livedisk row.
	if err != nil || !strings.HasSuffix(u, "redox_desktop_0.9.0_b_livedisk.iso.zst") || h != "hash222" {
		t.Fatalf("redoxos u=%q h=%q err=%v", u, h, err)
	}
	// Plain .iso resolves to the file, never the directory.
	r5, err := scrape("redoxos", "0.8.0", "desktop", "x86_64")
	u = r5.URL
	h = r5.Integrity.Digest
	if err != nil || !strings.HasSuffix(u, "redox_desktop_x86_64_2022-11-23_638_livedisk.iso") || strings.HasSuffix(u, "/") || h != "hash444" {
		t.Fatalf("redoxos 0.8.0 u=%q h=%q err=%v", u, h, err)
	}
	// No livedisk artifact → explicit error, not a directory URL.
	r6, err := scrape("redoxos", "0.7.0", "desktop", "x86_64")
	u = r6.URL
	if err == nil || strings.HasSuffix(u, "/") {
		t.Fatalf("redoxos 0.7.0 u=%q err=%v", u, err)
	}
	// Stale release names (and "latest", which has no upstream
	// symlink) fall back to the newest numeric dir on the index.
	r7, err := scrape("redoxos", "2.4.58", "desktop", "x86_64")
	u = r7.URL
	h = r7.Integrity.Digest
	if err != nil || !strings.Contains(u, "/0.9.0/x86_64/redox_desktop_0.9.0_b_livedisk.iso.zst") || h != "hash222" {
		t.Fatalf("redoxos fallback u=%q h=%q err=%v", u, h, err)
	}
}

// 0.7.x ships edition-agnostic redox_<date>_<rev>_livedisk.iso.gz —
// the unscoped fallback picks it up (quickget-vm decompresses .gz).
func TestScrapeRedoxosLegacy(t *testing.T) {
	// 0.7.x has no per-arch dir — SHA256SUM sits at releases/<rel>/.
	fakeFetch(t, map[string]string{
		"https://static.redox-os.org/releases/0.7.0/SHA256SUM": "hash777 *redox_2022-04-28_570_harddrive.img\nhash888 *redox_2022-04-28_570_livedisk.iso.gz",
	})
	r, err := scrape("redoxos", "0.7.0", "demo", "x86_64")
	u := r.URL
	h := r.Integrity.Digest
	if err != nil || !strings.HasSuffix(u, "redox_2022-04-28_570_livedisk.iso.gz") || h != "hash888" {
		t.Fatalf("redoxos 0.7.0 u=%q h=%q err=%v", u, h, err)
	}
}

// raspberrypios-desktop: the mirror lists each ISO twice — once in
// href="…" and again as link text `>name.iso<`. The loose [^"/]* class
// let a match start at '>', and versionLess preferred '>name' over
// 'name' ('>' 0x3E > '2' 0x32) → URL shipped a literal '>' (VISTA-044 B-1).
func TestScrapeRaspberrypiosDesktop(t *testing.T) {
	row := `<tr><td><a href="2026-10-13-raspios-trixie-amd64.iso">2026-10-13-raspios-trixie-amd64.iso</a></td><td>2.6G</td></tr>`
	fakeFetch(t, map[string]string{
		"https://downloads.raspberrypi.org/rpd_x86/images/":                   `<a href="rpd_x86-2024-11-19/">d</a><a href="rpd_x86-2026-10-15/">d</a>`,
		"https://downloads.raspberrypi.org/rpd_x86/images/rpd_x86-2026-10-15": row + `<a href="2026-10-13-raspios-trixie-amd64.iso.sha256">x</a>`,
	})
	r7, err := scrape("raspberrypios-desktop", "latest", "", "amd64")
	u := r7.URL
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if strings.Contains(u, ">") || !strings.HasSuffix(u, "rpd_x86-2026-10-15/2026-10-13-raspios-trixie-amd64.iso") {
		t.Fatalf("raspios u=%q", u)
	}
}

func TestScrapeSlax(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://ftp.fi.muni.cz/pub/linux/slax/Slax-12.x/md5.txt": "md5a  32bit-something\nmd5b  other file\nmd5c xx slax-64bit-12.2.iso",
	})
	r8, err := scrape("slax", "", "debian", "x86_64")
	u := r8.URL
	h := r8.Integrity.Digest
	if err != nil || !strings.HasSuffix(u, "slax-64bit-12.2.iso") || h != "md5c" {
		t.Fatalf("slax u=%q h=%q err=%v", u, h, err)
	}
	// Unknown edition → no URL (map default branch).
	if r, _ := scrape("slax", "", "bogus", "x86_64"); r.URL != "" {
		t.Fatalf("slax bogus edition url=%q", u)
	}
}

func TestScrapeKdelinux(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://kde-linux-images.s3.kde.org/?list-type=2&prefix=testing/kde-linux_&max-keys=500": `<Key>testing/kde-linux_202401011200.iso</Key><Key>testing/kde-linux_202403150800.iso</Key>`,
		"https://kde-linux-images.s3.kde.org/testing/SHA256SUMS":                                  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  kde-linux_202401011200.iso\nbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb  kde-linux_202403150800.iso",
	})
	r9, err := scrape("kdelinux", "", "", "x86_64")
	u := r9.URL
	h := r9.Integrity.Digest
	// indexISO picks the version-greatest match (sort -Vr | head -1
	// parity — the 12-digit stamps are version-comparable).
	if err != nil || !strings.HasSuffix(u, "kde-linux_202403150800.iso") {
		t.Fatalf("kdelinux u=%q err=%v", u, err)
	}
	if h != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("kdelinux h=%q", h)
	}
}

func TestScrapeKali(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://cdimage.kali.org/kali-2024.1/?C=M;O=D":   `<a href="kali-linux-2024.1-installer-amd64.iso">x</a>`,
		"https://cdimage.kali.org/kali-2024.1/SHA256SUMS": "torrhash  kali-linux-2024.1-installer-amd64.iso.torrent\nrealhash  kali-linux-2024.1-installer-amd64.iso",
	})
	r10, err := scrape("kali", "kali-2024.1", "", "x86_64")
	u := r10.URL
	h := r10.Integrity.Digest
	if err != nil || !strings.HasSuffix(u, "kali-linux-2024.1-installer-amd64.iso") {
		t.Fatalf("kali u=%q err=%v", u, err)
	}
	if h != "realhash" {
		t.Fatalf("kali h=%q (torrent line must be skipped)", h)
	}
}

func TestScrapeBlissos(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://sourceforge.net/projects/blissos-x86/rss?path=/": `x<y>Official/BlissOS15/Gapps/Generic/Bliss-v15.9-alpha1.iso</y>` +
			`<y>Official/BlissOS16/Gapps/Generic/Bliss-v16.0-beta2.iso</y>`,
	})
	r11, err := scrape("blissos", "16.0", "", "x86_64")
	u := r11.URL
	h := r11.Integrity.Digest
	if err != nil || u != "https://downloads.sourceforge.net/project/blissos-x86/Official/BlissOS16/Gapps/Generic/Bliss-v16.0-beta2.iso" || h != "" {
		t.Fatalf("blissos u=%q h=%q err=%v", u, h, err)
	}
}

func TestScrapeNobara(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://www.nobaraproject.org/download.html": `href=Nobara-39-Official-2024-01-05.iso href=Nobara-39-Official-2024-03-01.iso`,
	})
	r12, err := scrape("nobara", "39", "Official", "x86_64")
	u := r12.URL
	if err != nil || u != "https://nobara-images.nobaraproject.org/Nobara-39-Official-2024-03-01.iso" {
		t.Fatalf("nobara u=%q err=%v", u, err)
	}
}

func TestScrapeQ4os(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://sourceforge.net/projects/q4os/rss?path=/stable": `<x>files/stable/q4os-5.6-x64.r12.iso</x><x>files/stable/q4os-5.6-x64.r15.iso</x>`,
	})
	r13, err := scrape("q4os", "5.6", "kde", "x86_64")
	u := r13.URL
	// "files/" prefix is stripped from the sourceforge download path.
	if err != nil || u != "https://downloads.sourceforge.net/project/q4os/stable/q4os-5.6-x64.r15.iso" {
		t.Fatalf("q4os u=%q err=%v", u, err)
	}
}

func TestScrapeBazzite(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://download.bazzite.gg/bazzite-stable-amd64.iso-CHECKSUM": "cafebabe  bazzite-stable-amd64.iso",
	})
	// plasma maps to bazzite-stable (edition name is NOT in the file).
	r14, err := scrape("bazzite", "latest", "plasma", "x86_64")
	u := r14.URL
	h := r14.Integrity.Digest
	if err != nil || u != "https://download.bazzite.gg/bazzite-stable-amd64.iso" || h != "cafebabe" {
		t.Fatalf("bazzite u=%q h=%q err=%v", u, h, err)
	}
}

func TestScrapeBodhi(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://downloads.sourceforge.net/project/bodhilinux/7.0.0/bodhi-7.0.0-64-hwe.iso.sha256": "deadbeef  bodhi-7.0.0-64-hwe.iso",
	})
	r15, err := scrape("bodhi", "7.0.0", "hwe", "x86_64")
	u := r15.URL
	h := r15.Integrity.Digest
	if err != nil || u != "https://downloads.sourceforge.net/project/bodhilinux/7.0.0/bodhi-7.0.0-64-hwe.iso" || h != "deadbeef" {
		t.Fatalf("bodhi hwe u=%q h=%q err=%v", u, h, err)
	}
	// standard drops the edition suffix entirely.
	r16, err := scrape("bodhi", "7.0.0", "standard", "x86_64")
	u = r16.URL
	if !strings.HasSuffix(u, "bodhi-7.0.0-64.iso") {
		t.Fatalf("bodhi standard u=%q", u)
	}
}

func TestScrapeGnomeos(t *testing.T) {
	// 46.0 drops the minor in the iso name; the final URL comes from
	// web_redirect (finalURL seam).
	oldF := finalURL
	finalURL = func(u string) (string, error) { return u + "?dl", nil }
	t.Cleanup(func() { finalURL = oldF })
	r17, err := scrape("gnomeos", "46.0", "", "x86_64")
	u := r17.URL
	h := r17.Integrity.Digest
	if err != nil || u != "https://download.gnome.org/gnomeos/46.0/gnome_os_installer_46.iso?dl" || h != "" {
		t.Fatalf("gnomeos u=%q h=%q err=%v", u, h, err)
	}
	r18, err := scrape("gnomeos", "nightly", "", "x86_64")
	u = r18.URL
	if u != "https://os.gnome.org/download/latest/gnome_os_installer.iso?dl" {
		t.Fatalf("gnomeos nightly u=%q", u)
	}
}

func TestScrapeMxlinux(t *testing.T) {
	// The digest must satisfy the hex-hygiene gate (32/40/64/128
	// chars) — shorter fakes vacate verification exactly like the
	// sourceforge interstitial HTML the gate exists to reject.
	sha := strings.Repeat("ab", 32)
	fakeFetch(t, map[string]string{
		"https://sourceforge.net/projects/mx-linux/files/Final/Fluxbox/MX-25.3_fluxbox_x64.iso.sha256": sha + "  MX-25.3_fluxbox_x64.iso",
	})
	r19, err := scrape("mxlinux", "25.3", "Fluxbox", "x86_64")
	u := r19.URL
	h := r19.Integrity.Digest
	// Fluxbox is lowercase in the filename (not %EDITION%).
	if err != nil || u != "https://sourceforge.net/projects/mx-linux/files/Final/Fluxbox/MX-25.3_fluxbox_x64.iso" || h != sha {
		t.Fatalf("mxlinux u=%q h=%q err=%v", u, h, err)
	}
}

func TestScrapePeppermint(t *testing.T) {
	sha512 := strings.Repeat("ab", 64)
	fakeFetch(t, map[string]string{
		"https://sourceforge.net/projects/peppermintos/files/isos/XFCE/peppermint_debian-amd64.iso.sha512": sha512 + "  peppermint_debian-amd64.iso",
	})
	r20, err := scrape("peppermint", "latest", "debian-xfce", "x86_64")
	u := r20.URL
	h := r20.Integrity.Digest
	if err != nil || u != "https://sourceforge.net/projects/peppermintos/files/isos/XFCE/peppermint_debian-amd64.iso" || h != sha512 {
		t.Fatalf("peppermint u=%q h=%q err=%v", u, h, err)
	}
}

func TestScrapeFreedos(t *testing.T) {
	// 1.4: verify.txt has multiple hash sections; only the sha256sum
	// block counts (grep -A8 sha256sum | grep ISO).
	verify := "md5sum:\nmd5aaa  FD14-LiveCD.zip\nsha1sum:\nsha111  FD14-LiveCD.zip\n" +
		"sha256sum:\nline filler\nmore filler\npad\npad2\npad3\npad4\n256hex  FD14-LiveCD.zip"
	fakeFetch(t, map[string]string{
		"https://www.ibiblio.org/pub/micro/pc-stuff/freedos/files/distributions/1.4/verify.txt": verify,
	})
	r21, err := scrape("freedos", "1.4", "", "x86_64")
	u := r21.URL
	h := r21.Integrity.Digest
	if err != nil || u != "https://www.ibiblio.org/pub/micro/pc-stuff/freedos/files/distributions/1.4/FD14-LiveCD.zip" {
		t.Fatalf("freedos 1.4 u=%q err=%v", u, err)
	}
	if h != "256hex" {
		t.Fatalf("freedos hash must come from sha256sum section, got %q", h)
	}
	// Unknown release → empty (case table has no default).
	if r, _ := scrape("freedos", "9.9", "", "x86_64"); r.URL != "" {
		t.Fatalf("freedos unknown rel u=%q", u)
	}
}

func TestScrapeTinycore(t *testing.T) {
	fakeFetch(t, map[string]string{
		"http://www.tinycorelinux.net/15.x/x86_64/release/TinyCorePure64-15.0.iso.md5.txt": "md5hash  TinyCorePure64-15.0.iso",
	})
	r22, err := scrape("tinycore", "15", "TinyCorePure64", "x86_64")
	u := r22.URL
	h := r22.Integrity.Digest
	// *Pure* edition → x86_64 path even though the guest arch is amd64.
	if err != nil || u != "http://www.tinycorelinux.net/15.x/x86_64/release/TinyCorePure64-15.0.iso" || h != "md5hash" {
		t.Fatalf("tinycore u=%q h=%q err=%v", u, h, err)
	}
	r23, err := scrape("tinycore", "15", "Core", "x86_64")
	u = r23.URL
	if !strings.Contains(u, "/x86/release/") {
		t.Fatalf("non-Pure edition must stay x86: %q", u)
	}
}

func TestScrapeAndroid(t *testing.T) {
	settings := `x var settings = {"pool":{"f":[
		{"n":"android-x86_64-9.0-r2.iso","hash":{"sha256":"andsha"}},
		{"n":"other.iso","hash":{"sha256":"nope"}}
	]}}; </script>`
	fakeFetch(t, map[string]string{
		"https://www.fosshub.com/Android-x86-old.html":       settings,
		"https://mirrors.gigenet.com/OSDN/android-x86":       `<a href="71930">d</a><a href="80000">e</a>`,
		"https://mirrors.gigenet.com/OSDN/android-x86/80000": "contains android-x86_64-9.0-r2.iso here",
	})
	r24, err := scrape("android", "9.0-r2", "x86_64", "x86_64")
	u := r24.URL
	h := r24.Integrity.Digest
	if err != nil || u != "https://mirrors.gigenet.com/OSDN/android-x86/80000/android-x86_64-9.0-r2.iso" || h != "andsha" {
		t.Fatalf("android u=%q h=%q err=%v", u, h, err)
	}
}

// --- harvester pinned releases ---

func TestScrapeHarvesterPinned(t *testing.T) {
	// v1.9.0 carries a pinned sha256 (harvesterSHA256).
	r25, err := scrape("harvester", "v1.9.0", "", "x86_64")
	u := r25.URL
	h := r25.Integrity.Digest
	if err != nil {
		t.Fatalf("harvester pinned: %v", err)
	}
	want := "https://releases.rancher.com/harvester/v1.9.0/harvester-v1.9.0-amd64.iso"
	if u != want {
		t.Fatalf("url=%q want %q", u, want)
	}
	if h != harvesterSHA256["v1.9.0"] || h == "" {
		t.Fatalf("hash=%q want pinned sha", h)
	}
}

func TestScrapeHarvesterPinnedNoSHA(t *testing.T) {
	// Unknown tags resolve the URL but ship no pinned digest.
	r26, err := scrape("harvester", "v1.2.2", "", "x86_64")
	u := r26.URL
	h := r26.Integrity.Digest
	if err != nil {
		t.Fatalf("harvester v1.2.2: %v", err)
	}
	want := "https://releases.rancher.com/harvester/v1.2.2/harvester-v1.2.2-amd64.iso"
	if u != want || h != "" {
		t.Fatalf("url=%q hash=%q", u, h)
	}
}

func TestScrapeHarvesterLatest(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://api.github.com/repos/harvester/harvester/releases/latest": `{"tag_name": "v1.4.0"}`,
	})
	r27, err := scrape("harvester", "latest", "", "x86_64")
	u := r27.URL
	if err != nil || !strings.Contains(u, "/harvester/v1.4.0/") {
		t.Fatalf("latest url=%q err=%v", u, err)
	}
}

func TestGHReleaseTags(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://api.github.com/repos/harvester/harvester/releases?per_page=20": `[
			{"tag_name": "v1.4.0"},
			{"tag_name":"v1.3.2"},
			{"tag_name": "v1.2.2"}
		]`,
	})
	got := ghReleaseTags("harvester/harvester")
	want := []string{"v1.4.0", "v1.3.2", "v1.2.2"}
	if len(got) != len(want) {
		t.Fatalf("tags=%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tags[%d]=%q want %q", i, got[i], want[i])
		}
	}
}

func TestGHReleaseTagsFetchFails(t *testing.T) {
	fakeFetch(t, map[string]string{})
	if got := ghReleaseTags("harvester/harvester"); got != nil {
		t.Fatalf("tags=%v want nil on fetch failure", got)
	}
}

func TestScrapeReleasesHarvester(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://api.github.com/repos/harvester/harvester/releases?per_page=20": `[{"tag_name": "v1.4.0"}]`,
	})
	rels := scrapeReleases("harvester")
	if len(rels) != 1 || rels[0] != "v1.4.0" {
		t.Fatalf("releases=%v", rels)
	}
}
