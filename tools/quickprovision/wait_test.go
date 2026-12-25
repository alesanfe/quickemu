package main

// wait_test.go — offline tests of wait.go: free-port probing,
// pid-file liveness, SSH wait timeout/cancel and the serial tail.

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// --- wait.go ------------------------------------------------------------------

func TestFreePort(t *testing.T) {
	p, err := freePort()
	if err != nil || p <= 0 {
		t.Fatalf("port %d %v", p, err)
	}
}

func TestWaitPIDGone(t *testing.T) {
	dir := t.TempDir()
	e := newEmitter("r", "", "", "", true)
	ctx := context.Background()
	// no pidfile → immediately gone.
	if err := waitPIDGone(ctx, e, dir, "vm", time.Second); err != nil {
		t.Fatal(err)
	}
	// dead pid → gone.
	os.WriteFile(filepath.Join(dir, "vm.pid"), []byte("99999999"), 0o600)
	if err := waitPIDGone(ctx, e, dir, "vm", time.Second); err != nil {
		t.Fatal(err)
	}
	// alive pid (self) → still running → times out.
	os.WriteFile(filepath.Join(dir, "vm.pid"), []byte(fmt.Sprint(os.Getpid())), 0o600)
	if err := waitPIDGone(ctx, e, dir, "vm", 100*time.Millisecond); err == nil {
		t.Fatal("alive pid must time out")
	}
	// cancel path.
	c2, cancel := context.WithCancel(ctx)
	cancel()
	if err := waitPIDGone(c2, e, dir, "vm", time.Minute); err != context.Canceled {
		t.Fatalf("cancel %v", err)
	}
}

func TestWaitSSHTimeoutAndCancel(t *testing.T) {
	e := newEmitter("r", "", "", "", true)
	k, _ := genKeypair("")
	port, _ := freePort() // closed port — dial refused instantly
	ctx := context.Background()
	if err := waitSSH(ctx, e, port, "u", k, 50*time.Millisecond); err == nil ||
		!strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("timeout %v", err)
	}
	c2, cancel := context.WithCancel(ctx)
	cancel()
	if err := waitSSH(c2, e, port, "u", k, time.Minute); err != context.Canceled {
		t.Fatalf("cancel %v", err)
	}
}

