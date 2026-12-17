package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// provider_serial_macos_picker.go — the boot-picker choreography:
// signature calibration, terminal-nav key sequences (modern +
// legacy recovery) and the picker advance loop.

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
	// macExpandRebootWait covers the expand path's silent pre-install
	// phase (pkg curl + pkgutil expand + startosinstall copy) before
	// the guest's first reboot — verified phases can exceed the
	// wizard-calibrated 30 min budget.
	macExpandRebootWait = 90 * time.Minute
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
// Utilities-nav with region-change verification. It returns the live
// hmpScreen — a black-screen power-cycle swaps the monitor connection,
// so callers must adopt the returned value.
func (m *macosRecovery) bootToTerminal(ctx context.Context, r *runCtx,
	scr *hmpScreen, deadline time.Time, sig pickerSig, downs int) (*hmpScreen, error) {
	psig := sig
	for resets := 0; ; resets++ {
		if err := m.advancePicker(ctx, r, scr, &psig, downs, deadline); err != nil {
			return scr, err
		}
		r.e.progress("await-install", "macOS: recovery booting — settling")
		// Settle window: if the picker dims come back the guest reset
		// instead of booting recovery — retry the picker advance.
		settleDeadline := time.Now().Add(macRecoverySettle)
		reset := false
		for time.Now().Before(settleDeadline) {
			if r.qemuDead() {
				return scr, fmt.Errorf("macOS: guest exited during recovery boot")
			}
			if psig.w > 0 && scr.isPickerProbe(&psig) {
				reset = true
				break
			}
			time.Sleep(macPollInterval)
		}
		if reset {
			if resets >= macMaxRecoveryReset {
				return scr, fmt.Errorf("macOS: guest kept resetting to picker")
			}
			r.e.progress("await-install",
				"macOS: reset to picker — re-selecting recovery")
			continue
		}
		m.waitStill(ctx, r, scr, &psig)
		// A boot that never renders the recovery GUI leaves a black
		// screen — the nav sweep below would burn every menu candidate
		// against it (verified live on monterey: 14 blind attempts,
		// ~11 min, all on a black framebuffer). Power-cycle like a
		// picker reset, bounded by the same budget.
		if screenBlack(scr.grab()) {
			if resets >= macMaxRecoveryReset {
				scr.saveFrame(filepath.Join(r.artDir, "recovery-black.ppm"))
				return scr, fmt.Errorf("macOS: recovery boot stayed black "+
					"after %d resets — see recovery-black.ppm", resets)
			}
			r.e.progress("await-install",
				"macOS: black screen after boot — power-cycling")
			if err := m.powerCycle(ctx, r, &scr); err != nil {
				return scr, err
			}
			psig = m.calibratePicker(ctx, r, scr, deadline)
			continue
		}
		break
	}

	r.e.progress("await-install", "macOS: opening Terminal via Utilities")
	if !macosModernRecoveryNav(r.p.System.Release) {
		if err := m.bootToTerminalLegacy(ctx, r, scr, deadline); err != nil {
			return scr, err
		}
		return scr, nil
	}
	// A missed nav sequence lands inside the recovery window instead of
	// the menubar — its ret then opens the highlighted utility (Restore
	// from Time Machine is the default focus), which ALSO changes the
	// watched screen region, so regionChanged alone cannot tell a real
	// Terminal from a stray utility window. Verified live on Sonoma:
	// the fixed nav opened Time Machine System Restore and the typed
	// install command went into a dead-end wizard. Every "opened" must
	// answer the shell probe; wrong windows get cmd-w + esc before the
	// retry. The second/third attempts use menu type-ahead ('t' jumps
	// to Terminal — the only T item in Utilities), which tolerates
	// item-order drift better than the fixed down-count.
	navs := [][]string{
		terminalNav,
		{"ctrl-f2", "right", "right", "right", "right", "down", "t", "ret"},
		{"ctrl-f2", "right", "right", "right", "right", "down", "t", "ret"},
	}
	baseline := scr.grab()
	for attempt := 0; attempt < 3; attempt++ {
		wait := time.Duration([]int{10, 30, 60}[attempt]) * time.Second
		scr.seq(navs[attempt], macKeyDelay)
		if len(baseline) == 0 {
			time.Sleep(wait)
			return scr, nil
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
			if scr.shellProbe() {
				return scr, nil
			}
			r.e.progress("await-install",
				"macOS: window opened but no shell — closing stray utility")
			scr.seq([]string{"meta_l-w", "esc"}, macKeyDelay)
			time.Sleep(2 * time.Second)
			baseline = scr.grab()
			continue
		}
		if attempt < 2 {
			r.e.progress("await-install",
				"macOS: Terminal did not open — retrying Utilities nav")
			scr.seq([]string{"esc", "esc"}, macKeyDelay)
		}
	}
	return scr, fmt.Errorf("macOS: Terminal never opened from Utilities menu")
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
