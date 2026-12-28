package main

// provider_serial_macos_wizard.go: pre-Big-Sur macOS installers ship no
// `startosinstall` — the only install path is the InstallAssistant GUI
// wizard (Language → Welcome → License → Disk Select → Install →
// restart). This file drives that wizard through the same HMP screen
// primitives the rest of the provider uses, adding absolute-pointer
// mouse input for the buttons/rows the keyboard cannot reliably reach.
//
// Safety model (mirrors the Terminal/shellProbe philosophy): the driver
// never blind-sweeps. Every action is followed by a screen-change
// check, install progress is confirmed host-side by systemDiskWritten()
// (the only trustworthy "the target is being written" signal), and any
// ambiguous or stuck state saves an evidence frame and fails rather
// than guessing at Restart/Erase controls.

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// ---------- mouse primitives ----------

// mouseMove positions the absolute pointer. The VM uses usb-tablet, so
// HMP mouse_move takes guest pixel coordinates (0..w-1, 0..h-1).
func (s *hmpScreen) mouseMove(x, y int) {
	_ = s.cmd(fmt.Sprintf("mouse_move %d %d", x, y))
}

// mouseClick moves to (x,y) and presses+releases the left button.
func (s *hmpScreen) mouseClick(x, y int) {
	s.mouseMove(x, y)
	time.Sleep(150 * time.Millisecond)
	_ = s.cmd("mouse_button 1")
	time.Sleep(140 * time.Millisecond)
	_ = s.cmd("mouse_button 0")
}

// ---------- wizard step model ----------

// wizStep is the coarse InstallAssistant phase the current frame
// resembles. The classifier is deliberately conservative: when the
// signature is ambiguous it returns wizUnknown and the driver falls
// back to a generic advance rather than misfiring on Restart/Erase.
type wizStep int

const (
	wizUnknown  wizStep = iota
	wizLanguage         // Language Chooser / Welcome intro
	wizLicense          // license text + Agree/Disagree
	wizDiskPick         // target-disk list + Install/Continue
	wizProgress         // install running (progress bar / "Installing…")
	wizDone             // "Install Succeeded" / restart prompt
)

// classifyWizard inspects a PPM dump and returns the wizard phase it
// most likely shows. Thresholds are calibrated against the 10.13
// InstallAssistant frames captured during diagnosis; they err toward
// wizUnknown so the driver never acts on a guess.
func classifyWizard(b []byte) wizStep {
	w, h, off, ok := ppmInfo(b)
	if !ok || w < 200 || h < 200 {
		return wizUnknown
	}
	_ = off
	// Text density: license pages are wall-of-text; disk-pick has a
	// modest list; progress has almost none.
	textRows := ppmTextEdges(b)

	// Progress bar: scan the vertical middle band for a long run of
	// near-uniform non-background pixels (the filled portion).
	progress := hasProgressBar(b, w, h)
	if progress {
		return wizProgress
	}

	// List density: count rows in the central column with several
	// discrete dark/light transitions typical of selectable rows.
	listRows := countListRows(b, w, h)

	switch {
	case textRows >= 40 && listRows < 4:
		return wizLicense // dense prose, few controls
	case listRows >= 4 && textRows < 60:
		return wizDiskPick
	case textRows >= 12:
		return wizLanguage
	default:
		return wizUnknown
	}
}

// hasProgressBar reports whether a wide horizontal band of fairly
// uniform saturated pixels sits in the middle third of the frame —
// the InstallAssistant progress bar. Deliberately strict to avoid
// matching window chrome.
func hasProgressBar(b []byte, w, h int) bool {
	_, _, off, ok := ppmInfo(b)
	if !ok {
		return false
	}
	// Scan a few rows through the vertical centre for a contiguous
	// run of "accent" pixels (saturated, not grey chrome).
	for y := h / 3; y < 2*h/3; y += h / 40 {
		run := 0
		for x := w / 4; x < 3*w/4; x += 2 {
			i := off + (y*w+x)*3
			if i+2 >= len(b) {
				break
			}
			r, g, bl := int(b[i]), int(b[i+1]), int(b[i+2])
			// accent ≈ one channel clearly dominant, mid brightness
			mx := max3(r, g, bl)
			mn := min3(r, g, bl)
			if mx > 90 && mx-mn > 50 {
				run++
				continue
			}
			if run > w/8 {
				return true
			}
			run = 0
		}
		// The band may fill the whole scan width — validate the
		// trailing run the inner loop never broke on.
		if run > w/8 {
			return true
		}
	}
	return false
}

