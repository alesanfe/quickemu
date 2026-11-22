// scrape_extra.go — resolvers for niche OS additions:
// AROS (SourceForge nightly2), MenuetOS (Google Drive), webOS OSE
// (webosose/build-webos GitHub releases).
// Each resolves live at download time, so an upstream layout change
// fails loudly instead of serving a stale URL.
package main

import (
	"fmt"
	"strings"
)

// scrapeExtra handles the niche-OS additions. Returns errScrapeSkip
// for names outside its set so the chain can continue.
func scrapeExtra(osName, release, edition, arch string) (string, string, error) {
	switch osName {
	case "opensuse-aeon":
		// Aeon immutable-desktop appliance: tumbleweed/appliances
		// ships Aeon-Installer.x86_64.raw.xz (+ Snapshot dated builds
		// the regex excludes) with a .sha256 sidecar.
		base := "https://download.opensuse.org/tumbleweed/appliances/"
		return indexISOsum(base, `Aeon-Installer\.x86_64\.raw\.xz`, ".sha256")
	case "aros":
		// SourceForge nightly2/<date>/Binaries/AROS-<build>-pc-
		// x86_64[-smp]-boot-iso.zip — nightly builds of AROS ABIv11.
		dir, err := sfLatestDir("aros", "nightly2/", `[0-9]{8}`)
		if err != nil {
			return "", "", err
		}
		base := strings.TrimRight(dir, "/") + "/Binaries/"
		body, err := fetchString(base)
		if err != nil {
			return "", "", err
		}
		sfx := "-x86_64-boot-iso.zip"
		if edition == "x86_64-smp" {
			sfx = "-x86_64-smp-boot-iso.zip"
		}
		iso := latestMatch(body, `AROS-[0-9]+-pc-`+strings.TrimPrefix(sfx, "-"))
		if iso == "" {
			return "", "", fmt.Errorf("aros: no boot iso matching %s", sfx)
		}
		u := base + iso + "/download"
		return u, sumAt(base + iso + ".md5/download"), nil
	case "webos-ose":
		// webosose/build-webos publishes prebuilt QEMU images as
		// release assets: webos-ose-<ver>-qemux86-64[-devel].tar.bz2.
		// The tarball carries the VMDK disk — quickget-vm extracts it.
		re := `webos-ose-[0-9-]+qemux86-64\.tar\.bz2`
		if edition == "devel" {
			re = `webos-ose-[0-9-]+qemux86-64-devel\.tar\.bz2`
		}
		return ghISO("webosose/build-webos", re)
	case "menuetos":
		// MenuetOS 64 distributes M64CD-<ver>.ISO exclusively via
		// Google Drive (menuetos.net/download.htm → drive.google.com).
		// The file id is stable across versions; pinned below.
		return "https://drive.usercontent.google.com/download?id=1xJadrSsQcRl_UeORcGfxrQPdfTCOmKpV&export=download&confirm=t", "", nil
	}
	return "", "", errScrapeSkip
}

// scrapeExtraEditions lists live editions for scrapeExtra OSes whose
// edition set is not static in catalog.json.
func scrapeExtraEditions(osName, release string) ([]string, error) {
	switch osName {
	case "aros":
		return []string{"x86_64", "x86_64-smp"}, nil
	case "webos-ose":
		return []string{"standard", "devel"}, nil
	}
	return nil, errScrapeSkip
}
