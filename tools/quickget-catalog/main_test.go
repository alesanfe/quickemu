// main_test.go: run() re-exec against a fixture catalog pointed to by
// QUICKEMU_CATALOG/QUICKEMU_INFO — every non-network subcommand is
// exercised (scrape paths need live web and stay in e2e).
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib/qetest"
)

func TestMain(m *testing.M) {
	if qetest.HelperMain("quickget-catalog", run) {
		return
	}
	os.Exit(m.Run())
}

var catEnv []string

func runTool(t *testing.T, args ...string) (string, int) {
	out, _, rc := qetest.RunToolFull(t, catEnv, "", args...)
	return out, rc
}

func TestFixtureSetup(t *testing.T) {
	dir := t.TempDir()
	cat := `{"entries":[
	 {"os":"alpine","releases":["3.19","3.20"],"editions":["virt","standard"],
	  "arch":["amd64","aarch64"],"url":"https://cdn.alpine.org/x.iso","hash":"abc",
	  "scrape":false,"status":"active","image_type":"iso",
	  "download_mode":"direct","license":"redistributable","boot_mode":"both",
	  "support_level":"stable"},
	 {"os":"tiny","releases":[],"editions":[],"arch":[],
	  "url":"http://mirror.example/t.iso","scrape":false}]}`
	os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(cat), 0o600)
	info := `{"entries":{"alpine":{"name":"Alpine Linux","credentials":"u:p",
	 "homepage":"https://alpinelinux.org","info":"mini"},"tiny":{}}}`
	os.WriteFile(filepath.Join(dir, "info.json"), []byte(info), 0o600)
	catEnv = []string{
		"QUICKEMU_CATALOG=" + filepath.Join(dir, "catalog.json"),
		"QUICKEMU_INFO=" + filepath.Join(dir, "info.json"),
	}

	out, rc := runTool(t, "list")
	if rc != 0 || !strings.Contains(out, "alpine") || !strings.Contains(out, "tiny") {
		t.Fatalf("list rc=%d %s", rc, out)
	}
	out, rc = runTool(t, "releases", "alpine")
	if rc != 0 || strings.TrimSpace(out) != "3.19 3.20" {
		t.Fatalf("releases rc=%d %q", rc, out)
	}
	// releases-all: one "os<TAB>rel rel …" line per entry — the bulk
	// form quickget --list* consumes (fixture OSes never scrape).
	out, rc = runTool(t, "releases-all")
	if rc != 0 || !strings.Contains(out, "alpine\t3.19 3.20") ||
		!strings.Contains(out, "tiny\t") {
		t.Fatalf("releases-all rc=%d %q", rc, out)
	}
	out, rc = runTool(t, "editions", "alpine")
	if rc != 0 || strings.TrimSpace(out) != "virt standard" {
		t.Fatalf("editions rc=%d %q", rc, out)
	}
	out, rc = runTool(t, "arch", "alpine")
	if rc != 0 || strings.TrimSpace(out) != "amd64 aarch64" {
		t.Fatalf("arch rc=%d %q", rc, out)
	}
	out, rc = runTool(t, "arch", "tiny") // empty → amd64 default
	if rc != 0 || strings.TrimSpace(out) != "amd64" {
		t.Fatalf("arch default %q", out)
	}
	out, rc = runTool(t, "url", "alpine", "3.20")
	if rc != 0 || !strings.Contains(out, "x.iso") {
		t.Fatalf("url rc=%d %s", rc, out)
	}
	// trust grades: no hash source → D (probe yields no hash field)
	out, rc = runTool(t, "trust", "alpine")
	if rc != 0 || strings.TrimSpace(out) != "D" {
		t.Fatalf("trust https %q", out)
	}
	out, _ = runTool(t, "trust", "tiny")
	if strings.TrimSpace(out) != "D" {
		t.Fatalf("trust http %q", out)
	}
	out, _ = runTool(t, "trust", "nope")
	if strings.TrimSpace(out) != "E" {
		t.Fatalf("trust missing %q", out)
	}
	// info
	out, rc = runTool(t, "info", "alpine")
	if rc != 0 || !strings.Contains(out, "Alpine Linux|u:p|") {
		t.Fatalf("info rc=%d %s", rc, out)
	}
	out, rc = runTool(t, "info-json", "alpine")
	if rc != 0 || !strings.Contains(out, `"name":"Alpine Linux"`) {
		t.Fatalf("info-json %s", out)
	}
	// meta: per-os view and all-entries map
	out, rc = runTool(t, "meta", "alpine")
	if rc != 0 || !strings.Contains(out, `"status":"active"`) ||
		!strings.Contains(out, `"image_type":"iso"`) {
		t.Fatalf("meta alpine rc=%d %s", rc, out)
	}
	out, rc = runTool(t, "meta")
	if rc != 0 || !strings.Contains(out, `"alpine"`) ||
		!strings.Contains(out, `"tiny"`) {
		t.Fatalf("meta all rc=%d %s", rc, out)
	}
	if _, rc = runTool(t, "meta", "nope"); rc != 1 {
		t.Fatalf("meta missing rc=%d", rc)
	}
	// check: unsupported arch short-circuits as SKIP without network.
	out, rc = runTool(t, "check", "alpine", "3.20", "virt", "riscv64")
	if rc != 0 || !strings.Contains(out, "SKIP") {
		t.Fatalf("check skip rc=%d %s", rc, out)
	}
	// unknown os / usage / unknown sub
	if _, rc = runTool(t, "releases", "nope"); rc != 1 {
		t.Fatalf("missing os rc=%d", rc)
	}
	if _, rc = runTool(t); rc != 2 {
		t.Fatalf("usage rc=%d", rc)
	}
	if _, rc = runTool(t, "bogus"); rc != 2 {
		t.Fatalf("unknown rc=%d", rc)
	}
}

func TestMergedReleases(t *testing.T) {
	// Empty static → scraped list as-is.
	if got := mergedReleases(nil, []string{"a", "b"}); len(got) != 2 || got[0] != "a" {
		t.Fatalf("empty static: %v", got)
	}
	// Static order wins; scraped appends unseen only.
	got := mergedReleases([]string{"s1", "s2"}, []string{"s2", "live1", "s1"})
	want := []string{"s1", "s2", "live1"}
	if len(got) != len(want) {
		t.Fatalf("merged %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("merged %v want %v", got, want)
		}
	}
	// Static dupes collapse; scraped-empty keeps static.
	got = mergedReleases([]string{"x", "x"}, nil)
	if len(got) != 1 || got[0] != "x" {
		t.Fatalf("dedupe %v", got)
	}
}
