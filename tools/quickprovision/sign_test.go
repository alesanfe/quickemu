package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSignArtifactsDisabled(t *testing.T) {
	r := &runCtx{artDir: t.TempDir()}
	os.Unsetenv("QE_SIGN_CMD")
	if err := r.signArtifacts(); err != nil {
		t.Fatalf("unset QE_SIGN_CMD must be a no-op: %v", err)
	}
}

func TestSignArtifactsSignsPresentFiles(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"manifest.json", "junit.xml",
		"SHA256SUMS", "events.jsonl"} {
		os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o644)
	}
	os.Setenv("QE_SIGN_CMD", "printf x > {file}.sig")
	defer os.Unsetenv("QE_SIGN_CMD")
	r := &runCtx{artDir: dir}
	if err := r.signArtifacts(); err != nil {
		t.Fatalf("sign: %v", err)
	}
	for _, n := range []string{"manifest.json.sig", "junit.xml.sig",
		"SHA256SUMS.sig", "events.jsonl.sig"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Fatalf("missing signature %s", n)
		}
	}
	// Absent artifacts are skipped, not errors.
	if _, err := os.Stat(filepath.Join(dir, "summary.json.sig")); !os.IsNotExist(err) {
		t.Fatal("absent artifact must not be signed")
	}
}

func TestSignArtifactsFailureModes(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte("x"), 0o644)
	os.Setenv("QE_SIGN_CMD", "false")
	defer os.Unsetenv("QE_SIGN_CMD")
	r := &runCtx{artDir: dir}
	// Default: warn-only, seal continues.
	if err := r.signArtifacts(); err != nil {
		t.Fatalf("non-required signing failure must not error: %v", err)
	}
	// QE_SIGN_REQUIRED=1 fails the step.
	os.Setenv("QE_SIGN_REQUIRED", "1")
	defer os.Unsetenv("QE_SIGN_REQUIRED")
	if err := r.signArtifacts(); err == nil ||
		!strings.Contains(err.Error(), "signing incomplete") {
		t.Fatalf("required signing failure must error, got %v", err)
	}
}

func TestSqEscapesPaths(t *testing.T) {
	// A path with spaces and a quote must survive sh -c expansion.
	dir := filepath.Join(t.TempDir(), "with space'quote")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "f ile.txt")
	os.WriteFile(target, []byte("x"), 0o644)
	cmd := "cat " + sq(target) + " > " + sq(filepath.Join(dir, "out"))
	if out, err := exec.Command("sh", "-c", cmd).CombinedOutput(); err != nil {
		t.Fatalf("quoted path failed: %v %s", err, out)
	}
}
