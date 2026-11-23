// scrape_artix_test.go — artixlinux sha256sums parsing: the ISO name
// carries edition+date, the hash must come from the matching line,
// and releasesArtix derives the release list (yyyymmdd dates) from
// the same file.
package main

import (
	"strings"
	"testing"
)

const artixSHAOld = "1111111111111111111111111111111111111111111111111111111111111111"
const artixSHAXfce = "2222222222222222222222222222222222222222222222222222222222222222"
const artixSHAOpenbox = "3333333333333333333333333333333333333333333333333333333333333333"

func artixSums() string {
	return artixSHAOld + "  artix-base-20240101-x86_64.iso\n" +
		artixSHAXfce + "  artix-xfce-20240102-x86_64.iso\n" +
		artixSHAOpenbox + "  artix-openbox-20240102-x86_64.iso\n" +
		artixSHAXfce + "  artix-xfce-20240101-x86_64.iso\n"
}

func TestScrapeArtixlinux(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://iso.artixlinux.org/iso/sha256sums": artixSums(),
	})
	r1, err := scrape("artixlinux", "20240102", "xfce", "amd64")
	u := r1.URL
	sha := r1.Integrity.Digest
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	if !strings.HasSuffix(u, "artix-xfce-20240102-x86_64.iso") {
		t.Fatalf("url %q", u)
	}
	if sha != artixSHAXfce {
		t.Fatalf("sha %q want xfce line's %q", sha, artixSHAXfce)
	}
	// Edition is part of the ISO name — openbox resolves its own hash.
	r2, err := scrape("artixlinux", "20240102", "openbox", "amd64")
	u = r2.URL
	sha = r2.Integrity.Digest
	if err != nil || sha != artixSHAOpenbox {
		t.Fatalf("openbox: %q %q %v", u, sha, err)
	}
	// Per-edition cadence: "base" only ships 20240101 — a release pin
	// (or the global latest alias) naming 20240102 must fall back to
	// the newest date that actually exists for that edition instead
	// of 404ing on a file upstream never built.
	r3, err := scrape("artixlinux", "20240102", "base", "amd64")
	u = r3.URL
	sha = r3.Integrity.Digest
	if err != nil {
		t.Fatalf("base fallback: %v", err)
	}
	if !strings.HasSuffix(u, "artix-base-20240101-x86_64.iso") {
		t.Fatalf("base fallback url %q", u)
	}
	if sha != artixSHAOld {
		t.Fatalf("base fallback sha %q want %q", sha, artixSHAOld)
	}
}

func TestReleasesArtix(t *testing.T) {
	fakeFetch(t, map[string]string{
		"https://iso.artixlinux.org/iso/sha256sums": artixSums(),
	})
	got := scrapeReleases("artixlinux")
	want := []string{"20240102", "20240101"}
	if len(got) != len(want) {
		t.Fatalf("releases %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("releases %v want %v (sorted desc, deduped)", got, want)
		}
	}
	// Fetch failure → nil (live list unavailable, not an error).
	fakeFetch(t, map[string]string{})
	if got := scrapeReleases("artixlinux"); got != nil {
		t.Fatalf("offline releases %v", got)
	}
	// Unrelated OS → nil.
	if got := scrapeReleases("alpine"); got != nil {
		t.Fatalf("alpine releases %v", got)
	}
}
