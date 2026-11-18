package main

// provider_serial_macos.go: macOS has no serial console — the OpenCore
// picker, recoveryOS Terminal, the installer reboots and Setup
// Assistant are all GUI. Everything is driven through the QEMU HMP
// monitor socket (screendump + sendkey), the same primitives the
// proven osx-proxmox-next unattended installer uses on Proxmox/QEMU.
//
// Flow (all inside driveInstall):
//  1. OpenCore picker → recoveryOS → Utilities → Terminal
//  2. Terminal: diskutil eraseDisk APFS + startosinstall --nointeraction
//  3. First installer reboot → power-cycle with RecoveryImage detached
//     so the picker can only boot the installer volume
//  4. Ride the install reboots until the guest sits at Setup Assistant
//  5. Power off, re-attach RecoveryImage, open Terminal again and run
//     macsetup.sh (seed ISO or curl fallback): dscl user, .AppleSetupDone,
//     sshd enable, SSH host keys/TCC, hostname LaunchDaemon, sudoers
//  6. Power off — reconfigure() drops img/seed and launch-installed
//     boots the finished system straight to sshd.

import (
	"context"
	"crypto/md5"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// macosRecovery is the provider id used by profile.go's static map.
type macosRecovery struct{}

func (m *macosRecovery) id() string            { return "macos-recovery" }
func (m *macosRecovery) needsSecondBoot() bool { return true }
func (m *macosRecovery) interactive() bool     { return false }
func (m *macosRecovery) completion() completion {
	return completion{kind: completePoweroff}
}
func (m *macosRecovery) postInstallFiles() []string {
	// Once await-install completes, nothing in the VM dir is consumed
	// again: the installer payload was staged into the guest during
	// the install, RecoveryImage detached after the first reboot, and
	// macsetup.iso only rides the setup boot. Re-downloadable via
	// QE_MACOS_PAYLOAD / the osrecovery handshake if a fresh run
	// needs them — keeping ~7–13 GB per release is pure dead weight.
	return []string{
		"RecoveryImage.img",
		"macsetup.iso",
		"InstallESDDmg.pkg", "InstallESDDmg.chunklist",
		"InstallESD.dmg", "InstallESD.chunklist",
		"InstallAssistant.pkg",
		"InstallInfo.plist",
	}
}
func (m *macosRecovery) dropConfKeys() []string {
	return []string{"img", "iso", "kernel", "initrd", "boot_args",
		"fixed_iso", "seed", "keep_media"}
}
func (m *macosRecovery) sshUser(p *Profile) string { return p.Identity.Username }

// prepare renders macsetup.sh, packs it as an ISO9660 volume the
// launcher attaches as a virtio cdrom (seed=), starts the slirp HTTP
// server as a curl fallback, and floors RAM at the 8G macOS needs.
func (m *macosRecovery) prepare(r *runCtx) error {
	script := renderMacSetup(r.p, r.kp.pub)
	scriptPath := filepath.Join(r.artDir, "macsetup.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		return err
	}
	// qpinst.sh carries the phase-2 payload watcher + the install
	// command itself. The recovery Terminal accepts short typed lines
	// reliably, but multi-hundred-char typeText loses keystrokes on
	// this guest (kbd queue saturates — verified live: 500-char lines
	// echoed nothing, only rets landed). A ~30-char
	// "bash /Volumes/*/qpinst.sh" fetches the real command from the
	// seed ISO instead.
	instPath := filepath.Join(r.artDir, "qpinst.sh")
	if err := os.WriteFile(instPath,
		[]byte(m.renderInstallScript(r)), 0o755); err != nil {
		return err
	}
	iso := filepath.Join(r.vmDir, "macsetup.iso")
	if err := writeFilesISO(iso, "MACSETUP",
		map[string]string{"/macsetup.sh": scriptPath,
			"/qpinst.sh": instPath}); err != nil {
		return fmt.Errorf("macsetup.iso: %w", err)
	}
	// Full-installer payload pieces live in the VM dir (quickget's
	// QE_MACOS_PAYLOAD pass or a user-staged copy) — the recovery
	// image's SharedSupport is empty, so the watcher fetches them
	// over slirp. Hardlinking into artDir puts them on the seed
	// server without duplicating ~5G.
	staged := 0
	for _, pat := range []string{"InstallESD*", "InstallInfo.plist",
		"InstallAssistant.pkg"} {
		matches, _ := filepath.Glob(filepath.Join(r.vmDir, pat))
		for _, src := range matches {
			dst := filepath.Join(r.artDir, filepath.Base(src))
			if _, err := os.Stat(dst); err == nil {
				staged++
				continue
			}
			if err := os.Link(src, dst); err != nil {
				_ = streamCopy(src, dst)
			}
			staged++
		}
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	r.e.progress("prepare", fmt.Sprintf(
		"macsetup.sh on seed ISO + http://10.0.2.2:%d/macsetup.sh (%d payload files)",
		port, staged))

	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["seed"] = iso
	// quickget emits RecoveryImage.img as disk_img — the only disk.
	// The install needs a separate target: move the recovery image to
	// img= (ahci.1, emitMacStorage's RecoveryImage slot) and point
	// disk_img at a fresh SystemDisk.qcow2 the launcher creates at
	// disk_size. keep_media=1 stops prepareStorage from detaching
	// img= on the used disk during the phase-B recovery pass.
	if confGet(r.confPath, "img") == "" {
		if cur := confGet(r.confPath, "disk_img"); strings.HasSuffix(cur, "RecoveryImage.img") {
			edits["img"] = filepath.Join(r.vmDir, filepath.Base(cur))
			edits["disk_img"] = filepath.Join(r.vmDir, "SystemDisk.qcow2")
			edits["disk_format"] = "qcow2"
			if confGet(r.confPath, "disk_size") == "" {
				edits["disk_size"] = "128G"
			}
		}
	}
	edits["keep_media"] = "1"
	// Any release without an OpenCore VirtioNet injection defaults to
	// vmxnet3, which stock macOS has no driver for — the guest comes
	// up without a NIC and SSH can never connect. e1000-82545em
	// (8086:100f) is the NIC real Macs shipped and the only QEMU e1000
	// model Apple's kext claims natively — on every release from Lion
	// through Catalina. Verified: with plain e1000 (8086:100e) High
	// Sierra boots NIC-less.
	if !macosVirtioNet(r.p.System.Release) {
		edits["macos_net"] = "e1000-82545em"
	}
	// RAM floor is release-aware: modern macOS (Big Sur+) stalls or
	// panics mid-install under 8G, but the legacy installer userlands
	// run in far less — High Sierra's install+SSH was verified
	// end-to-end at 6G, and recoveryOS-era code predates the
	// multi-GB WindowServer. The launcher only warns, so the provider
	// enforces the floor.
	floor := 6
	if macosVirtioNet(r.p.System.Release) {
		floor = 8
	}
	if g := ramGiB(r.p.Machine.RAM); g < floor {
		edits["ram"] = fmt.Sprintf("%dG", floor)
	}
	return confSet(r.confPath, edits)
}

// ramGiB parses "8G"/"8192M"-style RAM to GiB; 0 on miss.
func ramGiB(s string) int {
	s = strings.TrimSpace(strings.ToUpper(s))
	if s == "" {
		return 0
	}
	if strings.HasSuffix(s, "G") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "G")); err == nil {
			return n
		}
	}
	if strings.HasSuffix(s, "M") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "M")); err == nil {
			return (n + 1023) / 1024
		}
	}
	return 0
}

