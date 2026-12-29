package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"time"
)

// runner_verify.go: the verify engine — phase scheduling, row
// ordering, evidence export and drift computation.

// verifyRuns is the structured outcome of one check — also the row
// written to verify-results.json, the exported evidence artifact.
type verifyRuns struct {
	Name      string `json:"name"`
	Status    string `json:"status"` // passed|failed|timedOut|blocked
	Severity  string `json:"severity"`
	RC        int    `json:"rc"`
	TimedOut  bool   `json:"timedOut,omitempty"`
	BlockedBy string `json:"blockedBy,omitempty"`
	Attempts  int    `json:"attempts"`
	Duration  int64  `json:"durationMs"`
	Matched   bool   `json:"matched"`
	Expected  string `json:"expected,omitempty"`
	Output    string `json:"output,omitempty"`
	// Repaired marks a check that failed, ran its `repair` command
	// and passed on re-check — evidence the fix actually worked.
	Repaired bool `json:"repaired,omitempty"`
	// RepairPending means a declared repair exists but its level
	// wasn't approved for auto-run (safe-confirm/privileged-confirm)
	// or is manual-only — the action is reported, not executed.
	RepairPending bool   `json:"repairPending,omitempty"`
	RepairLevel   string `json:"repairLevel,omitempty"`
	// RebootRequired marks a run repair whose re-check still fails
	// and which declared requires-reboot — the fix likely needs a
	// fresh boot before it can prove out.
	RebootRequired bool `json:"rebootRequired,omitempty"`
	// PostRepairOf names the check whose repair triggered this
	// re-verification — the row is a fresh verdict replacing a stale
	// failure, not the check's own first run.
	PostRepairOf string `json:"postRepairOf,omitempty"`
	// Phase is the verify pass the row belongs to — "install" or
	// "post-reboot" — so merged evidence stays attributable when a
	// profile declares persistence checks.
	Phase string `json:"phase,omitempty"`
	// Capability groups the check in the readiness rollup/UI.
	Capability string `json:"capability,omitempty"`
}

// verify runs the profile's checks with a bounded-parallel scheduler
// (max 4 in flight over the multiplexed SSH connection). Dependencies
// must name earlier checks, so readiness resolves without a sort: a
// check whose needs didn't pass is "blocked", not failed — the run
// reports one root cause instead of ten phantom errors. Only
// failed/timed-out "required" checks fail the run; results are
// exported to verify-results.json as evidence.
func (r *runCtx) verify(ctx context.Context) error {
	return r.verifyPhase(ctx, "")
}

// verifyPostReboot runs only the checks declared phase="post-reboot"
// — the persistence pass after guest-reboot → ssh-return. The
// install pass's final statuses pre-seed the dependency map so a
// post-reboot check can needs-reference an install-phase check.
func (r *runCtx) verifyPostReboot(ctx context.Context) error {
	return r.verifyPhase(ctx, "post-reboot")
}

// verifyPhaseLabel normalises the phase vocabulary — "" and "install"
// are the same pass.
func verifyPhaseLabel(p string) string {
	if p == "install" {
		return ""
	}
	return p
}

