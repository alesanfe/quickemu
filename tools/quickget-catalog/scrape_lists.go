// scrape_lists.go — scrapeReleases / scrapeEditions — live release/edition lists for scrape families.
package main

import (
	"regexp"
	"sort"
	"strings"
)

// scrapeEditions resolves editions for OSes whose editions_<os>() is a
// live scrape keyed on ${RELEASE} — the static catalog lists them as
// empty. Mirrors the Bash function output (page order, deduplicated).
// scrapeReleases: releases_<os> parity for OSes whose release list is
// live (empty in the static catalog). Each case mirrors the Bash
// web_pipe pipeline.
func scrapeReleases(osName string) []string {
	switch osName {
	case "pureos":
		return releasesPureOS()
	case "rockylinux":
		return releasesRocky()
	case "slitaz":
		return releasesSlitaz()
	case "harvester":
		// GitHub tags are valid releases too — older ISOs are far
		// smaller and lighter to install.
		return ghReleaseTags("harvester/harvester")
	case "artixlinux":
		return releasesArtix()
	case "vom":
		// Single pseudo-release: the museum snapshot the embedded
		// machine index was taken from; package versions inside the
		// apt repo move independently.
		return []string{"latest"}
	}
	return nil
}
func scrapeEditions(osName, release string) []string {
	if release == "" {
		return nil
	}
	switch osName {
	case "blackarch":
		// editions_blackarch: mirror listing → blackarch-linux-<ed>-<rel>-x86_64
		body, err := fetchString("https://ftp.halifax.rwth-aachen.de/blackarch/iso/")
		if err != nil {
			return nil
		}
		re := regexp.MustCompile(`blackarch-linux-([a-z]+)-` + regexp.QuoteMeta(release) + `-x86_64`)
		var eds []string
		seen := map[string]bool{}
		for _, m := range re.FindAllStringSubmatch(body, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				eds = append(eds, m[1])
			}
		}
		return eds
	case "vom":
		// Editions are the museum machine slugs — the release arg is
		// the "latest" pseudo-release above.
		return vomSlugs()
	}
	if eds, err := scrapeExtraEditions(osName, release); err == nil {
		return eds
	}
	return nil
}

// embeddedEditions returns edition sets that live inside the binary —
// no network, safe for the offline VariantStatus gate. Live-scraped
// edition lists (blackarch's mirror fetch) must NOT be added here:
// the gate promises resolution without network access.
func embeddedEditions(osName string) []string {
	switch osName {
	case "vom":
		// The museum machine index is a go:embed snapshot — the 395
		// machine slugs are editions the gate can validate offline.
		return vomSlugs()
	}
	return nil
}

func releasesPureOS() []string {
	// releases_pureos: the download page links storage.puri.sm ISOs
	// named pureos-<rel>-<edition>-live-<yyyymmdd>_amd64.iso — the
	// release is the PureOS major version.
	body, err := fetchString("https://www.pureos.net/download/")
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var rels []string
	for _, m := range regexp.MustCompile(
		`pureos-([0-9]+)-[a-z]+-live-[0-9]+_amd64\.iso`).FindAllStringSubmatch(body, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			rels = append(rels, m[1])
		}
	}
	sort.Slice(rels, func(i, j int) bool { return versionLess(rels[j], rels[i]) })
	return rels
}

func releasesRocky() []string {
	// releases_rockylinux: vault index links minus full/RC/ISO,
	// reversed (newest first).
	body, err := fetchString("https://dl.rockylinux.org/vault/rocky/")
	if err != nil {
		return nil
	}
	var rels []string
	for _, m := range regexp.MustCompile(`class="link"[^>]*>([^<"]+)/?<`).FindAllStringSubmatch(body, -1) {
		n := strings.Trim(m[1], "/")
		if n == "" || strings.ContainsAny(n, " ") {
			continue
		}
		low := strings.ToLower(n)
		if strings.Contains(low, "full") || strings.Contains(low, "rc") ||
			strings.Contains(low, "iso") || strings.Contains(low, "parent") {
			continue
		}
		rels = append(rels, n)
	}
	for i, j := 0, len(rels)-1; i < j; i, j = i+1, j-1 {
		rels[i], rels[j] = rels[j], rels[i]
	}
	return rels
}

func releasesArtix() []string {
	// sha256sums names every ISO artix-<ed>-<yyyymmdd>-x86_64.iso —
	// the date IS the release and only the newest date's files exist
	// upstream, so a pinned catalog release goes stale within a week.
	body, err := fetchString("https://iso.artixlinux.org/iso/sha256sums")
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var rels []string
	for _, m := range regexp.MustCompile(
		`artix-[a-z0-9-]+-(\d{8})-x86_64\.iso`).FindAllStringSubmatch(body, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			rels = append(rels, m[1])
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(rels)))
	return rels
}

func releasesSlitaz() []string {
	// releases_slitaz: /archives/rolling index — slitaz-rolling*.iso
	// stems are the rolling flavors; upstream ships no version numbers.
	body, err := fetchString("https://mirror.slitaz.org/archives/rolling/")
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var rels []string
	for _, m := range regexp.MustCompile(`href="slitaz-([a-z0-9-]+)\.iso"`).FindAllStringSubmatch(body, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			rels = append(rels, m[1])
		}
	}
	// "rolling" is the standard ISO — lead with it so `latest` and
	// the --list ordering put the default flavor first.
	sort.SliceStable(rels, func(i, j int) bool {
		ri, rj := rels[i] == "rolling", rels[j] == "rolling"
		if ri != rj {
			return ri
		}
		return rels[i] < rels[j]
	})
	return rels
}