// ---------- HMP screen client ----------

// hmpScreen wraps the QEMU human monitor socket: screendump writes a
// PPM on the host filesystem (no image data crosses the socket) and
// sendkey injects keystrokes — the only input channel a macOS guest
// exposes.
type hmpScreen struct {
	conn   net.Conn
	dir    string // scratch dir for screendumps
	prefix string // unique file prefix
	seqN   int
}

func newHmpScreen(r *runCtx) (*hmpScreen, error) {
	sock := qelib.SockPath(r.vmDir, r.vmName, qelib.SockMonitor)
	conn, err := net.DialTimeout("unix", sock, 10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("monitor socket %s: %w", sock, err)
	}
	s := &hmpScreen{
		conn:   conn,
		dir:    r.artDir,
		prefix: "frame",
	}
	// QEMU greets with the (qemu) prompt — consume it.
	if err := s.readPrompt(5 * time.Second); err != nil {
		conn.Close()
		return nil, fmt.Errorf("monitor greeting: %w", err)
	}
	return s, nil
}

func (s *hmpScreen) close() { _ = s.conn.Close() }

// readPrompt consumes monitor output through the "(qemu)" prompt.
// HMP emits the prompt without a trailing newline and echoes input
// with ANSI escapes, so this reads raw bytes rather than lines.
func (s *hmpScreen) readPrompt(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var acc strings.Builder
	buf := make([]byte, 8192)
	for time.Now().Before(deadline) {
		_ = s.conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, err := s.conn.Read(buf)
		if n > 0 {
			acc.Write(buf[:n])
			if strings.Contains(acc.String(), "(qemu)") {
				return nil
			}
			if acc.Len() > 1<<20 { // pathological echo flood — reset
				acc.Reset()
			}
		}
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			if err == io.EOF {
				return fmt.Errorf("monitor closed")
			}
			return err
		}
	}
	return fmt.Errorf("monitor prompt timeout (got %.200s)", acc.String())
}

// cmd sends one HMP command and waits for the prompt.
func (s *hmpScreen) cmd(c string) error {
	if _, err := fmt.Fprintf(s.conn, "%s\n", c); err != nil {
		return err
	}
	return s.readPrompt(15 * time.Second)
}

// framePath returns a fresh dump path.
func (s *hmpScreen) framePath(ext string) string {
	s.seqN++
	return filepath.Join(s.dir, fmt.Sprintf("%s-%d-%d.%s",
		s.prefix, time.Now().UnixNano(), s.seqN, ext))
}

// dump writes the current screen to path and returns the file size.
func (s *hmpScreen) dump(path string) int64 {
	if err := s.cmd("screendump " + path); err != nil {
		return 0
	}
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}

// sweepFrames deletes older screendumps so artDir doesn't fill with
// multi-MB PPMs over a multi-hour install.
func (s *hmpScreen) sweepFrames(keep string) {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	var old []string
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, s.prefix+"-") &&
			(strings.HasSuffix(n, ".ppm") || strings.HasSuffix(n, ".png")) &&
			filepath.Join(s.dir, n) != keep {
			old = append(old, filepath.Join(s.dir, n))
		}
	}
	if len(old) > 4 {
		for _, p := range old[:len(old)-4] {
			_ = os.Remove(p)
		}
	}
}

// frameInfo dumps the screen once and returns dims + content hash.
func (s *hmpScreen) frameInfo() (w, h int, hash string, size int64) {
	p := s.framePath("ppm")
	size = s.dump(p)
	if size == 0 {
		return 0, 0, "", 0
	}
	defer func() {
		// keep the newest few for debugging, drop the rest
		s.sweepFrames(p)
		_ = os.Remove(p)
	}()
	b, err := os.ReadFile(p)
	if err != nil || len(b) < 100 {
		return 0, 0, "", size
	}
	w, h, _, ok := ppmInfo(b)
	if !ok {
		return 0, 0, "", size
	}
	return w, h, fmt.Sprintf("%x", md5.Sum(b)), size
}

// grab dumps the screen and returns the PPM bytes (Terminal check).
func (s *hmpScreen) grab() []byte {
	p := s.framePath("ppm")
	if s.dump(p) == 0 {
		return nil
	}
	defer os.Remove(p)
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	return b
}

// saveFrame writes the current screen to dest for post-mortem debug.
func (s *hmpScreen) saveFrame(dest string) {
	if strings.HasSuffix(dest, ".ppm") {
		s.dump(dest)
		return
	}
	// PNG needs QEMU ≥7.1; fall back to PPM next to it.
	ppm := strings.TrimSuffix(dest, ".png") + ".ppm"
	if err := s.cmd("screendump " + dest + " -f png"); err != nil ||
		!fileNonEmpty(dest) {
		s.dump(ppm)
	}
}

func fileNonEmpty(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Size() > 0
}

// sendkey presses one QEMU key name (ret, esc, ctrl-f2, down, a…).
func (s *hmpScreen) sendkey(key string) {
	_ = s.cmd("sendkey " + key)
}

func (s *hmpScreen) seq(keys []string, delay time.Duration) {
	for _, k := range keys {
		s.sendkey(k)
		time.Sleep(delay)
	}
}

