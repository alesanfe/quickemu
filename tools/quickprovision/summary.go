// summary.go — the run summary set. Every run leaves four views of
// the same outcome in artDir: summary.txt (human), summary.json
// (machine), summary.md (rendered markdown) and junit.xml (CI test
// report). All derive from the emitter's step log, so they agree
// with events.jsonl on step durations and results.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// runSummaryDoc is the structured form shared by summary.json,
// summary.md and junit.xml — one assembly, three renderers.
type runSummaryDoc struct {
	RunID       string    `json:"runId"`
	VM          string    `json:"vm"`
	VMDir       string    `json:"vmDir"`
	Profile     string    `json:"profile"`
	OS          string    `json:"os"`
	Release     string    `json:"release"`
	Provider    string    `json:"provider"`
	Status      string    `json:"status"`
	DurationSec int       `json:"durationSeconds"`
	ErrorCode   string    `json:"errorCode,omitempty"`
	Error       string    `json:"error,omitempty"`
	SSHPort     int       `json:"sshPort"`
	SSHUser     string    `json:"sshUser"`
	Artifacts   string    `json:"artifactsDir"`
	Snapshot    string    `json:"snapshot,omitempty"`
	SnapshotErr string    `json:"snapshotError,omitempty"`
	FinishedAt  string    `json:"finishedAt"`
	Steps       []stepRec `json:"steps"`
}

