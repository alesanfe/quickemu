// provider_serial_macos_drive_test.go — driveInstall tests for
// macos-recovery through a fake QEMU human-monitor: a unix socket at
// <vmDir>/.s/monitor speaking the (qemu) prompt protocol, serving a
// static picker PPM so the driver parks in advancePicker until the
// test context cancels. Exercises the whole screen layer —
// newHmpScreen/readPrompt/cmd/dump/frameInfo/grab-adjacent paths,
// sendkey/seq, calibratePicker, isPicker, advancePicker — without a
// real QEMU.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// pickerPPM is a valid P6 frame — ppmInfo only needs w/h/maxval plus
// a few pixel bytes; a solid field gives a stable content hash, which
// is exactly what a parked OpenCore picker looks like to isPicker.
func pickerPPM() []byte {
	const w, h = 16, 16
	b := []byte(fmt.Sprintf("P6\n%d %d\n255\n", w, h))
	px := make([]byte, w*h*3)
	for i := range px {
		px[i] = 0x40
	}
	return append(b, px...)
}

// fakeHmp serves one HMP client: greeting prompt, then per-command
// "(qemu)" — except screendump, which must materialise the PPM file
// QEMU would have written before the prompt returns.
func fakeHmp(t *testing.T, ln net.Listener, ppm []byte) {
	t.Helper()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				if _, err := c.Write([]byte("(qemu) ")); err != nil {
					return
				}
				sc := bufio.NewScanner(c)
				sc.Buffer(make([]byte, 64<<10), 1<<20)
				for sc.Scan() {
					line := sc.Text()
					f := strings.Fields(line)
					if len(f) >= 2 && f[0] == "screendump" {
						_ = os.WriteFile(f[1], ppm, 0o644)
					}
					if _, err := c.Write([]byte("(qemu) ")); err != nil {
						return
					}
				}
			}(c)
		}
	}()
}

func macosRunCtx(t *testing.T) (*runCtx, string) {
	t.Helper()
	dir := t.TempDir()
	var p Profile
	p.Automation.InstallTimeoutMin = 5
	p.System.Release = "catalina"
	return &runCtx{
		artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p,
	}, dir
}

// No monitor socket → newHmpScreen fails fast with a named error.
func TestMacosRecoveryDriveInstallNoMonitor(t *testing.T) {
	r, _ := macosRunCtx(t)
	err := (&macosRecovery{}).driveInstall(context.Background(), r)
	if err == nil || !strings.Contains(err.Error(), "monitor") {
		t.Fatalf("driveInstall without monitor: %v", err)
	}
}

// Static picker PPM: calibratePicker locks dims+hash, isPicker keeps
// confirming "still picker", advancePicker RET-spams until the test
// context cancels — every screen-layer helper runs for real.
func TestMacosRecoveryDriveInstallPickerLoop(t *testing.T) {
	r, dir := macosRunCtx(t)
	sockDir := filepath.Join(dir, qelib.SockSubdir)
	if err := os.MkdirAll(sockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", qelib.SockPath(dir, "vm", qelib.SockMonitor))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fakeHmp(t, ln, pickerPPM())

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(9 * time.Second)
		cancel()
	}()
	err = (&macosRecovery{}).driveInstall(ctx, r)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("driveInstall = %v, want context.Canceled", err)
	}
}

// noisePPM is the "screen changed" frame — same dims, dense pixel
// noise → ppmTextEdges reports glyph rows, which is what typeLine
// uses to confirm typed text actually echoed into the guest.
func noisePPM() []byte {
	const w, h = 16, 16
	b := []byte(fmt.Sprintf("P6\n%d %d\n255\n", w, h))
	px := make([]byte, w*h*3)
	// Checkerboard: adjacent pixels differ by 255/channel — every
	// sampled pair clears ppmTextEdges' >120 delta bar.
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := byte(0)
			if (x+y)%2 == 0 {
				v = 255
			}
			i := (y*w + x) * 3
			px[i], px[i+1], px[i+2] = v, v, v
		}
	}
	return append(b, px...)
}

// hmpPeer is the QEMU side of an hmpScreen over net.Pipe: per-command
// "(qemu)", screendump materialises the PPM. No greeting — net.Pipe
// writes rendezvous, so an eager greeting would deadlock against the
// client's write-first cmd(); the first command's prompt satisfies
// readPrompt anyway. With flipOnType, the first character sendkey
// switches the served frame to noisePPM — simulating typed text
// echoing onto the screen.
func hmpPeer(t *testing.T, c net.Conn, ppm []byte, flipOnType bool) net.Conn {
	t.Helper()
	go func() {
		defer c.Close()
		sc := bufio.NewScanner(c)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		cur := ppm
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) >= 2 && f[0] == "screendump" {
				_ = os.WriteFile(f[1], cur, 0o644)
			}
			if flipOnType && len(f) >= 2 && f[0] == "sendkey" &&
				!strings.HasPrefix(f[1], "ctrl-") &&
				!strings.HasPrefix(f[1], "shift-") &&
				f[1] != "ret" && f[1] != "esc" {
				cur = noisePPM()
			}
			if _, err := c.Write([]byte("(qemu) ")); err != nil {
				return
			}
		}
	}()
	return c
}

// The hmpScreen leaf layer — every method driveInstall's phases call
// — exercised directly over a pipe so the 240s settle constants never
// gate the test.
func TestHmpScreenCommands(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	peer := hmpPeer(t, c2, pickerPPM(), true)
	defer peer.Close()
	dir := t.TempDir()
	s := &hmpScreen{conn: c1, dir: dir, prefix: "t"}
	defer s.close()

	// cmd round-trips through the prompt protocol.
	if err := s.cmd("sendkey ret"); err != nil {
		t.Fatalf("cmd: %v", err)
	}
	// typeLine expands every char to sendkey names — the peer sees
	// the translated stream, proving macCharMap end-to-end.
	if !s.typeLine("ls /", 0) {
		t.Fatal("typeLine returned false — shell never confirmed")
	}
	// dump+frameInfo decode dims/hash from the fake PPM.
	w, h, hash, size := s.frameInfo()
	if w != 16 || h != 16 || hash == "" || size == 0 {
		t.Fatalf("frameInfo = %dx%d %q %d", w, h, hash, size)
	}
	// grab reads bytes back; saveFrame honours the .ppm path;
	// fileNonEmpty stats it.
	if b := s.grab(); len(b) < 20 || !strings.HasPrefix(string(b), "P6") {
		t.Fatalf("grab = %d bytes, not a PPM", len(b))
	}
	dest := filepath.Join(dir, "shot.ppm")
	s.saveFrame(dest)
	if !fileNonEmpty(dest) {
		t.Fatal("saveFrame did not materialise the dump")
	}
	// sweepFrames keeps the newest few dumps, drops the rest — it
	// only matches the hmpScreen prefix, so shot.ppm survives too.
	var dumps []string
	for i := 0; i < 8; i++ {
		p := s.framePath("ppm")
		s.dump(p)
		dumps = append(dumps, p)
	}
	s.sweepFrames(dumps[len(dumps)-1])
	ents, _ := os.ReadDir(dir)
	ppmCount := 0
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "t-") && strings.HasSuffix(e.Name(), ".ppm") {
			ppmCount++
		}
	}
	// keep is excluded from the candidates: newest 4 + keep = 5 max
	if ppmCount > 5 {
		t.Fatalf("sweepFrames left %d ppm dumps", ppmCount)
	}
	if !fileNonEmpty(dumps[len(dumps)-1]) {
		t.Fatal("sweepFrames removed the kept frame")
	}
}
