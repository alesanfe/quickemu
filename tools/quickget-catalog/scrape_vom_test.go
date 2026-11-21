// scrape_vom_test.go — Virtual OS Museum resolver tests.
package main

import (
	"strings"
	"testing"
)

func TestParseVomPackages(t *testing.T) {
	idx := `Package: os-museum-machine-templeos-5.03-image
Version: 0
Filename: pool/a/templeos-image_0_all.deb
SHA256: aaa
Size: 1

Package: os-museum-machine-templeos-5.03-image
Version: 1
Filename: pool/a/templeos-image_1_all.deb
SHA256: bbb
Size: 2

Package: os-museum-machine-other-image
Version: 3
Filename: pool/b/other_3_all.deb
SHA256: ccc

Package: os-museum-common-info
Version: 9
Filename: pool/c/common_9_all.deb
SHA256: ddd

Package: os-museum-machine-nohash-image
Version: 1
Filename: pool/d/nohash_1_all.deb
`
	got := parseVomPackages(idx)
	if len(got) != 3 {
		t.Fatalf("want 3 machine pkgs, got %d: %v", len(got), got)
	}
	tm := got["templeos-5.03"]
	if tm.filename != "pool/a/templeos-image_1_all.deb" || tm.sha256 != "bbb" || tm.version != "1" {
		t.Fatalf("newest version not kept: %+v", tm)
	}
	if _, ok := got["os-museum-common-info"]; ok {
		t.Fatal("non-machine package leaked into index")
	}
}

func TestScrapeVOM(t *testing.T) {
	old := vomLiveFn
	vomLiveFn = func() map[string]vomPkgRef { return nil }
	t.Cleanup(func() { vomLiveFn = old })
	u, h, err := scrapeVOM("vom", "latest", "templeos-5.03", "amd64")
	if err != nil {
		t.Fatalf("scrapeVOM: %v", err)
	}
	if !strings.HasPrefix(u, vomAptBase) || !strings.HasSuffix(u, "_all.deb") {
		t.Fatalf("bad url: %s", u)
	}
	if len(h) != 64 {
		t.Fatalf("bad sha256: %q", h)
	}
}

func TestScrapeVOMUnknown(t *testing.T) {
	if _, _, err := scrapeVOM("vom", "latest", "no-such-machine", "amd64"); err == nil {
		t.Fatal("expected error for unknown slug")
	}
}

func TestScrapeVOMNeedsEdition(t *testing.T) {
	if _, _, err := scrapeVOM("vom", "latest", "", "amd64"); err == nil {
		t.Fatal("expected error for empty edition")
	}
}

func TestScrapeVOMSkipsOthers(t *testing.T) {
	if _, _, err := scrapeVOM("alpine", "latest", "x", "amd64"); err == nil {
		t.Fatal("expected errScrapeSkip for non-vom")
	}
}

func TestVomSlugs(t *testing.T) {
	slugs := vomSlugs()
	if len(slugs) < 300 {
		t.Fatalf("expected hundreds of machine slugs, got %d", len(slugs))
	}
	for i := 1; i < len(slugs); i++ {
		if slugs[i] < slugs[i-1] {
			t.Fatal("slugs not sorted")
		}
	}
	found := false
	for _, s := range slugs {
		if s == "templeos-5.03" {
			found = true
		}
	}
	if !found {
		t.Fatal("templeos-5.03 missing from edition list")
	}
}
