package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// AUT-EVI-003: verify-artifacts re-hashes SHA256SUMS entries — ok,
// mismatch, missing and path-traversal rows are all reported.
func TestVerifyArtifactsDir(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sum := func(data string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(data))) }

	write("good.log", "hello")
	write("bad.log", "tampered")
	// missing.log intentionally absent
	manifest := sum("hello") + "  good.log\n" +
		sum("original") + "  bad.log\n" +
		sum("x") + "  missing.log\n" +
		sum("x") + "  ../escape.log\n" +
		sum("x") + "  sub/dir.log\n"
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	v, err := verifyArtifactsDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if v.OK != 1 || v.Bad != 4 {
		t.Fatalf("ok=%d bad=%d, want 1/4", v.OK, v.Bad)
	}
	status := map[string]string{}
	for _, r := range v.Results {
		status[r.Path] = r.Status
	}
	for path, want := range map[string]string{
		"good.log": "ok", "bad.log": "mismatch", "missing.log": "missing",
		"../escape.log": "invalid-path", "sub/dir.log": "invalid-path",
	} {
		if status[path] != want {
			t.Errorf("%s = %q, want %q", path, status[path], want)
		}
	}
}

func TestVerifyArtifactsDirNoManifest(t *testing.T) {
	if _, err := verifyArtifactsDir(t.TempDir()); err == nil {
		t.Fatal("expected error for missing SHA256SUMS")
	}
}

// AUT-STA-004: list surfaces opId from state.json so the GUI can poll
// status() for external runs; corrupt files are skipped.
func TestListRunSummariesOpID(t *testing.T) {
	vmdir := t.TempDir()
	runDir := filepath.Join(vmdir, ".quickprovision", "run-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	st := runState{
		RunID: "run-1", Profile: "/tmp/p.toml", Workdir: "/tmp/w",
		SSHPort: 2222, OpID: "op-9", CompletedIndex: 2, Status: "running",
		Origin: "batch", ProfileHash: "deadbeef",
	}
	b, _ := json.Marshal(st)
	if err := os.WriteFile(filepath.Join(runDir, "state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	// A corrupt sibling must not break the listing.
	bad := filepath.Join(vmdir, ".quickprovision", "run-bad")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "state.json"), []byte("{oops"), 0o600); err != nil {
		t.Fatal(err)
	}

	runs := listRunSummaries(vmdir)
	if len(runs) != 1 {
		t.Fatalf("got %d runs, want 1", len(runs))
	}
	r := runs[0]
	if r.OpID != "op-9" || r.RunID != "run-1" || r.Status != "running" ||
		!r.Resumable || !r.External {
		t.Fatalf("bad summary: %+v", r)
	}
	// AUT-LIF-004/AUT-TOML-001: provenance fields round-trip.
	if r.Origin != "batch" || r.ProfileHash != "deadbeef" {
		t.Fatalf("provenance lost: %+v", r)
	}
	if r.ArtifactsDir != runDir {
		t.Fatalf("artifactsDir = %q, want %q", r.ArtifactsDir, runDir)
	}
}

