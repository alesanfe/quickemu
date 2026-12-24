package qespec

import (
	"encoding/json"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// QE-009 uniform cancellation, public contract: `operation cancel` must
// reach the journaled worker (SIGTERM to the registered workerPid), the
// worker must abort promptly, remove its partial artifact and confirm
// the cancelled state in the journal — never run to completion behind
// the user's back, never leave a truncated archive in place.

// cancelFixtureVM builds <parent>/<name>/ + <parent>/<name>.conf with a
// large incompressible member so the export stream stays in flight long
// enough for a cancel to land deterministically (gzip of random data
// compresses nothing — the stream is pure IO for seconds).
func cancelFixtureVM(t *testing.T, name string) (parent, dir string) {
	t.Helper()
	parent = t.TempDir()
	dir = filepath.Join(parent, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	Write(t, parent, name+".conf",
		"guest_os=\"linux\"\ndisk_img=\""+name+"/disk.qcow2\"\n")
	Write(t, dir, "disk.qcow2", "x")
	// 256 MiB of pseudo-random bytes — math/rand is plenty for
	// incompressibility and much faster than crypto/rand.
	rng := rand.New(rand.NewSource(42))
	buf := make([]byte, 256<<20)
	if _, err := rng.Read(buf); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "bigseed.img")
	if err := os.WriteFile(p, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	return parent, dir
}

// journalOp reads the single journal entry under <vmdir>/ops.
func journalOp(t *testing.T, vmdir string) map[string]any {
	t.Helper()
	ents, err := filepath.Glob(filepath.Join(vmdir, "ops", "*.json"))
	if err != nil || len(ents) == 0 {
		t.Fatalf("no journal entries under %s", vmdir)
	}
	b, err := os.ReadFile(ents[0])
	if err != nil {
		t.Fatal(err)
	}
	var o map[string]any
	if json.Unmarshal(b, &o) != nil {
		t.Fatalf("corrupt journal entry: %s", b)
	}
	return o
}

func TestExportCancelCleansUpAndConfirms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM cancellation is a posix surface")
	}
	parent, dir := cancelFixtureVM(t, "cancelvm")
	out := filepath.Join(t.TempDir(), "cancelvm.quickvm.tar.gz")

	vmBin := Bin(t, "quickemu-vm")
	opsBin := Bin(t, "quickemu-ops")
	worker := exec.Command(vmBin, "export", dir, out)
	worker.Dir = parent
	// Sibling resolution: the ops binary must sit next to the vm
	// binary — both live in the flat qespec bin dir already.
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.Wait() }()

	// Wait for the journal to record a live worker — the first opSet
	// carries --worker-pid, which is what makes the cancellation real.
	var opID string
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		ents, _ := filepath.Glob(filepath.Join(dir, "ops", "*.json"))
		if len(ents) == 1 {
			if b, err := os.ReadFile(ents[0]); err == nil {
				var o map[string]any
				if json.Unmarshal(b, &o) == nil {
					if pid, _ := o["workerPid"].(float64); pid > 0 {
						opID, _ = o["operationId"].(string)
						break
					}
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if opID == "" {
		worker.Process.Kill()
		<-done
		t.Fatal("journal never recorded a live worker pid — cancel would be a no-op")
	}

	// The cancellation itself — the exact verb the CLI/API proxy.
	cancel := exec.Command(opsBin, "cancel", "--vmdir", dir, "--id", opID)
	if co, err := cancel.CombinedOutput(); err != nil {
		t.Fatalf("cancel verb failed: %v\n%s", err, co)
	}

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		worker.Process.Kill()
		t.Fatal("worker did not exit promptly after cancellation — still streaming?")
	}

	// The truncated archive must be gone — a partial export is never a
	// valid artifact and must not masquerade as one.
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("partial archive survived cancellation: %v", err)
	}

	// Journal confirmation: cancelled is terminal — not stuck in
	// cancelRequested, never flipped back to completed.
	o := journalOp(t, dir)
	if o["state"] != "cancelled" {
		t.Fatalf("journal state = %v, want cancelled", o["state"])
	}
	if pid, _ := o["workerPid"].(float64); pid <= 0 {
		t.Fatalf("journal lost the worker pid: %v", o)
	}
}

func TestExportCompleteWinsLateCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM cancellation is a posix surface")
	}
	// Small fixture: the export finishes before the cancel lands — the
	// terminal-state guard must keep the journal honestly completed and
	// the artifact fully present. This is the race the one-way terminal
	// invariant exists for.
	parent := t.TempDir()
	name := "fastvm"
	dir := filepath.Join(parent, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	Write(t, parent, name+".conf",
		"guest_os=\"linux\"\ndisk_img=\""+name+"/disk.qcow2\"\n")
	Write(t, dir, "disk.qcow2", strings.Repeat("x", 1<<20))
	out := filepath.Join(t.TempDir(), "fastvm.quickvm.tar.gz")

	vmBin := Bin(t, "quickemu-vm")
	r := RunArgv(t, vmBin, nil, "export", dir, out)
	if r.Code != 0 {
		t.Fatalf("export rc=%d\n%s", r.Code, r.Combined())
	}
	o := journalOp(t, dir)
	opID, _ := o["operationId"].(string)
	if opID == "" || o["state"] != "completed" {
		t.Fatalf("journal after completion: %v", o)
	}
	// Cancel after completion must refuse, not corrupt the record.
	opsBin := Bin(t, "quickemu-ops")
	cancel := exec.Command(opsBin, "cancel", "--vmdir", dir, "--id", opID)
	co, err := cancel.CombinedOutput()
	if err == nil {
		t.Fatalf("cancel of a completed op succeeded: %s", co)
	}
	if got := journalOp(t, dir)["state"]; got != "completed" {
		t.Fatalf("state after late cancel = %v, want completed", got)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("completed archive missing after late cancel: %v", err)
	}
}
