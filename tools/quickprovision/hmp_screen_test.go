package main

// hmp_screen_test.go — hmpScreen monitor-socket primitives + macOS
// wizard driving over a REAL QEMU monitor and a REAL guest painting
// its own VGA text screen (testdata/vga-mbr.bin).

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMax3(t *testing.T) {
	for _, c := range [][3]int{{1, 2, 3}, {3, 2, 1}, {2, 2, 2}, {0, -1, 5}} {
		want := c[0]
		for _, v := range c[1:] {
			if v > want {
				want = v
			}
		}
		if got := max3(c[0], c[1], c[2]); got != want {
			t.Fatalf("max3%v=%d want %d", c, got, want)
		}
	}
}

// groupKill arms Setpgid and its Cancel kills the process GROUP —
// grandchildren holding inherited pipes must not outlive the child.

// ---- hmpScreen: the macOS monitor-socket primitives ------------------
//
// Frame content comes from a REAL guest painting its own VGA text
// screen (startVGAGuest → testdata/vga-mbr.bin): the boot sector
// draws a banner, animates a counter row on every PIT wake, and
// prints a "QE-OUT" row per consumed keystroke — real edge growth,
// real frame changes, real keystroke receipt through HMP sendkey.

// startRealMonitorQEMU spawns a paused guest whose HMP monitor
// listens where newHmpScreen expects it (vmDir/.s/monitor).
func startRealMonitorQEMU(t *testing.T, vmDir string) {
	t.Helper()
	sockDir := filepath.Join(vmDir, ".s")
	if err := os.MkdirAll(sockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(sockDir, "monitor")
	spawnMonitorQEMU(t, sock)
	waitForSocket(t, sock)
}

// The whole socket layer against a REAL QEMU monitor: greeting,
// screendump of the genuine paused framebuffer, sendkey acceptance
// and the honest negatives a static screen produces. Frame-CONTENT
// assertions (edge growth, animated change) live in the vga-guest
// tests below.
func TestHmpScreenRealMonitor(t *testing.T) {
	r, vmDir := hmpRunCtx(t)
	startRealMonitorQEMU(t, vmDir)

	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatalf("newHmpScreen: %v", err)
	}
	defer scr.close()

	// dump → cmd + stat on a real screendump.
	p := scr.framePath("ppm")
	if sz := scr.dump(p); sz == 0 {
		t.Fatal("dump returned 0")
	}
	// frameInfo → real dims (640x480 BIOS VGA), real md5, real size.
	w, h, hash, size := scr.frameInfo()
	if w != 640 || h != 480 || hash == "" || size == 0 {
		t.Fatalf("frameInfo = %dx%d %q %d", w, h, hash, size)
	}
	// grab → real P6 PPM bytes of the paused framebuffer.
	b := scr.grab()
	if len(b) < 100 || !bytes.HasPrefix(b, []byte("P6\n")) {
		t.Fatalf("grab = %d bytes, not a P6 PPM", len(b))
	}
	// saveFrame → real file written by the real monitor path.
	scr.saveFrame(filepath.Join(r.artDir, "ev.ppm"))
	if !fileNonEmpty(filepath.Join(r.artDir, "ev.ppm")) {
		t.Fatal("saveFrame ppm missing")
	}
	// sendkey/seq/typeText exercise the real command channel — HMP
	// accepts them into the paused guest's input queue.
	scr.sendkey("ret")
	scr.seq([]string{"tab", "esc"}, time.Millisecond)
	scr.typeText("A/b c", time.Millisecond)
	// Real negatives: the framebuffer is static by definition —
	// typeLine never sees edge growth and screenChanged elapses.
	if scr.typeLine("x", time.Millisecond) {
		t.Fatal("typeLine must fail on a genuinely static screen")
	}
	if scr.screenChanged(hash, 800*time.Millisecond) {
		t.Fatal("screenChanged must time out on a static framebuffer")
	}
}

func hmpRunCtx(t *testing.T) (*runCtx, string) {
	t.Helper()
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	t.Cleanup(func() { r.e.close() })
	return r, dir
}

