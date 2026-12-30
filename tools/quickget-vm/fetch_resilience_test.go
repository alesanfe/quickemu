// fetch_resilience_test.go — QEM-025: the .part staging contract under
// real failure injection. Every case asserts the FINAL state, not just
// the error: an interrupted download must leave a resumable .part and
// never a half-written dest; a failed write must not lose the staged
// bytes; a checksum mismatch must drop the .part entirely.
package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// rangeHandler serves payload with honest Range support: a request
// carrying `Range: bytes=N-` gets 206 + the tail, anything else gets
// the full body. truncateAfter, when >0, declares the full
// Content-Length but closes the body early — the client sees an
// unexpected EOF mid-download.
func rangeHandler(payload []byte, truncateAfter int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rg := r.Header.Get("Range"); rg != "" {
			var from int
			if _, err := fmt.Sscanf(rg, "bytes=%d-", &from); err == nil &&
				from >= 0 && from < len(payload) {
				remaining := payload[from:]
				w.Header().Set("Content-Range",
					fmt.Sprintf("bytes %d-%d/%d", from, len(payload)-1, len(payload)))
				w.Header().Set("Content-Length", strconv.Itoa(len(remaining)))
				w.WriteHeader(http.StatusPartialContent)
				if truncateAfter > 0 && truncateAfter < len(remaining) {
					w.Write(remaining[:truncateAfter])
					return
				}
				w.Write(remaining)
				return
			}
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if truncateAfter > 0 {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.Write(payload[:truncateAfter])
			return // declared length > sent bytes → unexpected EOF client-side
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.Write(payload)
	}
}

// TestFetchOnceInterruptedBodyRetainsPart: a connection dropped
// mid-body must leave the partial bytes in .part (resumable) and must
// not produce a dest.
func TestFetchOnceInterruptedBodyRetainsPart(t *testing.T) {
	payload := []byte(strings.Repeat("A", 1<<20))
	srv := httptest.NewServer(rangeHandler(payload, 400<<10))
	defer srv.Close()
	dir := t.TempDir()
	part := filepath.Join(dir, "img.iso.part")
	if rc := fetchOnce(srv.URL+"/img.iso", part, ""); rc != 1 {
		t.Fatalf("truncated body must fail, rc=%d", rc)
	}
	st, err := os.Stat(part)
	if err != nil {
		t.Fatalf("interrupted download must retain .part for resume: %v", err)
	}
	if st.Size() == 0 || st.Size() >= int64(len(payload)) {
		t.Fatalf(".part size %d — want 0 < size < payload", st.Size())
	}
	if _, err := os.Stat(strings.TrimSuffix(part, ".part")); !os.IsNotExist(err) {
		t.Fatal("dest must not exist after an interrupted download")
	}
}

// TestFetchOnceResumesAfterInterrupt: the retained .part is picked up
// by the next fetchOnce via Range — proving the staged bytes are not
// re-downloaded and the file completes byte-exact.
func TestFetchOnceResumesAfterInterrupt(t *testing.T) {
	payload := []byte(strings.Repeat("B", 1<<20))
	var sawRange bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			sawRange = true
		}
		rangeHandler(payload, 0)(w, r)
	}))
	defer srv.Close()
	srvTrunc := httptest.NewServer(rangeHandler(payload, 300<<10))
	defer srvTrunc.Close()
	dir := t.TempDir()
	part := filepath.Join(dir, "img.iso.part")
	if rc := fetchOnce(srvTrunc.URL+"/img.iso", part, ""); rc != 1 {
		t.Fatalf("first fetchOnce rc=%d", rc)
	}
	if rc := fetchOnce(srv.URL+"/img.iso", part, ""); rc != 0 {
		t.Fatalf("resume fetchOnce rc=%d", rc)
	}
	got, err := os.ReadFile(part)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("resumed .part corrupt: %d bytes, want %d identical",
			len(got), len(payload))
	}
	if !sawRange {
		t.Fatal("resume must send a Range header for the retained .part")
	}
}

