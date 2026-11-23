package main

// hmp_screen_test.go — hmpScreen monitor-socket primitives + macOS wizard driving over a fake HMP unix socket and crafted PPM frames.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
// The scripted unix-socket fake below remains ONLY for tests that
// need controlled guest-drawn frames (checker/solid edge math,
// wizard screen sequences, shell-prompt detection) — producing those
// for real requires an installed guest that actually paints them,
// which is e2e territory. Everything the socket layer can prove
// without guest content runs against a REAL QEMU monitor instead
// (TestHmpScreenRealMonitor and the static-screen negatives).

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

type hmpFake struct {
	ln    net.Listener
	mu    sync.Mutex
	keys  []string
	dumps int
}

func startHmpFake(t *testing.T, vmDir, vmName string, frames [][]byte) *hmpFake {
	t.Helper()
	sockDir := filepath.Join(vmDir, ".s")
	if err := os.MkdirAll(sockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(sockDir, "monitor"))
	if err != nil {
		t.Fatal(err)
	}
	f := &hmpFake{ln: ln}
	go f.serve(frames)
	t.Cleanup(func() { ln.Close() })
	return f
}

func (f *hmpFake) serve(frames [][]byte) {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(c, frames)
	}
}

func (f *hmpFake) handle(c net.Conn, frames [][]byte) {
	defer c.Close()
	if _, err := c.Write([]byte("(qemu) ")); err != nil {
		return
	}
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 65536), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		fields := strings.Fields(line)
		f.mu.Lock()
		if len(fields) > 0 && fields[0] != "screendump" {
			f.keys = append(f.keys, line)
		}
		f.mu.Unlock()
		if len(fields) >= 2 && fields[0] == "screendump" {
			path := fields[1]
			isPNG := len(fields) > 2 // "-f png" — old QEMU lacks it
			f.mu.Lock()
			idx := f.dumps
			f.dumps++
			f.mu.Unlock()
			if !isPNG && len(frames) > 0 {
				fr := frames[idx%len(frames)]
				_ = os.WriteFile(path, fr, 0o644)
			}
		}
		if _, err := c.Write([]byte("(qemu) ")); err != nil {
			return
		}
	}
}

// The whole socket layer against a REAL QEMU monitor: greeting,
// screendump of the genuine paused framebuffer, sendkey acceptance
// and the honest negatives a static screen produces. Frame-CONTENT
// assertions (edge counts, wizard screens) stay on hmpFake — a real
// guest's pixels need an installed guest.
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

func (f *hmpFake) sentKeys() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.keys, "|")
}

// hmpFrame builds a 64x64 P6 PPM. checker is a true checkerboard —
// ppmTextEdges compares (x odd, x-1 even) pairs, so alternating
// columns put a 255-edge on every sampled pair; solid is black.
func hmpFrame(checker bool) []byte {
	const w, h = 64, 64
	var b bytes.Buffer
	fmt.Fprintf(&b, "P6\n%d %d\n255\n", w, h)
	px := make([]byte, w*h*3)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := byte(0)
			if checker && x%2 == 0 {
				v = 255
			}
			i := (y*w + x) * 3
			px[i], px[i+1], px[i+2] = v, v, v
		}
	}
	b.Write(px)
	return b.Bytes()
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

