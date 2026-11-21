// checkjson_test.go — probeCheck outcomes feeding both `check`
// (historical PASS/FAIL/SKIP text) and `check-json` (coded JSON for
// `quickget --check-json`). webCheck is stubbed — no network.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func probeFixture(t *testing.T) *Catalog {
	t.Helper()
	dir := t.TempDir()
	cat := `{"entries":[
	 {"os":"alpine","releases":["3.19"],"editions":[],"arch":["amd64"],
	  "url":"https://cdn.example/alpine.iso","scrape":false},
	 {"os":"dead","releases":["1"],"editions":[],"arch":["amd64"],
	  "url":"https://cdn.example/dead.iso","scrape":false},
	 {"os":"armonly","releases":["1"],"editions":[],"arch":["aarch64"],
	  "url":"https://cdn.example/arm.iso","scrape":false},
	 {"os":"windows","releases":["11"],"editions":[],"arch":["amd64"],
	  "url":"https://x/win.iso","scrape":false},
	 {"os":"dironly","releases":["1"],"editions":[],"arch":["amd64"],
	  "url":"https://cdn.example/files/","scrape":false}
	]}`
	p := filepath.Join(dir, "catalog.json")
	if err := os.WriteFile(p, []byte(cat), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := loadCatalog(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// stubWebCheck replaces the probe seam; restore via t.Cleanup.
func stubWebCheck(t *testing.T, fn func(string) bool) {
	t.Helper()
	old := webCheck
	webCheck = fn
	t.Cleanup(func() { webCheck = old })
}

func probeArgs(osName, release, edition, arch string) []string {
	return []string{"check-json",
		osName, release, edition, arch}
}

func TestProbeCheckPassFail(t *testing.T) {
	cat := probeFixture(t)
	stubWebCheck(t, func(u string) bool {
		return !strings.Contains(u, "dead")
	})
	out, ok := probeCheck(cat, probeArgs("alpine", "3.19", "", "amd64"))
	if !ok || out.Status != "pass" ||
		out.URL != "https://cdn.example/alpine.iso" {
		t.Fatalf("pass = %+v ok=%v", out, ok)
	}
	out, ok = probeCheck(cat, probeArgs("dead", "1", "", "amd64"))
	if !ok || out.Status != "fail" || out.URL == "" {
		t.Fatalf("fail = %+v ok=%v", out, ok)
	}
	// A resolved directory URL answers 200 to HEAD but is not an
	// artifact — the redoxos 0.8.0 regression certified `.../x86_64/`
	// as PASS (VISTA-044 B-3). Trailing '/' must force FAIL.
	out, ok = probeCheck(cat, probeArgs("dironly", "1", "", "amd64"))
	if !ok || out.Status != "fail" || out.URL != "https://cdn.example/files/" {
		t.Fatalf("dir-only = %+v ok=%v", out, ok)
	}
}

func TestProbeCheckSkips(t *testing.T) {
	cat := probeFixture(t)
	stubWebCheck(t, func(string) bool { return true })
	// Unsupported arch → skip, probe never consulted.
	out, ok := probeCheck(cat, probeArgs("alpine", "3.19", "", "arm64"))
	if !ok || out.Status != "skip" ||
		!strings.Contains(out.Reason, "not available for arm64") {
		t.Fatalf("arch skip = %+v", out)
	}
	// Windows → skip (gated Microsoft flow can't be URL-probed).
	out, ok = probeCheck(cat, probeArgs("windows", "11", "", "amd64"))
	if !ok || out.Status != "skip" || out.Reason == "" {
		t.Fatalf("windows skip = %+v", out)
	}
	// Unknown OS → not ok.
	if _, ok := probeCheck(cat, probeArgs("nope", "1", "", "amd64")); ok {
		t.Fatal("unknown os must return ok=false")
	}
}

// check-json emits the same outcome as one JSON object — the contract
// `quickget --check-json` aggregates.
func TestCmdCheckJSONShape(t *testing.T) {
	cat := probeFixture(t)
	stubWebCheck(t, func(string) bool { return true })
	out, ok := probeCheck(cat, probeArgs("alpine", "3.19", "", "amd64"))
	if !ok {
		t.Fatal("probe failed")
	}
	b, _ := json.Marshal(out)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, k := range []string{"status", "label"} {
		if _, has := m[k]; !has {
			t.Fatalf("missing key %q in %s", k, b)
		}
	}
	if m["status"] != "pass" {
		t.Fatalf("status = %v", m["status"])
	}
}

// The text `check` path keeps its historical SKIP wording — the
// parenthetical reason only exists for arch skips; windows prints the
// bare legacy line.
func TestCmdCheckTextContract(t *testing.T) {
	cat := probeFixture(t)
	stubWebCheck(t, func(string) bool { return true })
	// Drive cmdCheck through a captured stdout.
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"arch-skip",
			probeArgs("alpine", "3.19", "", "arm64"),
			"SKIP: alpine-3.19"},
		{"windows-skip",
			probeArgs("windows", "11", "", "amd64"),
			"SKIP: windows-11"},
		{"pass",
			probeArgs("alpine", "3.19", "", "amd64"),
			"PASS: alpine-3.19"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// cmdCheck writes via fmt.Printf — capture with a pipe.
			old := os.Stdout
			r, w, _ := os.Pipe()
			os.Stdout = w
			rc := cmdCheck(cat, tc.args)
			w.Close()
			os.Stdout = old
			buf := make([]byte, 4096)
			n, _ := r.Read(buf)
			line := string(buf[:n])
			if rc != 0 || !strings.HasPrefix(line, tc.want) {
				t.Fatalf("rc=%d line=%q want prefix %q", rc, line, tc.want)
			}
		})
	}
}