// TestFetchOnceWriteFailureKeepsPart: RLIMIT_FSIZE makes the staged
// write fail with EFBIG — the same error branch ENOSPC takes (the
// kernel returns a write error either way; fetchOnce cannot and does
// not distinguish them). Asserts .part survives the failed write and
// a later fetchOnce completes it once the limit is lifted.
func TestFetchOnceWriteFailureKeepsPart(t *testing.T) {
	if os.Getenv("QE_FETCH_RLIMIT_HELPER") == "1" {
		// SIGXFSZ must be ignored or the kernel kills the helper at
		// the limit instead of returning EFBIG to Write.
		signal.Ignore(syscall.SIGXFSZ)
		defer signal.Reset(syscall.SIGXFSZ)
		var orig syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &orig); err != nil {
			t.Skipf("RLIMIT_FSIZE unsupported: %v", err)
		}
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE,
			&syscall.Rlimit{Cur: 1 << 20, Max: orig.Max}); err != nil {
			t.Skipf("cannot set RLIMIT_FSIZE: %v", err)
		}
		if rc := fetchOnce(os.Getenv("QE_FETCH_RLIMIT_URL"),
			os.Getenv("QE_FETCH_RLIMIT_PART"), ""); rc != 1 {
			t.Fatalf("over-limit write must fail, rc=%d", rc)
		}
		return
	}

	payload := []byte(strings.Repeat("C", 3<<20))
	srv := httptest.NewServer(rangeHandler(payload, 0))
	defer srv.Close()
	dir := t.TempDir()
	part := filepath.Join(dir, "img.iso.part")

	// RLIMIT_FSIZE is process-wide and the test runner's cache log
	// lives in this process too: a fixed 1MiB cap can make the final
	// log flush fail after every test has passed. Inject the limit in
	// a child test binary instead; the parent only observes the file.
	helper := exec.Command(os.Args[0], "-test.run=^TestFetchOnceWriteFailureKeepsPart$")
	helper.Env = append(os.Environ(),
		"QE_FETCH_RLIMIT_HELPER=1",
		"QE_FETCH_RLIMIT_URL="+srv.URL+"/img.iso",
		"QE_FETCH_RLIMIT_PART="+part)
	out, err := helper.CombinedOutput()
	if strings.Contains(string(out), "RLIMIT_FSIZE unsupported") ||
		strings.Contains(string(out), "cannot set RLIMIT_FSIZE") {
		t.Skipf("RLIMIT_FSIZE unavailable in helper: %s", out)
	}
	if err != nil {
		t.Fatalf("rlimited fetch helper: %v\n%s", err, out)
	}

	st, err := os.Stat(part)
	if err != nil {
		t.Fatalf("failed write must retain .part: %v", err)
	}
	if st.Size() > 1<<20 {
		t.Fatalf(".part grew past the rlimit: %d", st.Size())
	}
	if rc := fetchOnce(srv.URL+"/img.iso", part, ""); rc != 0 {
		t.Fatal("resume after write failure must succeed")
	}
	got, _ := os.ReadFile(part)
	if len(got) != len(payload) {
		t.Fatalf("resumed .part %d bytes, want %d", len(got), len(payload))
	}
}

// TestFetchHashMismatchDropsPart: a full download whose digest does
// not match must delete the .part — a corrupt payload is never left
// behind pretending to be resumable.
func TestFetchHashMismatchDropsPart(t *testing.T) {
	payload := []byte("payload-that-fails-verification")
	srv := httptest.NewServer(rangeHandler(payload, 0))
	defer srv.Close()
	dir := t.TempDir()
	part := filepath.Join(dir, "img.iso.part")
	bad := strings.Repeat("0", 64) // valid-length sha256, wrong value
	if rc := fetchOnce(srv.URL+"/img.iso", part, bad); rc != 1 {
		t.Fatalf("checksum mismatch must fail, rc=%d", rc)
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Fatal("mismatched .part must be removed, not left resumable")
	}
	// Correct digest of the same payload must pass.
	good := fmt.Sprintf("%x", sha256.Sum256(payload))
	if rc := fetchOnce(srv.URL+"/img.iso", part, good); rc != 0 {
		t.Fatalf("correct checksum must pass, rc=%d", rc)
	}
	if _, err := os.Stat(part); err != nil {
		t.Fatalf("verified .part must remain for rename: %v", err)
	}
}