// macCharMap translates typed characters to QEMU sendkey names —
// same namespace qm sendkey uses (both are QEMU KeyValues).
var macCharMap = map[rune]string{
	' ': "spc", '.': "dot", '/': "slash", '-': "minus", '_': "shift-minus",
	',': "comma", ';': "semicolon", ':': "shift-semicolon", '=': "equal",
	'+': "shift-equal", '\'': "apostrophe", '"': "shift-apostrophe",
	'\\': "backslash", '|': "shift-backslash", '*': "shift-8",
	'$': "shift-4", '(': "shift-9", ')': "shift-0", '&': "shift-7",
	'!': "shift-1", '{': "shift-bracket_left", '}': "shift-bracket_right",
	'[': "bracket_left", ']': "bracket_right",
	'<': "shift-comma", '>': "shift-dot", '?': "shift-slash",
	'#': "shift-3", '%': "shift-5", '@': "shift-2", '^': "shift-6",
	'~': "shift-grave_accent", '`': "grave_accent",
}

// typeText types a line into the focused guest window, one sendkey
// per character. Uppercase becomes shift-<lower>; unmapped characters
// are skipped rather than mistyped.
func (s *hmpScreen) typeText(text string, delay time.Duration) {
	for _, ch := range text {
		var key string
		switch {
		case ch >= 'a' && ch <= 'z', ch >= '0' && ch <= '9':
			key = string(ch)
		case ch >= 'A' && ch <= 'Z':
			key = "shift-" + strings.ToLower(string(ch))
		default:
			if k, ok := macCharMap[ch]; ok {
				key = k
			} else {
				continue
			}
		}
		s.sendkey(key)
		time.Sleep(delay)
	}
}

// typeLine types a command and presses ret only after verifying the
// input actually echoed: keystrokes sent before Terminal is ready
// (window visible but app not yet listening) vanish silently — the
// shell still accepts later rets, leaving bare prompts and a command
// that never ran, which is exactly what a headless E2E hit on
// high-sierra. An echoed line adds text rows to the frame; a dropped
// one changes nothing. ctrl-c clears a partially-typed line before
// retrying. Returns false when the text never landed.
func (s *hmpScreen) typeLine(text string, delay time.Duration) bool {
	for attempt := 0; attempt < 3; attempt++ {
		before := ppmTextEdges(s.grab())
		s.typeText(text, delay)
		if ppmTextEdges(s.grab()) > before {
			s.sendkey("ret")
			return true
		}
		s.sendkey("ctrl-c")
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

// ---------- screen-state helpers ----------

// ppmInfo parses a binary PPM (P6) header → (w, h, pixelOffset).
func ppmInfo(b []byte) (w, h, off int, ok bool) {
	fields := []int{}
	pos := 0
	for len(fields) < 3 && pos < len(b) {
		for pos < len(b) && (b[pos] == ' ' || b[pos] == '\n' ||
			b[pos] == '\r' || b[pos] == '\t') {
			pos++
		}
		start := pos
		for pos < len(b) && !(b[pos] == ' ' || b[pos] == '\n' ||
			b[pos] == '\r' || b[pos] == '\t') {
			pos++
		}
		if pos > start {
			if n, err := strconv.Atoi(string(b[start:pos])); err == nil {
				fields = append(fields, n)
			}
		}
	}
	// "P6" is non-numeric so fields = [w, h, maxval].
	if len(fields) >= 3 {
		w, h = fields[0], fields[1]
		off = pos + 1 // single whitespace after maxval
		if off > 0 && off+3 <= len(b) {
			return w, h, off, true
		}
	}
	return 0, 0, 0, false
}

// regionChanged reports whether the screen region used for Terminal
// detection changed between two PPM dumps — port of the Python
// region_changed (left part of screen under the Utilities window).
func regionChanged(before, after []byte) bool {
	aw, ah, aoff, aok := ppmInfo(after)
	bw, bh, boff, bok := ppmInfo(before)
	if !aok || !bok || aw != bw || ah != bh {
		return false
	}
	const (
		left   = 0.05
		top    = 0.15
		right  = 0.30
		bottom = 0.62
		diff   = 4
	)
	changed, total := 0, 0
	for y := int(float64(ah) * top); y < int(float64(ah)*bottom); y += 3 {
		for x := int(float64(aw) * left); x < int(float64(aw)*right); x += 3 {
			i := boff + (y*aw+x)*3
			j := aoff + (y*aw+x)*3
			if i+2 >= len(before) || j+2 >= len(after) {
				continue
			}
			d := 0
			for k := 0; k < 3; k++ {
				dv := int(before[i+k]) - int(after[j+k])
				if dv < 0 {
					dv = -dv
				}
				if dv > d {
					d = dv
				}
			}
			total++
			if d > diff {
				changed++
			}
		}
	}
	return total > 0 && float64(changed)/float64(total) > 0.5
}

// ---------- timing constants (ported from unattended.py) ----------

const (
	macRecoverySettle   = 240 * time.Second
	macStillMax         = 600 * time.Second
	macStillFrames      = 3
	macTerminalPoll     = 2 * time.Second
	macDoneQuiet        = 900 * time.Second
	macDoneMotion       = 120 * time.Second
	macHungStill        = 600 * time.Second
	macPickerRepress    = 30 * time.Second
	macMaxPowerCycles   = 2
	macPollInterval     = 6 * time.Second
	macKeyDelay         = 400 * time.Millisecond
	macTypeDelay        = 120 * time.Millisecond
	macMaxRecoveryReset = 2
	macFirstRebootWait  = 30 * time.Minute
)

// terminalNav is the recovery Utilities-menu path to Terminal proven on
// Ventura-and-later recoveryOS: focus menu bar, walk right to Utilities,
// third item down. Older recoveryOS (Monterey and earlier, incl. 10.13)
// lays the Utilities menu out differently — separators and a different
// item order — so those releases sweep candidates and confirm with a
// shell probe rather than trusting a fixed index.
var terminalNav = []string{"ctrl-f2", "right", "right", "right", "right",
	"down", "down", "down", "ret"}

// macosModernRecoveryNav reports whether a release uses the modern
// (Ventura+) recoveryOS Utilities menu that terminalNav was proven on.
// Everything older gets the legacy candidate sweep.
func macosModernRecoveryNav(release string) bool {
	switch strings.ToLower(release) {
	case "ventura", "sonoma", "sequoia", "tahoe":
		return true
	}
	return false
}

// terminalNavCandidates returns ordered Utilities-menu sequences that
// may reach Terminal on a legacy recoveryOS. On 10.13 the Utilities
// menu is [Startup Security Utility, Network Utility, (RAID Utility),
// Terminal] — Terminal is always last and the only item starting with
// "t", so menu type-ahead "terminal" selects it regardless of item
// count or separators. Because the exact menubar index of Utilities
// varies across releases, each candidate pairs a right-walk count with
// the type-ahead select; non-Utilities menus have no "terminal" item so
// a miss is harmless. Blind down-counts follow as a fallback for
// recoveryOS builds where type-ahead is unreliable.
func terminalNavCandidates(release string) [][]string {
	if macosModernRecoveryNav(release) {
		return [][]string{terminalNav}
	}
	var out [][]string
	for _, rights := range []int{4, 3, 5, 2, 6, 1} {
		seq := []string{"ctrl-f2"}
		for i := 0; i < rights; i++ {
			seq = append(seq, "right")
		}
		seq = append(seq, "down")
		for _, ch := range "terminal" {
			seq = append(seq, string(ch))
		}
		out = append(out, append(seq, "ret"))
	}
	// Fallback: blind item-index sweep on the most likely Utilities
	// position (right x4). Terminal is the last item — index 2 when RAID
	// Utility is hidden, index 3 when it shows — so those come first.
	for _, downs := range []int{2, 3, 4, 1, 5, 0, 6, 7} {
		seq := []string{"ctrl-f2", "right", "right", "right", "right", "down"}
		for i := 0; i < downs; i++ {
			seq = append(seq, "down")
		}
		out = append(out, append(seq, "ret"))
	}
	return out
}

// ---------- driveInstall ----------

func (m *macosRecovery) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	deadline := time.Now().Add(timeout)
	scr, err := newHmpScreen(r)
	if err != nil {
		return err
	}
	defer scr.close()

	// The first stable screen IS the OpenCore picker — calibrate its
	// signature (PPM dims) so later phases can tell picker frames from
	// macOS frames without absolute size assumptions.
	picker := m.calibratePicker(ctx, r, scr, deadline)

	r.e.progress("await-install", "macOS: waiting for OpenCore picker")
	if err := m.bootToTerminal(ctx, r, scr, deadline, picker, 0); err != nil {
		return err
	}

	// Pre-Big-Sur installers have no startosinstall — the install is
	// the InstallAssistant GUI wizard. Share the same Terminal entry
	// then hand off to the wizard driver, which still converges on the
	// shared first-reboot/detach/setup tail.
	if macosWizardInstall(r.p.System.Release) {
		return m.driveWizardInstall(ctx, r, scr, deadline, picker)
	}

	// Stage the phase-2 payload watcher first — on legacy full
	// installers the staged "macOS Install Data" references
	// InstallESDDmg.pkg with a relative URL but never carries the
	// payload itself, and phase 2 then dies with "error loading
	// installer resources". The watcher copies the pkg in as soon as
	// the directory appears. Verified end-to-end on high-sierra.
	// The full install command ships inside the seed ISO — typing
	// 500+ chars drops keystrokes on this guest, a ~100-char fetch
	// line lands reliably and leaves the same observable result.
	r.e.progress("await-install",
		"macOS: fetching qpinst.sh (watcher + startosinstall)")
	if !scr.typeLine(macFetchInstallCmd(r.artPort), macTypeDelay) {
		return fmt.Errorf("macOS: install fetch never reached the shell")
	}

	// First installer reboot → detach recovery so the picker has a
	// single bootable entry (blind selection can then never pick the
	// wrong volume — the failure mode osx-proxmox-next documented).
	if err := m.waitFirstReboot(ctx, r, scr, deadline, picker); err != nil {
		return err
	}
	img := confGet(r.confPath, "img")
	// A picker frame means the guest really rebooted — but if the
	// install target was never written the "install" did not run and
	// detaching recovery would only move the failure to an unbootable
	// disk. Surface the screen and fail here instead.
	if !r.systemDiskWritten() {
		scr.saveFrame(filepath.Join(r.artDir, "install-empty-disk.ppm"))
		return fmt.Errorf("macOS: installer rebooted but target disk is empty — install did not run")
	}
	r.e.progress("await-install",
		"macOS: first reboot — detaching recovery media")
	if err := m.detachRecovery(ctx, r); err != nil {
		return err
	}

	if err := m.rideReboots(ctx, r, scr, deadline, picker); err != nil {
		return err
	}
	return m.runGuestSetup(ctx, r, deadline, img)
}

// pickerSig is the OpenCore picker fingerprint: the PPM dims the
// picker renders at plus the last content hash (stillness check).
type pickerSig struct {
	w, h     int
	lastHash string
}

// calibratePicker waits for the first non-empty screendump and
// records its dims — that screen is the picker (or firmware, which
// shares the dims; either way "big still frame" = needs a ret).
func (m *macosRecovery) calibratePicker(ctx context.Context, r *runCtx,
	scr *hmpScreen, deadline time.Time) pickerSig {
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return pickerSig{}
		default:
		}
		w, h, hash, _ := scr.frameInfo()
		if w > 0 && hash != "" {
			return pickerSig{w: w, h: h, lastHash: hash}
		}
		time.Sleep(2 * time.Second)
	}
	return pickerSig{}
}

