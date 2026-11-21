package main

// cmd_test.go — dispatch-level tests for the cmd* entry points.
// emitErr is stubbed (it wraps qelib.Fail → os.Exit); every call
// site returns right after, so recording preserves control flow.

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const cmdTestProfile = `
[system]
os = "debian"
release = "12"
[machine]
ssh_port = 2222
[automation]
provider = "nocloud-image"
ssh_timeout_min = 1
`

type errRecord struct{ code, msg string }

// stubEmitErr replaces the exit-on-error seam for the test's duration.
func stubEmitErr(t *testing.T) *[]errRecord {
	t.Helper()
	var recs []errRecord
	old := emitErr
	emitErr = func(code, msg string) { recs = append(recs, errRecord{code, msg}) }
	t.Cleanup(func() { emitErr = old })
	return &recs
}

func lastErr(recs *[]errRecord) errRecord {
	if recs == nil || len(*recs) == 0 {
		return errRecord{}
	}
	return (*recs)[len(*recs)-1]
}

func TestEmitErrSeam(t *testing.T) {
	recs := stubEmitErr(t)
	emitErr("X", "y")
	if got := lastErr(recs); got.code != "X" || got.msg != "y" {
		t.Fatalf("recorded %v", got)
	}
}

func TestCmdValidate(t *testing.T) {
	recs := stubEmitErr(t)
	if rc := cmdValidate(nil); rc != 1 || lastErr(recs).code != "BAD_ARGS" {
		t.Fatalf("no args rc=%d err=%v", rc, lastErr(recs))
	}
	// Profile errors are issues, not emitErr — rc 1 + valid:false.
	out, rc := captureStdout(t, func() int {
		return cmdValidate([]string{"--profile", "/nonexistent/x.toml"})
	})
	if rc != 1 {
		t.Fatalf("missing profile rc=%d", rc)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(out), &env); err != nil ||
		env["success"] != true {
		t.Fatalf("validate envelope: %.200q", out)
	}
	data, _ := env["data"].(map[string]any)
	if data["valid"] != false {
		t.Fatalf("missing profile valid=%v", data["valid"])
	}
	// Garbage TOML → same shape.
	bad := filepath.Join(t.TempDir(), "bad.toml")
	os.WriteFile(bad, []byte("[[["), 0o600)
	if _, rc := captureStdout(t, func() int {
		return cmdValidate([]string{"--profile", bad})
	}); rc != 1 {
		t.Fatalf("bad toml rc=%d", rc)
	}
	// validateProfileIssues is the testable core — assert issue codes.
	issues, valid := validateProfileIssues("/nonexistent/x.toml", false)
	if valid || len(issues) == 0 || issues[0].Code != CodeProfileInvalid {
		t.Fatalf("issues=%+v valid=%v", issues, valid)
	}
	pf := writeProfile(t, cmdTestProfile)
	issues, valid = validateProfileIssues(pf, false)
	if !valid {
		t.Fatalf("valid profile issues=%+v", issues)
	}
	if len(*recs) != 1 { // only the initial BAD_ARGS
		t.Fatalf("validate emitted errors: %v", *recs)
	}
}

func TestCmdPlanArgsAndAttach(t *testing.T) {
	recs := stubEmitErr(t)
	if rc := cmdPlan(nil); rc != 1 || lastErr(recs).code != "BAD_ARGS" {
		t.Fatalf("no args rc=%d", rc)
	}
	pf := writeProfile(t, cmdTestProfile)
	rc := cmdPlan([]string{"--profile", pf})
	if rc != 0 {
		t.Fatalf("plan rc=%d errs=%v", rc, *recs)
	}
	// --attach path: provider override + warnings tolerated.
	rc = cmdPlan([]string{"--profile", pf, "--attach", "/nonexistent"})
	if rc != 0 {
		t.Fatalf("plan --attach rc=%d errs=%v", rc, *recs)
	}
}

func TestCmdRunBadArgs(t *testing.T) {
	recs := stubEmitErr(t)
	if rc := cmdRun(nil); rc != 1 || lastErr(recs).code != "BAD_ARGS" {
		t.Fatalf("no args rc=%d", rc)
	}
	// Missing profile file.
	if rc := cmdRun([]string{"--profile", "/nonexistent/x.toml"}); rc != 1 ||
		lastErr(recs).code != "BAD_PROFILE" {
		t.Fatalf("bad profile rc=%d err=%v", rc, lastErr(recs))
	}
	// Unknown provider id → NO_PROVIDER (empty id may auto-infer).
	pf := writeProfile(t, "[system]\nos=\"debian\"\nrelease=\"12\"\n[automation]\nprovider=\"bogus-provider\"\n")
	if rc := cmdRun([]string{"--profile", pf}); rc != 1 ||
		lastErr(recs).code != "NO_PROVIDER" {
		t.Fatalf("no provider rc=%d err=%v", rc, lastErr(recs))
	}
}

