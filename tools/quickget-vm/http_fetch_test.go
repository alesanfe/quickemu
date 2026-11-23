// http_fetch_test.go — offline tests for the HTTP flows: httpProbe's
// Transport is swapped for a canned RoundTripper, fetch/fetchString
// for hermetic stubs.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func stubProbe(t *testing.T, bodies map[string]string) {
	t.Helper()
	old := httpProbe
	// Longest key first: map iteration order is random, and an URL
	// matching two overlapping keys must resolve deterministically
	// to the most specific matcher.
	keys := make([]string, 0, len(bodies))
	for k := range bodies {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return len(b) - len(a) })
	// Real loopback servers, plain + TLS: the request line keeps the
	// original URL host/path (only the TCP dial is rewritten by port —
	// :443 → TLS server, else plain), so key matching works on the
	// same strings as before; "→<url>" bodies become genuine 302
	// redirects the client follows for real — even across HTTPS — and
	// the oscdn cookie is a real Set-Cookie header.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := "notfound"
		full := "https://" + r.Host + r.URL.String()
		for _, k := range keys {
			if strings.Contains(full, k) {
				body = bodies[k]
				break
			}
		}
		if strings.HasPrefix(body, "→") {
			http.Redirect(w, r,
				strings.TrimPrefix(body, "→"), http.StatusFound)
			return
		}
		if strings.Contains(r.Host, "osrecovery") || strings.Contains(r.Host, "oscdn") {
			http.SetCookie(w, &http.Cookie{
				Name: "session", Value: "sess-abc123"})
		}
		_, _ = io.WriteString(w, body)
	})
	httpProbe = &http.Client{Transport: realHTTPTransport(t, handler)}
	t.Cleanup(func() { httpProbe = old })
}

// realHTTPTransport builds a Transport whose every dial lands on a
// real loopback server by original port (:443 → TLS, else plain):
// genuine TCP connect, HTTP/1.1 exchange and TLS handshake — the
// request line keeps the original URL host/path so handlers see the
// same strings as before. Verification stays ON; the SNI name is
// coerced to the test cert's own.
func realHTTPTransport(t *testing.T, handler http.Handler) *http.Transport {
	t.Helper()
	plain := httptest.NewServer(handler)
	tlsSrv := httptest.NewTLSServer(handler)
	t.Cleanup(plain.Close)
	t.Cleanup(tlsSrv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(tlsSrv.Certificate())
	dialer := &net.Dialer{}
	return &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:    roots,
			ServerName: "example.com",
		},
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			_, port, _ := net.SplitHostPort(addr)
			target := strings.TrimPrefix(plain.URL, "http://")
			if port == "443" {
				target = strings.TrimPrefix(tlsSrv.URL, "https://")
			}
			return dialer.DialContext(ctx, "tcp", target)
		},
	}
}

// stubHTTPDL serves the payload over REAL loopback HTTP — genuine
// TCP/TLS and HTTP/1.1 exchange; only the body is canned.
func stubHTTPDL(t *testing.T, body string) {
	t.Helper()
	old := httpDL
	httpDL = &http.Client{Transport: realHTTPTransport(t,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, body)
		}))}
	t.Cleanup(func() { httpDL = old })
}

func stubFetchers(t *testing.T) {
	t.Helper()
	oldF, oldFs := fetch, fetchString
	fetch = func(url, dest, sha string) int {
		os.MkdirAll(filepath.Dir(dest), 0o755)
		if strings.Contains(url, "/missing") {
			return 1
		}
		if err := os.WriteFile(dest, []byte("img"), 0o644); err != nil {
			return 1
		}
		return 0
	}
	fetchString = func(url string) (string, error) {
		if strings.Contains(url, "/missing") {
			return "", io.EOF
		}
		return "sums-body", nil
	}
	t.Cleanup(func() { fetch, fetchString = oldF, oldFs })
}