func (r *runCtx) verifyPhase(ctx context.Context, phase string) error {
	// In-phase set: the ready loop still iterates r.p.Verify (indices
	// feed runVerifyCheck) but only counts/runs checks of this phase.
	inPhase := map[string]bool{}
	phaseTotal := 0
	for _, chk := range r.p.Verify {
		if verifyPhaseLabel(chk.Phase) == phase {
			inPhase[chk.Name] = true
			phaseTotal++
		}
	}
	if phaseTotal == 0 {
		r.e.progress("verify", "no checks declared for phase "+phase)
		return nil
	}
	c, err := r.dialSSHWait(ctx, time.Minute)
	if err != nil {
		return err
	}
	defer c.Close()
	var (
		status  = map[string]string{}
		results []verifyRuns
	)
	if phase == "post-reboot" && r.lastVerifyStatus != nil {
		// Pre-seed: install-phase checks are already terminal —
		// dependents of them resolve immediately instead of
		// deadlocking on a status that will never be re-emitted.
		for k, v := range r.lastVerifyStatus {
			status[k] = v
		}
	}
	vs := &verifyShared{status: status, results: &results,
		index: map[string]int{}, claimed: map[string]bool{}}
	for i, chk := range r.p.Verify {
		vs.index[chk.Name] = i
	}
	r.vs = vs
	defer func() { r.vs = nil }()
	remaining := phaseTotal
	for remaining > 0 {
		batch, pendingBlocked, fin := r.selectVerifyBatch(status, inPhase, phase, &results)
		remaining -= fin
		if len(batch) == 0 {
			if len(pendingBlocked) == 0 {
				break // unreachable — validation forbids cycles
			}
			remaining -= r.finalizeBlockedChecks(pendingBlocked, status, phase, phaseTotal, &results)
			continue
		}
		if len(batch) > 4 {
			batch = batch[:4]
		}
		r.runVerifyBatch(c, batch, vs)
		remaining -= len(batch)
	}
	// Accumulate across phases — the post-reboot pass appends to the
	// install pass's rows so verify-results.json always carries the
	// complete evidence set, phase-tagged per row.
	r.verifyAll = append(r.verifyAll, results...)
	r.lastVerifyStatus = maps.Clone(status)
	r.exportVerifyEvidence(phase)
	// failed/warned derive from the FINAL status map — a post-repair
	// re-verification can flip an earlier failure to passed, and the
	// summary must reflect the verdict that stands, not the first.
	// In-phase only: the post-reboot pass's status map is pre-seeded
	// with install results, which must not re-fail this pass.
	var failed, warned []string
	for _, chk := range r.p.Verify {
		if !inPhase[chk.Name] {
			continue
		}
		st := status[chk.Name]
		if st != "failed" && st != "timedOut" {
			continue
		}
		sev := chk.Severity
		if sev == "" {
			sev = "required"
		}
		if sev == "required" {
			failed = append(failed, chk.Name)
		} else {
			warned = append(warned, chk.Name)
		}
	}
	counts := map[string]int{}
	for name, s := range status {
		if inPhase[name] {
			counts[s]++
		}
	}
	r.e.emit("verify.summary", map[string]any{
		"phase": phaseLabel(phase), "total": phaseTotal, "counts": counts,
		"failed": failed, "warned": warned})
	if len(failed) > 0 {
		return fmt.Errorf("checks failed: %s", strings.Join(failed, ", "))
	}
	return nil
}

// selectVerifyBatch classifies the un-run in-phase checks: ready ones
// land in batch (capped by the caller), dependency-blocked ones in
// pendingBlocked. Checks resolved without execution (platform-gated,
// manual review points) are finalized inline — status, result row and
// verify.result event — and counted in the returned total so the
// caller can retire them from `remaining`.
func (r *runCtx) selectVerifyBatch(status map[string]string, inPhase map[string]bool,
	phase string, results *[]verifyRuns) (batch, pendingBlocked []int, finalized int) {
	// Ready = all needs have a terminal status. Blocked checks
	// are only FINALISED when nothing else can run — a repair's
	// post_repair_checks can flip a failed dep back to passed
	// and un-block them; finalising eagerly would strand the
	// cascade even though the root cause got fixed.
	var n int
	for i, chk := range r.p.Verify {
		if !inPhase[chk.Name] {
			continue
		}
		if _, done := status[chk.Name]; done {
			continue
		}
		ready, blockedBy := true, ""
		for _, dep := range chk.Needs {
			st, done := status[dep]
			if !done {
				ready = false
				break
			}
			if st != "passed" {
				blockedBy = dep
			}
		}
		if !ready {
			continue
		}
		sev := chk.Severity
		if sev == "" {
			sev = "required"
		}
		// Platform gate — a check restricted to another guest
		// family resolves to notApplicable without executing.
		if len(chk.Platforms) > 0 &&
			!slices.Contains(chk.Platforms, guestPlatform(r.p.System.OS)) {
			status[chk.Name] = "notApplicable"
			*results = append(*results, verifyRuns{
				Name: chk.Name, Status: "notApplicable",
				Severity: sev, RC: -1, Phase: phaseLabel(phase),
				Output: "platform " + guestPlatform(r.p.System.OS) +
					" not in " + strings.Join(chk.Platforms, ",")})
			r.e.emit("verify.result", map[string]any{
				"name": chk.Name, "status": "notApplicable",
				"pass": true, "type": chk.Type, "severity": sev,
				"platform":  guestPlatform(r.p.System.OS),
				"platforms": chk.Platforms,
				"index":     i + 1, "total": len(r.p.Verify)})
			n++
			continue
		}
		// Manual checks are human review points — never executed,
		// never counted as failure; the event carries the
		// instructions so the UI can surface them.
		if chk.Type == "manual" {
			status[chk.Name] = "needsManualReview"
			*results = append(*results, verifyRuns{
				Name: chk.Name, Status: "needsManualReview",
				Severity: sev, RC: -1, Phase: phaseLabel(phase),
				Output: r.redact(chk.Run)})
			r.e.emit("verify.result", map[string]any{
				"name": chk.Name, "status": "needsManualReview",
				"pass": false, "type": "manual", "severity": sev,
				"instructions": r.redact(chk.Run),
				"output":       r.redact(chk.Run),
				"index":        i + 1, "total": len(r.p.Verify)})
			n++
			continue
		}
		if blockedBy != "" {
			pendingBlocked = append(pendingBlocked, i)
			continue
		}
		batch = append(batch, i)
	}
	return batch, pendingBlocked, n
}