func TestCmdStatusCancelArgs(t *testing.T) {
	recs := stubEmitErr(t)
	for _, fn := range []func([]string) int{cmdStatus, cmdCancel} {
		if rc := fn(nil); rc != 1 || lastErr(recs).code != "BAD_ARGS" {
			t.Fatalf("%T no args rc=%d", fn, rc)
		}
		// Bogus vmdir/id → tool error path (OP_LOOKUP/OP_CANCEL).
		rc := fn([]string{"--vmdir", t.TempDir(), "--id", "nope"})
		if rc != 1 {
			t.Fatalf("%T bogus rc=%d", fn, rc)
		}
	}
}

func TestCmdList(t *testing.T) {
	recs := stubEmitErr(t)
	if rc := cmdList(nil); rc != 1 || lastErr(recs).code != "BAD_ARGS" {
		t.Fatalf("no args rc=%d", rc)
	}
	// Empty vmdir → prints [].
	dir := t.TempDir()
	if rc := cmdList([]string{"--vmdir", dir}); rc != 0 {
		t.Fatalf("empty list rc=%d", rc)
	}
	// With states → JSON rows; running-with-dead-worker → failed.
	writeRunState(t, dir, "20260101-000000-abc", "completed", 2222)
	writeRunState(t, dir, "20260102-000000-def", "running", 2223)
	// Age the running state's mtime past runAppearsLive's 2m window —
	// a fresh mtime reads as live and stays "running".
	old := time.Now().Add(-5 * time.Minute)
	sp := filepath.Join(dir, ".quickprovision", "20260102-000000-def", "state.json")
	os.Chtimes(sp, old, old)
	if rc := cmdList([]string{"--vmdir", dir}); rc != 0 {
		t.Fatalf("list rc=%d", rc)
	}
	rows := listRunSummaries(dir)
	if len(rows) != 2 {
		t.Fatalf("rows = %d", len(rows))
	}
	byStatus := map[string]runSummary{}
	for _, r := range rows {
		byStatus[r.RunID] = r
	}
	if byStatus["20260101-000000-abc"].Status != "completed" ||
		byStatus["20260101-000000-abc"].Resumable {
		t.Fatalf("completed row: %+v", byStatus["20260101-000000-abc"])
	}
	dead := byStatus["20260102-000000-def"]
	if dead.Status != "failed" || dead.LastError == "" {
		t.Fatalf("dead-worker row: %+v", dead)
	}
}

func TestRunIDStart(t *testing.T) {
	if _, ok := runIDStart("short"); ok {
		t.Fatal("short id should not parse")
	}
	if _, ok := runIDStart("not-a-timestamp-xxxx"); ok {
		t.Fatal("garbage prefix should not parse")
	}
	ts, ok := runIDStart("20260102-030405-deadbeef")
	if !ok || ts.Year() != 2026 || ts.Month() != 1 || ts.Day() != 2 {
		t.Fatalf("parse = %v %v", ts, ok)
	}
}

func TestBoundField(t *testing.T) {
	if got := boundField("short", 10); got != "short" {
		t.Fatalf("short = %q", got)
	}
	long := strings.Repeat("x", 600)
	got := boundField(long, 512)
	if len([]rune(got)) > 514 || !strings.HasSuffix(got, "…") {
		t.Fatalf("bound len=%d", len(got))
	}
}

