package main

// provider_serial_macos_runtime_test.go — the lifecycle and leaf
// helpers driveInstall's later phases call: conf/disk inspection,
// stream copy, the InstallAssistant-era command builders, hmpScreen
// probe/advance primitives over a pipe peer, and the VM stop/start
// helpers (detachRecovery/powerCycle/runGuestSetup entry) against a
// fake quickemu sibling + fake HMP socket.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// ---------- pure helpers ----------

func TestStreamCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	if err := os.WriteFile(src, []byte("payload-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "sub", "dst.bin")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := streamCopy(src, dst); err != nil {
		t.Fatalf("streamCopy: %v", err)
	}
	b, err := os.ReadFile(dst)
	if err != nil || string(b) != "payload-bytes" {
		t.Fatalf("dst = %q, %v", b, err)
	}
	if err := streamCopy(filepath.Join(dir, "missing"), dst); err == nil {
		t.Fatal("expected error on missing source")
	}
	// Unwritable destination must not leave a partial file.
	bad := filepath.Join(dir, "no-such-dir", "x")
	if err := streamCopy(src, bad); err == nil {
		t.Fatal("expected error on missing dst dir")
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatal("partial dst left behind")
	}
}

func TestSystemDiskWritten(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	r := &runCtx{confPath: conf, vmDir: dir, vmName: "vm"}

	// No disk_img key → false.
	if err := os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r.systemDiskWritten() {
		t.Fatal("no disk_img should report unwritten")
	}

	// Small fresh qcow2 → false.
	small := filepath.Join(dir, "disk.qcow2")
	if err := os.WriteFile(small, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := confSet(conf, map[string]string{"disk_img": "disk.qcow2"}); err != nil {
		t.Fatal(err)
	}
	if r.systemDiskWritten() {
		t.Fatal("1MiB disk should report unwritten")
	}

	// >256MiB → true. Sparse file keeps it cheap.
	big := filepath.Join(dir, "big.qcow2")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(300 << 20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := confSet(conf, map[string]string{"disk_img": "big.qcow2"}); err != nil {
		t.Fatal(err)
	}
	if !r.systemDiskWritten() {
		t.Fatal("300MiB disk should report written")
	}

	// Absolute path also resolves.
	if err := confSet(conf, map[string]string{"disk_img": big}); err != nil {
		t.Fatal(err)
	}
	if !r.systemDiskWritten() {
		t.Fatal("absolute disk_img should resolve")
	}

	// Missing file → false.
	if err := confSet(conf, map[string]string{"disk_img": "gone.qcow2"}); err != nil {
		t.Fatal(err)
	}
	if r.systemDiskWritten() {
		t.Fatal("missing disk should report unwritten")
	}
}

func TestGuestActive(t *testing.T) {
	dir := t.TempDir()
	artDir := filepath.Join(dir, "art")
	vmDir := filepath.Join(dir, "vm")
	for _, d := range []string{artDir, vmDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	conf := filepath.Join(vmDir, "vm.conf")
	if err := os.WriteFile(conf, []byte("guest_os=\"macos\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(vmDir, "SystemDisk.qcow2")
	if err := os.WriteFile(disk, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := confSet(conf, map[string]string{"disk_img": "SystemDisk.qcow2"}); err != nil {
		t.Fatal(err)
	}
	r := &runCtx{confPath: conf, vmDir: vmDir, artDir: artDir, vmName: "vm"}

	setAge := func(path string, age time.Duration) {
		mt := time.Now().Add(-age)
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	fresh := 10 * time.Second
	stale := 200 * time.Second // beyond the 150s liveness window
	// Age the freshly-written disk so "just created" doesn't read as
	// live I/O — only the signals under test should drive the result.
	setAge(disk, stale)

	// Neither signal present → inactive.
	if r.guestActive() {
		t.Fatal("no http.log and untouched disk should be inactive")
	}

	// Fresh seed log (guest polling InstallAssistant.pkg) → active.
	httpLog := filepath.Join(artDir, "http.log")
	if err := os.WriteFile(httpLog, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setAge(httpLog, fresh)
	setAge(disk, stale)
	if !r.guestActive() {
		t.Fatal("recent seed fetch should report active")
	}

	// Stale seed log but disk just written (mid-download/expand, when a
	// single HTTP request leaves http.log quiet) → still active.
	setAge(httpLog, stale)
	setAge(disk, fresh)
	if !r.guestActive() {
		t.Fatal("recent disk write should report active")
	}

	// Both stale → inactive (the wedged-restart case the detector wants).
	setAge(disk, stale)
	if r.guestActive() {
		t.Fatal("stale http.log and untouched disk should be inactive")
	}
}

func TestQemuDead(t *testing.T) {
	r := &runCtx{}
	if r.qemuDead() {
		t.Fatal("pid 0 must not report dead")
	}
	// Live pid (ourselves) → not dead.
	r.qemuPID.Store(int64(os.Getpid()))
	if r.qemuDead() {
		t.Fatal("live pid reported dead")
	}
	// A real qemu that has exited → dead.
	cmd := spawnPausedQEMU(t)
	pid := cmd.Process.Pid
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	r.qemuPID.Store(int64(pid))
	deadline := time.Now().Add(2 * time.Second)
	for r.qemuDead() == false && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !r.qemuDead() {
		t.Fatal("reaped child pid not reported dead")
	}
}

func TestMacExpandInstallCommand(t *testing.T) {
	cmd := macExpandInstallCommand("68.7", 8777)
	for _, want := range []string{
		"68.7", "8777", "InstallAssistant.pkg", "pkgutil --expand-full",
		"eraseDisk APFS MACOS", "startosinstall", "--nointeraction",
		"10.0.2.2",
		// QSHB heartbeat keeps the screen moving through the silent
		// curl+expand phase so waitFirstReboot's still-detector does
		// not power-cycle mid-download; speed-limit turns a stalled
		// slirp stream into a retry-loop resume instead of a hang.
		"QSHB", "--speed-limit", "--speed-time",
		// recoveryOS leaves wired interfaces unconfigured — the gate
		// must bring en* up and kick DHCP itself or it waits forever
		// on a link that was never brought up (the monterey stall).
		"ipconfig set en", "ifconfig en",
		// The download/expand/detect chain must stay decoupled: a
		// completed ia.pkg makes curl -C - resume answer HTTP 416,
		// and an && chain would then skip pkgutil forever — the live
		// 50-minute 416 stall that kept startosinstall from ever
		// launching. "|| true" tolerates the 416, "[ -s ia.pkg ]"
		// gates expand on the file's presence, and find-locating
		// startosinstall survives any Payload layout.
		"|| true", "[ -s /Volumes/MACOS/ia.pkg ]",
		"-name startosinstall",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("macExpandInstallCommand missing %q", want)
		}
	}
}

func TestExpandInstallPathAgreesWithScript(t *testing.T) {
	// driveInstall picks driveWizardInstall iff expandInstallPath is
	// false — the predicate must mirror renderInstallScript exactly or
	// the driver ret-spams a Terminal the classifier reads as the
	// Language page (the monterey regression this guards).
	for _, tc := range []struct {
		release string
		pkg     bool
		expand  bool
	}{
		{"monterey", true, true}, {"monterey", false, false},
		{"big-sur", true, true}, {"big-sur", false, false},
		{"catalina", true, false}, {"catalina", false, false},
		{"sierra", false, false},
		{"ventura", true, true}, {"sonoma", false, true},
		{"sequoia", true, true}, {"tahoe", false, true},
	} {
		name := tc.release + map[bool]string{true: "+pkg", false: "-pkg"}[tc.pkg]
		t.Run(name, func(t *testing.T) {
			r, _ := macosRunCtx(t)
			r.p.System.Release = tc.release
			if tc.pkg {
				if err := os.WriteFile(filepath.Join(r.vmDir, "InstallAssistant.pkg"), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			conf := filepath.Join(r.vmDir, "vm.conf")
			if err := os.WriteFile(conf, []byte("disk_size=\"64G\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			r.confPath = conf
			m := &macosRecovery{}
			if got := m.expandInstallPath(r); got != tc.expand {
				t.Fatalf("expandInstallPath(%s pkg=%v) = %v, want %v",
					tc.release, tc.pkg, got, tc.expand)
			}
			s := m.renderInstallScript(r)
			if tc.expand != strings.Contains(s, "pkgutil --expand-full") {
				t.Errorf("script/driver disagree for %s pkg=%v:\n%s",
					tc.release, tc.pkg, s)
			}
		})
	}
}

func TestRenderInstallScriptReleases(t *testing.T) {
	for _, tc := range []struct {
		release string
		want    string
		absent  string
	}{
		{"sierra", "eraseDisk JHFS+", "InstallAssistant.pkg"},
		{"ventura", "InstallAssistant.pkg", "eraseDisk JHFS+"},
		{"mojave", "eraseDisk JHFS+", "InstallAssistant.pkg"},
	} {
		t.Run(tc.release, func(t *testing.T) {
			r, _ := macosRunCtx(t)
			r.p.System.Release = tc.release
			conf := filepath.Join(r.vmDir, "vm.conf")
			if err := os.WriteFile(conf, []byte("disk_size=\"64G\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			r.confPath = conf
			s := (&macosRecovery{}).renderInstallScript(r)
			for _, want := range []string{
				"#!/bin/bash", "set -x", "QSPKG", // watcher marker
				tc.want, "68.7",
			} {
				if !strings.Contains(s, want) {
					t.Errorf("renderInstallScript(%s) missing %q", tc.release, want)
				}
			}
			if tc.absent != "" && strings.Contains(s, tc.absent) {
				t.Errorf("renderInstallScript(%s) leaked %q", tc.release, tc.absent)
			}
		})
	}
}

func TestRenderInstallScriptIAWizardPkg(t *testing.T) {
	// big-sur/monterey sit in both install-era lists: with a staged
	// InstallAssistant.pkg the offline expand+startosinstall path wins
	// (the recovery app is an Apple phone-home stub); without it the
	// wizard command stays.
	for _, tc := range []struct {
		release string
		pkg     bool
		want    string
		absent  string
	}{
		{"monterey", true, "startosinstall", "eraseDisk JHFS+"},
		{"monterey", false, "eraseDisk JHFS+", "startosinstall"},
		{"big-sur", true, "startosinstall", "eraseDisk JHFS+"},
		{"big-sur", false, "eraseDisk JHFS+", "startosinstall"},
		{"catalina", true, "eraseDisk JHFS+", "startosinstall"},
	} {
		t.Run(tc.release+map[bool]string{true: "+pkg", false: "-pkg"}[tc.pkg], func(t *testing.T) {
			r, _ := macosRunCtx(t)
			r.p.System.Release = tc.release
			if tc.pkg {
				if err := os.WriteFile(filepath.Join(r.vmDir, "InstallAssistant.pkg"), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			conf := filepath.Join(r.vmDir, "vm.conf")
			if err := os.WriteFile(conf, []byte("disk_size=\"64G\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			r.confPath = conf
			s := (&macosRecovery{}).renderInstallScript(r)
			if !strings.Contains(s, tc.want) {
				t.Errorf("renderInstallScript(%s pkg=%v) missing %q:\n%s", tc.release, tc.pkg, tc.want, s)
			}
			if tc.absent != "" && strings.Contains(s, tc.absent) {
				t.Errorf("renderInstallScript(%s pkg=%v) leaked %q", tc.release, tc.pkg, tc.absent)
			}
		})
	}
}

// ---------- hmpScreen probes over net.Pipe ----------

// hmpPeerFlip serves `before` until the first character sendkey, then
// `after` — the shellProbe/screenChanged "screen changed" model.
func hmpPeerFlip(t *testing.T, c net.Conn, before, after []byte) net.Conn {
	t.Helper()
	go func() {
		defer c.Close()
		sc := bufio.NewScanner(c)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		cur := before
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) >= 2 && f[0] == "screendump" {
				_ = os.WriteFile(f[1], cur, 0o644)
			}
			if len(f) >= 2 && f[0] == "sendkey" &&
				!strings.HasPrefix(f[1], "ctrl-") &&
				!strings.HasPrefix(f[1], "shift-") &&
				f[1] != "ret" && f[1] != "esc" {
				cur = after
			}
			if _, err := c.Write([]byte("(qemu) ")); err != nil {
				return
			}
		}
	}()
	return c
}

// ppmSolid builds a P6 frame of one colour — w×h must be ≥200 for
// classifyWizard but ppmInfo/ppmTextEdges accept any size.
func ppmSolid(w, h int, v byte) []byte {
	b := []byte(fmt.Sprintf("P6\n%d %d\n255\n", w, h))
	px := make([]byte, w*h*3)
	for i := range px {
		px[i] = v
	}
	return append(b, px...)
}

// ppmNoise builds a checkerboard — every sampled pixel pair differs,
// the maximum ppmTextEdges signal.
func ppmNoise(w, h int) []byte {
	b := []byte(fmt.Sprintf("P6\n%d %d\n255\n", w, h))
	px := make([]byte, w*h*3)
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

func pipeScreen(t *testing.T, ppm []byte) (*hmpScreen, net.Conn) {
	t.Helper()
	c1, c2 := net.Pipe()
	peer := hmpPeer(t, c2, ppm, false)
	s := &hmpScreen{conn: c1, dir: t.TempDir(), prefix: "t"}
	t.Cleanup(func() { s.close(); peer.Close() })
	return s, peer
}

func TestIsPickerProbe(t *testing.T) {
	s, _ := pipeScreen(t, pickerPPM())
	w, h, hash, _ := s.frameInfo()
	sig := &pickerSig{w: w, h: h, lastHash: hash}
	if !s.isPickerProbe(sig) {
		t.Fatal("matching dims+hash must probe as picker")
	}
	if s.isPickerProbe(&pickerSig{w: w + 1, h: h, lastHash: hash}) {
		t.Fatal("wrong width must not probe as picker")
	}
	if s.isPickerProbe(&pickerSig{w: w, h: h, lastHash: ""}) {
		t.Fatal("empty lastHash must not probe as picker")
	}
	// isPicker (mutating) agrees once lastHash is seeded.
	m := &macosRecovery{}
	if !m.isPicker(s, sig) {
		t.Fatal("isPicker should confirm a still picker frame")
	}
	if m.isPicker(s, &pickerSig{w: 0}) {
		t.Fatal("zero-width sig must never match")
	}
}

func TestScreenChanged(t *testing.T) {
	// Static frame: hash never moves → false within the poll window.
	s, _ := pipeScreen(t, pickerPPM())
	_, _, h0, _ := s.frameInfo()
	if s.screenChanged(h0, 300*time.Millisecond) {
		t.Fatal("static frame reported changed")
	}
	// Flip peer: a character sendkey swaps the served frame → the
	// next screendump hash differs → true.
	c1, c2 := net.Pipe()
	before, after := ppmSolid(32, 32, 0x40), ppmNoise(32, 32)
	peer := hmpPeerFlip(t, c2, before, after)
	defer peer.Close()
	s2 := &hmpScreen{conn: c1, dir: t.TempDir(), prefix: "t"}
	defer s2.close()
	_, _, h1, _ := s2.frameInfo()
	s2.sendkey("a") // flips the peer's frame
	if !s2.screenChanged(h1, 3*time.Second) {
		t.Fatal("flipped frame never reported changed")
	}
}

func TestScreenBlack(t *testing.T) {
	// Firmware-black and near-black frames are detected.
	if !screenBlack(ppmSolid(400, 300, 0)) {
		t.Fatal("black frame not detected")
	}
	if !screenBlack(ppmSolid(400, 300, 6)) {
		t.Fatal("near-black frame not detected")
	}
	// Bright GUI frames (recovery desktop, Terminal) never qualify.
	if screenBlack(ppmSolid(400, 300, 200)) {
		t.Fatal("bright frame misread as black")
	}
	if screenBlack(ppmNoise(400, 300)) {
		t.Fatal("textured frame misread as black")
	}
	// Sparse text-on-dark (picker chrome) still clears the lit
	// threshold — ~1.6% lit pixels.
	sparse := ppmMake(400, 300, func(x, y int) (byte, byte, byte) {
		if y%40 < 4 && x%50 < 8 {
			return 240, 240, 240
		}
		return 8, 8, 10
	})
	if screenBlack(sparse) {
		t.Fatal("sparse picker text misread as black")
	}
	// Undersized or unparseable frames count as black — no usable
	// signal means the boot cannot be trusted to have rendered.
	if !screenBlack([]byte("not a ppm")) {
		t.Fatal("garbage frame should count as black")
	}
	if !screenBlack(ppmSolid(50, 50, 200)) {
		t.Fatal("undersized frame should count as black")
	}
}

func TestShellProbe(t *testing.T) {
	// Solid→noise flip gives ppmTextEdges delta ≥15 → probe true.
	c1, c2 := net.Pipe()
	before, after := ppmSolid(64, 64, 0x40), ppmNoise(64, 64)
	peer := hmpPeerFlip(t, c2, before, after)
	defer peer.Close()
	s := &hmpScreen{conn: c1, dir: t.TempDir(), prefix: "t"}
	defer s.close()
	if !s.shellProbe() {
		t.Fatal("shellProbe should see the text-row delta")
	}
	// Static solid frame → no delta → false.
	s2, _ := pipeScreen(t, pickerPPM())
	if s2.shellProbe() {
		t.Fatal("static frame must not probe as shell")
	}
}

func TestWizardAdvanceAndMouse(t *testing.T) {
	// keys=["a"] flips the peer frame → advance reports true.
	c1, c2 := net.Pipe()
	before, after := ppmSolid(64, 64, 0x40), ppmNoise(64, 64)
	peer := hmpPeerFlip(t, c2, before, after)
	defer peer.Close()
	s := &hmpScreen{conn: c1, dir: t.TempDir(), prefix: "t"}
	defer s.close()
	m := &macosRecovery{}
	act := wizAction{keys: []string{"a"}}
	if !m.wizardAdvance(context.Background(), &runCtx{}, s, act, 3*time.Second) {
		t.Fatal("wizardAdvance should see the flipped frame")
	}
	// ret never flips → false within a short window.
	if m.wizardAdvance(context.Background(), &runCtx{}, s,
		wizAction{keys: []string{"ret"}}, 300*time.Millisecond) {
		t.Fatal("ret on a static frame must not advance")
	}
}

// hmpRecorder captures the command stream a peer receives — used to
// assert the exact HMP verbs mouse/seq primitives emit.
func hmpRecorder(t *testing.T, c net.Conn) *[]string {
	t.Helper()
	var mu sync.Mutex
	var cmds []string
	go func() {
		defer c.Close()
		sc := bufio.NewScanner(c)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			mu.Lock()
			cmds = append(cmds, sc.Text())
			mu.Unlock()
			if _, err := c.Write([]byte("(qemu) ")); err != nil {
				return
			}
		}
	}()
	return &cmds
}

func recorderCmds(cmds *[]string) string {
	// cmds is appended under the peer goroutine's lock; tests read it
	// after the client's writes have been answered, which happens
	// only once the peer has scanned the line — safe without the lock
	// for these short sequences but kept honest via a tiny sleep.
	time.Sleep(50 * time.Millisecond)
	return strings.Join(*cmds, "\n")
}

func TestMousePrimitives(t *testing.T) {
	c1, c2 := net.Pipe()
	cmds := hmpRecorder(t, c2)
	s := &hmpScreen{conn: c1, dir: t.TempDir(), prefix: "t"}
	defer s.close()
	s.mouseMove(100, 200)
	s.mouseClick(50, 60)
	got := recorderCmds(cmds)
	for _, want := range []string{
		"mouse_move 100 200", "mouse_move 50 60",
		"mouse_button 1", "mouse_button 0",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("HMP stream missing %q:\n%s", want, got)
		}
	}
	// Order: move→down→up→move→down→up for click.
	if strings.Index(got, "mouse_button 1") > strings.Index(got, "mouse_button 0") {
		t.Error("mouse_button 1 must precede mouse_button 0")
	}
}

func TestSeqPrimitive(t *testing.T) {
	c1, c2 := net.Pipe()
	cmds := hmpRecorder(t, c2)
	s := &hmpScreen{conn: c1, dir: t.TempDir(), prefix: "t"}
	defer s.close()
	s.seq([]string{"down", "ret"}, time.Millisecond)
	got := recorderCmds(cmds)
	if !strings.Contains(got, "sendkey down") ||
		!strings.Contains(got, "sendkey ret") {
		t.Fatalf("seq did not emit sendkeys:\n%s", got)
	}
}

// ---------- lifecycle helpers ----------

// macConf writes a minimal conf with the given extra keys.
func macConf(t *testing.T, dir string, kv map[string]string) string {
	t.Helper()
	conf := filepath.Join(dir, "vm.conf")
	body := "guest_os=\"linux\"\n"
	for k, v := range kv {
		body += fmt.Sprintf("%s=\"%s\"\n", k, v)
	}
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return conf
}

// fakeQuickemuLaunch drops a sibling that records the pidfile the
// real launcher would leave behind.
func fakeQuickemuLaunch(t *testing.T) {
	t.Helper()
	fakeTool(t, "quickemu",
		`d=$(dirname "$2"); echo $$ > "$d/vm.pid"; touch "$d/launched"`)
}

func TestDetachRecovery(t *testing.T) {
	r, dir := macosRunCtx(t)
	r.confPath = macConf(t, dir, map[string]string{"img": "/x/recovery.iso"})
	fakeQuickemuLaunch(t)
	m := &macosRecovery{}
	if err := m.detachRecovery(context.Background(), r); err != nil {
		t.Fatalf("detachRecovery: %v", err)
	}
	if confGet(r.confPath, "img") != "" {
		t.Fatal("img= not dropped from conf")
	}
	if _, err := os.Stat(filepath.Join(dir, "launched")); err != nil {
		t.Fatal("launch never ran")
	}
	if confGet(r.confPath, "guest_os") != "linux" {
		t.Fatal("confDrop ate unrelated keys")
	}
}

func TestDetachRecoveryLaunchFails(t *testing.T) {
	r, dir := macosRunCtx(t)
	r.confPath = macConf(t, dir, map[string]string{"img": "/x/recovery.iso"})
	fakeTool(t, "quickemu", "exit 1")
	m := &macosRecovery{}
	err := m.detachRecovery(context.Background(), r)
	if err == nil || !strings.Contains(err.Error(), "quickemu") {
		t.Fatalf("detachRecovery = %v, want launch error", err)
	}
}

func TestPowerCycle(t *testing.T) {
	r, dir := macosRunCtx(t)
	r.confPath = macConf(t, dir, nil)
	fakeQuickemuLaunch(t)

	// Monitor socket for the post-relaunch screen.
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

	// Pre-cycle screen over a pipe — powerCycle must close it and
	// reopen against the unix monitor.
	c1, c2 := net.Pipe()
	oldPeer := hmpPeer(t, c2, pickerPPM(), false)
	oldScr := &hmpScreen{conn: c1, dir: dir, prefix: "old"}
	defer oldPeer.Close()

	m := &macosRecovery{}
	if err := m.powerCycle(context.Background(), r, &oldScr); err != nil {
		t.Fatalf("powerCycle: %v", err)
	}
	if oldScr == nil {
		t.Fatal("powerCycle left scr nil")
	}
	// The new screen answers commands through the unix fake.
	if err := oldScr.cmd("sendkey ret"); err != nil {
		t.Fatalf("reopened screen dead: %v", err)
	}
	oldScr.close()
	if _, err := os.Stat(filepath.Join(dir, "launched")); err != nil {
		t.Fatal("launch never ran")
	}
}

func TestWaitFirstRebootPickerHit(t *testing.T) {
	r, dir := macosRunCtx(t)
	r.confPath = macConf(t, dir, nil)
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

	scr, err := newHmpScreen(r)
	if err != nil {
		t.Fatal(err)
	}
	defer scr.close()
	// Seed the picker signature from the live frame — isPicker then
	// confirms immediately and waitFirstReboot returns nil.
	w, h, hash, _ := scr.frameInfo()
	sig := pickerSig{w: w, h: h, lastHash: hash}
	m := &macosRecovery{}
	deadline := time.Now().Add(time.Minute)
	if err := m.waitFirstReboot(context.Background(), r, scr, deadline, sig); err != nil {
		t.Fatalf("waitFirstReboot picker path: %v", err)
	}
	// Context cancel mid-wait propagates.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	bad := pickerSig{w: 999, h: 999} // never matches → waits → ctx fires
	if err := m.waitFirstReboot(ctx, r, scr, deadline, bad); !errors.Is(err, context.Canceled) {
		t.Fatalf("waitFirstReboot cancel = %v", err)
	}
}

func TestRideRebootsCtxCancel(t *testing.T) {
	r, _ := macosRunCtx(t)
	m := &macosRecovery{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := m.rideReboots(ctx, r, &hmpScreen{}, time.Now().Add(time.Hour), pickerSig{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("rideReboots = %v, want context.Canceled", err)
	}
}

func TestWaitStillCtxCancel(t *testing.T) {
	r, _ := macosRunCtx(t)
	m := &macosRecovery{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Returns promptly on a cancelled context — no frame polling.
	m.waitStill(ctx, r, &hmpScreen{}, &pickerSig{})
}

func TestDriveWizardCtxCancel(t *testing.T) {
	r, dir := macosRunCtx(t)
	r.confPath = macConf(t, dir, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m := &macosRecovery{}
	err := m.driveWizard(ctx, r, &hmpScreen{}, time.Now().Add(time.Hour))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("driveWizard = %v, want context.Canceled", err)
	}
}

func TestBootToTerminalLegacyCtxCancel(t *testing.T) {
	r, _ := macosRunCtx(t) // needs p.System.Release for the candidate sweep
	r.p.System.Release = "catalina"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m := &macosRecovery{}
	err := m.bootToTerminalLegacy(ctx, r, nil,
		time.Now().Add(time.Hour))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("bootToTerminalLegacy = %v, want context.Canceled", err)
	}
}

func TestRunGuestSetupNoMonitor(t *testing.T) {
	r, dir := macosRunCtx(t)
	r.confPath = macConf(t, dir, map[string]string{"img": "/x/recovery.iso"})
	fakeQuickemuLaunch(t)
	m := &macosRecovery{}
	err := m.runGuestSetup(context.Background(), r,
		time.Now().Add(time.Minute), "/x/recovery.iso")
	if err == nil || !strings.Contains(err.Error(), "monitor") {
		t.Fatalf("runGuestSetup without monitor: %v", err)
	}
	// The img re-attach happened before the screen open.
	if confGet(r.confPath, "img") != "/x/recovery.iso" {
		t.Fatal("img= not re-attached before monitor failure")
	}
}