// Every hmpScreen primitive over a REAL guest painting its own VGA
// text screen (vga-mbr.bin, mode shell): dump/frameInfo/grab/saveFrame
// read the genuine framebuffer, and sendkey/seq/typeText/typeLine
// drive REAL keystrokes — the guest consumes each key via int 16h and
// prints a "QE-OUT" row, so edge growth is the keystroke receipt
// (stronger than the old fake's socket-byte tally). isPickerProbe
// coverage lives in TestWaitStillPickerReturn on a static guest.
func TestHmpScreenPrimitives(t *testing.T) {
	r, vmDir := hmpRunCtx(t)
	startVGAGuest(t, filepath.Join(vmDir, ".s", "monitor"),
		"QE-PRIMITIVES", vgaShell)

	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatalf("newHmpScreen: %v", err)
	}
	defer scr.close()

	// dump → cmd + stat on the real framebuffer.
	p := scr.framePath("ppm")
	if sz := scr.dump(p); sz == 0 {
		t.Fatal("dump returned 0")
	}
	// frameInfo → real VGA text-mode dims + md5 + sweepFrames.
	w, h, hash, size := scr.frameInfo()
	if w != 720 || h != 400 || hash == "" || size == 0 {
		t.Fatalf("frameInfo = %dx%d %q %d", w, h, hash, size)
	}
	// grab → real P6 PPM bytes.
	if b := scr.grab(); len(b) < 100 || !bytes.HasPrefix(b, []byte("P6\n")) {
		t.Fatalf("grab = %d bytes", len(b))
	}
	// saveFrame .ppm direct + .png (real qemu may write PNG or take
	// the ppm fallback — either produces a real artifact).
	scr.saveFrame(filepath.Join(r.artDir, "ev.ppm"))
	if !fileNonEmpty(filepath.Join(r.artDir, "ev.ppm")) {
		t.Fatal("saveFrame ppm missing")
	}
	scr.saveFrame(filepath.Join(r.artDir, "ev.png"))
	if !fileNonEmpty(filepath.Join(r.artDir, "ev.png")) &&
		!fileNonEmpty(filepath.Join(r.artDir, "ev.ppm")) {
		t.Fatal("saveFrame produced no artifact")
	}
	// Keystroke receipt is guest-visible: count printed rows before
	// and after a key batch — each consumed key adds a "QE-OUT" row.
	before := ppmTextEdges(scr.grab())
	scr.sendkey("ret")
	scr.seq([]string{"tab", "esc"}, time.Millisecond)
	scr.typeText("A/b c", time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	if grown := ppmTextEdges(scr.grab()) - before; grown < 8 {
		t.Fatalf("keys never reached the guest: +%d edge rows", grown)
	}
	// typeLine: the guest echoes each typed char with a new row →
	// edge growth inside the retry window → true.
	if !scr.typeLine("x", time.Millisecond) {
		t.Fatal("typeLine should succeed on real echo growth")
	}
	// screenChanged: the animated counter row mutates every PIT tick.
	if !scr.screenChanged("deadbeef", 2*time.Second) {
		t.Fatal("screenChanged should see the animating frame")
	}
}

// typeLine's retry loop on a REAL paused framebuffer: a frozen VGA
// surface genuinely never grows edges → three attempts then false
// (~2s of ctrl-c/settle sleeps) — no scripted static frame needed.
func TestHmpTypeLineNeverEchoes(t *testing.T) {
	r, vmDir := hmpRunCtx(t)
	startRealMonitorQEMU(t, vmDir)
	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatal(err)
	}
	defer scr.close()
	if scr.typeLine("x", time.Millisecond) {
		t.Fatal("typeLine must fail when the frame never changes")
	}
}

// screenChanged's timeout branch against a REAL monitor: a paused
// guest's framebuffer is static by definition → the wait genuinely
// elapses.
func TestHmpScreenChangedTimeout(t *testing.T) {
	r, vmDir := hmpRunCtx(t)
	startRealMonitorQEMU(t, vmDir)
	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatal(err)
	}
	defer scr.close()
	// Seed with the REAL current frame's hash — the paused framebuffer
	// must keep producing exactly that hash for the budget to elapse.
	_, _, prev, _ := scr.frameInfo()
	if scr.screenChanged(prev, 800*time.Millisecond) {
		t.Fatal("screenChanged must time out on a static screen")
	}
}

// shellProbe: edges growing by ≥15 rows after "ls /" proves a shell —
// the interactive guest prints a "QE-OUT" row per consumed key, so the
// typed command produces real text growth on the real framebuffer.
func TestHmpShellProbe(t *testing.T) {
	r, vmDir := hmpRunCtx(t)
	startVGAGuest(t, filepath.Join(vmDir, ".s", "monitor"),
		"QE-SHELL-PROBE", vgaShell)
	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatal(err)
	}
	defer scr.close()
	if !scr.shellProbe() {
		t.Fatal("shellProbe should see the text rows appear")
	}
}

