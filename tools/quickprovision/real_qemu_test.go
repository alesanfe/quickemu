package main

// real_qemu_test.go — fixtures backed by a REAL qemu-system-x86_64
// process instead of renamed sleepers or scripted protocol sockets.
// A guest frozen at power-on (-S, -nodefaults) still gives the
// host-side checks everything they consume — a genuine qemu cmdline
// and pid for proc checks, a real QMP monitor for negotiate and
// blockstats, a real HMP monitor for screendump/sendkey, and a real
// virtserialport channel — at near-zero CPU. Helpers self-skip when
// qemu-system-x86_64 is absent, matching the qemu-img convention.
//
// What stays scripted, and why it cannot be real on the host:
//   - guest shell/sshd handlers: real SSH transport already; the
//     command responses need a booted guest — e2e tier.
//   - QEMU ≥10 dropped the guest-* QMP proxies — production now
//     falls back to the direct agent socket, and the ping-ok test
//     runs against a real qemu-ga (startRealQGA in
//     guest_ssh_paths_test.go).
//   - fakeTool/fakeQuickemu*: sibling-binary stubs for arg
//     construction and injected failures — real siblings download
//     multi-GB media or spawn real guests — e2e tier.
//     (quickemu-ops is NOT stubbed: its journal is a cheap file
//     store, so flow tests drive the genuine binary — see realOps.)
//   - sleepers as foreign processes: pid-reuse/ownership checks
//     REQUIRE a process that is not qemu — that is their point.
//   - httptest servers: already real HTTP at the transport level;
//     the canned payload stands in for remote mirrors — e2e tier.

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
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

// spawnMonitorQEMU launches a paused guest with a REAL HMP monitor on
// sockPath — the job a scripted unix-socket fake used to do, done by
// QEMU itself: genuine "QEMU x.y monitor" greeting, readline echo,
// sendkey acceptance and a screendump of the real paused VGA
// framebuffer (640x480 BIOS surface, -vga std added because
// -nodefaults strips the display device).
func spawnMonitorQEMU(t *testing.T, sockPath string) *exec.Cmd {
	t.Helper()
	return spawnPausedQEMU(t, "-vga", "std",
		"-monitor", "unix:"+sockPath+",server,nowait")
}

// startVGAGuest boots a REAL guest that paints its own screen:
// testdata/vga-mbr.bin is a 512-byte boot sector (source vga-mbr.s,
// regenerated with `as --32` + `ld --oformat=binary`) that clears VGA
// text memory, prints a banner, then idles on hlt — near-zero host
// CPU even under TCG. The mode byte patched at image offset 380 picks
// the behavior: 0 static, 1 animate (hex counter on the last row,
// redrawn on every PIT wake), 2 shell (animate + one "QE-OUT line NN"
// row per consumed keystroke). Keystrokes arrive through the REAL
// monitor's sendkey → PS/2 → BIOS → int 16h path, and screendumps
// capture the genuine VGA framebuffer — no canned frames.
const (
	vgaStatic  = 0
	vgaAnimate = 1
	vgaShell   = 2
)

func startVGAGuest(t *testing.T, sockPath, banner string, mode byte) *exec.Cmd {
	t.Helper()
	qemu, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		t.Skip("qemu-system-x86_64 not installed")
	}
	img, err := os.ReadFile("testdata/vga-mbr.bin")
	if err != nil {
		t.Fatalf("vga-mbr.bin: %v", err)
	}
	if len(img) != 512 {
		t.Fatalf("vga-mbr.bin is %d bytes, want 512", len(img))
	}
	img[380] = mode
	b := []byte(banner)
	if len(b) > 60 {
		b = b[:60]
	}
	for i := 448; i < 510; i++ {
		img[i] = 0
	}
	copy(img[448:], b)
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	disk := sockPath + ".img"
	if err := os.WriteFile(disk, img, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(qemu,
		"-accel", "tcg", "-m", "64",
		"-display", "none", "-nodefaults", "-no-user-config",
		"-nic", "none", "-vga", "std",
		"-monitor", "unix:"+sockPath+",server,nowait",
		"-drive", "file="+disk+",format=raw")
	if err := cmd.Start(); err != nil {
		t.Skipf("qemu-system start: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	waitForSocket(t, sockPath)
	// Give the guest a few PIT ticks to reach the draw loop.
	time.Sleep(300 * time.Millisecond)
	return cmd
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