func TestCmdVerifyArtifactsPaths(t *testing.T) {
	recs := stubEmitErr(t)
	if rc := cmdVerifyArtifacts(nil); rc != 1 ||
		lastErr(recs).code != "BAD_ARGS" {
		t.Fatalf("no args rc=%d", rc)
	}
	// No manifest → NO_MANIFEST.
	empty := t.TempDir()
	if rc := cmdVerifyArtifacts([]string{"--dir", empty}); rc != 1 ||
		lastErr(recs).code != "NO_MANIFEST" {
		t.Fatalf("no manifest rc=%d err=%v", rc, lastErr(recs))
	}
	// Manifest with ok/missing/mismatch/invalid rows.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "good.txt"), []byte("hello"), 0o600)
	os.WriteFile(filepath.Join(dir, "tampered.txt"), []byte("evil"), 0o600)
	writeSHA256SUMS(dir)
	// Corrupt one file post-seal.
	os.WriteFile(filepath.Join(dir, "tampered.txt"), []byte("changed"), 0o600)
	// Hand-edit manifest to add missing + traversal rows.
	sums, _ := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	os.WriteFile(filepath.Join(dir, "SHA256SUMS"),
		append(sums, []byte("\n0000000000000000000000000000000000000000000000000000000000000000  ghost.txt\n"+
			"d41d8cd98f00b204e9800998ecf8427e  ../escape\n"+ // md5-looking len is fine — Fields split only
			"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  sub/dir/file\n")...), 0o600)
	rc := cmdVerifyArtifacts([]string{"--dir", dir})
	if rc != 1 {
		t.Fatalf("dirty artifacts rc=%d want 1", rc)
	}
	// Clean dir → rc 0.
	clean := t.TempDir()
	os.WriteFile(filepath.Join(clean, "a"), []byte("a"), 0o600)
	writeSHA256SUMS(clean)
	if rc := cmdVerifyArtifacts([]string{"--dir", clean}); rc != 0 {
		t.Fatalf("clean artifacts rc=%d", rc)
	}
}

func TestCmdResumeArgs(t *testing.T) {
	recs := stubEmitErr(t)
	if rc := cmdResume(nil); rc != 1 || lastErr(recs).code != "BAD_ARGS" {
		t.Fatalf("no args rc=%d", rc)
	}
	// Empty vmdir → RESUME error.
	if rc := cmdResume([]string{"--vmdir", t.TempDir()}); rc != 1 ||
		lastErr(recs).code != "RESUME" {
		t.Fatalf("empty rc=%d err=%v", rc, lastErr(recs))
	}
	// Live running run → RESUME_LIVE.
	dir := t.TempDir()
	writeRunState(t, dir, "20260101-000000-live", "running", 2222)
	if rc := cmdResume([]string{"--vmdir", dir}); rc != 1 ||
		lastErr(recs).code != "RESUME_LIVE" {
		t.Fatalf("live rc=%d err=%v", rc, lastErr(recs))
	}
	// --force bypasses liveness → proceeds to loadProfile(st.Profile)
	// which is empty → RESUME profile error.
	if rc := cmdResume([]string{"--vmdir", dir, "--force"}); rc != 1 ||
		lastErr(recs).code != "RESUME" {
		t.Fatalf("force rc=%d err=%v", rc, lastErr(recs))
	}
}

func TestLatestUnfinishedRunEdges(t *testing.T) {
	dir := t.TempDir()
	if _, err := latestUnfinishedRun(dir); err == nil {
		t.Fatal("empty should error")
	}
	writeRunState(t, dir, "20260101-000000-a", "completed", 1)
	writeRunState(t, dir, "20260102-000000-b", "failed", 2)
	st, err := latestUnfinishedRun(dir)
	if err != nil || st.RunID != "20260102-000000-b" {
		t.Fatalf("latest = %+v %v", st, err)
	}
	// Only completed → error.
	dir2 := t.TempDir()
	writeRunState(t, dir2, "20260101-000000-a", "completed", 1)
	if _, err := latestUnfinishedRun(dir2); err == nil {
		t.Fatal("all-completed should error")
	}
}

func TestListRunSummariesFields(t *testing.T) {
	dir := t.TempDir()
	writeRunState(t, dir, "20260101-120000-xyz", "failed", 2200)
	// Enrich state with the AUT-STA-003/RUN-003 fields.
	sp := filepath.Join(dir, ".quickprovision",
		"20260101-120000-xyz", "state.json")
	var st runState
	b, _ := os.ReadFile(sp)
	json.Unmarshal(b, &st)
	st.Profile = "prof.toml"
	st.Workdir = "/w"
	st.Provider = "debian-preseed"
	st.Origin = "cli"
	st.CurrentStep = "verify"
	st.LastError = strings.Repeat("e", 600)
	st.CreatedAt = "2026-01-01T12:00:00Z"
	st.UpdatedAt = "2026-01-01T12:30:00Z"
	st.CompletedIndex = 3
	nb, _ := json.Marshal(st)
	os.WriteFile(sp, nb, 0o600)
	rows := listRunSummaries(dir)
	if len(rows) != 1 {
		t.Fatalf("rows=%d", len(rows))
	}
	r := rows[0]
	if r.Profile != "prof.toml" || r.Provider != "debian-preseed" ||
		r.Origin != "cli" || r.CompletedIndex != 3 ||
		r.CurrentStep != "verify" || r.SSHPort != 2200 ||
		r.CreatedAt == "" || r.UpdatedAt == "" {
		t.Fatalf("row = %+v", r)
	}
	if len([]rune(r.LastError)) > 514 {
		t.Fatalf("LastError unbounded: %d", len(r.LastError))
	}
	if r.Resumable != true || r.External != true {
		t.Fatalf("flags = %+v", r)
	}
}

