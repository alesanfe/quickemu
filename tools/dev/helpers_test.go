// helpers_test.go — pure helpers of the dev tool: repo discovery,
// module listing, metric utilities and record persistence.
package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRootAndModules(t *testing.T) {
	r := root()
	if r == "" {
		t.Skip("no go.work above cwd")
	}
	if _, err := os.Stat(filepath.Join(r, "go.work")); err != nil {
		t.Fatalf("root %q lacks go.work", r)
	}
	mods := modules(r)
	if len(mods) < 5 {
		t.Fatalf("modules %v", mods)
	}
	// dev itself must be discovered as a main package.
	found := false
	for _, m := range mods {
		if strings.HasSuffix(m, "dev") || m == "dev" {
			found = true
		}
	}
	if !found {
		t.Fatalf("dev module not listed: %v", mods)
	}
	// The repo root must not be a main package — asserting the
	// invariant, not just exercising the predicate.
	if isMain(r) {
		t.Error("repo root resolved as a main package")
	}
}

func TestErrRcAndSmallHelpers(t *testing.T) {
	if errRc(nil) != 0 || errRc(errors.New("x")) == 0 {
		t.Fatal("errRc")
	}
	if num(3.0) == nil || num("x") != nil {
		t.Fatal("num")
	}
	if lines("a\nb\nc") != 3 || lines("") != 0 {
		t.Fatal("lines")
	}
	if uniq("a\nb\na\nc") != 3 {
		t.Fatal("uniq")
	}
	if or("", "fb") != "fb" || or("v", "fb") != "v" {
		t.Fatal("or")
	}
}

func TestCounters(t *testing.T) {
	r := root()
	if r == "" {
		t.Skip("no go.work above cwd")
	}
	if n := countSpecs(r); n <= 0 {
		t.Fatalf("countSpecs %d", n)
	}
	// countCatalogOS shells out to bin/quickget — absent on a fresh
	// checkout until `qedev build` runs. Self-skip like the
	// QEMU-dependent specs do when their runtime is missing. Windows
	// builds land as quickget.exe (os/exec resolves it via LookPath,
	// os.Stat does not), so probe both spellings.
	built := false
	for _, bin := range []string{"quickget", "quickget.exe"} {
		if _, err := os.Stat(filepath.Join(r, "bin", bin)); err == nil {
			built = true
		}
	}
	if !built {
		t.Skip("bin/quickget not built — run `qedev build` first")
	}
	if n := countCatalogOS(r); n <= 0 {
		t.Fatalf("countCatalogOS %d", n)
	}
	// goCoverage on a tree with no modules reports zero, not a
	// panic or garbage value.
	if got := goCoverage(t.TempDir()); got != "0%" {
		t.Fatalf("goCoverage on empty tree = %q", got)
	}
}

func TestMetricRecord(t *testing.T) {
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Skip("chdir")
	}
	defer os.Chdir(old)
	// metricRecord appends one JSON line per record — assert the
	// store exists and carries the values we passed.
	hist := filepath.Join(dir, "hist.jsonl")
	t.Setenv("QEDEV_HISTORY", hist)
	if rc := metricRecord([]string{"coverage=1.5", "specs=10"}); rc != 0 {
		t.Fatalf("metricRecord rc=%d", rc)
	}
	b, err := os.ReadFile(hist)
	if err != nil {
		t.Fatalf("history not written: %v", err)
	}
	if !strings.Contains(string(b), "coverage") ||
		!strings.Contains(string(b), "1.5") {
		t.Fatalf("record missing values: %s", b)
	}
}

// metricTestStats parses a test2json report: top-level tests count by
// terminal action, subtests only feed the skip counter, package
// Elapsed sums into spec_elapsed_s, and the slowest list ranks by
// per-test Elapsed.
func TestMetricTestStats(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "report.json")
	lines := []string{
		`{"Action":"start"}`,
		`{"Action":"run","Package":"p","Test":"TestFast"}`,
		`{"Action":"pass","Package":"p","Test":"TestFast","Elapsed":0.01}`,
		`{"Action":"run","Package":"p","Test":"TestSlow"}`,
		`{"Action":"output","Package":"p","Test":"TestSlow","Output":"=== RUN   TestSlow\n"}`,
		`{"Action":"run","Package":"p","Test":"TestSlow/sub"}`,
		`{"Action":"skip","Package":"p","Test":"TestSlow/sub","Elapsed":0}`,
		`{"Action":"output","Package":"p","Test":"TestSlow","Output":"--- PASS: TestSlow (2.50s)\n"}`,
		`{"Action":"pass","Package":"p","Test":"TestSlow","Elapsed":0}`,
		`{"Action":"run","Package":"p","Test":"TestFail"}`,
		`{"Action":"output","Package":"p","Test":"TestFail","Output":"--- FAIL: TestFail (0.20s)\n"}`,
		`{"Action":"fail","Package":"p","Test":"TestFail","Elapsed":0}`,
		`{"Action":"run","Package":"p","Test":"TestSkip"}`,
		`{"Action":"skip","Package":"p","Test":"TestSkip","Elapsed":0}`,
		`{"Action":"output","Package":"p","Output":"ok  \tp\t3.000s\n"}`,
		`{"Action":"pass","Package":"p","Elapsed":3.0}`,
	}
	if err := os.WriteFile(report, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hist := filepath.Join(dir, "hist.jsonl")
	t.Setenv("QEDEV_HISTORY", hist)
	if rc := metricTestStats(report); rc != 0 {
		t.Fatalf("metricTestStats rc=%d", rc)
	}
	b, err := os.ReadFile(hist)
	if err != nil {
		t.Fatalf("history not written: %v", err)
	}
	var rec map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(b))), &rec); err != nil {
		t.Fatalf("bad record: %v\n%s", err, b)
	}
	if rec["spec_pass"] != "2" || rec["spec_fail"] != "1" || rec["spec_skip"] != "1" {
		t.Fatalf("counts %v", rec)
	}
	if rec["spec_skip_events"] != "2" { // TestSkip + TestSlow/sub
		t.Fatalf("skip_events %v", rec["spec_skip_events"])
	}
	if rec["spec_elapsed_s"] != "3.0" {
		t.Fatalf("elapsed %v", rec["spec_elapsed_s"])
	}
	if !strings.HasPrefix(rec["spec_slowest"], "TestSlow=2.5s") {
		t.Fatalf("slowest %v", rec["spec_slowest"])
	}
	if rec["spec_skipped"] != "TestSkip" {
		t.Fatalf("skipped %v", rec["spec_skipped"])
	}
}