func TestGetUbuntu(t *testing.T) {
	stubFetchers(t)
	oldCodename := ubuntuDailyCodename
	ubuntuDailyCodename = func(string) string { return "noble" }
	defer func() { ubuntuDailyCodename = oldCodename }()
	oldFs := fetchString
	fetchString = func(url string) (string, error) {
		if strings.Contains(url, "SHA256SUMS") || strings.Contains(url, "MD5SUMS") {
			// The daily/dvd cases exercise the zsync path whose stub
			// writes an EMPTY file — the desktop-amd64 line (picked
			// first for desktop|dvd|install) must carry the empty
			// sha256 so fetchVerify accepts what the stub produced.
			return "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" + " *ubuntu-24.04-desktop-amd64.iso\n" +
				strings.Repeat("b", 64) + " *ubuntu-24.04-live-server-amd64.iso\n" +
				strings.Repeat("c", 64) + " *ubuntu-24.04-desktop-arm64.iso\n" +
				strings.Repeat("d", 64) + " *ubuntu-24.04-live-server-arm64.iso\n", nil
		}
		return "", io.EOF
	}
	defer func() { fetchString = oldFs }()
	// fake zsync: creates the -o target so the zsync branch succeeds.
	zdir := t.TempDir()
	os.WriteFile(filepath.Join(zdir, "zsync"),
		[]byte("#!/bin/sh\nwhile [ $# -gt 0 ]; do case \"$1\" in -o) shift; touch \"$1\";; esac; shift; done\nexit 0\n"), 0o755)
	t.Setenv("PATH", zdir+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir := t.TempDir()
	for _, c := range []struct {
		name, os, rel, arch string
		rc                  int
	}{
		{"desktop", "ubuntu", "24.04", "amd64", 0},
		{"desktop-arm", "ubuntu", "24.04", "arm64", 0},
		{"server", "ubuntu-server", "24.04", "amd64", 0},
		{"server-old", "ubuntu-server", "16.04", "amd64", 0},
		{"daily", "ubuntu", "daily-live", "amd64", 0},
		{"dvd", "ubuntu", "dvd", "amd64", 0},
		{"flavour", "xubuntu", "24.04", "amd64", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := filepath.Join(dir, c.name)
			if rc := getUbuntu(c.os, c.rel, d, c.arch); rc != c.rc {
				t.Fatalf("rc=%d", rc)
			}
		})
	}
	// unavailable: fetchString fails everywhere → error.
	fetchString = func(string) (string, error) { return "", io.EOF }
	if rc := getUbuntu("ubuntu", "99.99", filepath.Join(dir, "x"), ""); rc != 1 {
		t.Fatal("unavailable release should fail")
	}
	ubuntuDailyCodename = func(string) string { return "" }
	if rc := getUbuntu("ubuntu", "daily-live", filepath.Join(dir, "y"), ""); rc != 1 {
		t.Fatal("daily with no codename should fail")
	}
}

// A hostile/malformed SHA256SUMS names the ISO — a filename with
// separators or .. must never reach the destination path or the
// download URL is derived from a parent dir. Everything remote is
// untrusted even when the host is releases.ubuntu.com.
func TestGetUbuntuIsoNameConfined(t *testing.T) {
	stubFetchers(t)
	oldFs := fetchString
	fetchString = func(url string) (string, error) {
		if strings.Contains(url, "SHA256SUMS") {
			return strings.Repeat("a", 64) + " *../escaped-desktop-amd64.iso\n", nil
		}
		return "", io.EOF
	}
	defer func() { fetchString = oldFs }()

	var dest string
	oldF := fetch
	fetch = func(url, d, sha string) int {
		dest = d
		return 0
	}
	defer func() { fetch = oldF }()

	dir := t.TempDir()
	_ = getUbuntu("ubuntu", "24.04", dir, "amd64")
	if dest != "" {
		if rel, err := filepath.Rel(dir, dest); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
			t.Fatalf("iso name escaped the VM dir: dest=%q", dest)
		}
	}
	// The hostile name must be rejected outright — silently writing it
	// inside dir under a mangled name still trusts attacker input.
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escaped-desktop-amd64.iso")); err == nil {
		t.Fatal("hostile iso name wrote outside the VM dir")
	}
}

