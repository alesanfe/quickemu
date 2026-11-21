// scrape_harness_test.go — offline scrape() harness: canned pages + seam stubs (split of scrape_table_test.go)
package main

import (
	"testing"
)

const shaX = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const shaY = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

// bodyFor returns a canned page keyed on URL shape, so every scraper
// branch exercises its real parsing path.
func bodyFor(url string) (string, error) {
	if b, ok := matchBody(url, bodyRulesMain); ok {
		return b, nil
	}
	return bodyForTail(url)
}

func stubNet(t *testing.T) {
	t.Helper()
	oldF, oldU, oldW := fetchString, finalURL, webCheck
	fetchString = bodyFor
	finalURL = func(u string) (string, error) { return u + "?download=1", nil }
	webCheck = func(string) bool { return true }
	t.Cleanup(func() { fetchString, finalURL, webCheck = oldF, oldU, oldW })
}
