package main

// runner_visual_e2e_test.go — real-QEMU evidence: launches a
// headless qemu-system with a live HMP monitor and runs
// visualEvidence against its actual VGA framebuffer (SeaBIOS
// renders boot text even with no disk). Validates the whole chain
// — greeting, sendkey, screendump PPM decode, verdicts, artifact —
// against the monitor protocol QEMU really speaks.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

func TestVisualEvidenceRealQEMU(t *testing.T) {
	qemu, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		t.Skip("qemu-system-x86_64 not installed")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, qelib.SockSubdir), 0o755); err != nil {
		t.Fatal(err)
	}
	mon := filepath.Join(dir, qelib.SockSubdir, qelib.SockMonitor)
	pid := filepath.Join(dir, "pid")
	cmd := exec.Command(qemu,
		"-display", "none", "-vga", "std", "-m", "128",
		"-monitor", "unix:"+mon+",server,nowait",
		"-daemonize", "-pidfile", pid)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("qemu launch: %v %s", err, out)
	}
	t.Cleanup(func() {
		if b, err := os.ReadFile(pid); err == nil {
			if p, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				_ = syscall.Kill(p, syscall.SIGKILL)
			}
		}
	})
	// SeaBIOS needs a beat to paint the boot screen.
	deadline := time.Now().Add(10 * time.Second)
	for !fileIsSocket(mon) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(2 * time.Second)

	var p Profile
	p.Provision.VisualCheck = true
	r := &runCtx{
		artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p,
	}
	ev := map[string]any{"envChecks": map[string]any{"fail": 0}}
	r.visualEvidence(ev)
	v, ok := ev["visual"].(map[string]any)
	if !ok {
		t.Fatalf("visual block missing: %v", ev)
	}
	if v["captured"] != true {
		t.Fatalf("real monitor gave no frame: %v", v)
	}
	if _, err := os.Stat(filepath.Join(dir, "screen-final.ppm")); err != nil {
		t.Fatal("artifact missing")
	}
	// A booted SeaBIOS screen: text rows on mostly-black — every
	// hard verdict must pass.
	for id, rc := range v["checks"].(map[string]int) {
		if id != "screen-content" && rc != 0 {
			t.Fatalf("SeaBIOS frame %s=%d, want pass: %v", id, rc, v)
		}
	}
}

func fileIsSocket(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode()&os.ModeSocket != 0
}
