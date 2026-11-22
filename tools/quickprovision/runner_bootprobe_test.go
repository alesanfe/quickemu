package main

// runner_bootprobe_test.go — the post-launch boot probe for
// launch-ended providers (visual hand-over, self-completing
// appliance images): dead qemu fails the run, live qemu records
// boot-evidence.json, QP_BOOT_PROBE=0 opts out for hermetic tests.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func probeCtx(t *testing.T) *runCtx {
	t.Helper()
	vmDir := t.TempDir()
	artDir := filepath.Join(vmDir, "artifacts")
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return &runCtx{
		vmDir:  vmDir,
		vmName: "vm",
		artDir: artDir,
		e:      newEmitter("r", "vm", vmDir, artDir, true),
	}
}

func livePID(t *testing.T) (int, func()) {
	t.Helper()
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	return c.Process.Pid, func() {
		_ = c.Process.Kill()
		_ = c.Wait()
	}
}

func TestBootProbeDeadQemuFails(t *testing.T) {
	t.Setenv("QP_BOOT_PROBE_SEC", "0")
	r := probeCtx(t)
	r.qemuPID.Store(int64(deadPID(t)))
	err := r.bootProbe(context.Background())
	if err == nil || !strings.Contains(err.Error(), "did not boot") {
		t.Fatalf("dead qemu: err=%v", err)
	}
	b, rerr := os.ReadFile(filepath.Join(r.artDir, "boot-evidence.json"))
	if rerr != nil {
		t.Fatalf("boot-evidence.json missing: %v", rerr)
	}
	if !strings.Contains(string(b), `"qemuAlive": false`) {
		t.Fatalf("evidence lacks qemuAlive=false: %s", b)
	}
}

func TestBootProbeLiveQemuRecordsEvidence(t *testing.T) {
	t.Setenv("QP_BOOT_PROBE_SEC", "0")
	r := probeCtx(t)
	pid, cleanup := livePID(t)
	defer cleanup()
	r.qemuPID.Store(int64(pid))
	if err := r.bootProbe(context.Background()); err != nil {
		t.Fatalf("live qemu: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(r.artDir, "boot-evidence.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"qemuAlive": true`) {
		t.Fatalf("evidence lacks qemuAlive=true: %s", b)
	}
	if !strings.Contains(string(b), `"serialBytes": 0`) {
		t.Fatalf("evidence lacks serialBytes: %s", b)
	}
}

func TestBootProbeOptOut(t *testing.T) {
	t.Setenv("QP_BOOT_PROBE", "0")
	t.Setenv("QP_BOOT_PROBE_SEC", "0")
	r := probeCtx(t)
	r.qemuPID.Store(int64(deadPID(t)))
	if err := r.bootProbe(context.Background()); err != nil {
		t.Fatalf("opt-out should skip probe: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.artDir, "boot-evidence.json")); !os.IsNotExist(err) {
		t.Fatal("opt-out wrote boot-evidence.json")
	}
}

func TestBootProbeEarlyExitOnDeath(t *testing.T) {
	// No QP_BOOT_PROBE_SEC override: default is 60s, but a qemu that
	// dies at t=0 must fail fast — bound the test at 20s.
	r := probeCtx(t)
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	pid := c.Process.Pid
	r.qemuPID.Store(int64(pid))
	done := make(chan error, 1)
	go func() { done <- r.bootProbe(context.Background()) }()
	time.Sleep(500 * time.Millisecond)
	_ = c.Process.Kill()
	_ = c.Wait()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "did not boot") {
			t.Fatalf("early death: err=%v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("probe did not fail fast on qemu death")
	}
}

func TestLaunchEnded(t *testing.T) {
	cases := []struct {
		name string
		prov provider
		want bool
	}{
		{"visual", &visualProvider{}, true},
		{"appliance-image", &applianceImage{}, true},
		{"fake-pipe", fakePipeProvider{}, false},
	}
	for _, c := range cases {
		if got := launchEnded(c.prov); got != c.want {
			t.Errorf("%s: launchEnded=%v want %v", c.name, got, c.want)
		}
	}
}