// isPicker reports whether the current screen is the boot picker:
// same dims as calibrated AND still across two samples. Dims alone
// can't distinguish a parked picker from an idle macOS screen at the
// same resolution; stillness is what a picker always shows (it only
// moves when pressed).
func (m *macosRecovery) isPicker(scr *hmpScreen, sig *pickerSig) bool {
	if sig.w == 0 {
		return false
	}
	w, h, hash, _ := scr.frameInfo()
	if w != sig.w || h != sig.h || hash == "" {
		return false
	}
	still := hash == sig.lastHash
	sig.lastHash = hash
	return still
}

// advancePicker waits out the picker and selects entry `downs`
// (0 = first). Returns when the screen leaves picker dims.
func (m *macosRecovery) advancePicker(ctx context.Context, r *runCtx,
	scr *hmpScreen, sig *pickerSig, downs int, deadline time.Time) error {
	lastPress := time.Now().Add(-macPickerRepress)
	first := true
	for {
		if time.Now().After(deadline) {
			return fmt.Errorf("macOS: picker never left before deadline")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if !m.isPicker(scr, sig) {
			return nil
		}
		if time.Since(lastPress) >= macPickerRepress {
			// Downs only on the first press: if a ret is ever dropped
			// the highlight must not drift to a later entry on the
			// next cycle — ret alone re-selects the same entry.
			if first {
				for i := 0; i < downs; i++ {
					scr.sendkey("down")
					time.Sleep(macKeyDelay)
				}
				first = false
			}
			scr.sendkey("ret")
			lastPress = time.Now()
		}
		time.Sleep(macPollInterval)
	}
}

// bootToTerminal gets from picker to an open Terminal window:
// advance picker (entry `downs`), settle, wait for stillness, then
// Utilities-nav with region-change verification.
func (m *macosRecovery) bootToTerminal(ctx context.Context, r *runCtx,
	scr *hmpScreen, deadline time.Time, sig pickerSig, downs int) error {
	psig := sig
	for resets := 0; ; resets++ {
		if err := m.advancePicker(ctx, r, scr, &psig, downs, deadline); err != nil {
			return err
		}
		r.e.progress("await-install", "macOS: recovery booting — settling")
		// Settle window: if the picker dims come back the guest reset
		// instead of booting recovery — retry the picker advance.
		settleDeadline := time.Now().Add(macRecoverySettle)
		reset := false
		for time.Now().Before(settleDeadline) {
			if r.qemuDead() {
				return fmt.Errorf("macOS: guest exited during recovery boot")
			}
			if psig.w > 0 && scr.isPickerProbe(&psig) {
				reset = true
				break
			}
			time.Sleep(macPollInterval)
		}
		if reset {
			if resets >= macMaxRecoveryReset {
				return fmt.Errorf("macOS: guest kept resetting to picker")
			}
			r.e.progress("await-install",
				"macOS: reset to picker — re-selecting recovery")
			continue
		}
		m.waitStill(ctx, r, scr, &psig)
		break
	}

	r.e.progress("await-install", "macOS: opening Terminal via Utilities")
	if !macosModernRecoveryNav(r.p.System.Release) {
		return m.bootToTerminalLegacy(ctx, r, scr, deadline)
	}
	baseline := scr.grab()
	for attempt := 0; attempt < 3; attempt++ {
		wait := time.Duration([]int{10, 30, 60}[attempt]) * time.Second
		scr.seq(terminalNav, macKeyDelay)
		if len(baseline) == 0 {
			time.Sleep(wait)
			return nil
		}
		opened := false
		tEnd := time.Now().Add(wait)
		for time.Now().Before(tEnd) {
			time.Sleep(macTerminalPoll)
			if regionChanged(baseline, scr.grab()) {
				time.Sleep(3 * time.Second)
				opened = true
				break
			}
		}
		if opened {
			return nil
		}
		if attempt < 2 {
			r.e.progress("await-install",
				"macOS: Terminal did not open — retrying Utilities nav")
			scr.seq([]string{"esc", "esc"}, macKeyDelay)
		}
	}
	return fmt.Errorf("macOS: Terminal never opened from Utilities menu")
}

// bootToTerminalLegacy sweeps Utilities-menu candidates on pre-Ventura
// recoveryOS, confirming each with a shell probe (typing `ls /` must
// print rows) instead of the fixed-index + screen-region heuristic the
// modern menu needs. Wrong picks that open a GUI app fail the probe and
// the next candidate runs after an esc pair closes the stray window.
func (m *macosRecovery) bootToTerminalLegacy(ctx context.Context, r *runCtx,
	scr *hmpScreen, deadline time.Time) error {
	cands := terminalNavCandidates(r.p.System.Release)
	for i, nav := range cands {
		if !time.Now().Before(deadline) {
			return fmt.Errorf("macOS: Terminal never opened from Utilities menu")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if r.qemuDead() {
			return fmt.Errorf("macOS: guest exited during Terminal navigation")
		}
		r.e.progress("await-install", fmt.Sprintf(
			"macOS: trying Utilities Terminal nav %d/%d", i+1, len(cands)))
		scr.seq(nav, macKeyDelay)
		opened := false
		for probe := 0; probe < 3 && !opened; probe++ {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
			}
			opened = scr.shellProbe()
		}
		if opened {
			return nil
		}
		scr.seq([]string{"esc", "esc"}, macKeyDelay)
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("macOS: Terminal never opened from Utilities menu")
}

// shellProbe types `ls /` into the focused window and reports whether
// the screen gained a shell-like number of text rows. A real Terminal
// prints ~15-20 directory entries; a GUI app ignores the keystrokes and
// leaves the row count flat. This is the confirmation the narrow
// regionChanged region cannot give on recoveryOS versions whose
// Terminal window opens outside x∈[5%,30%].
func (s *hmpScreen) shellProbe() bool {
	before := ppmTextEdges(s.grab())
	s.typeText("ls /", macTypeDelay)
	s.sendkey("ret")
	time.Sleep(1800 * time.Millisecond)
	after := ppmTextEdges(s.grab())
	return after-before >= 15
}

// ppmTextEdges counts PPM rows that look like a line of text: rows with
// enough horizontal luminance edges (character strokes) to be a glyph
// row rather than a solid background band. Theme-agnostic — works for
// light-on-dark and dark-on-light text.
func ppmTextEdges(b []byte) int {
	w, h, off, ok := ppmInfo(b)
	if !ok || w <= 1 {
		return 0
	}
	rows := 0
	for y := 0; y < h; y += 2 {
		edges := 0
		for x := 1; x < w; x += 2 {
			i := off + (y*w+x)*3
			j := off + (y*w+x-1)*3
			if i+2 >= len(b) || j+2 >= len(b) {
				continue
			}
			d := abs3(int(b[i])-int(b[j])) +
				abs3(int(b[i+1])-int(b[j+1])) +
				abs3(int(b[i+2])-int(b[j+2]))
			if d > 120 {
				edges++
			}
		}
		if edges >= 8 {
			rows++
		}
	}
	return rows
}

func abs3(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// isPickerProbe is isPicker without mutating lastHash — used inside
// the settle window where we only want to detect a picker return.
func (s *hmpScreen) isPickerProbe(sig *pickerSig) bool {
	w, h, hash, _ := s.frameInfo()
	if w != sig.w || h != sig.h || hash == "" {
		return false
	}
	return hash == sig.lastHash
}

// waitStill holds until the screen stops animating (3 identical
// frames) or the still-max elapses.
func (m *macosRecovery) waitStill(ctx context.Context, r *runCtx,
	scr *hmpScreen, sig *pickerSig) {
	deadline := time.Now().Add(macStillMax)
	seen := ""
	still := 0
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if m.isPicker(scr, sig) {
			return // picker came back — caller's loop handles it
		}
		time.Sleep(macPollInterval)
		_, _, cur, _ := scr.frameInfo()
		if cur != "" && cur == seen {
			still++
			if still >= macStillFrames {
				return
			}
		} else {
			seen, still = cur, 1
		}
	}
	r.e.progress("await-install",
		"macOS: recovery screen still moving — navigating anyway")
}

// systemDiskWritten reports whether the install-target disk has grown
// well past a fresh qcow2 — proof the installer actually wrote to it.
// The recovery flow drops installer media before the second boot, so
// an empty target means the install never ran and detaching recovery
// would strand the guest on an unbootable disk. A never-written qcow2
// is ~197 KB (header + a few metadata clusters) and a bare eraseDisk
// APFS container stays in the low tens of MB; a real install writes
// GBs, so 256 MiB cleanly separates "only partitioned" from "install
// ran".
func (r *runCtx) systemDiskWritten() bool {
	d := confGet(r.confPath, "disk_img")
	if d == "" {
		return false
	}
	if !filepath.IsAbs(d) {
		d = filepath.Join(r.vmDir, d)
	}
	fi, err := os.Stat(d)
	if err != nil {
		return false
	}
	return fi.Size() > 256<<20
}

// qemuDead reports whether the QEMU process this run spawned is gone —
// a clean guest exit (shutdown, panic reset with -no-reboot, OOM kill)
// must abort the wait loops instead of leaving them polling frames of
// a dead VM. Verified live: a headless-shutdown script inside the
// install media made QEMU exit cleanly at ~2min and await-install sat
// through the whole settle window without noticing.
func (r *runCtx) qemuDead() bool {
	pid := int(r.qemuPID.Load())
	return pid > 0 && !pidAlive(pid)
}

// waitFirstReboot holds until the installer reboots the guest: a
// picker-dims frame, or a long-still screen (wedged EFI restart).
func (m *macosRecovery) waitFirstReboot(ctx context.Context, r *runCtx,
	scr *hmpScreen, deadline time.Time, sig pickerSig) error {
	r.e.progress("await-install",
		"macOS: installer running — waiting for first reboot")
	psig := sig
	inner := time.Now().Add(macFirstRebootWait)
	if deadline.Before(inner) {
		inner = deadline
	}
	seen := ""
	lastChange := time.Now()
	stalledShot := false
	for time.Now().Before(inner) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if m.isPicker(scr, &psig) {
			return nil
		}
		_, _, h, _ := scr.frameInfo()
		if h != "" && h != seen {
			seen, lastChange = h, time.Now()
		} else if h != "" && time.Since(lastChange) > macHungStill {
			// A still screen only means "rebooted" once the installer
			// has actually written the target disk — a static Terminal
			// (a stalled download, or an eraseDisk/startosinstall line
			// that failed) looks identical but leaves SystemDisk.qcow2
			// at its fresh ~197 KB size. Detaching recovery then would
			// strand the guest on an empty disk, so keep waiting and
			// grab a frame as evidence of what Terminal showed.
			if !r.systemDiskWritten() {
				if !stalledShot {
					stalledShot = true
					scr.saveFrame(filepath.Join(r.artDir, "install-stalled.ppm"))
					r.e.progress("await-install",
						"macOS: install screen still — target disk not written, waiting")
				}
				lastChange = time.Now()
				time.Sleep(macPollInterval)
				continue
			}
			r.e.progress("await-install",
				"macOS: guest froze restarting — power-cycling")
			return nil
		}
		time.Sleep(macPollInterval)
	}
	return fmt.Errorf("macOS: no installer reboot within deadline")
}

// detachRecovery powers the VM off, drops img= from the conf and
// relaunches — the picker then has a single bootable entry.
func (m *macosRecovery) detachRecovery(ctx context.Context, r *runCtx) error {
	r.shutdownVM()
	if err := waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute); err != nil {
		return err
	}
	if err := confDrop(r.confPath, "img"); err != nil {
		return fmt.Errorf("drop img=: %w", err)
	}
	r.e.progress("await-install", "macOS: recovery detached — relaunching")
	return r.launch(ctx)
}

