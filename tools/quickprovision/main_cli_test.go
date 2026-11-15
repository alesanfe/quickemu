package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
