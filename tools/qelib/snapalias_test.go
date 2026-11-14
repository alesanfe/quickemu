package qelib

import (
	"os"
	"path/filepath"
	"strconv"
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

// InventoryStale: a global-registry row claiming a live state keyed
// by a dead numeric pid degrades to the honest word ("stopped" when
// mid-stop, else "crashed"); healthy rows and unprobable
// QE_INSTANCE_ID keys are kept.
func TestInventoryStale(t *testing.T) {
	deadPid := "99999999" // no such pid
	if w, bad := InventoryStale(deadPid, map[string]any{"state": "running"}); !bad || w != "crashed" {
		t.Fatalf("running+dead pid => %q %v, want crashed true", w, bad)
	}
	if w, bad := InventoryStale(deadPid, map[string]any{"state": "stopping"}); !bad || w != "stopped" {
		t.Fatalf("stopping+dead pid => %q %v, want stopped true", w, bad)
	}
	if _, bad := InventoryStale(deadPid, map[string]any{"state": "stopped"}); bad {
		t.Fatal("stopped row is honest history, not stale")
	}
	if _, bad := InventoryStale("inst-abc", map[string]any{"state": "running"}); bad {
		t.Fatal("QE_INSTANCE_ID keys cannot be probed — kept")
	}
	if _, bad := InventoryStale(deadPid, map[string]any{"state": 42}); bad {
		t.Fatal("non-string state is not stale")
	}
	// A live pid-keyed row stays: this test process is alive.
	if _, bad := InventoryStale(strconv.Itoa(os.Getpid()),
		map[string]any{"state": "running"}); bad {
		t.Fatal("running row under a live pid must be kept")
	}
}