func TestMergeRepairApprove(t *testing.T) {
	var p Profile
	// Empty → no-op.
	if err := mergeRepairApprove(&p, ""); err != nil {
		t.Fatalf("empty: %v", err)
	}
	// CSV into automation.repair_approve.
	if err := mergeRepairApprove(&p, "safe-confirm,all"); err != nil {
		t.Fatalf("csv: %v", err)
	}
	if len(p.Automation.RepairApprove) != 2 {
		t.Fatalf("approve = %v", p.Automation.RepairApprove)
	}
	// Dedup + invalid token.
	if err := mergeRepairApprove(&p, "all,bogus"); err == nil {
		t.Fatal("bogus level should error")
	}
	if err := mergeRepairApprove(&p, "all"); err != nil {
		t.Fatalf("dup all: %v", err)
	}
	if len(p.Automation.RepairApprove) != 2 {
		t.Fatalf("dedup failed: %v", p.Automation.RepairApprove)
	}
}

// captureStdout runs fn with os.Stdout redirected to a pipe and
// returns what it printed — cmd* emit JSON via fmt.Print*.
func captureStdout(t *testing.T, fn func() int) (string, int) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string)
	go func() {
		var buf strings.Builder
		io.Copy(&buf, r)
		done <- buf.String()
	}()
	rc := fn()
	w.Close()
	os.Stdout = old
	return <-done, rc
}

func TestCmdListJSONShape(t *testing.T) {
	dir := t.TempDir()
	writeRunState(t, dir, "20260101-000000-aa", "completed", 2201)
	out, rc := captureStdout(t, func() int {
		return cmdList([]string{"--vmdir", dir})
	})
	if rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	var rows []runSummary
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &rows); err != nil {
		t.Fatalf("output not JSON array: %q err=%v", out[:min(200, len(out))], err)
	}
	if len(rows) != 1 || rows[0].RunID != "20260101-000000-aa" {
		t.Fatalf("rows=%+v", rows)
	}
}

func TestCmdVerifyArtifactsJSONShape(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600)
	writeSHA256SUMS(dir)
	out, rc := captureStdout(t, func() int {
		return cmdVerifyArtifacts([]string{"--dir", dir})
	})
	if rc != 0 {
		t.Fatalf("rc=%d out=%s", rc, out)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &v); err != nil {
		t.Fatalf("not JSON: %q", out)
	}
	if v["ok"].(float64) != 1 || v["bad"].(float64) != 0 {
		t.Fatalf("verdict=%v", v)
	}
}

func TestCmdPlanJSONShape(t *testing.T) {
	pf := writeProfile(t, cmdTestProfile)
	out, rc := captureStdout(t, func() int {
		return cmdPlan([]string{"--profile", pf})
	})
	if rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("plan not envelope JSON: %.200q", out)
	}
	if env["success"] != true {
		t.Fatalf("plan envelope=%v", env["success"])
	}
	data, _ := env["data"].(map[string]any)
	if data == nil || data["provider"] == nil || data["steps"] == nil {
		t.Fatalf("plan data=%v", data)
	}
}

func TestPreflightWarningsPasswordEnv(t *testing.T) {
	var p Profile
	// Minimal → warnings about missing creds etc. or none; just
	// ensure it doesn't panic and returns a slice.
	_ = preflightWarnings(&p)
	p.Identity.PasswordEnv = "QP_TEST_UNSET_VAR_XYZ"
	os.Unsetenv("QP_TEST_UNSET_VAR_XYZ")
	w := preflightWarnings(&p)
	found := false
	for _, s := range w {
		if strings.Contains(s, "QP_TEST_UNSET_VAR_XYZ") {
			found = true
		}
	}
	if !found {
		t.Fatalf("unset password_env should warn: %v", w)
	}
}

func TestRunSummaryJSONTags(t *testing.T) {
	// Field-name contract: the GUI keys on these JSON names.
	b, _ := json.Marshal(runSummary{RunID: "r", Status: "failed",
		CurrentStep: "verify", LastError: "boom"})
	s := string(b)
	for _, k := range []string{`"runId"`, `"currentStep"`, `"lastError"`,
		`"completedIndex"`, `"resumable"`, `"external"`} {
		if !strings.Contains(s, k) {
			t.Fatalf("missing %s in %s", k, s)
		}
	}
}
