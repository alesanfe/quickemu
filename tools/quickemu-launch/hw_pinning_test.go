package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

// cpuNamedProc spawns a process whose main thread comm starts with
// "CPU" so applyCPUPinning's /proc scan finds a pinnable vCPU thread.
// The while-loop keeps the shell alive (no exec-away) for the test's
// duration; Kill reaps it.
func cpuNamedProc(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sh", "-c",
		`echo "CPU 0/KVM" > /proc/self/comm; while :; do sleep 1; done`)
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn helper: %v", err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	// Wait until the helper has actually renamed its comm — Start
	// returns before sh runs the echo, and applyCPUPinning scans
	// /proc/<pid>/task/*/comm for a "CPU" prefix.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", cmd.Process.Pid)); err == nil &&
			strings.HasPrefix(string(b), "CPU") {
			return cmd.Process.Pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("helper comm never became CPU-prefixed")
	return 0
}

// capturePinningStdout redirects os.Stdout for the duration of fn and
// returns what was printed — applyCPUPinning reports via fmt.Printf.
func capturePinningStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	w.Close()
	os.Stdout = old
	b, _ := io.ReadAll(r)
	return string(b)
}

// applyCPUPinning must not claim success when taskset fails — a silent
// pinning loss leaves the guest unpinned while the log says otherwise.
func TestApplyCPUPinningTasksetFailure(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("taskset/pinning is Linux-only")
	}
	pid := cpuNamedProc(t)

	stub := func(name string, fail bool) {
		old := execCommandContext
		bin := "true"
		if fail {
			bin = "false"
		}
		execCommandContext = func(_ context.Context, n string, a ...string) *exec.Cmd {
			return exec.Command(bin)
		}
		t.Cleanup(func() { execCommandContext = old })
	}

	conf := Conf{"cpu_pinning": "0", "_threads": "1"}

	// Failure path: taskset exits nonzero → WARNING, never the
	// "Bind guest cores" success line.
	stub("taskset", true)
	out := capturePinningStdout(t, func() { applyCPUPinning(pid, conf) })
	if !strings.Contains(out, "WARNING") || strings.Contains(out, "Bind guest cores") {
		t.Fatalf("taskset failure must warn, not claim success; got %q", out)
	}

	// Success path: taskset exits zero → the normal bind line.
	stub("taskset", false)
	out = capturePinningStdout(t, func() { applyCPUPinning(pid, conf) })
	if !strings.Contains(out, "CPU Pinning: Bind guest cores") {
		t.Fatalf("taskset success should print bind line; got %q", out)
	}
}