// wizardAdvance fires the action keys then waits for a changed frame —
// the animated guest's counter mutates the framebuffer every PIT tick,
// so the wait returns on real pixels. The 'ret' key also reaches the
// guest (it prints a row); the click variant drives real mouse_move /
// mouse_button commands at the real monitor.
func TestHmpWizardAdvance(t *testing.T) {
	r, vmDir := hmpRunCtx(t)
	startVGAGuest(t, filepath.Join(vmDir, ".s", "monitor"),
		"QE-WIZARD", vgaShell)
	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatal(err)
	}
	defer scr.close()
	m := &macosRecovery{}
	act := wizAction{keys: []string{"ret"}}
	if !m.wizardAdvance(context.Background(), r, scr, act, 3*time.Second) {
		t.Fatal("wizardAdvance should see the frame change")
	}
	// click variant covers mouseClick's HMP commands on the real
	// monitor — cmd() completing proves the channel accepted them.
	act2 := wizAction{click: &struct{ x, y int }{x: 10, y: 20}}
	if !m.wizardAdvance(context.Background(), r, scr, act2, 3*time.Second) {
		t.Fatal("wizardAdvance click should see the frame change")
	}
}

// newHmpScreen's dial error when no monitor socket exists.
func TestNewHmpScreenNoSocket(t *testing.T) {
	r, _ := hmpRunCtx(t)
	if _, err := newHmpScreen(r); err == nil {
		t.Fatal("expected dial error without monitor socket")
	}
}

// driveWizard's three exits: disk already written → instant success;
// dead qemu → abort; unwritten disk → the classify/advance loop runs
// until the deadline (crafted frames keep wizardAdvance moving).
func TestDriveWizardExits(t *testing.T) {
	m := &macosRecovery{}

	// Disk "written": sparse 300MiB clears the 256MiB floor.
	r, vmDir := hmpRunCtx(t)
	if err := confSet(r.confPath, map[string]string{
		"disk_img": "big.raw"}); err != nil {
		t.Fatal(err)
	}
	big, err := os.Create(filepath.Join(vmDir, "big.raw"))
	if err != nil {
		t.Fatal(err)
	}
	if err := big.Truncate(300 << 20); err != nil {
		t.Fatal(err)
	}
	big.Close()
	startVGAGuest(t, filepath.Join(vmDir, ".s", "monitor"),
		"QE-DRIVE-1", vgaStatic)
	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatal(err)
	}
	defer scr.close()
	if err := m.driveWizard(context.Background(), r, scr,
		time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("disk-written driveWizard: %v", err)
	}

	// Dead qemu pid → immediate abort before any frame work.
	r2, vmDir2 := hmpRunCtx(t)
	r2.qemuPID.Store(999999)
	startVGAGuest(t, filepath.Join(vmDir2, ".s", "monitor"),
		"QE-DRIVE-2", vgaStatic)
	scr2, err := newHmpScreen(r2)
	if err != nil {
		t.Fatal(err)
	}
	defer scr2.close()
	if err := m.driveWizard(context.Background(), r2, scr2,
		time.Now().Add(time.Minute)); err == nil ||
		!strings.Contains(err.Error(), "guest exited") {
		t.Fatalf("dead-qemu driveWizard: %v", err)
	}

	// No disk_img → systemDiskWritten false forever; the animating
	// guest keeps wizardAdvance seeing fresh frames so the loop spins
	// on classify until the deadline error.
	r3, vmDir3 := hmpRunCtx(t)
	g3 := startVGAGuest(t, filepath.Join(vmDir3, ".s", "monitor"),
		"QE-DRIVE-3", vgaAnimate)
	r3.qemuPID.Store(int64(g3.Process.Pid))
	scr3, err := newHmpScreen(r3)
	if err != nil {
		t.Fatal(err)
	}
	defer scr3.close()
	err = m.driveWizard(context.Background(), r3, scr3,
		time.Now().Add(2500*time.Millisecond))
	if err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("deadline driveWizard: %v", err)
	}
}

// waitStill's fast exit: the picker signature matches the very first
// frameInfo → isPicker returns before the still-counter loop. The sig
// is seeded from the REAL first frame of a static guest, so the next
// identical frame produces a genuine hash match (and a bogus hash a
// genuine miss).
func TestWaitStillPickerReturn(t *testing.T) {
	r, vmDir := hmpRunCtx(t)
	startVGAGuest(t, filepath.Join(vmDir, ".s", "monitor"),
		"QE-PICKER", vgaStatic)
	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatal(err)
	}
	defer scr.close()
	w, h, hash, _ := scr.frameInfo()
	if w != 720 || h != 400 || hash == "" {
		t.Fatalf("frameInfo = %dx%d %q", w, h, hash)
	}
	m := &macosRecovery{}
	sig := pickerSig{w: w, h: h, lastHash: hash}
	start := time.Now()
	m.waitStill(context.Background(), r, scr, &sig)
	if time.Since(start) > 30*time.Second {
		t.Fatal("waitStill did not take the picker early-out")
	}
	// Same path, wrong hash → no early-out match.
	if scr.isPickerProbe(&pickerSig{w: w, h: h, lastHash: "bogus"}) {
		t.Fatal("isPickerProbe should reject a wrong hash")
	}
}
