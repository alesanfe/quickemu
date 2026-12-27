package main

// The janitor is the last line of defense against orphaned guests:
// a runner killed mid-run (SIGKILL, OOM) used to leave QEMU alive and
// state.json frozen at "running" forever. These tests exercise the
// reap + condemn path directly against a real paused QEMU — the
// pidfile contract is all the janitor consumes.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// realQemu spawns a genuine paused qemu-system — the janitor's
// /proc cmdline check, its SIGTERM→SIGKILL escalation and the
// zombie accounting below all run against the real thing.
func realQemu(t *testing.T) *exec.Cmd {
	t.Helper()
	return realQEMUProc(t)
}

func janitorFixture(t *testing.T, status string) (runDir, work string) {
	t.Helper()
	work = t.TempDir()
	runDir = filepath.Join(work, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	st, _ := json.Marshal(map[string]any{"status": status, "WorkerPID": 1})
	if err := os.WriteFile(filepath.Join(runDir, "state.json"), st, 0o600); err != nil {
		t.Fatal(err)
	}
	return runDir, work
}

// pinGeneration rewrites the fixture state.json with the qemu
// generation (pid + /proc starttime) the runner would have recorded —
// the janitor refuses to reap anything it cannot pin to the dead
// run's own generation, so a fixture without the pin tests nothing.
func pinGeneration(t *testing.T, runDir string, pid int) {
	t.Helper()
	st, _ := json.Marshal(map[string]any{
		"status": "running", "WorkerPID": 1,
		"vmPid": pid, "vmStart": qemuStartTime(pid),
	})
	if err := os.WriteFile(filepath.Join(runDir, "state.json"), st, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestJanitorReapsOrphanedRun(t *testing.T) {
	runDir, work := janitorFixture(t, "running")
	vm := realQemu(t)
	pinGeneration(t, runDir, vm.Process.Pid)
	pidFile := filepath.Join(work, "orphan.pid")
	if err := os.WriteFile(pidFile,
		[]byte(strconv.Itoa(vm.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	rc := janitorMain([]string{"--rundir", runDir, "--workdir", work, "--watch", "1"})
	if rc != 0 {
		t.Fatalf("janitorMain rc=%d", rc)
	}
	// state.json must be closed honestly.
	b, _ := os.ReadFile(filepath.Join(runDir, "state.json"))
	var st map[string]any
	if json.Unmarshal(b, &st) != nil || st["status"] != "failed" {
		t.Fatalf("state not marked failed: %s", b)
	}
	// A run.failed event must exist for the step contract.
	ev, err := os.ReadFile(filepath.Join(runDir, "events.jsonl"))
	if err != nil || len(ev) == 0 {
		t.Fatalf("no run.failed event written")
	}
	// The real qemu must be gone (TERM then KILL inside the janitor).
	// An un-Wait()ed child lingers as a zombie — signal(0) answers a
	// zombie, so read the procfs state instead.
	time.Sleep(300 * time.Millisecond)
	pstat, err := os.ReadFile("/proc/" + strconv.Itoa(vm.Process.Pid) + "/stat")
	if err == nil && !strings.Contains(string(pstat), ") Z ") {
		t.Fatal("orphaned qemu still alive")
	}
}

func TestJanitorLeavesFinishedRunAlone(t *testing.T) {
	runDir, work := janitorFixture(t, "completed")
	vm := realQemu(t)
	pidFile := filepath.Join(work, "done.pid")
	if err := os.WriteFile(pidFile,
		[]byte(strconv.Itoa(vm.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := janitorMain([]string{"--rundir", runDir, "--workdir", work, "--watch", "1"}); rc != 0 {
		t.Fatalf("janitorMain rc=%d", rc)
	}
	if err := vm.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal("janitor killed a VM belonging to a finished run")
	}
}

func TestJanitorIgnoresPidReuse(t *testing.T) {
	runDir, work := janitorFixture(t, "running")
	// A pidfile pointing at an innocent process — cmdline check must
	// refuse to kill it even though the run is condemned. The
	// generation pin matches so ONLY the cmdline defense stands
	// between the janitor and the innocent process.
	innocent := exec.Command("sleep", "60")
	if err := innocent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { innocent.Process.Kill(); innocent.Wait() })
	pinGeneration(t, runDir, innocent.Process.Pid)
	if err := os.WriteFile(filepath.Join(work, "stale.pid"),
		[]byte(strconv.Itoa(innocent.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	janitorMain([]string{"--rundir", runDir, "--workdir", work, "--watch", "1"})
	if err := innocent.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal("janitor killed a pid-reused innocent process")
	}
}

// deepin v4/v5 regression: the dying run's pidfile was rewritten by
// the overlapping retry before the reaper fired — the pid it names
// belongs to the NEW run's qemu. The generation pin must protect it:
// pid mismatch (or same number, different starttime) means hands off.
func TestJanitorSparesNewerGeneration(t *testing.T) {
	runDir, work := janitorFixture(t, "running")
	vm := realQemu(t)
	pinGeneration(t, runDir, vm.Process.Pid)
	// Two pidfiles: one names the dead run's own qemu (the pinned
	// generation — must be reaped), the other names the overlapping
	// retry's qemu (different generation — must be spared).
	other := realQemu(t)
	if err := os.WriteFile(filepath.Join(work, "vm.pid"),
		[]byte(strconv.Itoa(vm.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "retry.pid"),
		[]byte(strconv.Itoa(other.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	rc := janitorMain([]string{"--rundir", runDir, "--workdir", work, "--watch", "1"})
	if rc != 0 {
		t.Fatalf("janitorMain rc=%d", rc)
	}
	if err := other.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal("janitor reaped the overlapping retry's qemu")
	}
	// The pinned generation's own qemu must be gone, though — the
	// reap still covers the dead run's actual guest.
	time.Sleep(300 * time.Millisecond)
	pstat, err := os.ReadFile("/proc/" + strconv.Itoa(vm.Process.Pid) + "/stat")
	if err == nil && !strings.Contains(string(pstat), ") Z ") {
		t.Fatal("the dead run's own qemu was not reaped")
	}
}

// A failed run retried inside the stale janitor's poll+grace window
// rewrites state.json as "running" under the NEW worker's pid. The
// old watchdog must recognise the re-ownership and bow out — before
// the guard it read that state as its own dead worker's and reaped
// the retry's install QEMU seconds into a multi-hour install.
func TestJanitorBowsOutWhenRunReowned(t *testing.T) {
	work := t.TempDir()
	runDir := filepath.Join(work, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// state.json names a live worker that is NOT the pid this
	// janitor watches — the retry's runner. Use this test's own
	// pid: guaranteed alive, guaranteed != the watched pid 1.
	st, _ := json.Marshal(map[string]any{
		"status": "running", "workerPid": os.Getpid()})
	if err := os.WriteFile(filepath.Join(runDir, "state.json"), st, 0o600); err != nil {
		t.Fatal(err)
	}
	vm := realQemu(t)
	if err := os.WriteFile(filepath.Join(work, "retry.pid"),
		[]byte(strconv.Itoa(vm.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := janitorMain([]string{"--rundir", runDir, "--workdir", work, "--watch", "1"}); rc != 0 {
		t.Fatalf("janitorMain rc=%d", rc)
	}
	// signal(0) answers zombies, so prove liveness through procfs —
	// a reaped child of this test would linger as a zombie.
	time.Sleep(300 * time.Millisecond)
	pstat, err := os.ReadFile("/proc/" + strconv.Itoa(vm.Process.Pid) + "/stat")
	if err != nil || strings.Contains(string(pstat), ") Z ") {
		t.Fatal("stale janitor reaped the retry's VM")
	}
	// The run must not be condemned either — the new worker owns it.
	b, _ := os.ReadFile(filepath.Join(runDir, "state.json"))
	var after map[string]any
	if json.Unmarshal(b, &after) != nil || after["status"] != "running" {
		t.Fatalf("re-owned run was condemned: %s", b)
	}
}