// rideReboots keeps the picker advancing (ret on picker frames) until
// the guest sits quiet at Setup Assistant: no picker frames for
// macDoneQuiet while the screen still moves (menu-bar clock).
func (m *macosRecovery) rideReboots(ctx context.Context, r *runCtx,
	scr *hmpScreen, deadline time.Time, sig pickerSig) error {
	start := time.Now()
	boots := 0
	lastBig := time.Now()
	lastChange := time.Now()
	lastPress := time.Now().Add(-macPickerRepress)
	cycles := 0
	seen := ""
	psig := sig
	for time.Now().Before(deadline) && time.Since(start) < 3*time.Hour {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if m.isPicker(scr, &psig) {
			lastBig = time.Now()
			_, _, h, _ := scr.frameInfo()
			changed := h != "" && h != seen
			if changed {
				seen = h
				lastChange = time.Now()
				boots++
				time.Sleep(2 * time.Second)
				scr.sendkey("ret")
				lastPress = time.Now()
				r.e.progress("await-install",
					fmt.Sprintf("macOS: boot entry confirmed (%d)", boots))
				time.Sleep(macPickerRepress)
			} else if time.Since(lastPress) >= macPickerRepress {
				scr.sendkey("ret")
				lastPress = time.Now()
			}
		} else {
			_, _, h, _ := scr.frameInfo()
			if h != "" && h != seen {
				seen = h
				lastChange = time.Now()
			}
			if boots >= 1 && time.Since(lastBig) > macDoneQuiet &&
				time.Since(lastChange) <= macDoneMotion {
				r.e.progress("await-install",
					"macOS: install complete — Setup Assistant on console")
				return nil
			}
			if boots >= 1 && time.Since(lastChange) > macHungStill {
				if cycles >= macMaxPowerCycles {
					return fmt.Errorf("macOS: guest appears hung")
				}
				cycles++
				r.e.progress("await-install",
					"macOS: guest wedged — power-cycling")
				if err := m.powerCycle(ctx, r, &scr); err != nil {
					return err
				}
				lastChange, lastBig, seen = time.Now(), time.Now(), ""
			}
		}
		time.Sleep(macPollInterval)
	}
	return fmt.Errorf("macOS: install did not finish within budget")
}

