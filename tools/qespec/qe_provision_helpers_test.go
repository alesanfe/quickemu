// qe_provision_helpers_test.go — QEM-038/039: offline tests for the
// provision-run helpers that only execute inside gated e2e runs.
// Artifact stashing, ISO cleanup, shard/only parsing, WAN probe
// retries, pidfile scanning and JSONL event parsing are all testable
// without KVM.
package qespec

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

func TestStashProvisionArtifacts(t *testing.T) {
	work := t.TempDir()
	dest := filepath.Join(t.TempDir(), "artifacts", "case-1")

	// Diagnostic files at various depths + noise that must NOT copy.
	for _, rel := range []string{
		"vm/serial.log",
		"vm/events.jsonl",
		"vm/vm.events.jsonl", // VM-level journal (<vm>.events.jsonl)
		"state.json",
		"vm/disk.qcow2", // bulk — never stashed
		"vm/conf.iso",   // media — never stashed
		"notes.txt",     // unrelated — never stashed
	} {
		p := filepath.Join(work, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("payload-"+rel), 0o600)
	}

	got := stashProvisionArtifacts(work, dest, true)
	if got != 4 {
		t.Fatalf("stashed %d files, want 4", got)
	}
	for _, rel := range []string{
		"vm/serial.log", "vm/events.jsonl", "vm/vm.events.jsonl", "state.json",
	} {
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
	if len(extras) != 4 {
		t.Fatalf("unexpected files stashed: %v", extras)
	}
}

func TestWriteArtifactManifest(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "artifacts", "case-x")
	os.MkdirAll(filepath.Join(dest, "vm"), 0o755)
	os.WriteFile(filepath.Join(dest, "vm", "serial.log"),
		[]byte("boot log"), 0o600)
	os.WriteFile(filepath.Join(dest, "vm", "events.jsonl"), []byte(
		`{"seq":1,"event":"step.started","data":{"step":"prepare"}}`+"\n"+
			`{"seq":2,"event":"step.failed","data":{"step":"await-install"}}`+"\n"),
		0o600)
	os.WriteFile(filepath.Join(dest, "state.json"), []byte("{}"), 0o600)

	writeArtifactManifest(dest, "TestProvisionRunE2E/alpine", "quickprovision/9.9.9")

	b, err := os.ReadFile(filepath.Join(dest, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m artifactManifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("manifest not JSON: %v", err)
	}
	if m.Case != "TestProvisionRunE2E/alpine" {
		t.Fatalf("case %q", m.Case)
	}
	if m.ToolVersion != "quickprovision/9.9.9" {
		t.Fatalf("version %q", m.ToolVersion)
	}
	if m.CollectedAt == "" {
		t.Fatal("missing collected_at")
	}
	// Phase derives from the journal: last step.failed wins.
	if m.Phase != "await-install" {
		t.Fatalf("phase %q", m.Phase)
	}
	if len(m.Files) != 3 {
		t.Fatalf("manifest lists %d files, want 3 (self excluded)", len(m.Files))
	}
	// Every entry carries a verifiable digest of the stashed bytes.
	for _, f := range m.Files {
		raw, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(f.Path)))
		if err != nil {
			t.Fatalf("manifest path %s unreadable: %v", f.Path, err)
		}
		if f.Bytes != int64(len(raw)) ||
			f.SHA256 != fmt.Sprintf("%x", sha256.Sum256(raw)) {
			t.Fatalf("%s digest/size mismatch", f.Path)
		}
	}
}

func TestArtifactPhase(t *testing.T) {
	// No journal → empty phase, not a guess.
	if got := artifactPhase(t.TempDir()); got != "" {
		t.Fatalf("journal-less phase %q", got)
	}
	// Last step.failed wins over earlier starts/completions.
	dest := t.TempDir()
	os.MkdirAll(filepath.Join(dest, "vm"), 0o755)
	os.WriteFile(filepath.Join(dest, "vm", "events.jsonl"), []byte(
		`{"seq":1,"event":"step.started","data":{"step":"resolve"}}`+"\n"+
			`{"seq":2,"event":"step.completed","data":{"step":"resolve"}}`+"\n"+
			`{"seq":3,"event":"step.started","data":{"step":"await-install"}}`+"\n"+
			`{"seq":4,"event":"step.failed","data":{"step":"await-install"}}`+"\n"),
		0o600)
	if got := artifactPhase(dest); got != "await-install" {
		t.Fatalf("phase %q", got)
	}
	// Journal that never failed → last started step is the best hint.
	dest2 := t.TempDir()
	os.WriteFile(filepath.Join(dest2, "events.jsonl"), []byte(
		`{"seq":1,"event":"step.started","data":{"step":"seal"}}`+"\n"),
		0o600)
	if got := artifactPhase(dest2); got != "seal" {
		t.Fatalf("started-only phase %q", got)
	}
}

func TestStashProvisionArtifactsEmpty(t *testing.T) {
	if got := stashProvisionArtifacts(t.TempDir(), filepath.Join(t.TempDir(), "d"), true); got != 0 {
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

func TestProvisionResumableVMDir(t *testing.T) {
	work := t.TempDir()
	if got := provisionResumableVMDir(work); got != "" {
		t.Fatalf("empty work: got %q", got)
	}
	// <work>/<vm>/.quickprovision/<run>/state.json → vm dir is the
	// .quickprovision parent, not the run dir nor work itself.
	state := filepath.Join(work, "openbsd-8.0", ".quickprovision",
		"20261227-131502-x", "state.json")
	os.MkdirAll(filepath.Dir(state), 0o755)
	os.WriteFile(state, []byte("{}"), 0o600)
	want := filepath.Join(work, "openbsd-8.0")
	if got := provisionResumableVMDir(work); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestProvisionResumableVMDirNewest(t *testing.T) {
	work := t.TempDir()
	// Two vms with state — the newer mtime must win (the first run's
	// state is stale evidence once a second vm appears).
	for _, vm := range []string{"alpha-1.0", "beta-2.0"} {
		state := filepath.Join(work, vm, ".quickprovision", "run-1", "state.json")
		os.MkdirAll(filepath.Dir(state), 0o755)
		os.WriteFile(state, []byte("{}"), 0o600)
	}
	old := filepath.Join(work, "alpha-1.0", ".quickprovision", "run-1", "state.json")
	past := time.Now().Add(-time.Hour)
	os.Chtimes(old, past, past)
	if got := provisionResumableVMDir(work); got != filepath.Join(work, "beta-2.0") {
		t.Fatalf("newest state not picked: %q", got)
	}
}