// countListRows counts rows in the central window column that contain
// several separated text clusters — the signature of a selectable
// list (disk names, volumes) rather than prose or a button row.
func countListRows(b []byte, w, h int) int {
	_, _, off, ok := ppmInfo(b)
	if !ok {
		return 0
	}
	rows := 0
	for y := h / 5; y < 4*h/5; y += 3 {
		edges := 0
		for x := w / 3; x < 2*w/3; x += 2 {
			i := off + (y*w+x)*3
			j := off + (y*w+x-1)*3
			if i+2 >= len(b) || j+2 >= len(b) {
				break
			}
			d := abs3(int(b[i])-int(b[j])) +
				abs3(int(b[i+1])-int(b[j+1])) +
				abs3(int(b[i+2])-int(b[j+2]))
			if d > 120 {
				edges++
			}
		}
		// A list row has a modest number of glyph clusters; prose rows
		// are denser, blank rows none.
		if edges >= 6 && edges <= 40 {
			rows++
		}
	}
	return rows / 3 // sampled every 3px → ~rows
}

func max3(a, b, c int) int {
	if a > b {
		if a > c {
			return a
		}
		return c
	}
	if b > c {
		return b
	}
	return c
}

func min3(a, b, c int) int {
	if a < b {
		if a < c {
			return a
		}
		return c
	}
	if b < c {
		return b
	}
	return c
}

// ---------- wizard driver ----------

// wizAction is one candidate "move forward" input. keys runs a
// sendkey sequence; click (when non-nil) is an absolute mouse click.
// The driver tries actions in order and keeps whichever produced a
// screen change.
type wizAction struct {
	keys  []string
	click *struct{ x, y int }
}

// primaryButton returns a click point for the wizard's rightmost
// bottom "primary" button. Coordinates are fractions of the frame so
// they track the window regardless of exact placement; the 10.13
// wizard keeps Continue/Install/Agree in the lower-right of the
// window which itself sits centred.
func primaryButton(w, h int) (int, int) {
	return int(float64(w) * 0.62), int(float64(h) * 0.88)
}

// diskRowClick returns a point on the first selectable row of the
// disk-pick list — upper-middle of the window where the volume list
// renders.
func diskRowClick(w, h int) (int, int) {
	return int(float64(w) * 0.5), int(float64(h) * 0.42)
}

// screenChanged reports whether the frame hash moved since `prev`.
func (s *hmpScreen) screenChanged(prev string, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		_, _, h, _ := s.frameInfo()
		if h != "" && h != prev {
			return true
		}
		time.Sleep(700 * time.Millisecond)
	}
	return false
}

// wizardAdvance issues one forward action and reports success. It
// captures the pre-action hash, fires the action, then polls for a
// changed frame — the only proof the wizard actually transitioned.
func (m *macosRecovery) wizardAdvance(ctx context.Context, r *runCtx,
	scr *hmpScreen, act wizAction, wait time.Duration) bool {
	_, _, prev, _ := scr.frameInfo()
	for _, k := range act.keys {
		scr.sendkey(k)
		time.Sleep(macKeyDelay)
	}
	if act.click != nil {
		scr.mouseClick(act.click.x, act.click.y)
	}
	return scr.screenChanged(prev, wait)
}

// macWizardInstallCommand is the Terminal line that prepares the
// target and launches the GUI installer: erase the largest disk as
// JHFS+ "MACOS" (the format pre-Big-Sur installers expect and the one
// OSX-KVM uses), then exec InstallAssistant from the booted
// BaseSystem .app. Returns the command string for typeText.
func macWizardInstallCommand(sizeGB string) string {
	return fmt.Sprintf(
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
			`[ -n "$d" ] && diskutil eraseDisk JHFS+ MACOS "$d"; `+
			`sleep 2; `+
			// Launch InstallAssistant detached so it survives the shells
			// below, then quit BOTH covering apps: direct exec does
			// not activate a GUI app the way LaunchServices/`open` does,
			// so the wizard only takes keyboard focus once it is the sole
			// frontmost window. usb-tablet never reaches this guest and
			// osascript/open are absent from the minimal BaseSystem, so a
			// lone window is the only reliable focus path.
			`"$a/Contents/MacOS/InstallAssistant" >/tmp/ia.log 2>&1 & disown; `+
			`sleep 5; killall Terminal 2>/dev/null; `+
			`killall "macOS Utilities" 2>/dev/null; `+
			`kill $(ps ax 2>/dev/null | awk `+
			`'/Terminal\.app|Utilities\.app/ && !/awk/{print $1}') 2>/dev/null`,
		sizeGB)
}