// powerCycle stop/starts the VM (a reset can't clear an MP
// rendezvous wedge — only a full stop/start does) and reopens the
// monitor socket.
func (m *macosRecovery) powerCycle(ctx context.Context, r *runCtx,
	scr **hmpScreen) error {
	r.shutdownVM()
	if err := waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 2*time.Minute); err != nil {
		return err
	}
	if err := r.launch(ctx); err != nil {
		return err
	}
	(*scr).close()
	var err error
	*scr, err = newHmpScreen(r)
	return err
}

// runGuestSetup is phase B: power off the Setup-Assistant guest,
// re-attach RecoveryImage, boot recovery again, open Terminal and run
// macsetup.sh — creating the user, skipping Setup Assistant and
// enabling sshd before the installed system ever boots.
func (m *macosRecovery) runGuestSetup(ctx context.Context, r *runCtx,
	deadline time.Time, img string) error {
	r.e.progress("await-install",
		"macOS: powering off to re-enter recovery for guest setup")
	r.shutdownVM()
	if err := waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute); err != nil {
		return err
	}
	if img != "" {
		if err := confSet(r.confPath, map[string]string{"img": img}); err != nil {
			return fmt.Errorf("re-attach img=: %w", err)
		}
	}
	if err := r.launch(ctx); err != nil {
		return err
	}
	scr, err := newHmpScreen(r)
	if err != nil {
		return err
	}
	defer scr.close()

	sig := m.calibratePicker(ctx, r, scr, deadline)
	// Two bootable entries now (recovery + installed macOS): try each
	// picker position until Terminal verification proves recoveryOS —
	// the installed system has no Utilities menu, so a wrong entry
	// simply fails the Terminal check and we power-cycle to the next.
	inRecovery := false
	for pos := 0; pos < 3 && !inRecovery; pos++ {
		if time.Now().After(deadline) {
			return fmt.Errorf("macOS: guest-setup deadline")
		}
		r.e.progress("await-install",
			fmt.Sprintf("macOS: guest setup — trying picker entry %d", pos+1))
		if err := m.bootToTerminal(ctx, r, scr, deadline, sig, pos); err != nil {
			r.e.progress("await-install",
				"macOS: not recoveryOS — trying next picker entry")
			if err := m.powerCycle(ctx, r, &scr); err != nil {
				return err
			}
			sig = m.calibratePicker(ctx, r, scr, deadline)
			continue
		}
		inRecovery = true
	}
	if !inRecovery {
		return fmt.Errorf("macOS: could not reach recoveryOS for guest setup")
	}

	// Terminal open in recoveryOS — fetch and run macsetup.sh. The
	// seed ISO mounts at /Volumes/MACSETUP when virtio-cdrom works;
	// curl over slirp is the fallback.
	// Only run in recoveryOS — /Install macOS *.app exists solely in
	// the recovery ramdisk. If a wrong picker entry landed on the
	// installed system this guard exits instead of running the
	// payload against the live volumes.
	setupCmd := fmt.Sprintf(
		`ls -d "/Install macOS "*.app >/dev/null 2>&1 && { `+
			`f=$(ls /Volumes/*/macsetup.sh 2>/dev/null | head -1); `+
			`if [ -n "$f" ]; then bash "$f"; `+
			`else curl -fsS http://10.0.2.2:%d/macsetup.sh | bash; fi; `+
			`} || echo "__NOT_RECOVERY__"`,
		r.artPort)
	r.e.progress("await-install", "macOS: running macsetup.sh in recovery")
	if !scr.typeLine(setupCmd, macTypeDelay) {
		return fmt.Errorf("macOS: setup command never reached the shell")
	}

	// The script ends with `shutdown -h now`; if it doesn't take,
	// power off from the host after a grace window.
	wait := time.Now().Add(8 * time.Minute)
	for time.Now().Before(wait) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if pid := readPidFile(r.vmDir, r.vmName); pid > 0 && !pidAlive(pid) {
			r.e.progress("await-install",
				"macOS: guest setup complete — VM off")
			return nil
		}
		time.Sleep(5 * time.Second)
	}
	r.e.progress("await-install",
		"macOS: setup script did not power off — forcing")
	r.shutdownVM()
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
}

