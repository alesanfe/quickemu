package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// parTestBody is a deterministic payload: byte i = i%251 so content
// verification catches any range misplacement.
func parTestBody(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i % 251)
	}
	return b
}

// parseTestRange accepts "bytes=start-end" and "bytes=start-".
func parseTestRange(h string, size int64) (int64, int64, bool) {
	if !strings.HasPrefix(h, "bytes=") {
		return 0, 0, false
	}
	parts := strings.SplitN(h[6:], "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, 0, false
	}
	end := size - 1
	if parts[1] != "" {
		end, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return 0, 0, false
		}
	}
	if end >= size {
		end = size - 1
	}
	if end < start {
		return 0, 0, false
	}
	return start, end, true
}

// rangeServer serves body with HTTP Range support (206 + Content-Range).
func rangeServer(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rg := r.Header.Get("Range")
		if rg == "" {
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			w.Write(body)
			return
		}
		start, end, ok := parseTestRange(rg, int64(len(body)))
		if !ok {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(body)))
			w.WriteHeader(416)
			return
		}
		w.Header().Set("Content-Range",
			fmt.Sprintf("bytes %d-%d/%d", start, end, len(body)))
		w.WriteHeader(206)
		w.Write(body[start : end+1])
	}))
}

// noRangeServer always answers 200 with the full body — the classic
// single-stream path's assumption.
func noRangeServer(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.Write(body)
	}))
}

func parTestEnv(t *testing.T) {
	t.Helper()
	t.Setenv("QE_DL_PARALLEL", "4")
	old := parMinSize
	parMinSize = 4 << 10
	t.Cleanup(func() { parMinSize = old })
}

func TestFetchParallelAssembles(t *testing.T) {
	parTestEnv(t)
	body := parTestBody(300 << 10)
	srv := rangeServer(t, body)
	defer srv.Close()

	dir := t.TempDir()
	part := filepath.Join(dir, "x.iso.part")
	if rc := fetchOnce(srv.URL, part, ""); rc != 0 {
		t.Fatalf("fetchOnce rc=%d", rc)
	}
	got, err := os.ReadFile(part)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(body) {
		t.Fatal("assembled content mismatch")
	}
	if _, err := os.Stat(parSidecar(part)); !os.IsNotExist(err) {
		t.Fatal("sidecar should be removed after success")
	}
}

func TestFetchParallelResumesPrefix(t *testing.T) {
	parTestEnv(t)
	body := parTestBody(300 << 10)
	srv := rangeServer(t, body)
	defer srv.Close()

	dir := t.TempDir()
	part := filepath.Join(dir, "x.iso.part")
	// Sequential prefix already on disk, no sidecar: parallel must
	// treat [0,prefix) as done and fetch only the remainder.
	prefix := 100 << 10
	if err := os.WriteFile(part, body[:prefix], 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := fetchOnce(srv.URL, part, ""); rc != 0 {
		t.Fatalf("fetchOnce rc=%d", rc)
	}
	got, err := os.ReadFile(part)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(body) {
		t.Fatal("content mismatch after prefix resume")
	}
}

func TestFetchParallelResumesSidecar(t *testing.T) {
	parTestEnv(t)
	body := parTestBody(300 << 10)
	srv := rangeServer(t, body)
	defer srv.Close()

	dir := t.TempDir()
	part := filepath.Join(dir, "x.iso.part")

	// Simulate a killed parallel download: preallocated .part with
	// two ranges partially written and a matching sidecar.
	st := tileRanges(int64(len(body)), 0, 4)
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(int64(len(body))); err != nil {
		t.Fatal(err)
	}
	for i := range st.Ranges {
		r := &st.Ranges[i]
		switch i {
		case 0:
			r.D = (r.E - r.S + 1) / 2
		case 1:
			r.D = (r.E - r.S + 1) / 4
		}
		if r.D > 0 {
			if _, err := f.WriteAt(body[r.S:r.S+r.D], r.S); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.Close()
	sc := parSidecar(part)
	if err := saveParState(sc, st); err != nil {
		t.Fatal(err)
	}

	if rc := fetchOnce(srv.URL, part, ""); rc != 0 {
		t.Fatalf("fetchOnce rc=%d", rc)
	}
	got, err := os.ReadFile(part)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(body) {
		t.Fatal("content mismatch after sidecar resume")
	}
}

func TestFetchParallelFallsBackNoRanges(t *testing.T) {
	parTestEnv(t)
	body := parTestBody(300 << 10)
	srv := noRangeServer(t, body)
	defer srv.Close()

	dir := t.TempDir()
	part := filepath.Join(dir, "x.iso.part")
	if rc := fetchOnce(srv.URL, part, ""); rc != 0 {
		t.Fatalf("fetchOnce rc=%d", rc)
	}
	got, err := os.ReadFile(part)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(body) {
		t.Fatal("content mismatch on single-stream fallback")
	}
	if _, err := os.Stat(parSidecar(part)); !os.IsNotExist(err) {
		t.Fatal("no sidecar should exist on the serial path")
	}
}

func TestFetchParallelSmallFileStaysSerial(t *testing.T) {
	parTestEnv(t)
	body := parTestBody(2 << 10) // below parMinSize (4KiB)
	srv := rangeServer(t, body)
	defer srv.Close()

	dir := t.TempDir()
	part := filepath.Join(dir, "x.iso.part")
	if rc := fetchOnce(srv.URL, part, ""); rc != 0 {
		t.Fatalf("fetchOnce rc=%d", rc)
	}
	if _, err := os.Stat(parSidecar(part)); !os.IsNotExist(err) {
		t.Fatal("small file must not create a sidecar")
	}
	got, err := os.ReadFile(part)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(body) {
		t.Fatal("content mismatch")
	}
}

func TestFetchParallelHTTPError(t *testing.T) {
	parTestEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
	}))
	defer srv.Close()

	dir := t.TempDir()
	part := filepath.Join(dir, "x.iso.part")
	if rc := fetchOnce(srv.URL, part, ""); rc == 0 {
		t.Fatal("expected failure on HTTP 404")
	}
}

func TestParConns(t *testing.T) {
	t.Setenv("QE_DL_PARALLEL", "")
	if got := parConns(); got != parDefaultConn {
		t.Fatalf("default=%d", got)
	}
	t.Setenv("QE_DL_PARALLEL", "0")
	if got := parConns(); got != 0 {
		t.Fatalf("disabled=%d", got)
	}
	t.Setenv("QE_DL_PARALLEL", "100")
	if got := parConns(); got != parMaxConn {
		t.Fatalf("clamped=%d", got)
	}
}
