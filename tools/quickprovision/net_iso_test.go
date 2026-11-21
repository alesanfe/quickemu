package main

// net_iso_test.go — net.go seed fetch/stash + iso.go codec edges: fetchFile, encodeInitramfs, isoPanicGuard.

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- fetchFile: the QE_FETCH_SEED stash ------------------------------

func TestFetchFileSeedStash(t *testing.T) {
	stash := t.TempDir()
	payload := []byte("stashed-boot-com")
	if err := os.WriteFile(filepath.Join(stash, "boot-com.iso"),
		payload, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QE_FETCH_SEED", stash)
	dir := t.TempDir()

	// Hardlink path: fresh dest, same filesystem.
	dest := filepath.Join(dir, "a.iso")
	// Unroutable URL proves the stash short-circuits before HTTP.
	if err := fetchFile("http://127.0.0.1:1/x/boot-com.iso", dest); err != nil {
		t.Fatalf("stash fetch: %v", err)
	}
	if b, _ := os.ReadFile(dest); string(b) != string(payload) {
		t.Fatalf("stash content=%q", b)
	}

	// Copy fallback: a pre-existing dest makes os.Link fail EEXIST,
	// so the open/create/copy branch must carry the payload.
	dest2 := filepath.Join(dir, "b.iso")
	os.WriteFile(dest2, []byte("old"), 0o644)
	if err := fetchFile("http://127.0.0.1:1/x/boot-com.iso", dest2); err != nil {
		t.Fatalf("stash copy: %v", err)
	}
	if b, _ := os.ReadFile(dest2); string(b) != string(payload) {
		t.Fatalf("copy content=%q", b)
	}

	// Stash miss falls through to HTTP.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("http-payload"))
	}))
	defer srv.Close()
	dest3 := filepath.Join(dir, "c.bin")
	if err := fetchFile(srv.URL+"/other.bin", dest3); err != nil {
		t.Fatalf("http fallback: %v", err)
	}
	if b, _ := os.ReadFile(dest3); string(b) != "http-payload" {
		t.Fatalf("http content=%q", b)
	}
}

// ---- encodeInitramfs: zstd codec + CreateTemp failure -----------------
// (gzip/none/xz/lz4 round-trips live in iso_engine_test.go's
// TestInitramfsCodecRoundTrip — zstd was the missing codec.)

func TestEncodeInitramfsZstd(t *testing.T) {
	raw := bytes.Repeat([]byte("zstd-payload-"), 32)
	p := filepath.Join(t.TempDir(), "ir.zst")
	if err := encodeInitramfs(p, codecZstd, raw); err != nil {
		t.Fatalf("encode zstd: %v", err)
	}
	if c, err := initramfsMagic(p); err != nil || c != codecZstd {
		t.Fatalf("zstd magic codec=%v err=%v", c, err)
	}
	got, err := decodeInitramfs(p, codecZstd)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("zstd roundtrip err=%v match=%v", err, bytes.Equal(got, raw))
	}
	// CreateTemp on an impossible dir → the entry error branch.
	if err := encodeInitramfs("/no/such/dir/x", codecGzip, []byte("x")); err == nil {
		t.Fatal("expected CreateTemp failure")
	}
}

// ---- isoPanicGuard: a parse panic becomes a named error ---------------

func TestISOPanicGuardCorrupt(t *testing.T) {
	// Truncated/garbage inputs must surface as errors — the vendored
	// parser can panic on malformed descriptors, the guard converts
	// that into "malformed ISO9660".
	bad := filepath.Join(t.TempDir(), "bad.iso")
	os.WriteFile(bad, []byte("NOTANISO"+string(make([]byte, 2048))), 0o644)
	for _, fn := range []func(string, string, string, []string) (map[string]string, error){
		extractBootfiles,
	} {
		if _, err := fn(bad, "", t.TempDir(), []string{"vmlinuz"}); err == nil {
			t.Fatal("corrupt ISO accepted")
		}
	}
	// isoPanicGuard directly: a panic inside f is recovered into err.
	var err error
	func() {
		defer isoPanicGuard("x.iso", &err)
		panic("boom")
	}()
	if err == nil || !strings.Contains(err.Error(), "malformed ISO9660") {
		t.Fatalf("guard err=%v", err)
	}
}