// streamCopy copies src→dst in 4MiB chunks — the cross-filesystem
// fallback when hardlinking a multi-GB payload piece into artDir.
func streamCopy(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	cerr := out.Close()
	if err != nil {
		os.Remove(dst)
		return err
	}
	return cerr
}

// ---------- helpers ----------

// confDiskSizeGB reads disk_size= ("64G") and returns the decimal GB
// string diskutil prints (GiB × 1.073741824, one decimal) — the awk
// match in the erase command needs that exact rendering.
func confDiskSizeGB(confPath string) string {
	d := confGet(confPath, "disk_size")
	if d == "" {
		d = "128G"
	}
	g := ramGiB(d) // same GiB parser
	if g <= 0 {
		return ""
	}
	return strconv.FormatFloat(float64(g)*1.073741824, 'f', 1, 64)
}

// renderInstallScript builds qpinst.sh: the payload watcher plus the
// release-appropriate install command (wizard vs startosinstall),
// resolved against the conf's target disk size.
func (m *macosRecovery) renderInstallScript(r *runCtx) string {
	diskGB := confDiskSizeGB(r.confPath)
	cmd := macEraseInstallCommand(diskGB)
	if macosWizardInstall(r.p.System.Release) {
		cmd = macWizardInstallCommand(diskGB)
	} else if macosIAEra(r.p.System.Release) {
		cmd = macExpandInstallCommand(diskGB, r.artPort)
	}
	return "#!/bin/bash\nset -x\n" + macPayloadWatcher(r.artPort) + "\n" + cmd + "\n"
}

// macFetchInstallCmd is the short Terminal line that runs qpinst.sh
// from the seed ISO, with the slirp HTTP server as fallback — short
// enough to type reliably on recoveryOS.
func macFetchInstallCmd(port int) string {
	return fmt.Sprintf(
		`f=$(ls /Volumes/*/qpinst.sh 2>/dev/null|head -1);`+
			`[ -n "$f" ]&&bash "$f"||curl -fs http://10.0.2.2:%d/qpinst.sh|bash`, port)
}

