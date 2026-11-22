// Scraper handling: OSes whose get_ needs live page/JSON resolution.
// Implements the common patterns (json API, html links, yaml) natively
// — no bash delegation for these.
package main

import "errors"

// scrape resolves URL+hash for scrape-type OSes. Each case mirrors its
// get_<os> logic exactly. The leaf cases return the (url, sha)
// primitive; provenance ("resolver:<os>") and the typed kind are
// stamped here — the orchestrator is the mechanism boundary.
func scrape(osName, release, edition, arch string) (resolution, error) {
	src := "resolver:" + osName
	for _, resolve := range []func(string, string, string, string) (string, string, error){
		scrapeHTML, scrapeMirror, scrapeAPI0, scrapeUbuntuFamily, scrapeCloud, scrapeVOM, scrapeExtra,
	} {
		u, h, err := resolve(osName, release, edition, arch)
		if !errors.Is(err, errScrapeSkip) {
			return resolution{URL: u, Integrity: integrityOf(h, src)}, err
		}
	}
	u, h, err := scrapeRescued(osName, release, edition, arch)
	return resolution{URL: u, Integrity: integrityOf(h, src)}, err
}