// TestFetchRejectsNonHTTPSScheme: file://, ftp:// and friends must be
// refused before any network or filesystem side effect.
func TestFetchRejectsNonHTTPSScheme(t *testing.T) {
	dir := t.TempDir()
	for _, u := range []string{
		"file:///etc/passwd", "ftp://example.com/x", "gopher://x/",
		"://no-scheme", "not a url",
	} {
		if rc := fetch(u, filepath.Join(dir, "out"), ""); rc != 1 {
			t.Fatalf("%q must be rejected, rc=%d", u, rc)
		}
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 0 {
		t.Fatalf("rejected schemes left artifacts: %v", ents)
	}
}

// TestFetchRetriesAreBounded: a server that always fails must see
// exactly 3 attempts (curl --retry 3 parity) and leave no dest.
func TestFetchRetriesAreBounded(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	dir := t.TempDir()
	if rc := fetch(srv.URL+"/img.iso", filepath.Join(dir, "img.iso"), ""); rc != 1 {
		t.Fatalf("persistent 500 must fail, rc=%d", rc)
	}
	if calls != 3 {
		t.Fatalf("expected exactly 3 attempts, saw %d", calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "img.iso")); !os.IsNotExist(err) {
		t.Fatal("dest must not exist after bounded retries exhausted")
	}
	// .part may remain for a later resume — that is the contract.
	if _, err := os.Stat(filepath.Join(dir, "img.iso.part")); err != nil {
		t.Logf("note: .part absent after 500s (%v) — acceptable, empty", err)
	}
}

// TestFetchOnceMidBodyReset: a TCP reset mid-body must surface as a
// fetchOnce failure while retaining every byte received so far.
func TestFetchOnceMidBodyReset(t *testing.T) {
	payload := []byte(strings.Repeat("D", 512<<10))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.Write(payload[:100<<10])
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, _ := hj.Hijack()
			conn.Close() // RST mid-body
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	part := filepath.Join(dir, "img.iso.part")
	if rc := fetchOnce(srv.URL+"/img.iso", part, ""); rc != 1 {
		t.Fatalf("mid-body reset must fail, rc=%d", rc)
	}
	if st, err := os.Stat(part); err != nil || st.Size() == 0 {
		t.Fatalf(".part must retain the bytes received before reset: %v", err)
	}
}

// TestFetchRejectsHTMLISOPayload: scrape-type catalogs often carry no
// checksum, so a mirror answering 200 with an HTML interstitial used to
// be renamed to .iso and only blew up inside the provisioner's ISO
// parser (real KVM: bodhi prepare died on `volume descriptor !=
// "CD001"` — fragments of a web page). The fetch pipeline must reject
// non-ISO9660 .iso bodies and retry instead.
func TestFetchRejectsHTMLISOPayload(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><html><body><a class="x" href="/dl">s="br mirror</a></body></html>`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	dest := filepath.Join(dir, "img.iso")
	if rc := fetch(srv.URL+"/img.iso", dest, ""); rc != 1 {
		t.Fatalf("HTML payload must fail the .iso download, rc=%d", rc)
	}
	if calls != 3 {
		t.Fatalf("expected 3 bounded attempts, saw %d", calls)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("HTML must never be renamed to .iso")
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Fatal("rejected .part must be removed, not left resumable")
	}
}

// TestFetchRejectsShiftedISOPayload: a download carrying a garbage
// prefix can put CD001 at a later descriptor sector while sector 16
// holds junk — real KVM: mxlinux prepare died on `volume descriptor
// "/sche" != "CD001"`. The provisioner reads the PVD at exactly
// sector 16, so the gate must reject a descriptor that only appears
// further out — not accept it as "an ISO somewhere".
func TestFetchRejectsShiftedISOPayload(t *testing.T) {
	payload := make([]byte, 48*2048)
	copy(payload[16*2048:], "XXXXX/sche")    // garbage where the PVD must sit
	copy(payload[17*2048:], "\x01CD001\x01") // a real descriptor one sector late
	srv := httptest.NewServer(rangeHandler(payload, 0))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "img.iso")
	if rc := fetch(srv.URL+"/img.iso", dest, ""); rc != 1 {
		t.Fatalf("shifted CD001 must fail the .iso download, rc=%d", rc)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("rejected payload must never be renamed to .iso")
	}
}

