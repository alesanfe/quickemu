package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMacosLegacyDirectTable pins the rescue contract: every delisted
// pre-high-sierra release carries a direct source with a pinned
// InstallESD sha1 — the integrity anchor that keeps even the
// archive.org mavericks copy trustworthy.
func TestMacosLegacyDirectTable(t *testing.T) {
	for _, rel := range []string{"lion", "mountainlion", "mavericks",
		"yosemite", "elcapitan", "sierra"} {
		src, ok := macosLegacyDirect[rel]
		if !ok {
			t.Errorf("%s missing from macosLegacyDirect", rel)
			continue
		}
		if !strings.HasPrefix(src.url, "http") {
			t.Errorf("%s url %q malformed", rel, src.url)
		}
		if len(src.esdSHA1) != 40 {
			t.Errorf("%s esdSHA1 %q is not a sha1 hex", rel, src.esdSHA1)
		}
	}
	// The table must not swallow catalog-viable releases: anything
	// high-sierra or newer belongs to the sucatalog path.
	for _, rel := range []string{"high-sierra", "mojave", "catalina",
		"big-sur", "monterey", "ventura", "sonoma", "sequoia", "tahoe"} {
		if _, ok := macosLegacyDirect[rel]; ok {
			t.Errorf("%s must resolve through the sucatalog, not the rescue table", rel)
		}
	}
}

// writeZip builds a zip with the given name→content members.
func writeZip(t *testing.T, path string, members map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for name, body := range members {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestPeelInstallESDZip exercises the mavericks-shaped chain: a zip
// carrying the .app tree yields both SharedSupport pieces.
func TestPeelInstallESDZip(t *testing.T) {
	dir := t.TempDir()
	payload := strings.Repeat("x", 1<<20) // small stand-in for the GBs
	writeZip(t, filepath.Join(dir, "mav.zip"), map[string]string{
		"Install OS X Mavericks.app/Contents/SharedSupport/InstallESD.dmg":       payload,
		"Install OS X Mavericks.app/Contents/SharedSupport/InstallESD.chunklist": "chunky",
	})
	esd, chunk, err := peelInstallESD(filepath.Join(dir, "mav.zip"), filepath.Join(dir, "work"))
	if err != nil {
		t.Fatal(err)
	}
	if esd == "" || chunk == "" {
		t.Fatalf("esd %q chunk %q — want both", esd, chunk)
	}
	b, err := os.ReadFile(chunk)
	if err != nil || string(b) != "chunky" {
		t.Fatalf("chunklist content %q err %v", b, err)
	}
}

// TestPeelInstallESDMissing fails loud when no payload hides inside.
func TestPeelInstallESDMissing(t *testing.T) {
	dir := t.TempDir()
	writeZip(t, filepath.Join(dir, "empty.zip"), map[string]string{"readme": "hi"})
	if _, _, err := peelInstallESD(filepath.Join(dir, "empty.zip"), filepath.Join(dir, "work")); err == nil {
		t.Fatal("want error for payload-less container")
	}
}

// TestFindFileBiggestWins pins the stub-shadowing defense: the
// biggest same-named file is the payload, not a decoy.
func TestFindFileBiggestWins(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "a", "InstallESD.dmg")
	big := filepath.Join(dir, "b", "InstallESD.dmg")
	for p, size := range map[string]int{small: 10, big: 1000} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := findFile(dir, "InstallESD.dmg"); got != big {
		t.Fatalf("findFile = %q, want %q", got, big)
	}
}