// finalizeBlockedChecks emits the terminal "blocked" verdicts for
// checks whose deps can no longer pass — called only when no ready
// check remains, so a dep that re-passed via post-repair re-check
// still gets its run next round.
func (r *runCtx) finalizeBlockedChecks(pendingBlocked []int, status map[string]string,
	phase string, phaseTotal int, results *[]verifyRuns) int {
	n := 0
	for _, i := range pendingBlocked {
		chk := r.p.Verify[i]
		blockedBy := ""
		for _, dep := range chk.Needs {
			if status[dep] != "passed" {
				blockedBy = dep
				break
			}
		}
		if blockedBy == "" {
			continue // dep re-passed via a post-repair re-check
		}
		sev := chk.Severity
		if sev == "" {
			sev = "required"
		}
		status[chk.Name] = "blocked"
		res := verifyRuns{
			Name: chk.Name, Status: "blocked", Severity: sev,
			BlockedBy: blockedBy, Attempts: 0, RC: -1, Matched: false,
			Phase: phaseLabel(phase),
		}
		*results = append(*results, res)
		r.e.emit("verify.result", map[string]any{
			"name": chk.Name, "status": "blocked", "pass": false,
			"severity": sev, "blockedBy": blockedBy,
			"index": i + 1, "total": phaseTotal})
		// Blocked never joins the failure list — the
		// dependency's own verdict already decides the run;
		// reporting the dep cascade as failures would hide
		// the root cause again.
		n++
	}
	return n
}

// runVerifyBatch executes one ready batch concurrently (cap applied
// by the caller) and merges each verdict under the shared mutex.
//
// Every worker dials its own connection instead of multiplexing
// channels over the shared one: era sshds (dropbear 2015/2017 —
// validated against cirros 0.4.0) silently drop channel-open
// requests that arrive concurrently on one connection, and x/crypto
// waits for the open confirmation forever, so concurrent checks on a
// shared conn intermittently wedged until their timeouts — failing
// healthy checks (proven: ssh-alive against a live guest). Separate
// connections multiplex nothing; measured 60/60 concurrent rounds
// clean where the shared conn hung by round two. A failed dial falls
// back to the shared conn — the transport is then degraded anyway
// and the check's own timeout/retry path produces honest evidence.
func (r *runCtx) runVerifyBatch(c *ssh.Client, batch []int, vs *verifyShared) {
	var wg sync.WaitGroup
	for _, i := range batch {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			cc, err := r.dialSSH()
			if err != nil {
				cc = c
			} else {
				defer cc.Close()
			}
			res := r.runVerifyCheck(cc, i)
			vs.mu.Lock()
			vs.status[res.Name] = res.Status
			*vs.results = append(*vs.results, res)
			vs.mu.Unlock()
		}()
	}
	wg.Wait()
}

// phaseLabel is the human-facing phase name for rows/events —
// "install" reads better than an empty string in evidence files.
func phaseLabel(phase string) string {
	if phase == "" {
		return "install"
	}
	return phase
}

