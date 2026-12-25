package main

// runner_envchecks_e2e_test.go — REAL guest battery: boots a
// flatcar-class ISO kernel+initrd under QEMU (TCG is fine, just
// slow) with console=ttyS0 + autologin, taps the serial socket
// exactly like the runner does, and drives the FULL envChecks
// plan through serialEnvExec → parseProbeOut. This is the check
// matrix executed by a real guest shell, not syntax conformance.
//
// Gated: needs QP_E2E_ISO (ISO with /flatcar/{vmlinuz,cpio.gz}),
// qemu-system-x86_64 and isoinfo on PATH. Everything else skips.

import (
	"context"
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

func e2eExtract(t *testing.T, iso, member, dest string) {
	t.Helper()
	cmd := exec.Command("isoinfo", "-i", iso, "-R", "-x", member)
	out, err := cmd.Output()
	if err != nil || len(out) < 1024 {
		t.Skipf("isoinfo %s: %v (%d bytes)", member, err, len(out))
	}
	if err := os.WriteFile(dest, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEnvChecksRecordedGuest(t *testing.T) {
	path := os.Getenv("QP_E2E_SERIAL_LOG")
	if path == "" {
		t.Skip("QP_E2E_SERIAL_LOG not set")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(b)
	if i := strings.LastIndex(raw, "@@SER_42"); i >= 0 {
		raw = raw[i:]
	} else {
		t.Fatal("missing shell sentinel")
	}
	p := &Profile{}
	p.System.OS = "flatcar"
	p.Identity.Username = "core"
	r := &runCtx{p: p}
	checks, _ := r.envPlanFor()
	res := parseProbeOut(raw)
	summary := map[string]any{}
	probeIntegrity(summary, checks, res)
	if summary["complete"] != true {
		t.Fatalf("recorded guest: received=%d integrity=%+v", len(res), summary)
	}
	pass, fail, skip := 0, 0, 0
	for _, row := range res {
		switch row.RC {
		case 0:
			pass++
		case 77:
			skip++
		default:
			fail++
		}
	}
	t.Logf("recorded guest: planned=%d received=%d pass=%d fail=%d skip=%d", len(checks), len(res), pass, fail, skip)
}

func TestEnvChecksRealGuest(t *testing.T) {
	// Attach mode: QP_E2E_VMDIR points at a running VM dir whose
	// .s/serial socket is already live — skips the launch dance.
	dir := os.Getenv("QP_E2E_VMDIR")
	if dir == "" {
		iso := os.Getenv("QP_E2E_ISO")
		if iso == "" {
			t.Skip("QP_E2E_ISO/QP_E2E_VMDIR not set")
		}
		qemu, err := exec.LookPath("qemu-system-x86_64")
		if err != nil {
			t.Skip("qemu-system-x86_64 not installed")
		}
		if _, err := exec.LookPath("isoinfo"); err != nil {
			t.Skip("isoinfo not installed")
		}
		dir = t.TempDir()
		kern, initrd := filepath.Join(dir, "vmlinuz"), filepath.Join(dir, "initrd")
		e2eExtract(t, iso, "/flatcar/vmlinuz", kern)
		e2eExtract(t, iso, "/flatcar/cpio.gz", initrd)
		if err := os.MkdirAll(filepath.Join(dir, qelib.SockSubdir), 0o755); err != nil {
			t.Fatal(err)
		}
		mon := filepath.Join(dir, qelib.SockSubdir, qelib.SockMonitor)
		ser := filepath.Join(dir, qelib.SockSubdir, qelib.SockSerial)
		pid := filepath.Join(dir, "pid")
		cmd := exec.Command(qemu,
			"-m", "2048", "-display", "none", "-accel", "tcg",
			"-monitor", "unix:"+mon+",server,nowait",
			"-serial", "unix:"+ser+",server,nowait",
			"-kernel", kern, "-initrd", initrd,
			"-append", "console=ttyS0 flatcar.autologin",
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
	}
	ser := filepath.Join(dir, qelib.SockSubdir, qelib.SockSerial)

	var p Profile
	p.System.OS = "flatcar"
	p.Identity.Username = "core" // flatcar live autologin
	p.Identity.Password = ""
	tap := &serialTap{}
	e := newEmitter("e2e", "vm", dir, dir, true)
	r := &runCtx{ser: tap, artDir: dir, vmDir: dir, vmName: "vm", e: e, p: &p}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	fh, err := os.OpenFile(filepath.Join(dir, "serial.log"),
		os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	go tailSerial(ctx, ser, fh, e, tap)
	// tailSerial dials async — don't let serialEnvExec write into a
	// nil conn.
	connDeadline := time.Now().Add(30 * time.Second)
	for !tap.connected() && time.Now().Before(connDeadline) {
		time.Sleep(200 * time.Millisecond)
	}
	if !tap.connected() {
		t.Fatal("serial never connected")
	}

	checks, fam := r.envPlanFor()
	if fam == "" || len(checks) == 0 {
		t.Fatalf("empty plan for flatcar")
	}
	out, err := r.serialEnvExec(ctx, checks, 1)
	if err != nil {
		t.Fatalf("serialEnvExec: %v", err)
	}
	res := parseProbeOut(out)
	integrity := map[string]any{}
	probeIntegrity(integrity, checks, res)
	if integrity["complete"] != true {
		t.Fatalf("incomplete guest battery: %+v", integrity)
	}
	pass, fail, skip := 0, 0, 0
	var failed []string
	for _, e2 := range res {
		switch e2.RC {
		case 0:
			pass++
		case 77:
			skip++
		default:
			fail++
			failed = append(failed, e2.ID)
		}
	}
	t.Logf("real guest: %d probes, pass=%d fail=%d skip=%d failed=%v",
		len(res), pass, fail, skip, failed)
	// A real booted guest must pass the core of the battery —
	// total coverage is family-dependent, but zero passes or a
	// majority-fail means the channel or the probes are broken.
	if pass == 0 || fail > len(res)/2 {
		t.Fatalf("battery did not execute sanely: pass=%d fail=%d/%d",
			pass, fail, len(res))
	}
}
