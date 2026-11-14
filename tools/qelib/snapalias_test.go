package qelib

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSnapAliasRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if got := SnapAliasRead(dir); got != nil {
		t.Fatalf("missing file should read nil, got %v", got)
	}
	if err := SnapAliasWrite(dir, map[string]string{"snap1": "before-os-update"}); err != nil {
		t.Fatal(err)
	}
	got := SnapAliasRead(dir)
	if got["snap1"] != "before-os-update" {
		t.Fatalf("alias not persisted: %v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".snapshot-aliases.json")); err != nil {
		t.Fatalf("sidecar not written: %v", err)
	}
}

func TestSnapAliasResolve(t *testing.T) {
	dir := t.TempDir()
	_ = SnapAliasWrite(dir, map[string]string{"snap1": "clean-boot"})
	if got := SnapAliasResolve(dir, "clean-boot"); got != "snap1" {
		t.Fatalf("alias should resolve to tag, got %q", got)
	}
	if got := SnapAliasResolve(dir, "snap1"); got != "snap1" {
		t.Fatalf("tag should pass through, got %q", got)
	}
	if got := SnapAliasResolve(dir, "unknown"); got != "unknown" {
		t.Fatalf("unknown input should pass through, got %q", got)
	}
}

func TestSnapAliasCorruptFile(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(SnapAliasFile(dir), []byte("{not json"), 0o644)
	if got := SnapAliasRead(dir); got != nil {
		t.Fatalf("corrupt sidecar should read nil, got %v", got)
	}
	if got := SnapAliasResolve(dir, "x"); got != "x" {
		t.Fatalf("resolve over corrupt sidecar should pass through, got %q", got)
	}
}
