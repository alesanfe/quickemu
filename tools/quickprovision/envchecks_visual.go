package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// envchecks_visual.go — host-side framebuffer verification.
//
// What the guest CLAIMS (xrandr "connected", a drm card node) and
// what the QEMU monitor actually SHOWS are different truths:
// display-out proves the guest wired a connector, the probes here
// prove PIXELS arrived — non-flat frame, not a dead black screen,
// text or a rich palette. Plus the frame itself lands in the
// artifacts dir as screen-final.ppm, so the residual judgement a
// script can't make stays one `display screen-final.ppm` away.
// Opt-in: provision.visual_check — auto-enabled for desktop-edition
// profiles, where a boot without pixels is definitionally broken.

// visualEvidence screendumps the framebuffer once, analyses it and
// folds the verdicts into envChecks — a flat or pure-black frame on
// a provisioned VM is a defect, not a shrug.
func (r *runCtx) visualEvidence(ev map[string]any) {
	desktop := desktopExpected(r.p.System.OS, r.p.System.Edition)
	if !r.p.Provision.VisualCheck && !desktop {
		return
	}
	vis := map[string]any{"enabled": true}
	ev["visual"] = vis
	s, err := newHmpScreen(r)
	if err != nil {
		// No monitor socket is a host-side tooling gap (display=none
		// launch, monitor held by another driver) — evidence says
		// "unavailable", it does not invent a guest defect.
		vis["unavailable"] = err.Error()
		environmentGap(ev, "visual monitor unavailable")
		return
	}
	defer s.close()
	// DPMS/screensaver wake jiggle before judging darkness — a
	// blanked-but-alive screen wakes on input; give it a beat to
	// actually repaint before the dump judges it.
	s.sendkey("shift")
	s.sendkey("shift")
	time.Sleep(visualWakeDelay)
	dest := filepath.Join(r.artDir, "screen-final.ppm")
	size := s.dump(dest)
	if size == 0 {
		vis["captured"] = false
		r.envFailNote(ev, "screen-signal")
		return
	}
	b, err := os.ReadFile(dest)
	if err != nil {
		vis["captured"] = false
		r.envFailNote(ev, "screen-read")
		return
	}
	st := frameStats(b)
	vis["captured"] = true
	vis["artifact"] = filepath.Base(dest)
	// The frame is the guest's literal screen — if secrets were
	// visible at seal, they are in the artifacts dir now.
	vis["sensitive"] = "frame may contain on-screen secrets; " +
		"treat the artifacts dir as confidential"
	vis["resolution"] = fmt.Sprintf("%dx%d", st.w, st.h)
	vis["dominantPct"] = round1(st.dominantPct)
	vis["blackPct"] = round1(st.blackPct)
	vis["colors"] = st.colors
	vis["textRows"] = st.textRows

	// Verdicts — rc 0/1, recorded in visual.checks; render/dark
	// failures also enter the envChecks failure tally.
	checks := map[string]int{}
	st.verdicts(checks)
	vis["checks"] = checks
	var fails []string
	for id, rc := range checks {
		if rc != 0 && id != "screen-content" { // content is advisory
			fails = append(fails, id)
		}
	}
	// Resolution floor: a desktop frame below 1024x768 is the
	// firmware fallback mode surviving into the session — readable
	// in a pinch, broken as a desktop. Text consoles (servers)
	// legitimately run 720x400, so this verdict is desktop-only.
	if desktop && st.w > 0 && st.w < 1024 {
		checks["screen-res"] = 1
		r.envFailNote(ev, "screen-res")
	} else if st.w > 0 {
		checks["screen-res"] = 0
	}
	vis["checks"] = checks

	// Input round-trip + freeze probe: perturb the console and
	// re-dump. A compositor that repaints (cursor movement, blink,
	// clock, the wake animation itself) proves input reaches the
	// guest AND the display stack is alive. A byte-identical frame
	// after the burst is suspicious but not proof — a truly static
	// healthy desktop can repaint nothing — so screen-static is
	// evidence tier, never a hard fail: the verdict a script can't
	// make stays with the paired artifacts screen-final/screen-probe.
	if st.w > 0 {
		_ = s.cmd("mouse_move 300 300")
		s.sendkey("shift")
		_ = s.cmd("mouse_move -300 -300")
		s.sendkey("ctrl")
		time.Sleep(visualInputProbeDelay)
		probe := filepath.Join(r.artDir, "screen-probe.ppm")
		if size2 := s.dump(probe); size2 > 0 {
			if b2, err := os.ReadFile(probe); err == nil {
				same := bytes.Equal(b, b2)
				vis["inputProbe"] = map[string]any{
					"artifact":  filepath.Base(probe),
					"identical": same,
				}
				checks["screen-static"] = 0
				if same {
					checks["screen-static"] = 1
				}
				vis["checks"] = checks
			}
		}
	}
	for _, f := range fails {
		r.envFailNote(ev, f)
	}
}