// summaryDoc assembles the doc from runCtx + the optional success
// manifest. manifest may be nil on the failure path — the doc then
// carries only what runCtx knows.
func (r *runCtx) summaryDoc(manifest map[string]any, status, code, errStr string) runSummaryDoc {
	d := runSummaryDoc{
		RunID:      r.runID,
		VM:         r.vmName,
		VMDir:      r.vmDir,
		Status:     status,
		SSHPort:    r.sshPort,
		Artifacts:  r.artDir,
		ErrorCode:  code,
		Error:      errStr,
		FinishedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if r.p != nil {
		d.Profile = r.p.Profile.Name
		d.OS = r.p.System.OS
		d.Release = r.p.System.Release
	}
	if r.prov != nil {
		d.Provider = r.prov.id()
		d.SSHUser = r.prov.sshUser(r.p)
	}
	if !r.startedAt.IsZero() {
		d.DurationSec = int(time.Since(r.startedAt).Seconds())
	}
	if manifest != nil {
		if s, ok := manifest["snapshot"].(string); ok {
			d.Snapshot = s
		}
		if s, ok := manifest["snapshotError"].(string); ok {
			d.SnapshotErr = s
		}
	}
	if r.e != nil {
		d.Steps = r.e.stepRecords()
	}
	return d
}

func writeSummaryJSON(r *runCtx, d runSummaryDoc) {
	b, _ := json.MarshalIndent(d, "", "  ")
	_ = os.WriteFile(filepath.Join(r.artDir, "summary.json"),
		append(b, '\n'), 0o644)
}

func writeSummaryMD(r *runCtx, d runSummaryDoc) {
	var b strings.Builder
	fmt.Fprintf(&b, "# quickprovision run %s\n\n", d.RunID)
	b.WriteString("| field | value |\n|---|---|\n")
	fmt.Fprintf(&b, "| status | **%s** |\n", d.Status)
	fmt.Fprintf(&b, "| profile | %s (%s %s) |\n", d.Profile, d.OS, d.Release)
	fmt.Fprintf(&b, "| provider | %s |\n", d.Provider)
	fmt.Fprintf(&b, "| vm | %s (%s) |\n", d.VM, d.VMDir)
	fmt.Fprintf(&b, "| duration | %ds |\n", d.DurationSec)
	if d.Snapshot != "" {
		fmt.Fprintf(&b, "| snapshot | %s |\n", d.Snapshot)
	}
	if d.SnapshotErr != "" {
		fmt.Fprintf(&b, "| snapshot error | %s |\n", d.SnapshotErr)
	}
	if d.Error != "" {
		fmt.Fprintf(&b, "| error | %s: %s |\n", d.ErrorCode, d.Error)
	}
	fmt.Fprintf(&b, "| ssh | port %d, user %s |\n", d.SSHPort, d.SSHUser)
	fmt.Fprintf(&b, "| artifacts | `%s` |\n\n", d.Artifacts)
	b.WriteString("## Steps\n\n| # | step | duration | result |\n|---|---|---|---|\n")
	for _, s := range d.Steps {
		res := "ok"
		if s.Error != "" {
			res = "FAIL"
		}
		fmt.Fprintf(&b, "| %d | %s | %dms | %s |\n",
			s.Index, s.ID, s.DurationMs, res)
	}
	b.WriteString("\nEvidence: `events.jsonl` (phases), `serial.log` (console), " +
		"`http.log` (seed requests), `SHA256SUMS` (payload integrity).\n")
	_ = os.WriteFile(filepath.Join(r.artDir, "summary.md"),
		[]byte(b.String()), 0o644)
}

// xmlEsc escapes text for JUnit XML attribute and element content.
func xmlEsc(s string) string {
	return strings.NewReplacer(
		"&", "&amp;", "<", "&lt;", ">", "&gt;",
		`"`, "&quot;", "'", "&apos;").Replace(s)
}

// writeJUnitXML renders the step log as a JUnit testsuite so CI can
// ingest quickprovision runs with stock test reporters. Each pipeline
// step is a testcase; a failed step becomes a <failure> element. A
// run that failed outside any step still reports one synthetic
// "run" testcase so the suite never shows zero tests on a failure.
func writeJUnitXML(r *runCtx, d runSummaryDoc) {
	failures := 0
	var totalMs int64
	for _, s := range d.Steps {
		totalMs += s.DurationMs
		if s.Error != "" {
			failures++
		}
	}
	tests := len(d.Steps)
	runLevel := ""
	if d.Status == "failed" && failures == 0 {
		tests++
		failures++
		runLevel = d.Error
		if runLevel == "" {
			runLevel = d.ErrorCode
		}
	}
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	fmt.Fprintf(&b,
		"<testsuite name=\"quickprovision\" tests=\"%d\" failures=\"%d\" time=\"%.3f\">\n",
		tests, failures, float64(totalMs)/1000)
	for _, s := range d.Steps {
		fmt.Fprintf(&b, "  <testcase name=\"%s\" time=\"%.3f\"",
			xmlEsc(s.ID), float64(s.DurationMs)/1000)
		if s.Error != "" {
			fmt.Fprintf(&b, ">\n    <failure message=\"%s\"/>\n  </testcase>\n",
				xmlEsc(s.Error))
		} else {
			b.WriteString("/>\n")
		}
	}
	if runLevel != "" {
		fmt.Fprintf(&b,
			"  <testcase name=\"run\">\n    <failure message=\"%s\"/>\n  </testcase>\n",
			xmlEsc(runLevel))
	}
	b.WriteString("</testsuite>\n")
	_ = os.WriteFile(filepath.Join(r.artDir, "junit.xml"),
		[]byte(b.String()), 0o644)
}

// writeRunSummaries emits the JSON/MD/JUnit views for a finished
// run — called from writeRunSummary so all four artifacts land
// together.
func writeRunSummaries(r *runCtx, manifest map[string]any) {
	d := r.summaryDoc(manifest, "completed", "", "")
	writeSummaryJSON(r, d)
	writeSummaryMD(r, d)
	writeJUnitXML(r, d)
}

// writeFailureSummary leaves the same artifact set on the failure
// path — a run that dies at step 3 still gets a JUnit report CI can
// ingest and a markdown postmortem.
func writeFailureSummary(r *runCtx, code string, err error) {
	if r.artDir == "" || r.e == nil {
		return
	}
	manifest := map[string]any{
		"runId": r.runID, "vm": r.vmName, "vmDir": r.vmDir,
		"conf": r.confPath, "sshPort": r.sshPort,
		"finishedAt": time.Now().UTC().Format(time.RFC3339),
	}
	if r.p != nil {
		manifest["profile"] = r.p.Profile.Name
		manifest["os"] = r.p.System.OS
		manifest["release"] = r.p.System.Release
	}
	if r.prov != nil {
		manifest["provider"] = r.prov.id()
	}
	if !r.startedAt.IsZero() {
		manifest["durationSeconds"] = int(time.Since(r.startedAt).Seconds())
	}
	d := r.summaryDoc(manifest, "failed", code, err.Error())
	writeSummaryJSON(r, d)
	writeSummaryMD(r, d)
	writeJUnitXML(r, d)
}
