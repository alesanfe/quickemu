// url_test.go — pure URL/template resolution + httptest-backed hash fetch.
package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib"
)

func TestFindLine(t *testing.T) {
	body := "junk\nabc123 sha256\nmore"
	if got := findLine(body, `([a-f0-9]{6})`, 1); got != "abc123" {
		t.Fatalf("field %q", got)
	}
	if got := findLine(body, `abc`, 0); got != "abc" {
		t.Fatalf("whole %q", got)
	}
	if got := findLine(body, `zzz`, 0); got != "" {
		t.Fatalf("miss %q", got)
	}
}

func TestResolveURLTemplate(t *testing.T) {
	e := &Entry{URL: "https://cdn/%RELEASE%/%EDITION%/%ARCH%",
		ISO: "img-%RELEASE%.iso"}
	full, hash := resolveURL(e, "3.20", "virt", "amd64")
	if full != "https://cdn/3.20/virt/amd64/img-3.20.iso" || hash != "" {
		t.Fatalf("template %q %q", full, hash)
	}
	// Trailing-slash base joins without extra separator.
	e2 := &Entry{URL: "https://cdn/base/", ISO: "a.iso"}
	if full, _ = resolveURL(e2, "", "", "amd64"); full != "https://cdn/base/a.iso" {
		t.Fatalf("slash join %q", full)
	}
	// QArch swaps tokens.
	e3 := &Entry{URL: "https://cdn/%ARCH%/", ISO: "a.iso"}
	if full, _ = resolveURL(e3, "", "", "amd64"); !strings.Contains(full, "amd64") {
		t.Fatalf("plain arch %q", full)
	}
	e3.QArch = true
	if full, _ = resolveURL(e3, "", "", "amd64"); !strings.Contains(full, "x86_64") {
		t.Fatalf("qarch amd64 %q", full)
	}
	if full, _ = resolveURL(e3, "", "", "arm64"); !strings.Contains(full, "aarch64") {
		t.Fatalf("qarch arm64 %q", full)
	}
	if full, _ = resolveURL(&Entry{}, "", "", ""); full != "" {
		t.Fatalf("empty %q", full)
	}
}

func TestResolveURLArtifactISO(t *testing.T) {
	e := &Entry{URL: "https://cdn/%RELEASE%", ISO: "Solus-%EDITION%-Release-%RELEASE%.iso",
		Metadata: map[string]any{"artifacts": []any{
			map[string]any{"release": "4.4", "edition": "Budgie", "iso": "Solus-4.4-Budgie.iso"},
			map[string]any{"release": "2026-04-18", "edition": "Budgie"},
		}}}
	// Pinned artifact overrides the template.
	full, _ := resolveURL(e, "4.4", "Budgie", "amd64")
	if full != "https://cdn/4.4/Solus-4.4-Budgie.iso" {
		t.Fatalf("override %q", full)
	}
	// Artifact without "iso" falls back to the template.
	full, _ = resolveURL(e, "2026-04-18", "Budgie", "amd64")
	if full != "https://cdn/2026-04-18/Solus-Budgie-Release-2026-04-18.iso" {
		t.Fatalf("template %q", full)
	}
	// No matching artifact → template.
	full, _ = resolveURL(e, "4.5", "Budgie", "amd64")
	if full != "https://cdn/4.5/Solus-Budgie-Release-4.5.iso" {
		t.Fatalf("miss %q", full)
	}
}

func TestResolveURLHash(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("img-1.iso  deadbeef" + strings.Repeat("0", 56) + "\n"))
	}))
	defer srv.Close()
	e := &Entry{URL: "https://cdn/", ISO: "img-%RELEASE%.iso",
		HashURL: srv.URL + "/SUMS"}
	full, hash := resolveURL(e, "1", "", "amd64")
	if !strings.HasSuffix(full, "img-1.iso") || len(hash) != 64 {
		t.Fatalf("hash resolve %q %q", full, hash)
	}
	// Explicit HashRE wins over the iso-derived default.
	e.HashRE = `([0-9a-f]{6})`
	_, hash = resolveURL(e, "1", "", "amd64")
	if hash != "deadbe" {
		t.Fatalf("hashre %q", hash)
	}
	// Broken hash source → empty hash, still resolves URL.
	e.HashURL = srv.URL + "/missing"
	srv.Close()
	_, hash = resolveURL(e, "1", "", "amd64")
	if hash != "" {
		t.Fatalf("bad hash %q", hash)
	}
}

func TestFindHash(t *testing.T) {
	sha := strings.Repeat("a", 64)
	// hash-first "sha  name" (Bash `cut -d' ' -f1` order).
	if h := findHash(sha+"  img-1.iso\n", "img-1.iso"); h != sha {
		t.Fatalf("hash-first %q", h)
	}
	// name-first "name  sha" (MD5SUMS order).
	if h := findHash("img-1.iso  "+sha+"\n", "img-1.iso"); h != sha {
		t.Fatalf("name-first %q", h)
	}
	// bare-hash file with no ISO mention.
	if h := findHash(sha+"\n", "img-1.iso"); h != sha {
		t.Fatalf("bare-hash %q", h)
	}
	// ISO named elsewhere but never on a hash line → no match.
	if h := findHash("img-1.iso is great\n"+sha+"  other.iso\n", "img-1.iso"); h != "" {
		t.Fatalf("non-matching iso should yield no hash, got %q", h)
	}
	// BSD format: "SHA256 (name) = hash".
	if h := findHash("SHA256 (img-1.iso) = "+sha+"\n", "img-1.iso"); h != sha {
		t.Fatalf("bsd sums %q", h)
	}
	// grep -v .xz parity: an <iso>.xz row is not the iso itself.
	xz := strings.Repeat("b", 64)
	body := "SHA256 (img-1.iso.xz) = " + xz + "\nSHA256 (img-1.iso) = " + sha + "\n"
	if h := findHash(body, "img-1.iso"); h != sha {
		t.Fatalf("xz exclusion %q", h)
	}
}

