// qe_provision_helpers_test.go — QEM-038/039: offline coverage for the
// provision-run helpers that only execute inside gated e2e runs.
// Artifact stashing, ISO cleanup, shard/only parsing, WAN probe
// retries, pidfile scanning and JSONL event parsing are all testable
// without KVM.
package qespec

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStashProvisionArtifacts(t *testing.T) {
	work := t.TempDir()
	dest := filepath.Join(t.TempDir(), "artifacts", "case-1")

	// Diagnostic files at various depths + noise that must NOT copy.
	for _, rel := range []string{
		"vm/serial.log",
		"vm/events.jsonl",
		"state.json",
		"vm/disk.qcow2", // bulk — never stashed
		"vm/conf.iso",   // media — never stashed
		"notes.txt",     // unrelated — never stashed
	} {
		p := filepath.Join(work, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("payload-"+rel), 0o600)
	}

	got := stashProvisionArtifacts(work, dest)
	if got != 3 {
		t.Fatalf("stashed %d files, want 3", got)
	}
	for _, rel := range []string{"vm/serial.log", "vm/events.jsonl", "state.json"} {
		b, err := os.ReadFile(filepath.Join(dest, rel))
		if err != nil {
			t.Fatalf("missing stashed %s: %v", rel, err)
		}
		if string(b) != "payload-"+rel {
			t.Fatalf("%s content mangled: %q", rel, b)
		}
	}
	// Nothing else may land in dest.
	var extras []string
	filepath.WalkDir(dest, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			extras = append(extras, p)
		}
		return nil
	})
	if len(extras) != 3 {
		t.Fatalf("unexpected files stashed: %v", extras)
	}
}

func TestStashProvisionArtifactsEmpty(t *testing.T) {
	if got := stashProvisionArtifacts(t.TempDir(), filepath.Join(t.TempDir(), "d")); got != 0 {
		t.Fatalf("empty run stashed %d files", got)
	}
}

func TestRemoveProvisionISOs(t *testing.T) {
	dir := t.TempDir()
	keep := []string{"disk.qcow2", "seed.img", "notes.txt", "x.iso.bak"}
	gone := []string{"alpine.iso", "netinst.iso.part", "sub/dir/fedora.iso"}
	for _, n := range append(append([]string{}, keep...), gone...) {
		p := filepath.Join(dir, n)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o600)
	}
	removeProvisionISOs(dir)
	for _, n := range keep {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Errorf("non-ISO %s was removed", n)
		}
	}
	for _, n := range gone {
		if _, err := os.Stat(filepath.Join(dir, n)); !os.IsNotExist(err) {
			t.Errorf("ISO %s survived cleanup", n)
		}
	}
}

func TestProvisionOnlyParsing(t *testing.T) {
	t.Setenv("QESPEC_PROVISION_ONLY", " alpine-unattended , anaconda-kickstart ,, ")
	only := provisionOnly()
	for _, want := range []string{"alpine-unattended", "anaconda-kickstart"} {
		if !only[want] {
			t.Errorf("family %q missing from only-set %v", want, only)
		}
	}
	if only[""] || len(only) != 2 {
		t.Errorf("empty segments leaked into only-set: %v", only)
	}
	t.Setenv("QESPEC_PROVISION_ONLY", "")
	if len(provisionOnly()) != 0 {
		t.Error("empty env must select nothing (all cases run)")
	}
}

func TestWorkPidFilesSkipsNonQemu(t *testing.T) {
	work := t.TempDir()
	vm := filepath.Join(work, "vm")
	os.MkdirAll(vm, 0o755)
	// Garbage pidfiles — none may be collected: self pid is not a
	// qemu comm, malformed content is skipped, negatives rejected.
	for name, content := range map[string]string{
		"a.pid": fmt.Sprint(os.Getpid()),
		"b.pid": "not-a-number",
		"c.pid": "-5",
		"d.pid": "0",
	} {
		os.WriteFile(filepath.Join(vm, name), []byte(content), 0o600)
	}
	if pids := workPidFiles(work); len(pids) != 0 {
		t.Fatalf("collected %v pids from non-qemu pidfiles", pids)
	}
}

func TestQemuPidsForWorkEmptyWithoutQemu(t *testing.T) {
	// No qemu-system processes exist in this environment — the scan
	// must return empty rather than erroring on /proc races.
	if pids := qemuPidsForWork(t.TempDir()); len(pids) != 0 {
		t.Fatalf("unexpected qemu pids %v", pids)
	}
}

func TestParseRunEvents(t *testing.T) {
	out := strings.Join([]string{
		`{"seq":1,"event":"step.started","data":{"step":"plan"}}`,
		`not json`,
		``,
		`{"seq":2,"event":"step.completed","data":{"step":"plan","ok":true}}`,
		`{"seq":3,"event":"run.failed"}`, // no data map
		`{"seq":4,"event":"run.done","data":{}}`,
	}, "\n")
	evs := parseRunEvents(out)
	if len(evs) != 4 {
		t.Fatalf("parsed %d events, want 4 (noise skipped)", len(evs))
	}
	if evs[0]["event"] != "step.started" {
		t.Fatalf("first event wrong: %v", evs[0])
	}
	if d := eventData(evs[1]); d["ok"] != true {
		t.Fatalf("eventData lost payload: %v", d)
	}
	if d := eventData(evs[2]); d != nil {
		t.Fatalf("missing data must map to nil, got %v", d)
	}
}

func TestKVMUsableIsStable(t *testing.T) {
	// Probe twice — must be a pure predicate, never panic, and agree
	// with itself (no flaky open/close ordering issues).
	a, b := KVMUsable(), KVMUsable()
	if a != b {
		t.Fatal("KVMUsable flipped between calls")
	}
}