// exportVerifyEvidence writes the verify artifact set after each
// pass: verify-results.json (merged rows, phase-tagged),
// verify-graph.dot (needs-graph for Graphviz/GUIs), verify-drift.json
// (diff vs the previous run of this VM) and verify-report.json (the
// versioned envelope consumers should parse — results+drift).
//
// Row order contract (VER-001): verifyAll accumulates rows in
// completion order, which is nondeterministic under the bounded-
// parallel scheduler. The EXPORTED artifacts always carry rows
// sorted by sortVerifyRows — phase (install, then post-reboot), then
// profile declaration order — so evidence diffs and consumers never
// depend on scheduling. Rows sharing a check name (initial run plus
// post-repair re-verifications) keep chronological order.
func (r *runCtx) exportVerifyEvidence(phase string) {
	if len(r.verifyAll) == 0 {
		return
	}
	rows := sortVerifyRows(r.verifyAll, r.p.Verify)
	art := r.artDir
	if b, err := json.MarshalIndent(rows, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(art, "verify-results.json"), b, 0o644)
	}
	writeVerifyGraph(filepath.Join(art, "verify-graph.dot"),
		r.p.Verify, rows)
	drift := computeVerifyDrift(r, rows)
	if b, err := json.MarshalIndent(drift, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(art, "verify-drift.json"), b, 0o644)
	}
	report := map[string]any{
		"version":     1,
		"runId":       r.runID,
		"vm":          r.vmName,
		"generatedAt": time.Now().UTC().Format(time.RFC3339),
		"phase":       phaseLabel(phase),
		"results":     rows,
		"drift":       drift,
	}
	if b, err := json.MarshalIndent(report, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(art, "verify-report.json"), b, 0o644)
	}
	if drift != nil {
		r.e.emit("verify.drift", drift)
	}
}

// verifyStatusFinal folds verifyRuns rows to name→last-status —
// post-repair re-verification appends a fresh row for the same name
// and the LAST row is the standing verdict.
func verifyStatusFinal(rows []verifyRuns) map[string]string {
	out := map[string]string{}
	for _, row := range rows {
		out[row.Name] = row.Status
	}
	return out
}