func TestTailSerial(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "s.sock")
	log := filepath.Join(dir, "serial.log")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix sockets")
	}
	defer l.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := newEmitter("r", "", "", "", true)
	fh, err := os.OpenFile(log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { tailSerial(ctx, sock, fh, e, &serialTap{}); close(done) }()
	go func() {
		c, err := l.Accept()
		if err == nil {
			c.Write([]byte("serial-bytes"))
			c.Close()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(log); strings.Contains(string(b), "serial-bytes") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("serial bytes never logged")
}

// --- boot-stall guard ---------------------------------------------------------

// realBlockQEMU runs a paused QEMU with a real QMP socket and a 4M
// raw drive on a real virtio-blk device. query-blockstats counts
// only backend-facing I/O — block jobs and node-level qemu-io never
// reach it — so the returned trigger makes the GUEST touch the disk:
// first call resumes the vCPU (SeaBIOS reads the boot sector), later
// calls system_reset so the firmware re-reads. Genuine deltas on
// genuine counters.
func realBlockQEMU(t *testing.T) (string, func(t *testing.T)) {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "qmp.sock")
	img := filepath.Join(dir, "d.img")
	if out, err := exec.Command("qemu-img", "create", "-f", "raw",
		img, "4M").CombinedOutput(); err != nil {
		t.Skipf("qemu-img unavailable: %s %v", out, err)
	}
	spawnPausedQEMU(t,
		"-qmp", "unix:"+sock+",server=on,wait=off",
		"-drive", "if=none,id=d0,file="+img+",format=raw",
		"-device", "virtio-blk-pci,drive=d0")
	waitForSocket(t, sock)
	booted := false
	return sock, func(t *testing.T) {
		if booted {
			qmpCommand(t, sock, `{"execute":"system_reset"}`)
			return
		}
		qmpCommand(t, sock, `{"execute":"cont"}`)
		booted = true
	}
}

// waitActivityGrew polls qmpBlockActivity until the real counter
// exceeds base — SeaBIOS disk reads land on their own schedule.
func waitActivityGrew(t *testing.T, sock string, base int64) int64 {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if a := qmpBlockActivity(context.Background(), sock); a > base {
			return a
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("block activity did not grow past %d", base)
	return -1
}

func TestQmpBlockActivity(t *testing.T) {
	sock, diskIO := realBlockQEMU(t)
	base := qmpBlockActivity(context.Background(), sock)
	if base < 0 {
		t.Fatalf("baseline activity = %d, want ≥0", base)
	}
	diskIO(t)
	if grew := waitActivityGrew(t, sock, base); grew <= base {
		t.Fatalf("activity did not grow after boot reads: base=%d got=%d",
			base, grew)
	}
	if got := qmpBlockActivity(context.Background(),
		filepath.Join(t.TempDir(), "missing.sock")); got != -1 {
		t.Fatalf("missing socket activity=%d want -1", got)
	}
}

func TestBootStallGuardArming(t *testing.T) {
	t.Setenv("QE_STALL_MINUTES", "")
	ctx := context.Background()
	if g := newBootStallGuard(ctx, t.TempDir(), "vm", 3*time.Minute); g != nil {
		t.Fatal("3-minute shutdown wait must not arm the stall guard")
	}
	if g := newBootStallGuard(ctx, t.TempDir(), "vm", 30*time.Minute); g == nil {
		t.Fatal("install-scale wait must arm the stall guard")
	}
	t.Setenv("QE_STALL_MINUTES", "0")
	if g := newBootStallGuard(ctx, t.TempDir(), "vm", 30*time.Minute); g != nil {
		t.Fatal("QE_STALL_MINUTES=0 must disable the guard")
	}
}

func TestBootStallGuardFiresOnFrozenDisk(t *testing.T) {
	sock, _ := realBlockQEMU(t)
	base := qmpBlockActivity(context.Background(), sock)
	if base < 0 {
		t.Fatalf("real qmp baseline = %d", base)
	}
	e := newEmitter("r", "", "", "", true)
	g := &bootStallGuard{
		ctx:     context.Background(),
		qmpPath: sock,
		last:    base,
		lastChg: time.Now().Add(-time.Hour),
		window:  time.Minute,
	}
	if err := g.check(e); err == nil ||
		!strings.Contains(err.Error(), "no disk or cpu activity") {
		t.Fatalf("frozen disk must fail the wait, got %v", err)
	}
}

func TestBootStallGuardAliveOnCPUTicks(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("needs /proc for qemu cpu ticks")
	}
	sock, _ := realBlockQEMU(t)
	base := qmpBlockActivity(context.Background(), sock)
	if base < 0 {
		t.Fatalf("real qmp baseline = %d", base)
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "vm.pid")
	if err := os.WriteFile(pidFile,
		[]byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newEmitter("r", "", "", "", true)
	// Frozen disk + stale window, but the QEMU pid's cpu ticks
	// advance (this test process is running) → guest alive → the
	// guard must stay quiet. lastCPU=1 seeds the baseline low so
	// the first sample already counts as advancing.
	g := &bootStallGuard{
		ctx:     context.Background(),
		qmpPath: sock,
		last:    base,
		lastCPU: 1,
		lastChg: time.Now().Add(-time.Hour),
		window:  time.Minute,
		pidPath: pidFile,
	}
	if err := g.check(e); err != nil {
		t.Fatalf("advancing qemu cpu must disarm the stall verdict: %v", err)
	}
	if time.Since(g.lastChg) > time.Minute {
		t.Fatal("cpu activity must refresh the stall window")
	}
}

func TestQemuCPUTicks(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("needs /proc")
	}
	if got := qemuCPUTicks(filepath.Join(t.TempDir(), "missing.pid")); got != -1 {
		t.Fatalf("missing pidfile ticks=%d want -1", got)
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "vm.pid")
	if err := os.WriteFile(pidFile,
		[]byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := qemuCPUTicks(pidFile); got < 0 {
		t.Fatalf("own pid ticks=%d want >=0", got)
	}
}

func TestBootStallGuardQuietWhileActive(t *testing.T) {
	sock, diskIO := realBlockQEMU(t)
	e := newEmitter("r", "", "", "", true)
	g := &bootStallGuard{
		ctx:     context.Background(),
		qmpPath: sock,
		last:    -1, // first sample always counts as activity
		lastChg: time.Now().Add(-time.Hour),
		window:  time.Minute,
	}
	if err := g.check(e); err != nil {
		t.Fatalf("first sample must not stall: %v", err)
	}
	// Real disk growth → the re-sample sees movement, never a stall.
	prev := qmpBlockActivity(context.Background(), sock)
	diskIO(t)
	waitActivityGrew(t, sock, prev)
	g.next = time.Time{} // force re-sample inside the 30s cadence
	g.lastChg = time.Now()
	if err := g.check(e); err != nil {
		t.Fatalf("fresh activity must not stall: %v", err)
	}
	// Monitor unreachable → unknown, never a stall.
	g.qmpPath = filepath.Join(t.TempDir(), "missing.sock")
	g.next = time.Time{}
	g.lastChg = time.Now().Add(-time.Hour)
	if err := g.check(e); err != nil {
		t.Fatalf("unreachable monitor must disarm, got %v", err)
	}
}
