package qespec

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// ---- spec/resilience/fault_injection_spec.sh ----
//
// The .part/ENOSPC download contract lives in tools/quickget-vm
// (fetch_resilience_test.go) where the staging code is directly
// reachable; what remains here is the VM-lock contract exercised
// through the real binary — the surface operators actually hit.

// plantVMLock writes <dir>/vm.lock with the owner records a foreign
// acquirer would leave: bare "pid" for legacy readers and the
// fingerprinted "owner" record ("pid start-time op" — "-" skips the
// fingerprint check, live-pid alone decides).
func plantVMLock(t *testing.T, dir string, pid int, owner string) {
	t.Helper()
	lock := filepath.Join(dir, "vm.lock")
	if err := os.MkdirAll(lock, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lock, "pid"),
		[]byte(fmt.Sprint(pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	if owner != "" {
		if err := os.WriteFile(filepath.Join(lock, "owner"),
			[]byte(owner), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// startSleeper spawns a guaranteed-live foreign process for lock
// ownership; killed at test end.
func startSleeper(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "300")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn sleeper: %v", err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	return cmd.Process.Pid
}

// statusEnvelope runs --status --format json and returns the decoded
// v1 envelope (Envelope() fails the test on non-envelope output).
func statusEnvelope(t *testing.T, conf string) map[string]any {
	t.Helper()
	r := Run(t, "quickemu", nil, "--vm", conf, "--status", "--format", "json")
	return r.Envelope(t)
}

// TestLiveForeignLockBlocksStatus: an exclusive lock held by a live
// foreign pid must surface as a typed lock failure — never a hang,
// never a silent pass. Once the owner dies the same command must
// succeed (stale reclaim), proving recovery end-to-end.
func TestLiveForeignLockBlocksStatus(t *testing.T) {
	d := t.TempDir()
	conf := VMConf(t, d, "")
	pid := startSleeper(t)
	plantVMLock(t, d, pid, fmt.Sprintf("%d - foreign-op", pid))

	env := statusEnvelope(t, conf)
	if env["success"] == true {
		t.Fatalf("status succeeded under a live foreign lock: %v", env)
	}
	// The failure must be the typed lock refusal, not a generic error.
	found := false
	for _, e := range env["errors"].([]any) {
		if m, ok := e.(map[string]any); ok {
			code, _ := m["code"].(string)
			if code == "VM_LOCKED" || code == "LOCK_BUSY" ||
				code == "VM_LOCK" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("expected a lock-typed error, got %v", env["errors"])
	}

	// Owner exits → the lock is stale → status recovers.
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill sleeper: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		env = statusEnvelope(t, conf)
		if env["success"] == true {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status never recovered after owner death: %v", env)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// TestReusedPidFingerprintReclaims: a lock whose owner record names a
// LIVE pid but a start-time that cannot match (pid recycling) must be
// reclaimed — liveness alone is not proof of ownership.
func TestReusedPidFingerprintReclaims(t *testing.T) {
	d := t.TempDir()
	conf := VMConf(t, d, "")
	pid := startSleeper(t)
	// "1" jiffy is never a real process start-time on a booted host —
	// the fingerprint mismatch marks the record stale despite the
	// live pid.
	plantVMLock(t, d, pid, fmt.Sprintf("%d 1 recycled-op", pid))
	env := statusEnvelope(t, conf)
	if env["success"] != true {
		t.Fatalf("fingerprint-mismatched lock must be reclaimed: %v", env)
	}
}

// TestCorruptOwnerRecordAgedLockReclaims: a truncated/garbage owner
// file on an AGED lock is a crash remnant — reclaimed deterministically
// (the fresh-lock creation window is covered by unit tests in
// tools/quickemu-cli/lock_adv_test.go).
func TestCorruptOwnerRecordAgedLockReclaims(t *testing.T) {
	d := t.TempDir()
	conf := VMConf(t, d, "")
	lock := filepath.Join(d, "vm.lock")
	if err := os.MkdirAll(lock, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lock, "pid"),
		[]byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lock, "owner"),
		[]byte("\x00\x01 truncated-record"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Backdate past the creation window so reclaim is deterministic.
	past := time.Now().Add(-10 * time.Second)
	if err := os.Chtimes(lock, past, past); err != nil {
		t.Fatal(err)
	}
	env := statusEnvelope(t, conf)
	if env["success"] != true {
		t.Fatalf("aged corrupt lock must be reclaimed: %v", env)
	}
}