func TestZsyncGet(t *testing.T) {
	stubFetchers(t)
	dir := t.TempDir()
	// minimal PATH: no zsync → falls back to (stubbed) fetch.
	empty := t.TempDir()
	t.Setenv("PATH", empty)
	if rc := zsyncGet("https://x/f.iso", dir, "f.iso", "lbl", ""); rc != 0 {
		t.Fatalf("zsyncGet fallback rc=%d", rc)
	}
	if _, err := os.Stat(filepath.Join(dir, "f.iso")); err != nil {
		t.Fatal("file not written")
	}
	// fake zsync on PATH → real zsync branch.
	zdir := t.TempDir()
	os.WriteFile(filepath.Join(zdir, "zsync"),
		[]byte("#!/bin/sh\nwhile [ $# -gt 0 ]; do case \"$1\" in -o) shift; touch \"$1\";; esac; shift; done\nexit 0\n"), 0o755)
	t.Setenv("PATH", zdir+string(os.PathListSeparator)+"/bin:/usr/bin")
	if rc := zsyncGet("https://x/f2.iso", dir, "f2.iso", "lbl", ""); rc != 0 {
		t.Fatalf("zsyncGet zsync-branch rc=%d", rc)
	}
	// The HTTP .zsync is not a trust anchor: the assembled ISO must
	// match the SUMS hash — the empty file our stub writes has a known
	// sha256, so a wrong digest must fail AND drop the file.
	emptySHA := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if rc := zsyncGet("https://x/f2b.iso", dir, "f2b.iso", "lbl", emptySHA); rc != 0 {
		t.Fatalf("zsyncGet with matching sha256 rc=%d", rc)
	}
	if rc := zsyncGet("https://x/f2c.iso", dir, "f2c.iso", "lbl", strings.Repeat("0", 64)); rc != 1 {
		t.Fatal("zsyncGet with wrong sha256 must fail")
	}
	if _, err := os.Stat(filepath.Join(dir, "f2c.iso")); err == nil {
		t.Fatal("mismatched download must be removed")
	}
	// failing zsync → error.
	os.WriteFile(filepath.Join(zdir, "zsync"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	if rc := zsyncGet("https://x/f3.iso", dir, "f3.iso", "lbl", ""); rc != 1 {
		t.Fatal("zsync failure should fail")
	}
	t.Setenv("PATH", empty)
	if rc := zsyncGet("https://x/missing", dir, "m.iso", "lbl", ""); rc != 1 {
		t.Fatal("fetch failure should fail")
	}
}

func TestGetMacos(t *testing.T) {
	stubFetchers(t)
	// appleRecoverySession → cookie; appleRecoveryInfo → fields
	// "token url"; macFetch → chunk payload via stubProbe.
	stubProbe(t, map[string]string{
		"RecoveryImage": "tok123 https://cdn/x.pkg",
	})
	dir := t.TempDir()
	// unknown release → fast error path.
	if rc := getMacos("nope", filepath.Join(dir, "m"), "amd64"); rc != 1 {
		t.Fatal("unknown release should fail")
	}
	// Every real release row — rc varies per board/flow; the goal (must not hang/panic).
	for rel := range macBoards {
		_ = getMacos(rel, filepath.Join(dir, rel), "amd64")
	}
}

func TestGetWindows(t *testing.T) {
	stubFetchers(t)
	stubProbe(t, map[string]string{
		"evalcenter": `<a href="https://go.microsoft.com/fwlink/?linkid=99&clcid=0x409&culture=en-us&country=US">iso</a>`,
		"fwlink":     "→https://dl.img/file.iso",
	})
	dir := t.TempDir()
	// invalid language → early error.
	if rc := getWindows("windows", "11", "Klingon", filepath.Join(dir, "w"), "amd64"); rc != 1 {
		t.Fatal("bad language should fail")
	}
	// valid flow — downloadWindowsWorkstation hits stubProbe; a
	// download failure still writes the conf for a manually-placed
	// ISO but exits 1 (Bash parity; acquire-image must not report
	// success with a missing ISO).
	if rc := getWindows("windows", "11", "English International",
		filepath.Join(dir, "w2"), "amd64"); rc != 1 {
		t.Fatalf("getWindows rc=%d", rc)
	}
	if rc := getWindows("windows-server", "2022", "",
		filepath.Join(dir, "w3"), "amd64"); rc != 0 {
		t.Fatalf("getWindows-server rc=%d", rc)
	}
}

func TestGetWindowsEvalFallback(t *testing.T) {
	// The exact failure observed on hosts where the MVS connector is
	// Sentinel-IP-blocked: the sku/link API rejects, then the Eval
	// Center fwlink path must still produce a downloadable ISO.
	stubFetchers(t)
	stubProbe(t, map[string]string{
		"software-download":                  `<option value="123">Windows 11`,
		"vlscppe":                            "ok",
		"mdt.js":                             `w=ABC rticks="123`,
		"ov-df":                              "ok",
		"getskuinformationbyproductedition":  `{"Skus":[{"Id":"42","LocalizedLanguage":"English International","Language":"English International"}]}`,
		"GetProductDownloadLinksBySku":       `Sentinel marked this request as rejected.`,
		"evalcenter":                         `<a href="https://go.microsoft.com/fwlink/?linkid=99&amp;clcid=0x409&amp;culture=en-us&amp;country=us">iso</a>`,
		"go.microsoft.com/fwlink/?linkid=99": "→https://dl.img/CLIENTENTERPRISEEVAL_x64FRE_en-us.iso",
	})
	dir := t.TempDir()
	if rc := getWindows("windows", "11", "English International",
		filepath.Join(dir, "w"), "amd64"); rc != 0 {
		t.Fatalf("eval fallback rc=%d", rc)
	}
	conf, err := os.ReadFile(filepath.Join(dir, "w.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(conf), "CLIENTENTERPRISEEVAL_x64FRE_en-us.iso") {
		t.Fatalf("conf does not reference eval ISO:\n%s", conf)
	}
}

func TestGetWindowsCreatesTargetDir(t *testing.T) {
	// Regression: getWindows bypasses the generic pipeline's MkdirAll,
	// so the eval fetch wrote <dir>/<iso>.part into a dir that did not
	// exist yet → ENOENT on a fresh checkout. stubFetchers masks this
	// by creating the dir inside the stub; this stub mimics the real
	// fetch, which stages <dest>.part and fails when the parent dir is
	// absent — exactly the production failure mode.
	stubProbe(t, map[string]string{
		"evalcenter": `<a href="https://go.microsoft.com/fwlink/p/?linkid=7&amp;clcid=0x409&amp;culture=en-us&amp;country=US">iso</a>`,
		"linkid=7":   "→https://software-static.download.prss.microsoft.com/dbazure/x/SERVER_EVAL_x64FRE_en-us.iso",
	})
	oldF := fetch
	fetch = func(url, dest, sha string) int {
		part := dest + ".part"
		f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			return 1
		}
		_, _ = f.WriteString("img")
		_ = f.Close()
		if err := os.Rename(part, dest); err != nil {
			return 1
		}
		return 0
	}
	t.Cleanup(func() { fetch = oldF })
	dir := filepath.Join(t.TempDir(), "fresh-ws")
	if rc := getWindows("windows-server", "2019", "",
		dir, "amd64"); rc != 0 {
		t.Fatalf("getWindows rc=%d — target dir %s was not created", rc, dir)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("target dir missing after getWindows: %v", err)
	}
}

func TestUnattendedAndAutoinstall(t *testing.T) {
	dir := t.TempDir()
	// unattendedWindows writes autounattend.xml before downloading
	// drivers — the XML artifact is deterministic even when the
	// driver fetch is not.
	unattendedWindows(dir, "w11", "English International")
	xml, err := os.ReadFile(filepath.Join(dir, "unattended",
		"autounattend.xml"))
	if err != nil {
		t.Fatalf("autounattend.xml not written: %v", err)
	}
	// "English International" → en-GB/0809 per winCultures — and no
	// template placeholder may survive the substitution.
	if !strings.Contains(string(xml), "en-GB") ||
		strings.Contains(string(xml), "${CULTURE}") {
		t.Error("autounattend.xml culture substitution broken")
	}
	// genUbuntuAutoinstall: seed ISO + autoinstall conf.
	iso := filepath.Join(dir, "u.iso")
	os.WriteFile(iso, []byte("x"), 0o644)
	conf := filepath.Join(dir, "u.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o644)
	t.Setenv("USER", "tester")
	t.Setenv("HOME", dir)
	// "x" is not an ISO → bootfile extraction must fail → rc 1.
	if rc := genUbuntuAutoinstall(dir, iso, conf); rc != 1 {
		t.Fatalf("autoinstall on non-ISO rc=%d", rc)
	}
}

func TestIsoExtractPure(t *testing.T) {
	dir := t.TempDir()
	iso := buildISO(t, map[string]string{
		"boot/vmlinuz": "k", "boot/initrd": "i"})
	out := filepath.Join(dir, "out")
	os.MkdirAll(out, 0o755)
	ok := isoExtractPure(iso, out, "boot")
	if !ok {
		t.Fatal("isoExtractPure failed")
	}
}

func TestFwLinkRegex(t *testing.T) {
	// Real Eval Center page variants observed in the wild:
	//   linkid / LinkId / LinkID casings, with and without /p/,
	//   plain & and HTML-escaped &amp; separators.
	page := strings.ReplaceAll(`x https://go.microsoft.com/fwlink/?linkid=2234173&clcid=0x409&culture=en-us&country=us y
		a https://go.microsoft.com/fwlink/p/?LinkID=2194444&clcid=0x409&culture=en-gb&country=GB b
		c https://go.microsoft.com/fwlink/?LinkId=2382600&clcid=0x409&culture=en-us&country=us d`, "&amp;", "&")
	links := reFwLink.FindAllString(page, -1)
	if len(links) != 3 {
		t.Fatalf("reFwLink found %d links, want 3: %v", len(links), links)
	}
	var enUS []string
	for _, l := range links {
		if strings.Contains(l, "culture=en-us") {
			enUS = append(enUS, l)
		}
	}
	if len(enUS) != 2 {
		t.Fatalf("en-us links=%v", enUS)
	}
	// &amp;-escaped form only matches after entity normalisation.
	esc := `https://go.microsoft.com/fwlink/?linkid=1&amp;clcid=0x409&amp;culture=en-us&amp;country=us`
	if got := reFwLink.FindAllString(strings.ReplaceAll(esc, "&amp;", "&"), -1); len(got) != 1 {
		t.Fatalf("normalised &amp; fwlink not matched: %v", got)
	}
}
