package main

// runner_screen.go — framebuffer evidence: a QMP screendump (PPM)
// analysed for "something is actually drawn". This is how the run
// proves the guest landed on a drawn UI — desktop, greeter or text
// console — instead of only "qemu stayed alive". Raw metrics are
// recorded; classification stays conservative (screenDrawn), never
// an overclaimed "desktop" verdict from pixels alone.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// screenStats is the measurable content of one P6 screendump.
type screenStats struct {
	File           string  `json:"file"`
	Width          int     `json:"width"`
	Height         int     `json:"height"`
	Bytes          int     `json:"bytes"`
	DistinctColors int     `json:"distinctColors"` // sampled
	TopColorShare  float64 `json:"topColorShare"`  // most frequent color, 0-1
	Drawn          bool    `json:"drawn"`          // not a blank/uniform frame
}

// analyzeScreen parses a P6 PPM and measures how uniform it is. A
// blank VT or dead display is a single flat color; a booted installer,
// greeter or desktop is not. Color sampling buckets RGB to 5 bits per
// channel — enough to separate "wallpaper + widgets" from "flat".
func analyzeScreen(path string) (*screenStats, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// P6\n<w> <h>\n<max>\n<binary rgb>
	var w, h, maxv, off int
	fields := 0
	for i := 0; i < len(b) && fields < 4; i++ {
		if b[i] == '#' { // comment line
			for i < len(b) && b[i] != '\n' {
				i++
			}
			continue
		}
		if b[i] <= ' ' {
			continue
		}
		j := i
		for j < len(b) && b[j] > ' ' {
			j++
		}
		var n int
		fmt.Sscanf(string(b[i:j]), "%d", &n)
		switch fields {
		case 0:
			if string(b[i:j]) != "P6" {
				return nil, fmt.Errorf("not P6 ppm")
			}
		case 1:
			w = n
		case 2:
			h = n
		case 3:
			maxv = n
		}
		fields++
		i = j
		off = j
	}
	_ = maxv // 255 in practice; scale-invariant analysis
	if fields < 4 || w <= 0 || h <= 0 {
		return nil, fmt.Errorf("bad ppm header")
	}
	// Skip the single whitespace after maxval.
	if off < len(b) && b[off] <= ' ' {
		off++
	}
	px := b[off:]
	colors := map[uint32]int{}
	step := 3
	if len(px) > 3*400000 { // sample big frames
		step = (len(px) / 400000) * 3
	}
	counted := 0
	for i := 0; i+3 <= len(px); i += step {
		c := uint32(px[i]>>3)<<10 | uint32(px[i+1]>>3)<<5 | uint32(px[i+2]>>3)
		colors[c]++
		counted++
	}
	top := 0
	for _, n := range colors {
		if n > top {
			top = n
		}
	}
	share := 0.0
	if counted > 0 {
		share = float64(top) / float64(counted)
	}
	return &screenStats{
		File: filepath.Base(path), Width: w, Height: h,
		Bytes: len(b), DistinctColors: len(colors),
		TopColorShare: share,
		// A frame counts as drawn when its dominant color covers
		// under 99.5% — any text cursor, banner or widget breaks
		// uniformity; a dead/blank console does not.
		Drawn: share < 0.995 && counted > 0,
	}, nil
}

// screenEvidence captures + analyses the guest framebuffer into
// <tag>-evidence.json. Returns the stats (nil when headless/absent —
// a headless guest is honest absence, not failure).
func (r *runCtx) screenEvidence(tag string) *screenStats {
	name := r.captureScreen()
	if name == "" {
		return nil
	}
	st, err := analyzeScreen(filepath.Join(r.artDir, name))
	if err != nil || st == nil {
		return nil
	}
	st.File = name
	doc := map[string]any{
		"captured": time.Now().UTC().Format(time.RFC3339),
		"tag":      tag, "screen": st,
	}
	// OCR text extraction — openQA-style evidence when tesseract is
	// installed: real UI text ("login", "Welcome", a username) is the
	// strongest "a session drew" proof pixels alone cannot give.
	// Absent binary degrades to an honest "skipped" record.
	if ocr := screenOCR(filepath.Join(r.artDir, name)); ocr != nil {
		doc["ocr"] = ocr
	}
	if js, err := json.MarshalIndent(doc, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(r.artDir,
			tag+"-evidence.json"), append(js, '\n'), 0o644)
	}
	return st
}

// sessionKeywords mark UI text worth surfacing — greeter, installer
// and desktop vocabulary across the matrix's languages/families.
var sessionKeywords = []string{
	"login", "log in", "sign in", "password", "username", "welcome",
	"install", "activities", "start", "desktop", "next", "continue",
	"skip", "try", "live", "language", "keyboard",
}

// screenOCR runs tesseract over the screendump when available and
// returns extracted text plus matched session keywords. nil when the
// binary is absent — caller records nothing rather than a synthetic
// failure; needle-matching against a reference corpus remains future
// work (no needle set exists yet to compare against).
func screenOCR(ppm string) map[string]any {
	bin, err := exec.LookPath("tesseract")
	if err != nil {
		return map[string]any{"status": "skipped:no-tesseract"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, ppm, "stdout",
		"--psm", "11", "-l", "eng").Output()
	text := strings.TrimSpace(string(out))
	res := map[string]any{"status": "ok"}
	if err != nil {
		res["status"] = "error:" + err.Error()
		return res
	}
	res["chars"] = len(text)
	low := strings.ToLower(text)
	var hits []string
	for _, k := range sessionKeywords {
		if strings.Contains(low, k) {
			hits = append(hits, k)
		}
	}
	res["keywords"] = hits
	if len(text) > 400 {
		text = text[:400]
	}
	res["text"] = text
	return res
}

// guestUpAfterStep lists the steps after which the guest is normally
// alive — the framebuffer can only be captured while qemu runs.
var guestUpAfterStep = map[string]bool{
	"attach": true, "launch": true, "launch-install": true,
	"launch-installed": true, "bootstrap-ssh": true, "wait-ssh": true,
	"provision": true, "verify": true, "verify-post": true,
	"guest-reboot": true, "await-reboot": true,
	// await-install normally powers the guest off — the capture then
	// simply returns nothing (poweroff IS the install-complete
	// signal), so including it costs one harmless QMP attempt.
	"await-install": true,
}

// anyLaterGuestUp reports whether any remaining step will still run
// with the guest alive — the final screen dump belongs to the LAST
// live-guest moment of the run, whatever the pipeline shape.
func anyLaterGuestUp(rest []string) bool {
	for _, s := range rest {
		if guestUpAfterStep[s] {
			return true
		}
	}
	return false
}

// finalScreenEvidence emits the last-guest-alive screen capture: for
// a graphical profile this is the "arrancada en el escritorio" proof;
// console guests record what is honestly on screen (login prompt
// counts as drawn).
func (r *runCtx) finalScreenEvidence() {
	st := r.screenEvidence("final")
	if st == nil {
		return
	}
	r.e.emit("desktop.evidence", map[string]any{
		"drawn": st.Drawn, "colors": st.DistinctColors,
		"topShare": st.TopColorShare, "file": st.File})
}