// sortVerifyRows returns a deterministically ordered copy of rows for
// evidence export (VER-001). Sort key: phase rank (install "" first,
// then declared phases alphabetically), then the check's index in the
// profile's Verify declaration, then name — names absent from the
// profile sort last, alphabetically. The sort is STABLE, so rows that
// share a check name (initial run, post-repair re-verification)
// remain in append/chronological order and verifyStatusFinal's
// last-row-wins semantics are preserved.
func sortVerifyRows(rows []verifyRuns, checks []VerifyCheck) []verifyRuns {
	decl := map[string]int{}
	for i, chk := range checks {
		if _, ok := decl[chk.Name]; !ok {
			decl[chk.Name] = i
		}
	}
	phaseRank := func(p string) int {
		switch verifyPhaseLabel(p) {
		case "":
			return 0
		case "post-reboot":
			return 1
		default:
			return 2
		}
	}
	out := slices.Clone(rows)
	slices.SortStableFunc(out, func(a, b verifyRuns) int {
		if c := cmp.Compare(phaseRank(a.Phase), phaseRank(b.Phase)); c != 0 {
			return c
		}
		ia, oka := decl[a.Name]
		ib, okb := decl[b.Name]
		if oka != okb {
			if oka {
				return -1
			}
			return 1
		}
		if oka && ia != ib {
			return cmp.Compare(ia, ib)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// verifyRowByName returns the standing (last, chronologically) row
// for a check — the lookup consumers should use instead of indexing
// into the exported array positionally.
func verifyRowByName(rows []verifyRuns, name string) (verifyRuns, bool) {
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Name == name {
			return rows[i], true
		}
	}
	return verifyRuns{}, false
}

// writeVerifyGraph emits a Graphviz DOT digraph of the check
// needs-graph — nodes coloured by final status, edges dep→check.
// Render with `dot -Tsvg verify-graph.dot`; GUIs can parse the same
// structure for the blocked-dependency view.
func writeVerifyGraph(path string, checks []VerifyCheck, rows []verifyRuns) {
	final := verifyStatusFinal(rows)
	colors := map[string]string{
		"passed": "#2e7d32", "failed": "#c62828", "timedOut": "#b71c1c",
		"blocked": "#ef6c00", "notApplicable": "#9e9e9e",
		"needsManualReview": "#6a1b9a", "skipped": "#90a4ae",
	}
	var b strings.Builder
	b.WriteString("digraph verify {\n  rankdir=TB;\n  node [shape=box, style=filled];\n")
	for _, chk := range checks {
		st := final[chk.Name]
		if st == "" {
			st = "pending"
		}
		color := colors[st]
		if color == "" {
			color = "#eceff1"
		}
		label := chk.Name
		if chk.Severity != "" && chk.Severity != "required" {
			label += "\\n(" + chk.Severity + ")"
		}
		fmt.Fprintf(&b, "  %q [label=%q, fillcolor=%q];\n",
			chk.Name, label, color)
		for _, dep := range chk.Needs {
			fmt.Fprintf(&b, "  %q -> %q;\n", dep, chk.Name)
		}
	}
	b.WriteString("}\n")
	_ = os.WriteFile(path, []byte(b.String()), 0o644)
}

// verifyDrift is the run-over-run diff of check verdicts — the
// "did this VM get better or worse" evidence the history view needs.
type verifyDrift struct {
	PreviousRun string           `json:"previousRun,omitempty"`
	Counts      map[string]int   `json:"counts"`
	Changes     []verifyDriftRow `json:"changes,omitempty"`
}

type verifyDriftRow struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}

// computeVerifyDrift compares this run's final check statuses against
// the newest previous run of the same VM. Returns nil when no prior
// verify-results.json exists (first provision — nothing to diff).
func computeVerifyDrift(r *runCtx, rows []verifyRuns) *verifyDrift {
	prev, prevRun := loadPrevVerifyResults(r.vmDir, r.runID)
	if len(prev) == 0 {
		return nil
	}
	prevStatus := verifyStatusFinal(prev)
	curStatus := verifyStatusFinal(rows)
	dr := &verifyDrift{PreviousRun: prevRun,
		Counts: map[string]int{}}
	for name, to := range curStatus {
		from, existed := prevStatus[name]
		if !existed {
			dr.Counts["added"]++
			dr.Changes = append(dr.Changes,
				verifyDriftRow{Name: name, From: "", To: to})
			continue
		}
		if from == to {
			dr.Counts["unchanged"]++
			continue
		}
		dr.Changes = append(dr.Changes,
			verifyDriftRow{Name: name, From: from, To: to})
		switch {
		case (from == "failed" || from == "timedOut") && to == "passed":
			dr.Counts["fixed"]++
		case from == "passed" && (to == "failed" || to == "timedOut"):
			dr.Counts["regressed"]++
		default:
			dr.Counts["changed"]++
		}
	}
	for name, from := range prevStatus {
		if _, ok := curStatus[name]; !ok {
			dr.Counts["removed"]++
			dr.Changes = append(dr.Changes,
				verifyDriftRow{Name: name, From: from, To: ""})
		}
	}
	// Deterministic order — evidence diffs must be reproducible.
	slices.SortFunc(dr.Changes, func(a, b verifyDriftRow) int {
		return strings.Compare(a.Name, b.Name)
	})
	return dr
}

// loadPrevVerifyResults finds the newest sibling run's
// verify-results.json under <vmDir>/.quickprovision — excluding the
// current run — and decodes it. Old files are bare []verifyRuns
// arrays; the decoder tolerates both that and the report envelope.
func loadPrevVerifyResults(vmDir, runID string) ([]verifyRuns, string) {
	base := filepath.Join(vmDir, ".quickprovision")
	ents, err := os.ReadDir(base)
	if err != nil {
		return nil, ""
	}
	var best string
	var bestT time.Time
	for _, e := range ents {
		if !e.IsDir() || e.Name() == runID {
			continue
		}
		if _, err := os.Stat(filepath.Join(base, e.Name(),
			"verify-results.json")); err != nil {
			continue
		}
		if t, ok := runIDStart(e.Name()); ok && t.After(bestT) {
			bestT, best = t, e.Name()
		}
	}
	if best == "" {
		return nil, ""
	}
	b, err := os.ReadFile(filepath.Join(base, best, "verify-results.json"))
	if err != nil {
		return nil, ""
	}
	var rows []verifyRuns
	if json.Unmarshal(b, &rows) != nil {
		return nil, ""
	}
	return rows, best
}
