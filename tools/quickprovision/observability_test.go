package main

// observability_test.go — event severity levels, event severity levels,
// step durations in the JSONL stream, and the four summary artifacts
// (txt/json/md/junit) on both success and failure paths.

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEventLevel(t *testing.T) {
	cases := map[string]string{
		"step.failed":    "error",
		"run.failed":     "error",
		"step.completed": "info",
		"step.started":   "info",
		"step.progress":  "info",
		"run.started":    "info",
		"run.completed":  "info",
		"run.resumed":    "info",
		"verify.summary": "info",
		"verify.result":  "info",
		"verify.repair":  "warn",
		"warning":        "warn",
		"artifacts":      "info",
		"provision.file": "info",
		"provision.skip": "info",
		"protocol":       "info",
	}
	for typ, want := range cases {
		if got := eventLevel(typ); got != want {
			t.Errorf("eventLevel(%q) = %q, want %q", typ, got, want)
		}
	}
}

// Every event record carries seq/ts/run/vm (correlation) plus the
// derived level; step terminal events carry durationMs.
func TestEmitterLevelAndDuration(t *testing.T) {
	dir := t.TempDir()
	art := filepath.Join(dir, "art")
	os.MkdirAll(art, 0o755)
	e := newEmitter("run-obs", "vm1", dir, art, true)
	e.emit("run.started", nil)
	e.emit("warning", map[string]any{"code": "X"})
	if err := e.step("prepare", 1, 2, func() error {
		time.Sleep(2 * time.Millisecond)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.step("verify", 2, 2, func() error {
		return errors.New("check boom")
	}); err == nil {
		t.Fatal("expected step error")
	}
	e.close()

	b, err := os.ReadFile(filepath.Join(art, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var levels []string
	var completed, failed map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("bad jsonl: %v\n%s", err, line)
		}
		lv, _ := rec["level"].(string)
		levels = append(levels, lv)
		if rec["event"] == "step.completed" {
			completed = rec
		}
		if rec["event"] == "step.failed" {
			failed = rec
		}
		// correlation fields on every record
		for _, k := range []string{"seq", "ts", "run", "vm", "level"} {
			if _, ok := rec[k]; !ok {
				t.Fatalf("record missing %q: %v", k, rec)
			}
		}
	}
	// protocol(info) + run.started(info) + warning(warn) +
	// step.started×2 + completed + failed×(started+failed)
	if levels[0] != "info" || levels[2] != "warn" {
		t.Fatalf("levels %v", levels)
	}
	for _, l := range levels {
		if l != "info" && l != "warn" && l != "error" {
			t.Fatalf("bad level %q in %v", l, levels)
		}
	}
	d, ok := completed["data"].(map[string]any)
	if !ok {
		t.Fatalf("completed data %v", completed)
	}
	if ms, ok := d["durationMs"].(float64); !ok || ms < 1 {
		t.Fatalf("completed durationMs = %v", d["durationMs"])
	}
	fd, _ := failed["data"].(map[string]any)
	if fd["durationMs"] == nil {
		t.Fatal("failed event lacks durationMs")
	}
	if fd["error"] != "check boom" {
		t.Fatalf("failed error %v", fd["error"])
	}
	// The step log the summaries read.
	recs := e.stepRecords()
	if len(recs) != 2 || recs[0].ID != "prepare" || recs[1].Error == "" {
		t.Fatalf("stepRecords %v", recs)
	}
	if recs[0].DurationMs < 1 {
		t.Fatal("prepare duration not recorded")
	}
}

// The success path writes all four summary views with consistent
// content; junit.xml must parse as XML.
func TestWriteRunSummaryArtifacts(t *testing.T) {
	r, dir := testRunCtx(t)
	r.p.Profile.Name = "demo"
	r.p.System.OS = "linux"
	r.p.System.Release = "trixie"
	art := t.TempDir()
	r.artDir = art
	r.e = newEmitter("run-sum", "vm", dir, art, true)
	r.startedAt = time.Now().Add(-3 * time.Second)

	if err := r.e.step("prepare", 1, 2, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := r.e.step("seal", 2, 2, func() error { return nil }); err != nil {
		t.Fatal(err)
	}

	manifest := map[string]any{
		"durationSeconds": 3, "snapshot": "snap-1",
	}
	writeRunSummary(r, manifest, "")

	// summary.json — machine view.
	jb, err := os.ReadFile(filepath.Join(art, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc runSummaryDoc
	if err := json.Unmarshal(jb, &doc); err != nil {
		t.Fatalf("summary.json: %v\n%s", err, jb)
	}
	if doc.Status != "completed" || doc.RunID != "run-1" ||
		doc.Provider == "" || doc.Profile == "" {
		t.Fatalf("doc %+v", doc)
	}
	if len(doc.Steps) != 2 || doc.Steps[0].ID != "prepare" ||
		doc.Steps[1].ID != "seal" {
		t.Fatalf("steps %+v", doc.Steps)
	}
	if doc.Snapshot != "snap-1" || doc.SSHPort != 2222 {
		t.Fatalf("doc %+v", doc)
	}

	// summary.md — rendered view.
	mb, err := os.ReadFile(filepath.Join(art, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	md := string(mb)
	for _, want := range []string{"# quickprovision run", "completed",
		"prepare", "seal", "snap-1", "2222"} {
		if !strings.Contains(md, want) {
			t.Fatalf("summary.md missing %q:\n%s", want, md)
		}
	}

	// junit.xml — CI view, must be well-formed XML.
	xb, err := os.ReadFile(filepath.Join(art, "junit.xml"))
	if err != nil {
		t.Fatal(err)
	}
	var suite struct {
		XMLName  xml.Name `xml:"testsuite"`
		Tests    int      `xml:"tests,attr"`
		Failures int      `xml:"failures,attr"`
		Cases    []struct {
			Name    string `xml:"name,attr"`
			Failure *struct {
				Message string `xml:"message,attr"`
			} `xml:"failure"`
		} `xml:"testcase"`
	}
	if err := xml.Unmarshal(xb, &suite); err != nil {
		t.Fatalf("junit.xml: %v\n%s", err, xb)
	}
	if suite.Tests != 2 || suite.Failures != 0 || len(suite.Cases) != 2 {
		t.Fatalf("suite %+v", suite)
	}
	if suite.Cases[0].Name != "prepare" || suite.Cases[1].Name != "seal" {
		t.Fatalf("cases %+v", suite.Cases)
	}
}

// A failed step surfaces as a JUnit <failure> and status=failed on
// the failure-path summary set.
func TestWriteFailureSummary(t *testing.T) {
	r, dir := testRunCtx(t)
	art := t.TempDir()
	r.artDir = art
	r.e = newEmitter("run-fail", "vm", dir, art, true)
	r.startedAt = time.Now().Add(-time.Second)

	_ = r.e.step("prepare", 1, 3, func() error { return nil })
	_ = r.e.step("launch-install", 2, 3,
		func() error { return errors.New("installer died & <broke>") })

	writeFailureSummary(r, "STEP_FAILED",
		errors.New("launch-install: installer died & <broke>"))

	jb, err := os.ReadFile(filepath.Join(art, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc runSummaryDoc
	if err := json.Unmarshal(jb, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Status != "failed" || doc.ErrorCode != "STEP_FAILED" ||
		doc.Error == "" {
		t.Fatalf("doc %+v", doc)
	}
	if len(doc.Steps) != 2 || doc.Steps[1].Error == "" {
		t.Fatalf("steps %+v", doc.Steps)
	}

	xb, err := os.ReadFile(filepath.Join(art, "junit.xml"))
	if err != nil {
		t.Fatal(err)
	}
	// Must remain well-formed even with hostile error text.
	var suite struct {
		Tests    int `xml:"tests,attr"`
		Failures int `xml:"failures,attr"`
		Cases    []struct {
			Name    string `xml:"name,attr"`
			Failure *struct {
				Message string `xml:"message,attr"`
			} `xml:"failure"`
		} `xml:"testcase"`
	}
	if err := xml.Unmarshal(xb, &suite); err != nil {
		t.Fatalf("junit.xml invalid: %v\n%s", err, xb)
	}
	if suite.Failures != 1 || suite.Cases[1].Failure == nil {
		t.Fatalf("suite %+v", suite)
	}
	if !strings.Contains(suite.Cases[1].Failure.Message, "installer died") {
		t.Fatalf("failure message %q", suite.Cases[1].Failure.Message)
	}

	mb, _ := os.ReadFile(filepath.Join(art, "summary.md"))
	if !strings.Contains(string(mb), "failed") ||
		!strings.Contains(string(mb), "STEP_FAILED") {
		t.Fatalf("summary.md:\n%s", mb)
	}
}

// A run that fails before any step still reports one synthetic
// testcase — a JUnit suite must never claim zero tests on failure.
func TestJUnitRunLevelFailure(t *testing.T) {
	r, _ := testRunCtx(t)
	art := t.TempDir()
	r.artDir = art
	r.e = newEmitter("run-early", "vm", t.TempDir(), art, true)

	writeFailureSummary(r, "KEYPAIR", errors.New("no space left"))

	xb, err := os.ReadFile(filepath.Join(art, "junit.xml"))
	if err != nil {
		t.Fatal(err)
	}
	var suite struct {
		Tests    int `xml:"tests,attr"`
		Failures int `xml:"failures,attr"`
		Cases    []struct {
			Name string `xml:"name,attr"`
		} `xml:"testcase"`
	}
	if err := xml.Unmarshal(xb, &suite); err != nil {
		t.Fatal(err)
	}
	if suite.Tests != 1 || suite.Failures != 1 || len(suite.Cases) != 1 ||
		suite.Cases[0].Name != "run" {
		t.Fatalf("suite %+v", suite)
	}
}

// writeRunSummary with no emitter (early harness use) must not
// panic — the step log is simply empty.
func TestWriteRunSummaryNoEmitter(t *testing.T) {
	dir := t.TempDir()
	r := &runCtx{
		runID: "r", vmName: "v", vmDir: dir, artDir: dir,
		prov: &attachProvider{}, p: &Profile{},
	}
	r.p.Profile.Name = "x"
	r.p.System.OS = "linux"
	writeRunSummary(r, map[string]any{}, "")
	for _, f := range []string{"summary.txt", "summary.json",
		"summary.md", "junit.xml"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("missing %s: %v", f, err)
		}
	}
}
