package main

import (
	"crypto/md5"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// provider_serial_macos_screen.go — the HMP/QMP screen driver:
// screendump PPM capture, region-diff detection, sendkey typing
// and the shell/picker probes that read the framebuffer.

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
			// Clamp h to the rows the payload actually holds — the
			// header is attacker/fuzzer-controlled input and a
			// declared megapixel frame over a truncated buffer would
			// otherwise size every scan loop downstream (the w×h
			// iteration space is what hangs, not the indexing).
			// Division-first ordering cannot overflow; frames too
			// truncated degrade to h=0 and every caller's dimension
			// gate rejects them cheaply. Real screendumps are
			// complete, so honest frames are unaffected.
			if w > 0 && h > 0 {
				avail := len(b) - off
				if avail < 0 {
					avail = 0
				}
				if realH := avail / 3 / w; h > realH {
					h = realH
				}
			}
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
				break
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
				break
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

// screenBlack reports whether a frame is effectively blank — a hung
// boot leaves firmware-black (or a lone cursor) while the picker and
// every recoveryOS GUI carry text/window chrome well past the lit
// threshold. bootToTerminal uses it to power-cycle a boot that never
// rendered instead of blind-sweeping menu keys at a black screen.
func screenBlack(b []byte) bool {
	w, h, off, ok := ppmInfo(b)
	if !ok || w < 200 || h < 200 {
		return true
	}
	lit, total := 0, 0
	for y := 0; y < h; y += 6 {
		for x := 0; x < w; x += 6 {
			i := off + (y*w+x)*3
			if i+2 >= len(b) {
				break
			}
			// Rec.601 luma scaled ×256 for integer math.
			lum := int(b[i])*77 + int(b[i+1])*150 + int(b[i+2])*29
			if lum > 50*256 {
				lit++
			}
			total++
		}
	}
	return total == 0 || float64(lit) < float64(total)*0.005
}

func abs3(v int) int {
	if v < 0 {
		return -v
	}
	return v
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

// isPickerProbe is isPicker without mutating lastHash — used inside
// the settle window where we only want to detect a picker return.
func (s *hmpScreen) isPickerProbe(sig *pickerSig) bool {
	w, h, hash, _ := s.frameInfo()
	if w != sig.w || h != sig.h || hash == "" {
		return false
	}
	return hash == sig.lastHash
}