// envBumpFails adds n host-side failures into the envChecks tally —
// the single counter soak/boot/visual defects share.
func envBumpFails(ev map[string]any, n int) {
	s, ok := ev["envChecks"].(map[string]any)
	if !ok {
		return
	}
	if f, ok := s["fail"].(int); ok {
		s["fail"] = f + n
	}
	if n > 0 && s["status"] != "incomplete" {
		s["status"] = "failed"
	}
}

// envFailNote records one named host-side failure: the counter
// bump plus the id in the failures list.
func (r *runCtx) envFailNote(ev map[string]any, id string) {
	envBumpFails(ev, 1)
	s, ok := ev["envChecks"].(map[string]any)
	if !ok {
		return
	}
	if list, ok := s["failures"].([]string); ok {
		s["failures"] = append(list, id)
	} else {
		s["failures"] = []string{id}
	}
}

// frameStat is what one framebuffer dump measured.
type frameStat struct {
	w, h        int
	dominantPct float64 // most-common quantized colour, %
	blackPct    float64 // near-black pixels, %
	colors      int     // distinct 4-bit/channel colours (sampled)
	textRows    int     // rows with glyph-like edge density
}

// verdicts maps the measurements to pass/fail ids:
//
//	screen-render — the frame isn't one flat featureless colour.
//	  Dead compositor / unpainted console. A sparse-text screen
//	  (SeaBIOS, a 3-line login) is 98%+ dominant yet healthy —
//	  text rows or ≥5 colours mean something drew.
//	screen-dark — not pure black with zero text. A black frame
//	  AFTER the wake jiggle is no-signal or a dead display path,
//	  not DPMS (blanked screens wake on input).
//	screen-content — advisory: glyph rows OR a palette of ≥16
//	  colours. A login/desktop/console all clear it; its absence
//	  is suspicious but not proof (fullscreen photo, splash).
func (st frameStat) verdicts(out map[string]int) {
	out["screen-signal"] = 0
	if st.w == 0 {
		out["screen-signal"] = 1
		return
	}
	out["screen-render"] = 0
	if st.dominantPct >= 98 && st.textRows == 0 && st.colors <= 4 {
		out["screen-render"] = 1
	}
	out["screen-dark"] = 0
	if st.blackPct >= 98 && st.textRows == 0 {
		out["screen-dark"] = 1
	}
	out["screen-content"] = 0
	if st.textRows == 0 && st.colors < 16 {
		out["screen-content"] = 1
	}
}

// frameStats samples a P6 PPM on an adaptive grid — ~64 points per
// dimension, full coverage on small frames. A fixed stride aliases
// against periodic patterns (a 2px checkerboard sampled every 4px
// reads as one flat colour); scaling the stride to the frame keeps
// the survey honest at any resolution.
func frameStats(b []byte) frameStat {
	w, h, off, ok := ppmInfo(b)
	if !ok || len(b) < 3 || string(b[:2]) != "P6" || w <= 0 || h <= 0 ||
		w > 8192 || h > 8192 || off < 0 || off > len(b) || (len(b)-off)/3/w < h {
		return frameStat{}
	}
	st := frameStat{w: w, h: h}
	st.textRows = ppmTextEdges(b)
	step := min(w, h) / 64
	if step < 1 {
		step = 1
	}
	hist := map[uint16]int{}
	total, black := 0, 0
	for y := 0; y < h; y += step {
		for x := 0; x < w; x += step {
			i := off + (y*w+x)*3
			if i+2 >= len(b) {
				continue
			}
			r, g, bl := b[i], b[i+1], b[i+2]
			q := uint16(r>>4)<<8 | uint16(g>>4)<<4 | uint16(bl>>4)
			hist[q]++
			if r < 16 && g < 16 && bl < 16 {
				black++
			}
			total++
		}
	}
	if total == 0 {
		return st
	}
	max := 0
	for _, c := range hist {
		if c > max {
			max = c
		}
	}
	st.colors = len(hist)
	st.dominantPct = float64(max) * 100 / float64(total)
	st.blackPct = float64(black) * 100 / float64(total)
	return st
}

func round1(f float64) float64 {
	return float64(int(f*10+0.5)) / 10
}