// macPayloadWatcher is a self-contained background watcher run inside
// qpinst.sh before the install command: it waits for the staged
// "macOS Install Data" directory to appear on the target volume and
// fills it with the payload pieces phase 2 resolves through
// InstallInfo.plist's relative URLs. Two sources, in order: the
// recovery app's SharedSupport (empty on genuine recovery media —
// kept for assembled/full-installer images) and the seed HTTP server
// at 10.0.2.2 (quickget's sucatalog payload pass). Only missing files
// are written — the installer's own staged InstallInfo.plist wins.
// Verified live on high-sierra: staging InstallESDDmg.pkg turned
// "error loading installer resources" into a completed install.
func macPayloadWatcher(port int) string {
	// Bounded (~50 min) so a never-staged install doesn't leak a sleep
	// loop for the life of the boot. The fixed name list covers both
	// payload eras — InstallESDDmg.pkg (sierra+ full installers) and
	// bare InstallESD.dmg (lion..el-capitan) — plus the chunklist
	// InstallInfo.plist references on releases that verify chunks.
	return `( a=$(ls -d "/Install macOS "*.app 2>/dev/null | head -1); ` +
		`n=0; while [ ! -d "/Volumes/MACOS/macOS Install Data" ] && ` +
		`[ $n -lt 300 ]; do sleep 10; n=$((n+1)); done; sleep 5; ` +
		`D="/Volumes/MACOS/macOS Install Data"; ` +
		`for s in "$a/Contents/SharedSupport/"InstallESD*; do ` +
		`[ -f "$s" ] || continue; b=$(basename "$s"); ` +
		`[ -f "$D/$b" ] || { cp "$s" "$D/$b" && echo "QSPKG staged $b"; }; ` +
		`done; ` +
		`for b in InstallESDDmg.pkg InstallESDDmg.chunklist ` +
		`InstallESD.dmg InstallESD.chunklist InstallInfo.plist; do ` +
		`[ -f "$D/$b" ] && continue; ` +
		`curl -fs -o "$D/$b" http://10.0.2.2:` +
		fmt.Sprintf("%d", port) +
		`/$b && echo "QSPKG fetched $b"; ` +
		`done ) >/tmp/qpstage.log 2>&1 &`
}

// macEraseInstallCommand is one Terminal line: pick the target disk
// by its diskutil size (never a hardcoded device), erase it as APFS
// "MACOS", then run the non-interactive installer from the
// recovery-bundled Install macOS.app. The awk compares the size
// field numerically (substring regexes misfire on "1137.4"-style
// neighbours) and falls back to the largest GB disk — in these VMs
// the only big disk is the install target (recovery ~2 GB, OpenCore
// ESP ~240 MB).
// macosIAEra reports whether the release's installer payload arrives
// as InstallAssistant.pkg (big-sur onward) rather than InstallESD*
// pieces — mirrors quickget's sucatalog resolution.
func macosIAEra(release string) bool {
	switch strings.ToLower(strings.TrimSpace(release)) {
	case "big-sur", "monterey", "ventura", "sonoma", "sequoia", "tahoe":
		return true
	}
	return false
}

// macExpandInstallCommand is the InstallAssistant-era install: erase
// the target, fetch InstallAssistant.pkg over slirp, expand it with
// the recovery-bundled pkgutil, and run startosinstall from the
// fully-staged app. Falls back to the recovery stub app (online
// install) when the pkg was never provisioned — the guest still has
// network through slirp.
func macExpandInstallCommand(sizeGB string, port int) string {
	return fmt.Sprintf(
		`d=$(diskutil list | awk -v t='%s' `+
			`'$1 ~ /^[0-9]+:$/ {for(i=3;i<=NF;i++) if($i=="GB"){s=$(i-1); `+
			`gsub(/\*/,"",s); if(s+0>=t-0.05 && s+0<=t+0.05){print $NF; exit}}}'); `+
			`[ -n "$d" ] || `+
			`d=$(diskutil list | awk `+
			`'$1 ~ /^[0-9]+:$/ {for(i=3;i<=NF;i++) if($i=="GB"){s=$(i-1); `+
			`gsub(/\*/,"",s); if(s+0>m){m=s+0; id=$NF}}} END{print id}'); `+
			`echo "QSCMD disk=$d"; `+
			`[ -n "$d" ] && diskutil eraseDisk APFS MACOS "$d" && `+
			`echo "QSCMD erased" && `+
			`a=""; `+
			`if curl -fs -o /Volumes/MACOS/ia.pkg `+
			`http://10.0.2.2:%d/InstallAssistant.pkg; then `+
			`pkgutil --expand-full /Volumes/MACOS/ia.pkg /Volumes/MACOS/iax && `+
			`a=$(ls -d "/Volumes/MACOS/iax/"*/Payload/"Install "*.app `+
			`"/Volumes/MACOS/iax/Install "*.app 2>/dev/null | head -1); `+
			`fi; `+
			`[ -z "$a" ] && a=$(ls -d "/Install macOS "*.app | head -1); `+
			`echo "QSCMD app=$a"; `+
			`"$a/Contents/Resources/startosinstall" --agreetolicense `+
			`--applicationpath "$a" --volume /Volumes/MACOS --nointeraction`,
		sizeGB, port)
}

// macEraseInstallCommand is one Terminal line: pick the target disk
// by its diskutil size (never a hardcoded device), erase it as APFS
// "MACOS", then run the non-interactive installer from the
// recovery-bundled Install macOS.app. The awk compares the size
// field numerically (substring regexes misfire on "1137.4"-style
// neighbours) and falls back to the largest GB disk — in these VMs
// the only big disk is the install target (recovery ~2 GB, OpenCore
// ESP ~240 MB).
func macEraseInstallCommand(sizeGB string) string {
	return fmt.Sprintf(
		`a="/Install macOS "*.app; [ -d "$a" ] || `+
			`a=$(ls -d "/Install macOS "*.app 2>/dev/null | head -1); `+
			`echo "QSCMD app=$a"; `+
			`d=$(diskutil list | awk -v t='%s' `+
			`'$1 ~ /^[0-9]+:$/ {for(i=3;i<=NF;i++) if($i=="GB"){s=$(i-1); `+
			`gsub(/\*/,"",s); if(s+0>=t-0.05 && s+0<=t+0.05){print $NF; exit}}}'); `+
			`[ -n "$d" ] || `+
			`d=$(diskutil list | awk `+
			`'$1 ~ /^[0-9]+:$/ {for(i=3;i<=NF;i++) if($i=="GB"){s=$(i-1); `+
			`gsub(/\*/,"",s); if(s+0>m){m=s+0; id=$NF}}} END{print id}'); `+
			`echo "QSCMD disk=$d"; `+
			`[ -n "$d" ] && `+
			`diskutil eraseDisk APFS MACOS "$d" && `+
			`echo "QSCMD erased" && `+
			`"$a/Contents/Resources/startosinstall" --agreetolicense `+
			`--volume /Volumes/MACOS --nointeraction`,
		sizeGB)
}
