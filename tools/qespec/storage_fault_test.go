package qespec

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// ---- spec/resilience/storage_faults_spec.sh ----
//
// Storage-fault matrix (QEM-026): what the CLI promises when the VM
// dir or conf is damaged. The observed contract is graceful
// degradation — reads report state=stopped with a valid v1 envelope,
// never a panic, hang or malformed payload. These tests pin exactly
// that so a refactor cannot turn a corrupt conf into a crash.

// statusState runs --status --format json and returns (success, state).
// Lock refusals legitimately carry data:null — navigate safely.
func statusState(t *testing.T, conf string) (bool, string) {
	t.Helper()
	r := Run(t, "quickemu", nil, "--vm", conf, "--status", "--format", "json")
	env := r.Envelope(t) // fails on non-envelope output — the real assertion
	ok, _ := env["success"].(bool)
	var state string
	if d, isMap := env["data"].(map[string]any); isMap {
		state, _ = d["state"].(string)
	}
	return ok, state
}

// A conf of pure garbage must not crash the status path: the parser
// is lenient (unknown lines drop), the VM reports stopped and the
// envelope stays valid. inspect-conf exposes the detectable signal —
// zero parsed entries.
func TestCorruptConfDegradesToStopped(t *testing.T) {
	d := t.TempDir()
	conf := Write(t, d, "vm.conf", "\x00\x01\x02garbage===not-a-conf")
	ok, state := statusState(t, conf)
	if !ok || state != "stopped" {
		t.Fatalf("corrupt conf: success=%v state=%q, want true/stopped", ok, state)
	}
	r := Run(t, "quickemu", nil, "--vm", conf, "--inspect-conf", "--format", "json")
	env := r.Envelope(t)
	entries, _ := env["data"].(map[string]any)["entries"].(map[string]any)
	if len(entries) != 0 {
		t.Fatalf("garbage conf parsed %d entries, want 0", len(entries))
	}
}

// A conf whose disk image does not exist yet still reports a coherent
// stopped state and a well-formed delete plan — missing media is a
// normal pre-download state, not an error.
func TestMissingDiskImageDegrades(t *testing.T) {
	d := t.TempDir()
	conf := VMConf(t, d, "")
	// VMConf references disk.qcow2/iso which were never created.
	ok, state := statusState(t, conf)
	if !ok || state != "stopped" {
		t.Fatalf("missing disk: success=%v state=%q", ok, state)
	}
	r := Run(t, "quickemu", nil, "--vm", conf, "--delete-plan", "--format", "json")
	env := r.Envelope(t)
	if env["success"] != true {
		t.Fatalf("delete-plan on missing disk failed: %v", env["errors"])
	}
}

// --vm pointing at a directory (not a conf file) must still produce a
// valid envelope — the name falls back to the basename and the VM
// reports stopped.
func TestConfPathIsDirectoryDegrades(t *testing.T) {
	d := t.TempDir()
	if err := os.MkdirAll(filepath.Join(d, "confdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	ok, state := statusState(t, filepath.Join(d, "confdir"))
	if !ok || state != "stopped" {
		t.Fatalf("dir-as-conf: success=%v state=%q", ok, state)
	}
}

// A VM dir containing only an AGED vm.lock directory (a crash
// remnant from a killed acquirer — no pid/owner records) must be
// reclaimed: status succeeds instead of wedging forever. The fresh
// case is the in-progress acquisition window, covered by the live
// foreign-lock test.
func TestAgedEmptyLockDirReclaims(t *testing.T) {
	d := t.TempDir()
	conf := VMConf(t, d, "")
	lock := filepath.Join(d, "vm.lock")
	if err := os.MkdirAll(lock, 0o755); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-10 * time.Second)
	if err := os.Chtimes(lock, past, past); err != nil {
		t.Fatal(err)
	}
	ok, state := statusState(t, conf)
	if !ok || state != "stopped" {
		t.Fatalf("aged empty lock dir: success=%v state=%q", ok, state)
	}
}
