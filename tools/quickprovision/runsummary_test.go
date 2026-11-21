package main

// runsummary_test.go — run-summary artifacts: artifactType vocabulary, writeRunSummaries/writeFailureSummary outputs and the junit xmlEsc helper.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---- artifactType: the QP-OBS summary vocabulary -------------------

func TestArtifactTypeSummarySet(t *testing.T) {
	for name, want := range map[string]string{
		"summary.json": "summary",
		"summary.md":   "summary",
		"junit.xml":    "test-report",
	} {
		if got := artifactType(name); got != want {
			t.Fatalf("artifactType(%q)=%q want %q", name, got, want)
		}
	}
}

func TestWriteRunSummariesArtifacts(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.startedAt = time.Now().Add(-2 * time.Second)
	r.p.Profile.Name = "tprof"
	r.p.System.OS = "debian"
	r.p.System.Release = "13"
	r.p.Identity.Username = "u1"
	r.prov = NewTestProvider(t, "debian-preseed")
	r.sshPort = 2222

	// Two steps: one ok, one failed.
	r.e.step("prepare", 1, 3, func() error { return nil })
	r.e.step("install", 2, 3, func() error {
		return fmt.Errorf("guest exploded")
	})

	manifest := map[string]any{
		"snapshot": "post-install", "snapshotError": "",
	}
	writeRunSummaries(r, manifest)

	// summary.json round-trips.
	jb, err := os.ReadFile(filepath.Join(r.artDir, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(jb, &doc); err != nil {
		t.Fatalf("summary.json invalid: %v", err)
	}
	if doc["status"] != "completed" || doc["provider"] != "debian-preseed" {
		t.Fatalf("doc=%v", doc)
	}
	if doc["snapshot"] != "post-install" {
		t.Fatalf("snapshot=%v", doc["snapshot"])
	}
	steps, _ := doc["steps"].([]any)
	if len(steps) != 2 {
		t.Fatalf("steps=%v", steps)
	}

	// summary.md has the FAIL row and snapshot line.
	mb, err := os.ReadFile(filepath.Join(r.artDir, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	md := string(mb)
	// The step table marks failures but doesn't echo the error text —
	// that lives in junit.xml's <failure> element (checked below).
	for _, want := range []string{"| FAIL |", "post-install", "| install |"} {
		if !strings.Contains(md, want) {
			t.Fatalf("summary.md missing %q", want)
		}
	}

	// junit.xml: 2 testcases, 1 failure, valid XML.
	xb, err := os.ReadFile(filepath.Join(r.artDir, "junit.xml"))
	if err != nil {
		t.Fatal(err)
	}
	xml := string(xb)
	if !strings.Contains(xml, `tests="2" failures="1"`) {
		t.Fatalf("junit header wrong:\n%s", xml)
	}
	if strings.Count(xml, "<testcase") != 2 {
		t.Fatalf("testcase count wrong:\n%s", xml)
	}
	if !strings.Contains(xml, `<failure message="guest exploded"/>`) {
		t.Fatalf("junit failure element wrong:\n%s", xml)
	}
}

// writeFailureSummary's synthetic "run" testcase: a run that failed
// before/outside any step still yields one failing testcase so CI
// never reports an empty suite.

func TestWriteFailureSummaryRunLevel(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()

	writeFailureSummary(r, "QP-PROV-001", fmt.Errorf("no <b>provider</b>"))

	xb, err := os.ReadFile(filepath.Join(r.artDir, "junit.xml"))
	if err != nil {
		t.Fatal(err)
	}
	xml := string(xb)
	// No steps → tests=1, the synthetic "run" testcase carries the
	// error with XML escaping applied.
	if !strings.Contains(xml, `tests="1" failures="1"`) {
		t.Fatalf("junit header wrong:\n%s", xml)
	}
	if !strings.Contains(xml, `<testcase name="run">`) {
		t.Fatalf("synthetic testcase missing:\n%s", xml)
	}
	if !strings.Contains(xml, "no &lt;b&gt;provider&lt;/b&gt;") {
		t.Fatalf("error not xml-escaped:\n%s", xml)
	}
	jb, _ := os.ReadFile(filepath.Join(r.artDir, "summary.json"))
	if !strings.Contains(string(jb), `"status": "failed"`) {
		t.Fatalf("summary.json status wrong:\n%s", jb)
	}
}

// xmlEsc covers the full replacer set.

func TestXMLEscAll(t *testing.T) {
	got := xmlEsc(`a&b<c>d"e'f`)
	want := `a&amp;b&lt;c&gt;d&quot;e&apos;f`
	if got != want {
		t.Fatalf("xmlEsc=%q want %q", got, want)
	}
}

// Profile validation helpers: the charset sanitizers that keep
// guest-supplied values inside YAML/Nix/shell-safe alphabets, the
// Alpine/release gates, dep-name rewriting and the svc/disk parsers.
