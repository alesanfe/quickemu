package main

// real_qemu_test.go — fixtures backed by a REAL qemu-system-x86_64
// process instead of renamed sleepers or scripted protocol sockets.
// A guest frozen at power-on (-S, -nodefaults) still gives the
// host-side checks everything they consume — a genuine qemu cmdline
// and pid for proc checks, a real QMP monitor for negotiate and
// blockstats, and a real virtserialport channel for guest-ping —
// at near-zero CPU. Helpers self-skip when qemu-system-x86_64 is
// absent, matching the qemu-img convention elsewhere in the suite.

import (
	"bufio"
	"fmt"
	"net"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

// spawnPausedQEMU launches qemu-system-x86_64 frozen at reset plus
// the caller's extra args (-qmp, -chardev/-device, -drive, …). The
// returned Cmd's .Process.Pid is a real qemu pid — suitable for
// pidfiles and qemuPID where a renamed sleeper used to stand in.
// Cleanup kills the process.
func spawnPausedQEMU(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	qemu, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		t.Skip("qemu-system-x86_64 not installed")
	}
	base := []string{
		"-S", "-accel", "tcg", "-m", "64",
		"-display", "none", "-nodefaults", "-no-user-config",
		"-nic", "none",
	}
	cmd := exec.Command(qemu, append(base, args...)...)
	if err := cmd.Start(); err != nil {
		t.Skipf("qemu-system start: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	// A bad arg kills QEMU at exec — require the process to survive
	// a settle window so no caller reads a dead pid as a live guest.
	deadline := time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !pidAlive(cmd.Process.Pid) {
			t.Fatalf("qemu exited during startup (extra args: %v)", args)
		}
		time.Sleep(25 * time.Millisecond)
	}
	return cmd
}

// waitForSocket polls until QEMU's freshly bound unix socket path
// exists — server sockets appear asynchronously after Start.
func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fileIsSocket(path) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("socket %s never appeared", path)
}

// qmpCommand runs one QMP command over a fresh connection —
// greeting → qmp_capabilities → cmd — and fails the test if any
// reply carries an "error" member. Returns cmd's raw reply line.
func qmpCommand(t *testing.T, sock, cmd string) string {
	t.Helper()
	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		t.Fatalf("qmp dial %s: %v", sock, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	rd := bufio.NewReader(conn)
	if _, err := rd.ReadString('\n'); err != nil {
		t.Fatalf("qmp greeting: %v", err)
	}
	var last string
	for _, c := range []string{`{"execute":"qmp_capabilities"}`, cmd} {
		if _, err := fmt.Fprintf(conn, "%s\n", c); err != nil {
			t.Fatalf("qmp write: %v", err)
		}
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("qmp read: %v", err)
		}
		if strings.Contains(line, `"error"`) {
			t.Fatalf("qmp %s refused: %s", cmd, strings.TrimSpace(line))
		}
		last = line
	}
	return last
}

// realQEMUProc is spawnPausedQEMU gated to linux for tests whose
// assertions read procfs directly.
func realQEMUProc(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("procfs cmdline check is linux-only")
	}
	return spawnPausedQEMU(t, args...)
}