// macosWizardInstall reports whether a release installs through the
// InstallAssistant GUI rather than startosinstall — every pre-Big-Sur
// release whose media is a full installer / legacy recoveryOS. Catalog
// names are the unhyphenated forms (mountainlion, elcapitan); the
// dashed aliases stay accepted for profiles written against version
// strings.
func macosWizardInstall(release string) bool {
	switch strings.ToLower(strings.TrimSpace(release)) {
	case "lion", "mountain-lion", "mountainlion", "mavericks", "yosemite",
		"el-capitan", "elcapitan", "sierra", "high-sierra", "mojave",
		"catalina", "big-sur", "monterey":
		return true
	}
	return false
}

// macosVirtioNet reports whether a release's OpenCore stack injects
// VirtioNet — matching the macos_release table in quickemu-launch's
// quirkMacosDevices (big-sur and monterey-and-later get virtio-net-pci).
// Those keep their default NIC; everything older needs e1000-82545em.
func macosVirtioNet(release string) bool {
	switch strings.ToLower(strings.TrimSpace(release)) {
	case "big-sur", "monterey", "ventura", "sonoma", "sequoia", "tahoe":
		return true
	}
	return false
}

// driveWizardInstall is the pre-Big-Sur variant of the install phase:
// same picker→Terminal entry as driveInstall, but instead of typing
// startosinstall it erases the target and drives the InstallAssistant
// GUI until the target disk is genuinely being written, then hands off
// to the shared reboot/setup machinery.
func (m *macosRecovery) driveWizardInstall(ctx context.Context, r *runCtx,
	scr *hmpScreen, deadline time.Time, picker pickerSig) error {
	// The watcher + wizard command ship inside qpinst.sh on the seed
	// ISO — one short fetch line instead of two ~500-char typed lines
	// that lose keystrokes on this guest.
	r.e.progress("await-install",
		"macOS: fetching qpinst.sh (watcher + InstallAssistant)")
	if !scr.typeLine(macFetchInstallCmd(r.artPort), macTypeDelay) {
		return fmt.Errorf("macOS: install fetch never reached the shell")
	}

	// The wizard window takes a few seconds to appear after the app
	// execs; give it a settle window before classifying. If a shell
	// still answers afterwards the fetch line failed or qpinst.sh
	// exited before launching InstallAssistant (a dead fetch curl,
	// an unmounted seed ISO) — retry the fetch once, then fail with
	// evidence instead of letting driveWizard ret-spam a shell it
	// misclassifies as the Language page.
	time.Sleep(12 * time.Second)
	for attempt := 0; attempt < 2 && scr.shellProbe(); attempt++ {
		if attempt == 1 {
			scr.saveFrame(filepath.Join(r.artDir, "wizard-never-opened.ppm"))
			return fmt.Errorf("macOS: InstallAssistant never opened — " +
				"shell still answering after install fetch (see wizard-never-opened.ppm)")
		}
		r.e.progress("await-install",
			"macOS: shell still answering — retrying install fetch")
		if !scr.typeLine(macFetchInstallCmd(r.artPort), macTypeDelay) {
			return fmt.Errorf("macOS: install fetch never reached the shell")
		}
		time.Sleep(12 * time.Second)
	}
	if err := m.driveWizard(ctx, r, scr, deadline); err != nil {
		return err
	}

	// Install started (systemDiskWritten fired inside driveWizard) —
	// ride the same first-reboot → detach → setup path as startosinstall.
	if err := m.waitFirstReboot(ctx, r, scr, deadline, picker); err != nil {
		return err
	}
	img := confGet(r.confPath, "img")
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

// driveWizard advances the InstallAssistant GUI until the target disk
// is being written (systemDiskWritten) or the wizard reaches its
// restart/done state. It is bounded by the install deadline and saves
// an evidence frame on any ambiguous stall.
func (m *macosRecovery) driveWizard(ctx context.Context, r *runCtx,
	scr *hmpScreen, deadline time.Time) error {
	// Forward actions, safest/most-common first. ret activates the
	// default button (Continue on intro, Agree on license); tab+ret
	// reaches secondary buttons; a primary-button click covers cases
	// where focus is not on the default control.
	acts := []wizAction{
		{keys: []string{"ret"}},
		{keys: []string{"tab", "ret"}},
		{keys: []string{"right", "ret"}},
	}
	// Add a mouse click on the primary button as a later fallback once
	// we know the frame dims.
	stall := 0
	langPolls := 0
	diskPolls := 0
	lastStep := wizUnknown
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if r.qemuDead() {
			return fmt.Errorf("macOS: guest exited during install wizard")
		}
		// Hard success signal: the target disk is being written.
		if r.systemDiskWritten() {
			r.e.progress("await-install",
				"macOS: installer writing target disk")
			return nil
		}
		frame := scr.grab()
		step := classifyWizard(frame)
		w, h, _, _ := ppmInfo(frame)

		// A Terminal full of prompt rows classifies as wizLanguage and
		// every ret "advances" it (a fresh prompt is a screen change),
		// so a shell would loop forever on the generic advance. The
		// real wizard leaves the Language page after one advance —
		// five consecutive Language-classified polls means we are
		// feeding rets to a shell, not a wizard.
		if step == wizLanguage {
			langPolls++
			if langPolls >= 5 {
				scr.saveFrame(filepath.Join(r.artDir, "wizard-lost.ppm"))
				return fmt.Errorf("macOS: Language page never advanced " +
					"— likely a shell, not InstallAssistant (see wizard-lost.ppm)")
			}
		} else {
			langPolls = 0
		}

		// wizDiskPick always `continue`s without touching stall — a
		// static frame misclassified as the disk page (dead keys, hung
		// app) would loop silently until the install deadline. Cap
		// consecutive disk-pick polls like langPolls.
		if step == wizDiskPick {
			diskPolls++
			if diskPolls >= 12 {
				scr.saveFrame(filepath.Join(r.artDir,
					"wizard-diskpick-stuck.ppm"))
				return fmt.Errorf("macOS: disk-select never advanced " +
					"— likely not InstallAssistant (see wizard-diskpick-stuck.ppm)")
			}
		} else {
			diskPolls = 0
		}

		switch step {
		case wizProgress:
			// Copy in progress — nothing to press; keep watching for
			// the reboot or disk writes.
			stall = 0
			lastStep = step
			time.Sleep(5 * time.Second)
			continue
		case wizDiskPick:
			// Select the target row then activate Install/Continue.
			// Pointer input never reaches this guest (usb-tablet has no
			// driver in the minimal BaseSystem), so the disk list must be
			// driven by keyboard: Tab reaches the volume list, arrows move
			// the selection, Tab again reaches Install/Continue, ret fires.
			// We try the keyboard sequence first; the mouse click stays as
			// a harmless fallback for guests where the tablet DOES work.
			if w > 0 && h > 0 {
				_, _, prev, _ := scr.frameInfo()
				scr.seq([]string{"tab", "down", "down", "tab", "ret"},
					macKeyDelay)
				if scr.screenChanged(prev, 6*time.Second) {
					stall = 0
					continue
				}
				x, y := diskRowClick(w, h)
				scr.mouseClick(x, y)
				time.Sleep(600 * time.Millisecond)
				scr.sendkey("ret")
				time.Sleep(2 * time.Second)
				stall = 0
				continue
			}
		case wizDone:
			// "Install Succeeded" — press ret/restart handled by the
			// reboot watcher; treat as progress-complete.
			stall = 0
			lastStep = step
			time.Sleep(4 * time.Second)
			continue
		}

		// Generic advance: try each candidate until one moves the
		// screen. A mouse click on the primary button is appended as
		// the last resort once dims are known.
		advanced := false
		for _, act := range acts {
			if m.wizardAdvance(ctx, r, scr, act, 6*time.Second) {
				advanced = true
				break
			}
		}
		if !advanced && w > 0 && h > 0 {
			x, y := primaryButton(w, h)
			act := wizAction{click: &struct{ x, y int }{x, y}}
			if m.wizardAdvance(ctx, r, scr, act, 6*time.Second) {
				advanced = true
			}
		}
		if advanced {
			stall = 0
			lastStep = step
			continue
		}

		// Nothing moved the wizard. If the step changed since last
		// poll we are making progress through states we can't name —
		// keep going; otherwise count a stall.
		stall++
		r.e.progress("await-install", fmt.Sprintf(
			"macOS: wizard step=%d unchanged — stall %d", step, stall))
		if stall >= 4 {
			scr.saveFrame(filepath.Join(r.artDir, "wizard-stuck.ppm"))
			return fmt.Errorf("macOS: InstallAssistant stuck at step %d "+
				"(lastStep=%d) — see wizard-stuck.ppm", step, lastStep)
		}
		time.Sleep(3 * time.Second)
	}
	return fmt.Errorf("macOS: InstallAssistant did not finish before deadline")
}