// TestFetchAcceptsISO9660Payload: the same gate must let a real
// descriptor area through — CD001 at a volume-descriptor sector.
func TestFetchAcceptsISO9660Payload(t *testing.T) {
	payload := make([]byte, 48*2048)
	copy(payload[16*2048:], "\x01CD001\x01") // PVD: type 1 + CD001 + v1
	srv := httptest.NewServer(rangeHandler(payload, 0))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "img.iso")
	if rc := fetch(srv.URL+"/img.iso", dest, ""); rc != 0 {
		t.Fatalf("valid ISO9660 payload must pass, rc=%d", rc)
	}
	if st, err := os.Stat(dest); err != nil || st.Size() != int64(len(payload)) {
		t.Fatalf("dest size=%v err=%v", st, err)
	}
}

// TestResolveFinalURLSkipsRefererInterstitial: SourceForge's /files/
// page redirects file.iso -> file.iso/ -> file.iso/download, and the
// /download route answers a 200 text/html interstitial whenever the
// request carries a Referer — which is what net/http's own redirect
// loop injects on every hop. resolveFinalURL walks the chain with
// fresh Referer-free requests, so it must land on the mirror's real
// file endpoint, not the page.
func TestResolveFinalURLSkipsRefererInterstitial(t *testing.T) {
	payload := []byte(strings.Repeat("ISO", 4096))
	var mux = http.NewServeMux()
	// Mirror: the real bytes, range-capable.
	mux.Handle("/mirror/minino-x.iso", rangeHandler(payload, 0))
	// /download: HTML when a Referer slipped in (the net/http redirect
	// shape), a mirror redirect when the request is clean.
	mux.HandleFunc("/files/m/minino/minino-x.iso/download", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Referer") != "" {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><html><body>interstitial</body></html>`))
			return
		}
		http.Redirect(w, r, "/mirror/minino-x.iso", http.StatusFound)
	})
	// The two page-form hops SourceForge emits before /download.
	mux.HandleFunc("/files/m/minino/minino-x.iso/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/files/m/minino/minino-x.iso/download", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/files/m/minino/minino-x.iso", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/files/m/minino/minino-x.iso/", http.StatusMovedPermanently)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	page := srv.URL + "/files/m/minino/minino-x.iso"
	got := resolveFinalURL(page)
	wantSuffix := "/mirror/minino-x.iso"
	if !strings.HasSuffix(got, wantSuffix) {
		t.Fatalf("resolveFinalURL=%q, want suffix %q", got, wantSuffix)
	}
}

// TestFetchOnceBeatsRefererInterstitial: end-to-end proof — a page-form
// URL whose redirect chain passes a Referer-sensitive /download route
// must still yield the real payload, not the HTML page. Before
// resolveFinalURL the auto-following client carried Referer into
// /download, got the interstitial, and .part held ~112KB of markup.
func TestFetchOnceBeatsRefererInterstitial(t *testing.T) {
	payload := []byte(strings.Repeat("CD001-PAYLOAD-", 2048))
	var mux = http.NewServeMux()
	mux.Handle("/mirror/minino-x.iso", rangeHandler(payload, 0))
	mux.HandleFunc("/files/m/minino/minino-x.iso/download", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Referer") != "" {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><html><body>interstitial</body></html>`))
			return
		}
		http.Redirect(w, r, "/mirror/minino-x.iso", http.StatusFound)
	})
	mux.HandleFunc("/files/m/minino/minino-x.iso/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/files/m/minino/minino-x.iso/download", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/files/m/minino/minino-x.iso", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/files/m/minino/minino-x.iso/", http.StatusMovedPermanently)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	part := filepath.Join(dir, "minino-x.iso.part")
	page := srv.URL + "/files/m/minino/minino-x.iso"
	if rc := fetchOnce(page, part, ""); rc != 0 {
		t.Fatalf("fetchOnce rc=%d — interstitial must not break the download", rc)
	}
	got, err := os.ReadFile(part)
	if err != nil {
		t.Fatalf("read .part: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf(".part holds %d bytes, want the %d-byte payload — got head %q",
			len(got), len(payload), got[:min(40, len(got))])
	}
}