func TestFetchFileHTTPErrors(t *testing.T) {
	t.Setenv("QE_FETCH_SEED", t.TempDir()) // empty stash → HTTP path
	dir := t.TempDir()

	// Connection refused → http.Get error.
	if err := fetchFile("http://127.0.0.1:1/x.bin",
		filepath.Join(dir, "a")); err == nil {
		t.Fatal("dead host must fail")
	}
	// Non-200 → named status error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if err := fetchFile(srv.URL+"/x",
		filepath.Join(dir, "b")); err == nil ||
		!strings.Contains(err.Error(), "500") {
		t.Fatalf("500 err=%v", err)
	}
	// CreateTemp in a missing dir → error before any download.
	if err := fetchFile(srv.URL+"/x",
		filepath.Join(dir, "nope", "c")); err == nil {
		t.Fatal("missing dest dir must fail")
	}
}

// The /done webhook's guard matrix: wrong method, empty body,
// oversize payload and an unwritable marker dir each get their own
// status — only a real payload may drop .install-done.

func TestSeedServerDoneGuards(t *testing.T) {
	dir := t.TempDir()
	port, srv, err := startSeedHTTPServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	resp, err := http.Get(base + "/done")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /done=%d", resp.StatusCode)
	}
	resp, err = http.Post(base+"/done", "text/plain", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty POST=%d", resp.StatusCode)
	}
	big := strings.NewReader(strings.Repeat("x", 1<<20+2))
	resp, err = http.Post(base+"/done", "text/plain", big)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("big POST=%d", resp.StatusCode)
	}

	// Marker write failure → 500 (read-only dir).
	dir2 := t.TempDir()
	os.Chmod(dir2, 0o555)
	t.Cleanup(func() { os.Chmod(dir2, 0o755) })
	port2, srv2, err := startSeedHTTPServer(dir2)
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()
	resp, err = http.Post(fmt.Sprintf("http://127.0.0.1:%d/done", port2),
		"text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("ro POST=%d", resp.StatusCode)
	}
}

// Backslash traversal: %5c decodes into r.URL.Path but path.Base
// only splits on '/', so "a\..\..\x.eopkg" used to pass every check
// and reach FileServer — on Windows hosts '\' is a real separator
// and the request escaped the seed dir for any *.eopkg on disk.
func TestSeedHandlerRejectsBackslash(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "user-data"), []byte("ok"), 0o644)
	// A decoy outside the seed dir, .eopkg-suffixed so only the
	// path checks stand between it and the client.
	outside := filepath.Join(filepath.Dir(dir), "loot-"+filepath.Base(dir)+".eopkg")
	os.WriteFile(outside, []byte("SECRET"), 0o644)
	t.Cleanup(func() { os.Remove(outside) })

	h := seedHandler(dir)
	for _, p := range []string{
		`/a\..\..\loot-` + filepath.Base(dir) + `.eopkg`,
		`/..\..\loot-` + filepath.Base(dir) + `.eopkg`,
		`/%5c..%5c..%5cloot-` + filepath.Base(dir) + `.eopkg`,
	} {
		req := httptest.NewRequest(http.MethodGet, "http://x"+p, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "SECRET") {
			t.Fatalf("%q served %d: %q", p, rec.Code, rec.Body.String())
		}
	}
	// Sanity: the allowlisted file still serves.
	req := httptest.NewRequest(http.MethodGet, "http://x/user-data", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("user-data=%d %q", rec.Code, rec.Body.String())
	}
}

// waitSerialMatch's compile-error branch.