// AUT-DISC-003b: `list` emits the ops journal's raw verdict inline
// (journalState) — the same ops/<id>.json `status` reads — so a GUI
// can skip the per-run status subprocess for terminal verdicts.
func TestListRunSummariesJournalState(t *testing.T) {
	vmdir := t.TempDir()
	for _, id := range []string{"run-js", "run-nojs"} {
		d := filepath.Join(vmdir, ".quickprovision", id)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		st := runState{RunID: id, Status: "failed", OpID: "op-" + id}
		b, _ := json.Marshal(st)
		if err := os.WriteFile(filepath.Join(d, "state.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(vmdir, "ops"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmdir, "ops", "op-run-js.json"),
		[]byte(`{"state":"failed","workerPid":4321}`), 0o600); err != nil {
		t.Fatal(err)
	}
	runs := listRunSummaries(vmdir)
	byID := map[string]runSummary{}
	for _, r := range runs {
		byID[r.RunID] = r
	}
	if byID["run-js"].JournalState != "failed" {
		t.Fatalf("journalState = %q, want failed", byID["run-js"].JournalState)
	}
	if byID["run-nojs"].JournalState != "" {
		t.Fatalf("missing ops file leaked state: %+v", byID["run-nojs"])
	}
}

func TestOpJournalState(t *testing.T) {
	dir := t.TempDir()
	// Unsafe/empty ids never reach the filesystem.
	for _, id := range []string{"", "../escape", "a/b", ".."} {
		if got := opJournalState(dir, id); got != "" {
			t.Fatalf("opJournalState(%q) = %q, want empty", id, got)
		}
	}
	ops := filepath.Join(dir, "ops")
	if err := os.MkdirAll(ops, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ops, "op-ok.json"),
		[]byte(`{"state":"cancelled","workerPid":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ops, "op-bad.json"),
		[]byte("{oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ops, "op-big.json"),
		make([]byte, 1<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := opJournalState(dir, "op-ok"); got != "cancelled" {
		t.Fatalf("op-ok = %q, want cancelled", got)
	}
	for _, id := range []string{"op-missing", "op-bad", "op-big"} {
		if got := opJournalState(dir, id); got != "" {
			t.Fatalf("opJournalState(%s) = %q, want empty", id, got)
		}
	}
}

// AUT-LIF-003: a runner killed mid-step leaves state.json frozen at
// "running" — `list` must reconcile on read (dead worker = failed,
// still resumable) instead of reporting a phantom live run forever.
func TestListRunSummariesDeadWorker(t *testing.T) {
	vmdir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(vmdir, "ops"), 0o755); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(vmdir, ".quickprovision", "run-dead")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	st := runState{
		RunID: "run-dead", Profile: "/tmp/p.toml", Workdir: "/tmp/w",
		OpID: "op-dead", CompletedIndex: 2, Status: "running",
	}
	b, _ := json.Marshal(st)
	stateFile := filepath.Join(runDir, "state.json")
	if err := os.WriteFile(stateFile, b, 0o600); err != nil {
		t.Fatal(err)
	}

	// Journal entry naming an implausible (dead) pid.
	op := map[string]any{
		"operationId": "op-dead", "state": "running",
		"workerPid": 1 << 30,
	}
	b, _ = json.Marshal(op)
	if err := os.WriteFile(filepath.Join(vmdir, "ops", "op-dead.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	// Stale mtime so the freshness fallback cannot bless it either.
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(stateFile, old, old); err != nil {
		t.Fatal(err)
	}

	runs := listRunSummaries(vmdir)
	if len(runs) != 1 {
		t.Fatalf("got %d runs, want 1", len(runs))
	}
	r := runs[0]
	if r.Status != "failed" {
		t.Fatalf("dead-worker run should list as failed, got %q", r.Status)
	}
	if !r.Resumable {
		t.Fatal("interrupted run must stay resumable — resume is the recovery path")
	}
	if r.LastError != "worker dead" {
		t.Fatalf("lastError = %q, want %q", r.LastError, "worker dead")
	}

	// Journal-less attach run (pre-journal runs) — same verdict via
	// the mtime fallback alone.
	st.OpID = ""
	b, _ = json.Marshal(st)
	if err := os.WriteFile(stateFile, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(stateFile, old, old); err != nil {
		t.Fatal(err)
	}
	runs = listRunSummaries(vmdir)
	if len(runs) != 1 || runs[0].Status != "failed" {
		t.Fatalf("journal-less dead run must reconcile too: %+v", runs)
	}
}

// AUT-TST-006: state.json is user-writable — hostile runId/opId
// values must never reach filepath.Join (ops/<id>.json,
// .quickprovision/<runID>/). Unsafe runIds are skipped entirely;
// unsafe opIds lose the journal link but stay resumable.
func TestListRunSummariesHostileIDs(t *testing.T) {
	vmdir := t.TempDir()
	mk := func(dirName, runID, opID string) {
		dir := filepath.Join(vmdir, ".quickprovision", dirName)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		st := runState{
			RunID: runID, Profile: "/tmp/p.toml", Workdir: "/tmp/w",
			OpID: opID, CompletedIndex: 1, Status: "running",
		}
		b, _ := json.Marshal(st)
		if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The on-disk dir is always a safe leaf — the hostile value lives
	// in the state.json FIELD, which is what reaches filepath.Join.
	mk("run-evil", "../../escape", "op-ok")   // traversal runId — skipped
	mk("run-good", "run-good", "../../ops-x") // traversal opId — link dropped
	mk("run-good2", "run-good2", "op-fine")   // clean control

	runs := listRunSummaries(vmdir)
	if len(runs) != 2 {
		t.Fatalf("got %d runs, want 2 (hostile runId skipped)", len(runs))
	}
	for _, r := range runs {
		if r.RunID == "../../escape" {
			t.Fatal("traversal runId must not be listed")
		}
	}
	var good, good2 *runSummary
	for i := range runs {
		switch runs[i].RunID {
		case "run-good":
			good = &runs[i]
		case "run-good2":
			good2 = &runs[i]
		}
	}
	if good == nil || good2 == nil {
		t.Fatalf("missing expected runs: %+v", runs)
	}
	if good.OpID != "" {
		t.Fatalf("hostile opId must be dropped, got %q", good.OpID)
	}
	if good2.OpID != "op-fine" {
		t.Fatalf("clean opId lost: %q", good2.OpID)
	}
	// The resume selector applies the same policy.
	st, err := latestUnfinishedRun(vmdir)
	if err != nil {
		t.Fatal(err)
	}
	if st.RunID == "../../escape" || (st.OpID != "" && st.OpID == "../../ops-x") {
		t.Fatalf("latestUnfinishedRun leaked hostile id: %+v", st)
	}
}

// AUT-RUN-003: list surfaces createdAt/updatedAt — explicit state
// fields win; pre-timestamp files fall back to the runId-embedded
// start and the state.json mtime.
func TestListRunSummariesTimestamps(t *testing.T) {
	vmdir := t.TempDir()
	mk := func(dirName string, st runState) {
		dir := filepath.Join(vmdir, ".quickprovision", dirName)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(st)
		if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mk("run-new", runState{
		RunID: "run-new", Status: "running",
		CreatedAt: "2026-11-15T20:00:00+01:00",
		UpdatedAt: "2026-11-16T01:00:00+01:00",
	})
	mk("run-old", runState{
		RunID: "20261115-231546-716d5b5c", Status: "running",
	})

	runs := listRunSummaries(vmdir)
	if len(runs) != 2 {
		t.Fatalf("got %d runs, want 2", len(runs))
	}
	byID := map[string]runSummary{}
	for _, r := range runs {
		byID[r.RunID] = r
	}
	if got := byID["run-new"].CreatedAt; got != "2026-11-15T20:00:00+01:00" {
		t.Fatalf("explicit createdAt lost: %q", got)
	}
	if got := byID["run-new"].UpdatedAt; got != "2026-11-16T01:00:00+01:00" {
		t.Fatalf("explicit updatedAt lost: %q", got)
	}
	old := byID["20261115-231546-716d5b5c"]
	if old.CreatedAt == "" || !strings.HasPrefix(old.CreatedAt, "2026-11-15T23:15") {
		t.Fatalf("runId fallback failed: createdAt=%q", old.CreatedAt)
	}
	if old.UpdatedAt == "" {
		t.Fatal("mtime fallback produced empty updatedAt")
	}
	// runIDStart rejects short/garbage ids.
	if _, ok := runIDStart("run-1"); ok {
		t.Fatal("short runId parsed as timestamp")
	}
	if _, ok := runIDStart("20261115-231546-716d5b5c"); !ok {
		t.Fatal("valid runId rejected")
	}
}

func TestSafeJournalID(t *testing.T) {
	for _, ok := range []string{
		"20261115-230829-f05ac5ea", "op-9", "a_b-c", "0123456789abcdef",
	} {
		if !safeJournalID(ok) {
			t.Fatalf("safe id rejected: %q", ok)
		}
	}
	for _, bad := range []string{
		"", "../x", "a/b", `a\b`, "..", "a.b", "a b", "a;b",
		string(make([]byte, 200)),
	} {
		if safeJournalID(bad) {
			t.Fatalf("hostile id accepted: %q", bad)
		}
	}
}

// AUT-TOML-001: the profile content hash is stable, content-sensitive
// and never fatal on unreadable input.
func TestProfileHashOf(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "p.toml")
	if err := os.WriteFile(p, []byte("[profile]\nname = \"x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h1 := profileHashOf(p)
	if len(h1) != 64 {
		t.Fatalf("hash %q", h1)
	}
	if h1 != profileHashOf(p) {
		t.Fatal("hash not stable")
	}
	if err := os.WriteFile(p, []byte("[profile]\nname = \"y\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if profileHashOf(p) == h1 {
		t.Fatal("hash must change with content")
	}
	if got := profileHashOf(filepath.Join(dir, "missing.toml")); got != "" {
		t.Fatalf("missing file must yield empty hash, got %q", got)
	}
}

// AUT-LIF-003: resume must refuse while the owning runner looks
// alive — live worker pid, fresh state.json — and allow it once the
// evidence says the runner is gone.
func TestRunAppearsLive(t *testing.T) {
	vmdir := t.TempDir()
	runDir := filepath.Join(vmdir, ".quickprovision", "run-1")
	if err := os.MkdirAll(filepath.Join(vmdir, "ops"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(runDir, "state.json")
	st := runState{
		RunID: "run-1", Profile: "/tmp/p.toml", Workdir: "/tmp/w",
		OpID: "op-1", CompletedIndex: 1, Status: "running",
	}
	writeState := func() {
		b, _ := json.Marshal(st)
		if err := os.WriteFile(stateFile, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeState()

	// No ops entry at all + fresh state.json → possibly live.
	if live, _ := runAppearsLive(vmdir, &st); !live {
		t.Fatal("fresh running state should look live")
	}

	// Ops entry naming a dead pid → not live even with fresh state.
	op := map[string]any{
		"operationId": "op-1", "state": "running",
		"workerPid": 1 << 30, // implausible pid
	}
	b, _ := json.Marshal(op)
	if err := os.WriteFile(filepath.Join(vmdir, "ops", "op-1.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	// state.json now stale → the freshness fallback must not fire.
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(stateFile, old, old); err != nil {
		t.Fatal(err)
	}
	if live, why := runAppearsLive(vmdir, &st); live {
		t.Fatalf("dead worker should not look live (%s)", why)
	}

	// Terminal journal state + stale state.json → not live.
	op["state"] = "completed"
	b, _ = json.Marshal(op)
	if err := os.WriteFile(filepath.Join(vmdir, "ops", "op-1.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if live, _ := runAppearsLive(vmdir, &st); live {
		t.Fatal("completed op must not look live")
	}
}

// runAppearsLive's liveness must survive the quiet-wait case: a live
// runner parked in await-install/wait-ssh writes neither state.json
// (step-boundary checkpoint) nor necessarily events.jsonl (progress
// only on change), so neither file mtime can be trusted alone. The
// workerPid persisted in state.json and the events.jsonl heartbeat
// cover the gap the ops journal leaves.
func TestRunAppearsLiveHeartbeat(t *testing.T) {
	newRun := func(t *testing.T) (string, string, *runState) {
		vmdir := t.TempDir()
		runDir := filepath.Join(vmdir, ".quickprovision", "run-hb")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		st := &runState{
			RunID: "run-hb", Profile: "/tmp/p.toml",
			CompletedIndex: 3, Status: "running",
		}
		b, _ := json.Marshal(st)
		if err := os.WriteFile(filepath.Join(runDir, "state.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		// Age state.json past the 2m freshness window — a run parked
		// in a long wait looks exactly like this.
		old := time.Now().Add(-10 * time.Minute)
		if err := os.Chtimes(filepath.Join(runDir, "state.json"), old, old); err != nil {
			t.Fatal(err)
		}
		return vmdir, runDir, st
	}

	// Stale state.json but a fresh events.jsonl heartbeat → live.
	// waitPIDGone emits progress every poll, so a live await-install
	// keeps events.jsonl warm even though state.json is frozen.
	t.Run("fresh events heartbeat", func(t *testing.T) {
		vmdir, runDir, st := newRun(t)
		ev := filepath.Join(runDir, "events.jsonl")
		if err := os.WriteFile(ev, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if live, _ := runAppearsLive(vmdir, st); !live {
			t.Fatal("fresh events.jsonl should read as live")
		}
	})

	// A live workerPid in state.json → live even with every artifact
	// stale. quickprovision.test's own cmdline contains "quickprovision".
	t.Run("live worker pid", func(t *testing.T) {
		vmdir, _, st := newRun(t)
		st.WorkerPID = os.Getpid()
		if live, why := runAppearsLive(vmdir, st); !live {
			t.Fatalf("live worker pid should read as live (%s)", why)
		}
	})

	// Dead worker pid + stale events → not live (resumable).
	t.Run("dead worker stale events", func(t *testing.T) {
		vmdir, runDir, st := newRun(t)
		st.WorkerPID = 1 << 30 // implausible pid
		ev := filepath.Join(runDir, "events.jsonl")
		if err := os.WriteFile(ev, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-10 * time.Minute)
		if err := os.Chtimes(ev, old, old); err != nil {
			t.Fatal(err)
		}
		if live, _ := runAppearsLive(vmdir, st); live {
			t.Fatal("dead worker with stale artifacts must not look live")
		}
	})
}
