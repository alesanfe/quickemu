// Scraper handling: OSes whose get_ needs live page/JSON resolution.
// Implements the common patterns (json API, html links, yaml) natively
// — no bash delegation for these.
package main

import "errors"

// scrape resolves URL+hash for scrape-type OSes. Each case mirrors its
// get_<os> logic exactly. The leaf cases return the (url, sha)
// primitive; provenance ("resolver:<os>") and the typed kind are
// stamped here — the orchestrator is the mechanism boundary.
// scrapeChecksumSource overrides the opaque "resolver:<os>"
// provenance when the resolver's digest provably comes from a
// specific checksum document — grading can then score origin and
// transport instead of stopping at C. Entries must name the exact
// URL the resolver fetches (not a logical description).
var scrapeChecksumSource = map[string]string{
	// vom digests come from the museum's apt Packages index on the
	// same host as the .deb artifacts — a same-origin https checksum
	// document grades A, not resolver-opaque C.
	"vom": vomAptBase + vomPackagesPath,
}

func scrape(osName, release, edition, arch string) (resolution, error) {
	src, ok := scrapeChecksumSource[osName]
	if !ok {
		src = "resolver:" + osName
	}
	for _, resolve := range []func(string, string, string, string) (string, string, error){
		scrapeHTML, scrapeMirror, scrapeAPI0, scrapeUbuntuFamily, scrapeCloud, scrapeVOM, scrapeExtra,
	} {
		recordSumSource("")
		u, h, err := resolve(osName, release, edition, arch)
		if !errors.Is(err, errScrapeSkip) {
			return resolution{URL: u, Integrity: integrityOf(h, sumProvenance(h, src))}, err
		}
	}
	recordSumSource("")
	u, h, err := scrapeRescued(osName, release, edition, arch)
	return resolution{URL: u, Integrity: integrityOf(h, sumProvenance(h, src))}, err
}

// sumProvenance upgrades the integrity source to the checksum
// document actually fetched during resolution (recorded by sumAt /
// recordSumSource) — a same-origin https doc then grades A instead
// of the opaque resolver default. Map-override entries (vom's apt
// index) keep their declared source when nothing was recorded.
func sumProvenance(sha, declared string) string {
	if sha == "" {
		return declared
	}
	if rec := sumSourceURL(); rec != "" {
		return rec
	}
	return declared
}