// TestTrustOf: HP-04 A–E rubric — hash provenance decides the grade:
// same-origin https hash_url → A, weaker hash channels → B, scrape →
// C (opaque), no hash → D, unresolvable → E.
func TestTrustOf(t *testing.T) {
	sums := "img-1.iso  deadbeef" + strings.Repeat("0", 56) + "\n"
	stubSums := func() {
		old := fetchString
		fetchString = func(string) (string, error) { return sums, nil }
		t.Cleanup(func() { fetchString = old })
	}

	// Same-origin https hash source → A.
	stubSums()
	a := &Entry{URL: "https://cdn.example.com/dl/", ISO: "img-%RELEASE%.iso",
		HashURL: "https://cdn.example.com/SHA256SUMS"}
	if got := trustOf(a, "1", "", "amd64"); got != "A" {
		t.Fatalf("same-origin https = %q, want A", got)
	}
	// Sub/super-domain counts as same publishing origin → A.
	sub := &Entry{URL: "https://cdn.example.com/x.iso",
		HashURL: "https://example.com/SHA256SUMS"}
	if got := trustOf(sub, "", "", "amd64"); got != "A" {
		t.Fatalf("subdomain origin = %q, want A", got)
	}
	// Cross-origin hash source → B.
	cross := &Entry{URL: "https://cdn/x.iso",
		HashURL: "https://sums.other.org/SHA256SUMS"}
	if got := trustOf(cross, "", "", "amd64"); got != "B" {
		t.Fatalf("cross-origin = %q, want B", got)
	}
	// Cleartext hash channel → B even on the same host.
	clr := &Entry{URL: "https://cdn/x.iso",
		HashURL: "http://cdn/SHA256SUMS"}
	if got := trustOf(clr, "", "", "amd64"); got != "B" {
		t.Fatalf("cleartext hash src = %q, want B", got)
	}
	// No hash source at all → D.
	if got := trustOf(&Entry{URL: "https://cdn/x.iso"}, "", "", "amd64"); got != "D" {
		t.Fatalf("hashless source %q", got)
	}
	// Unresolvable entry → E.
	if got := trustOf(&Entry{}, "", "", "amd64"); got != "E" {
		t.Fatalf("empty entry %q, want E", got)
	}

	// Live fetch path: a real httptest server proves the hash
	// actually resolves — cleartext http srv grades B.
	old := fetchString
	defer func() { fetchString = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sums))
	}))
	defer srv.Close()
	fetchString = func(u string) (string, error) { return qelib.FetchString(u, 4<<20) }
	e := &Entry{URL: "https://cdn/", ISO: "img-%RELEASE%.iso",
		HashURL: srv.URL + "/SUMS"}
	if got := trustOf(e, "1", "", "amd64"); got != "B" {
		t.Fatalf("live http hash src = %q, want B", got)
	}
	// Broken hash source → probe yields no hash → D.
	bad := &Entry{URL: "https://cdn/", ISO: "i.iso", HashURL: srv.URL + "/gone"}
	srv.Close()
	if got := trustOf(bad, "", "", "amd64"); got != "D" {
		t.Fatalf("failed probe %q", got)
	}
}

func TestExpandVars(t *testing.T) {
	cases := map[string]string{
		"${URL}/x":        "BASE/x",
		"${BASE}":         "BASE",
		"${ISO}":          "ISO",
		"${ISONAME}":      "ISO",
		"${edition}":      "ed",
		"${ED_UPPER}":     "ED",
		"${README}":       "README",
		"${VER_MAJ}":      "3",
		"${VER_MIN}":      "20",
		"${RELEASE#3.}":   "20",
		"${RELEASE:0:3}":  "3.2",
		"${RELEASE:2}":    "20",
		"${RELEASE//./-}": "3-20",
		"${ISO//IS/x}":    "xO",
		"plain":           "plain",
		"${RELEASE:9:2}":  "",
		"${UNKNOWN}":      "${UNKNOWN}",
	}
	for in, want := range cases {
		if got := expandVars(in, "BASE", "ISO", "3.20", "ed"); got != want {
			t.Errorf("expandVars(%q)=%q want %q", in, got, want)
		}
	}
}

// Regression: catalog-driven templates/regexes must not crash the tool —
// ${RELEASE:off:len} accepted a negative offset (release[-1:] panic) and
// findLine compiled the catalog's hash_re with MustCompile (panic on an
// invalid pattern). Both now degrade to empty results.
func TestHostileCatalogInputs(t *testing.T) {
	if got := expandVars("${RELEASE:-1:2}", "BASE", "ISO", "3.20", "ed"); got != "" {
		t.Fatalf("negative offset %q", got)
	}
	if got := expandVars("${RELEASE:-1}", "BASE", "ISO", "3.20", "ed"); got != "" {
		t.Fatalf("negative bare offset %q", got)
	}
	if got := findLine("abc", "(", 0); got != "" {
		t.Fatalf("invalid regex %q", got)
	}
	// End to end: an entry whose hash_re does not compile still resolves.
	e := &Entry{URL: "https://cdn/", ISO: "a.iso",
		HashURL: "http://127.0.0.1:1/x", HashRE: "("}
	if full, _ := resolveURL(e, "1", "", "amd64"); full == "" {
		t.Fatal("resolveURL must survive a broken hash_re")
	}
}