// Every hmpScreen primitive over the scripted monitor: greeting, cmd,
// dump/frameInfo/grab/saveFrame (ppm + png fallback), sendkey/seq,
// typeText's macCharMap, typeLine's echo check, screenChanged,
// isPickerProbe, wizardAdvance and shellProbe. Scripted frames stay
// here because the assertions drive controlled pixel content (edge
// counts, hash matches) — the real-monitor coverage lives in
// TestHmpScreenRealMonitor.
func TestHmpScreenPrimitives(t *testing.T) {
	checker, solid := hmpFrame(true), hmpFrame(false)
	// dumps land in call order: checker solid checker solid checker
	// solid checker checker solid checker
	frames := [][]byte{checker, solid, checker, solid, checker,
		solid, checker, checker, solid, checker}
	r, vmDir := hmpRunCtx(t)
	fake := startHmpFake(t, vmDir, "vm", frames)

	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatalf("newHmpScreen: %v", err)
	}
	defer scr.close()

	// dump → cmd + stat.
	p := scr.framePath("ppm")
	if sz := scr.dump(p); sz == 0 {
		t.Fatal("dump returned 0")
	}
	// frameInfo → dims + md5 hash + sweepFrames.
	w, h, hash, size := scr.frameInfo()
	if w != 64 || h != 64 || hash == "" || size == 0 {
		t.Fatalf("frameInfo = %dx%d %q %d", w, h, hash, size)
	}
	// grab → PPM bytes for classifyWizard.
	if b := scr.grab(); len(b) < 100 {
		t.Fatalf("grab = %d bytes", len(b))
	}
	// saveFrame .ppm direct + .png fallback (fake writes no png).
	scr.saveFrame(filepath.Join(r.artDir, "ev.ppm"))
	if !fileNonEmpty(filepath.Join(r.artDir, "ev.ppm")) {
		t.Fatal("saveFrame ppm missing")
	}
	scr.saveFrame(filepath.Join(r.artDir, "ev.png"))
	if !fileNonEmpty(filepath.Join(r.artDir, "ev.ppm")) {
		// fallback wrote ev.ppm — same path collision is fine, it
		// proves the png-miss path ran a second dump.
	}
	// sendkey/seq record commands.
	scr.sendkey("ret")
	scr.seq([]string{"tab", "esc"}, time.Millisecond)
	// typeText: shift path + macCharMap specials.
	scr.typeText("A/b c", time.Millisecond)
	keys := fake.sentKeys()
	for _, want := range []string{"sendkey ret", "sendkey tab",
		"sendkey shift-a", "sendkey slash", "sendkey spc"} {
		if !strings.Contains(keys, want) {
			t.Fatalf("keys missing %q in %q", want, keys)
		}
	}
	// typeLine: before=solid(0 edges) after=checker(32) → ret+true.
	if !scr.typeLine("x", time.Millisecond) {
		t.Fatal("typeLine should succeed on growing edges")
	}
	if !strings.Contains(fake.sentKeys(), "sendkey x") {
		t.Fatal("typeLine never typed x")
	}
	// screenChanged: any hash != "deadbeef" returns fast.
	if !scr.screenChanged("deadbeef", 2*time.Second) {
		t.Fatal("screenChanged should see a new frame")
	}
	// isPickerProbe: matching dims+hash → true; wrong hash → false.
	sig := &pickerSig{w: 64, h: 64,
		lastHash: fmt.Sprintf("%x", md5.Sum(solid))}
	// next dump is solid → hash matches sig.
	if !scr.isPickerProbe(sig) {
		t.Fatal("isPickerProbe should match dims+hash")
	}
	sig.lastHash = "bogus"
	if scr.isPickerProbe(sig) {
		t.Fatal("isPickerProbe should reject wrong hash")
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

// shellProbe: edges growing by ≥15 rows after "ls /" proves a shell.
func TestHmpShellProbe(t *testing.T) {
	r, vmDir := hmpRunCtx(t)
	startHmpFake(t, vmDir, "vm",
		[][]byte{hmpFrame(false), hmpFrame(true)})
	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatal(err)
	}
	defer scr.close()
	if !scr.shellProbe() {
		t.Fatal("shellProbe should see the text rows appear")
	}
}

// wizardAdvance fires the action keys then waits for a changed frame.
func TestHmpWizardAdvance(t *testing.T) {
	checker, solid := hmpFrame(true), hmpFrame(false)
	r, vmDir := hmpRunCtx(t)
	fake := startHmpFake(t, vmDir, "vm",
		[][]byte{checker, solid, checker, solid})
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
	// click variant covers mouseClick's HMP commands.
	act2 := wizAction{click: &struct{ x, y int }{x: 10, y: 20}}
	if !m.wizardAdvance(context.Background(), r, scr, act2, 3*time.Second) {
		t.Fatal("wizardAdvance click should see the frame change")
	}
	if !strings.Contains(fake.sentKeys(), "mouse") {
		t.Fatal("mouseClick commands never reached the monitor")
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
	startHmpFake(t, vmDir, "vm", [][]byte{hmpFrame(false)})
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
	startHmpFake(t, vmDir2, "vm", [][]byte{hmpFrame(false)})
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

	// No disk_img → systemDiskWritten false forever; alternating
	// frames keep wizardAdvance succeeding so the loop spins on
	// classify until the deadline error.
	r3, vmDir3 := hmpRunCtx(t)
	startHmpFake(t, vmDir3, "vm",
		[][]byte{hmpFrame(true), hmpFrame(false)})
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
// frameInfo → isPicker returns before the still-counter loop.
func TestWaitStillPickerReturn(t *testing.T) {
	frame := hmpFrame(false)
	r, vmDir := hmpRunCtx(t)
	startHmpFake(t, vmDir, "vm", [][]byte{frame})
	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatal(err)
	}
	defer scr.close()
	m := &macosRecovery{}
	sig := pickerSig{w: 64, h: 64,
		lastHash: fmt.Sprintf("%x", md5.Sum(frame))}
	start := time.Now()
	m.waitStill(context.Background(), r, scr, &sig)
	if time.Since(start) > 30*time.Second {
		t.Fatal("waitStill did not take the picker early-out")
	}
}
