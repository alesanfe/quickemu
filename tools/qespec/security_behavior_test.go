package qespec

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---- spec/security/adversarial_download_spec.sh ----
//
// Behavioral adversarial coverage: the real quickgetc binary against
// hostile local HTTP servers — the defenses web.sh enforced are proven
// by what the download DOES (refuse, bound, verify, confine), not by
// grepping source for the pattern that used to implement them. The
// client-level redirect/scheme guard also has unit coverage in
// tools/qelib/http_test.go; this file proves the wiring end-to-end.

// qgcHostileEnv is qgcSetup's hermetic shape pointed at a caller-chosen
// handler: catalog override + cwd, no shared fixture assumptions.
func qgcHostileEnv(t *testing.T, handler http.HandlerFunc, catalogExtra string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	os.MkdirAll(cache, 0o755)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	cat := fmt.Sprintf(`[{"name":"evilos","pretty_name":"EvilOS","guest_os":"linux",
 "homepage":"https://evil.example","description":"hostile",
 "releases":[{"release":"1.0","edition":null,"arch":"x86_64","ram":268435456,
  "iso":[{"web":{"url":"%s/payload.iso","file_name":"payload.iso"%s}}]}]}]`,
		srv.URL, catalogExtra)
	Write(t, cache, "quickget_data.json", cat)
	return dir, cache
}

func qgcHostileRun(t *testing.T, dir, cache string, args ...string) Result {
	t.Helper()
	return Run(t, "quickgetc",
		[]RunOpt{InDir(dir), Env("XDG_CACHE_HOME=" + cache)},
		args...)
}

// A 302 to file:// must be refused by the redirect scheme guard —
// the payload never reaches the filesystem.
func TestAdversarialRedirectToFileRefused(t *testing.T) {
	dir, cache := qgcHostileEnv(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
	}, "")
	r := qgcHostileRun(t, dir, cache, "--download", "evilos", "1.0")
	if r.OK() {
		t.Fatal("download through file:// redirect succeeded")
	}
	if _, err := os.Stat(filepath.Join(dir, "payload.iso")); !os.IsNotExist(err) {
		t.Fatal("redirected payload landed on disk")
	}
}

// A redirect loop must terminate via the hop bound, not hang.
func TestAdversarialRedirectLoopBounded(t *testing.T) {
	var hops int
	dir, cache := qgcHostileEnv(t, func(w http.ResponseWriter, r *http.Request) {
		hops++
		http.Redirect(w, r, "/payload.iso", http.StatusFound)
	}, "")
	done := make(chan Result, 1)
	go func() {
		done <- qgcHostileRun(t, dir, cache, "--download", "evilos", "1.0")
	}()
	select {
	case r := <-done:
		if r.OK() {
			t.Fatal("redirect loop download succeeded")
		}
	case <-time.After(60 * time.Second):
		t.Fatal("redirect loop was not bounded — download hung")
	}
	if hops > 30 {
		t.Fatalf("redirect guard allowed %d hops, want ≤ ~20 (two clients × 10)", hops)
	}
}

// A catalog checksum that does not match the served bytes must fail
// the download — integrity is verified, not assumed.
func TestAdversarialChecksumMismatchRejected(t *testing.T) {
	payload := []byte("not-the-payload-the-catalog-promised")
	dir, cache := qgcHostileEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
		w.Write(payload)
	}, `,"checksum":"`+strings.Repeat("0", 64)+`"`)
	r := qgcHostileRun(t, dir, cache, "--download", "evilos", "1.0")
	if r.OK() {
		t.Fatal("checksum-mismatched download succeeded")
	}
}

// A file_name that escapes the work dir must be refused before any
// write — catalog data is untrusted input.
func TestAdversarialFileNameTraversalRefused(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	os.MkdirAll(cache, 0o755)
	payload := []byte("x")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	}))
	defer srv.Close()
	Write(t, cache, "quickget_data.json", fmt.Sprintf(`[{"name":"evilos","pretty_name":"EvilOS","guest_os":"linux",
 "homepage":"https://evil.example","description":"hostile",
 "releases":[{"release":"1.0","edition":null,"arch":"x86_64","ram":268435456,
  "iso":[{"web":{"url":"%s/p.bin","file_name":"../escape.iso"}}]}]}]`, srv.URL))
	r := qgcHostileRun(t, dir, cache, "--download", "evilos", "1.0")
	if r.OK() {
		t.Fatal("traversal file_name accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "escape.iso")); !os.IsNotExist(err) {
		t.Fatal("file escaped the work dir")
	}
}

// A file:// URL planted directly in the catalog must fail at the
// transport — no local-file reads through the downloader.
func TestAdversarialDirectFileSchemeRefused(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	os.MkdirAll(cache, 0o755)
	Write(t, cache, "quickget_data.json", `[{"name":"evilos","pretty_name":"EvilOS","guest_os":"linux",
 "homepage":"https://evil.example","description":"hostile",
 "releases":[{"release":"1.0","edition":null,"arch":"x86_64","ram":268435456,
  "iso":[{"web":{"url":"file:///etc/hostname","file_name":"stolen.iso"}}]}]}]`)
	r := qgcHostileRun(t, dir, cache, "--download", "evilos", "1.0")
	if r.OK() {
		t.Fatal("file:// catalog URL downloaded")
	}
	if _, err := os.Stat(filepath.Join(dir, "stolen.iso")); !os.IsNotExist(err) {
		t.Fatal("file:// payload landed on disk")
	}
}
