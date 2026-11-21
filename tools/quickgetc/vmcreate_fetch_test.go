// vmcreate_fetch_test.go — fetchInput over httptest: remote image
// fetch for --create-config. Local-path branches live in
// main_test.go's createConfig coverage.
package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFetchInput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/disk.iso":
			w.Write([]byte("iso-bytes"))
		case "/redir":
			http.Redirect(w, r, "/disk.iso", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()

	// Happy path: downloads and returns the joined local path.
	got, ok := fetchInput(srv.URL+"/disk.iso", dir)
	if !ok {
		t.Fatal("fetchInput failed")
	}
	want := filepath.Join(dir, "disk.iso")
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if b, err := os.ReadFile(want); err != nil || string(b) != "iso-bytes" {
		t.Fatalf("content %q err=%v", b, err)
	}

	// Redirect is followed before the extension check.
	got, ok = fetchInput(srv.URL+"/redir", dir)
	if !ok || !strings.HasSuffix(got, "disk.iso") {
		t.Fatalf("redirect: got=%q ok=%v", got, ok)
	}

	// Non-image extension → rejected before any download.
	if _, ok := fetchInput(srv.URL+"/page.html", dir); ok {
		t.Fatal("html input accepted")
	}

	// 404 → false.
	if _, ok := fetchInput(srv.URL+"/missing.iso", dir); ok {
		t.Fatal("404 input accepted")
	}

	// .img and .qcow2 suffixes are accepted too.
	for _, name := range []string{"a.img", "b.qcow2"} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("x"))
		}))
		got, ok := fetchInput(s.URL+"/"+name, t.TempDir())
		s.Close()
		if !ok || !strings.HasSuffix(got, name) {
			t.Fatalf("%s: got=%q ok=%v", name, got, ok)
		}
	}
}
