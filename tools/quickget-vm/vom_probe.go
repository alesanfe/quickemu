package main

// vom-probe: headless boot test for Virtual OS Museum machines.
// Boots a downloaded machine under QEMU with period-faithful devices
// (-machine pc -vga std, snapshot, no NIC) and classifies how far the
// guest got: os-booted / bios-only / shutdown / inconclusive /
// qemu-error / not-downloaded / no-media. Evidence (VGA text buffer,
// screendump stats, VM status) rides in the JSON verdict so results
// stay honest — a static BIOS screen is never reported as booted.
//
// Unlike vom-shots --capture this does NOT gate on boot_script: the
// whole point is measuring whether non-QEMU museum packages run
// under QEMU. Batch mode (--all) walks a directory of downloaded VMs
// and appends one JSON object per machine to a report file.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// vomProbeSample is one evidence point taken while the guest runs.
type vomProbeSample struct {
	At      int    `json:"at"`               // seconds since launch
	Pixels  int    `json:"pixels"`           // non-black screen pixels
	Colors  int    `json:"colors"`           // distinct colours on screen
	Changed bool   `json:"changed"`          // display differs from previous sample
	Status  string `json:"status,omitempty"` // QEMU VM status
	VGA     string `json:"vga,omitempty"`    // printable VGA text snippet
}

// vomProbeResult is the per-machine verdict record.
type vomProbeResult struct {
	Slug        string           `json:"slug"`
	Verdict     string           `json:"verdict"`
	Detail      string           `json:"detail,omitempty"`
	BootScript  string           `json:"boot_script,omitempty"`
	Conf        string           `json:"conf,omitempty"`
	Samples     []vomProbeSample `json:"samples,omitempty"`
	QemuSecs    float64          `json:"qemu_secs"`
	QemuVersion string           `json:"qemu_version,omitempty"`
	TestedAt    string           `json:"tested_at,omitempty"`
	Err         string           `json:"error,omitempty"`
}

// vomGuestErrorMarkers are fatal guest messages — proof the guest
// executed but did not reach a working system. Kept narrow: these
// strings are terminal in practice (a panic does not un-panic).
var vomGuestErrorMarkers = []string{
	"kernel panic", "panic:", "oops:", "general protection",
	"unable to mount root", "fatal error", "fatal exception",
	"stop: 0x", "irql_not_less_or_equal", "bug: unable",
	"this disk is not bootable", "error loading operating system",
	"invalid system disk", "missing operating system",
	"a media driver error", "winload.efi", "bootmgr",
}

// vomProbeWaits are the default sample offsets — early enough to
// catch firmware stalls, late enough for slow TCG boots.
var vomProbeWaits = []int{15, 45}

// vomBiosMarkers are strings the SeaBIOS boot path leaves in the VGA
// text buffer. Their presence at the last sample means the firmware,
// not a guest OS, owns the screen.
var vomBiosMarkers = []string{
	"SeaBIOS", "Booting from", "Select boot device", "No bootable",
	"Reboot and Select", "Press ESC", "Press any key", "Nothing else to boot",
	"iPXE", "gPXE", "BdsDxe", "Starting Reboot",
	// SeaBIOS device-exhaustion failures — firmware output, not guest.
	"Boot failed", "not a bootable", "Could not read from", "Rebooting",
}

// runVomProbe implements `quickget-vm vom-probe [flags] <slug>` and
// the batch form `vom-probe --all [--dir <path>] [--report <file>]`.
func runVomProbe(args []string) int {
	var pos []string
	all := false
	dir, report, waitArg, vmDir, reclass := "", "", "", "", ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			i++
			if i >= len(args) {
				return ""
			}
			return args[i]
		}
		switch {
		case a == "--all" || a == "-all":
			all = true
		case a == "--dir" || a == "-dir":
			dir = next()
		case a == "--report" || a == "-report":
			report = next()
		case a == "--vm" || a == "-vm":
			vmDir = next()
		case a == "--reclassify" || a == "-reclassify":
			reclass = next()
		case a == "--wait" || a == "-wait":
			waitArg = next()
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(os.Stderr, "vom-probe: unknown flag %q\n", a)
			return 2
		default:
			pos = append(pos, a)
		}
	}
	waits := vomProbeWaits
	if waitArg != "" {
		w, err := parseWaitList(waitArg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "vom-probe:", err)
			return 2
		}
		if len(w) > 0 {
			waits = w
		}
	}
	if reclass != "" {
		return vomReclassify(reclass, report)
	}
	if all {
		if dir == "" {
			dir = "."
		}
		return vomProbeAll(dir, report, waits)
	}
	if len(pos) < 1 {
		fmt.Fprintln(os.Stderr, "usage: quickget-vm vom-probe [--vm <dir>] [--wait <15,45>] [--report <file>] <slug> | vom-probe --all [--dir <path>] [--report <file>] | vom-probe --reclassify <report.jsonl> [--report <out.jsonl>]")
		return 2
	}
	res := vomProbeOne(pos[0], vmDir, waits)
	out, _ := json.Marshal(res)
	fmt.Println(string(out))
	if report != "" {
		appendVomReport(report, res)
	}
	if res.Verdict == "os-booted" {
		return 0
	}
	return 1
}

// vomProbeAll scans dir (and one level of subdirs) for downloaded VOM
// confs and probes each sequentially, appending JSONL to report (or
// stdout when report is empty).
func vomProbeAll(dir, report string, waits []int) int {
	confs := vomFindConfFiles(dir)
	if len(confs) == 0 {
		fmt.Fprintln(os.Stderr, "vom-probe: no vom VMs found under", dir)
		return 1
	}
	var out *os.File
	if report != "" {
		f, err := os.OpenFile(report, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
		if err != nil {
			fmt.Fprintln(os.Stderr, "vom-probe: report:", err)
			return 1
		}
		defer f.Close()
		out = f
	}
	for _, c := range confs {
		slug := vomSlugFromConf(c)
		res := vomProbeConf(slug, c, filepath.Dir(c), waits)
		res.Conf = c
		line, _ := json.Marshal(res)
		if out != nil {
			fmt.Fprintln(out, string(line))
		}
		fmt.Println(string(line))
	}
	return 0
}

// vomFindConfFiles returns *.conf paths that belong to VOM machines:
// the VM dir carries the .vom-boot extraction marker, or the conf/dir
// name has the vom- prefix quickget gives museum downloads.
func vomFindConfFiles(dir string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(c string) {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	for _, pat := range []string{"*.conf", "*/*.conf"} {
		for _, c := range mustGlob(filepath.Join(dir, pat)) {
			vmDir := filepath.Dir(c)
			base := strings.TrimSuffix(filepath.Base(c), ".conf")
			// The .vom-boot marker lives in the payload dir — the
			// conf's sibling named after it (vom-latest-x.conf →
			// vom-latest-x/) or, for nested layouts, beside the conf.
			payload := filepath.Join(vmDir, base)
			if _, err := os.Stat(filepath.Join(payload, vomBootMarker)); err == nil {
				add(c)
				continue
			}
			if _, err := os.Stat(filepath.Join(vmDir, vomBootMarker)); err == nil {
				add(c)
				continue
			}
			dname := filepath.Base(vmDir)
			if strings.HasPrefix(base, "vom-") || strings.HasPrefix(dname, "vom-") {
				add(c)
			}
		}
	}
	sort.Strings(out)
	return out
}

// vomSlugFromConf derives the museum slug from a VOM conf path —
// vom-latest-<slug>.conf or <vmDir>/vom-latest-<slug>.conf.
func vomSlugFromConf(confPath string) string {
	cands := []string{
		strings.TrimSuffix(filepath.Base(confPath), ".conf"),
		filepath.Base(filepath.Dir(confPath)),
	}
	for _, c := range cands {
		c = strings.TrimPrefix(c, "vom-")
		c = strings.TrimPrefix(c, "latest-")
		if c != "" && c != "vom" && c != "latest" {
			return c
		}
	}
	return ""
}

// vomReclassify re-scores a JSONL probe report with the current
// classifier — samples carry every evidence field the verdict needs,
// so classifier refinements never require re-running the VMs.
// Reads <file>, writes re-scored rows to --report (or stdout).
func vomReclassify(path, out string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vom-probe reclassify:", err)
		return 1
	}
	var w *os.File
	if out != "" {
		f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			fmt.Fprintln(os.Stderr, "vom-probe reclassify:", err)
			return 1
		}
		defer f.Close()
		w = f
	}
	n, changed := 0, 0
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var res vomProbeResult
		if json.Unmarshal([]byte(line), &res) != nil {
			continue
		}
		// Only re-score rows that actually ran — operational
		// verdicts (not-downloaded/no-media/qemu-error without
		// samples) are inputs, not outputs of the classifier.
		if len(res.Samples) > 0 {
			v, d := vomClassifyProbe(res.Samples)
			if v != res.Verdict || d != res.Detail {
				changed++
			}
			res.Verdict, res.Detail = v, d
		}
		b, _ := json.Marshal(res)
		if w != nil {
			fmt.Fprintln(w, string(b))
		} else {
			fmt.Println(string(b))
		}
		n++
	}
	fmt.Fprintf(os.Stderr, "vom-probe reclassify: %d rows, %d re-scored\n", n, changed)
	return 0
}

// appendVomReport appends one result as a JSONL row.
func appendVomReport(path string, res vomProbeResult) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	line, _ := json.Marshal(res)
	fmt.Fprintln(f, string(line))
}

// vomProbeOne runs the headless boot test for one slug and returns
// the classified result. vmDir overrides slug-based conf discovery.
func vomProbeOne(slug, vmDir string, waits []int) vomProbeResult {
	confPath := ""
	if vmDir != "" {
		// quickget lays the conf beside the payload dir
		// (vom-latest-x.conf + vom-latest-x/); also accept a conf
		// inside the dir itself.
		base := filepath.Base(vmDir)
		for _, c := range []string{
			filepath.Join(filepath.Dir(vmDir), base+".conf"),
			filepath.Join(vmDir, base+".conf"),
		} {
			if _, err := os.Stat(c); err == nil {
				confPath = c
				break
			}
		}
		if confPath == "" {
			matches, _ := filepath.Glob(filepath.Join(vmDir, "*.conf"))
			if len(matches) > 0 {
				confPath = matches[0]
			}
		}
	} else {
		confPath, vmDir = vomFindVM(slug)
	}
	if confPath == "" {
		return vomProbeResult{Slug: slug, Verdict: "not-downloaded",
			Detail: "no .conf found — run `quickget vom latest " + slug + "` first"}
	}
	// Media paths in generated confs are relative to the conf's own
	// directory — resolve against it, not the payload dir --vm may
	// have pointed at.
	return vomProbeConf(slug, confPath, filepath.Dir(confPath), waits)
}

// vomProbeConf probes an already-resolved conf — vmDir is the working
// directory the conf's relative media paths resolve against.
func vomProbeConf(slug, confPath, vmDir string, waits []int) vomProbeResult {
	res := vomProbeResult{Slug: slug, BootScript: vomBootScript(slug)}
	start := time.Now()
	media, err := parseVomConf(confPath, vmDir)
	if err != nil {
		res.Verdict = "qemu-error"
		res.Err = err.Error()
		return res
	}
	if media.disk == "" && media.floppy == "" && media.iso == "" {
		res.Verdict = "no-media"
		res.Detail = "conf carries no bootable media"
		return res
	}
	qemu := qemuBinary()
	if qemu == "" {
		res.Verdict = "qemu-error"
		res.Err = "qemu-system-x86_64/i386 not on PATH"
		return res
	}
	res.Conf = confPath
	res.Samples = vomProbeBoot(qemu, media, waits)
	res.QemuSecs = time.Since(start).Seconds()
	res.QemuVersion = vomQemuVersion(qemu)
	res.TestedAt = time.Now().UTC().Format(time.RFC3339)
	res.Verdict, res.Detail = vomClassifyProbe(res.Samples)
	vomProbeStore(res, confPath)
	return res
}

// vomProbeStore drops the verdict beside the machine's other
// extraction markers (.vom-boot) so GUI/detail views can find it
// without parsing batch reports: <payloadDir>/.vom-probe.json.
// Best-effort — a probe result is evidence, never a hard failure.
func vomProbeStore(res vomProbeResult, confPath string) {
	if res.Conf == "" {
		res.Conf = confPath
	}
	payload := filepath.Join(filepath.Dir(confPath),
		strings.TrimSuffix(filepath.Base(confPath), ".conf"))
	dir := filepath.Dir(confPath)
	if st, err := os.Stat(payload); err == nil && st.IsDir() {
		dir = payload
	}
	b, err := json.Marshal(res)
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, ".vom-probe.json"),
		append(b, '\n'), 0644)
}

// vomQemuVersion returns the first line of `qemu --version` for
// provenance — matrix rows stay meaningful across QEMU upgrades.
func vomQemuVersion(qemu string) string {
	out, err := exec.Command(qemu, "--version").Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimSpace(line)
}

// vomProbeBoot launches QEMU headless, samples evidence at each wait
// offset, then kills the process. Never writes to guest disks
// (-snapshot); returns whatever was collected even on early failure.
func vomProbeBoot(qemu string, media *vomCaptureMedia, waits []int) []vomProbeSample {
	tmp, err := os.MkdirTemp("", "vom-probe-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(tmp)
	sock := filepath.Join(tmp, "mon.sock")
	ram := media.ram
	if ram == "" {
		ram = "128M"
	}
	args := []string{"-machine", "pc", "-m", ram,
		"-display", "none", "-vga", "std", "-snapshot", "-nic", "none",
		"-monitor", "unix:" + sock + ",server=on,wait=off"}
	args = append(args, media.qemuMediaArgs()...)
	// KVM when available — matches what quickemu-launch gives users
	// (accel=kvm -cpu host); TCG remains the fallback.
	if _, err := os.Stat("/dev/kvm"); err == nil {
		args = append([]string{"-enable-kvm", "-cpu", "host"}, args...)
	}
	last := waits[len(waits)-1]
	ctx, cancel := context.WithTimeout(context.Background(),
		time.Duration(last+45)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, qemu, args...)
	var qerr strings.Builder
	cmd.Stdout, cmd.Stderr = &qerr, &qerr
	if err := cmd.Start(); err != nil {
		return []vomProbeSample{{At: 0, Status: "spawn-error"}}
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	// Monitor socket gate: QEMU needs a moment to create it.
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if cmd.ProcessState != nil || time.Now().After(deadline) {
			return []vomProbeSample{{At: 0, Status: "no-monitor",
				VGA: strings.TrimSpace(qerr.String())}}
		}
		time.Sleep(100 * time.Millisecond)
	}
	start := time.Now()
	var samples []vomProbeSample
	var prevHash uint64
	for _, w := range waits {
		if d := time.Until(start.Add(time.Duration(w) * time.Second)); d > 0 {
			timer := time.NewTimer(d)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
			}
		}
		s := vomProbeSample{At: w}
		s.Status = vomMonitorInfo(ctx, sock, "info status")
		if st := vomMonitorInfo(ctx, sock, "info registers"); st != "" {
			// RIP presence proves the CPU is not parked in shutdown.
			_ = st
		}
		s.VGA = vomVgaText(ctx, sock)
		ppm := filepath.Join(tmp, fmt.Sprintf("s-%d.ppm", w))
		if err := vomScreendump(ctx, sock, ppm); err == nil {
			if px, cols, hash, err := ppmStats(ppm); err == nil {
				s.Pixels, s.Colors = px, cols
				s.Changed = prevHash != 0 && hash != prevHash
				prevHash = hash
			}
		}
		samples = append(samples, s)
	}
	return samples
}

// vomMonitorInfo sends a QMP/HMP info command and returns the last
// meaningful line (status word or register dump fragment).
func vomMonitorInfo(ctx context.Context, sock, cmd string) string {
	conn, err := net.DialTimeout("unix", sock, 3*time.Second)
	if err != nil {
		return ""
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	fmt.Fprintf(conn, "%s\n", cmd)
	buf := make([]byte, 64*1024)
	n, _ := conn.Read(buf)
	out := string(buf[:n])
	// "info status" → "VM status: running|paused|debug|shutdown".
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "VM status:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "VM status:"))
		}
	}
	return ""
}

// vomVgaText reads the VGA text buffer (0xb8000, 80x25 char/attr
// pairs) through the monitor and returns printable lines — the same
// evidence an operator would see on a text console.
func vomVgaText(ctx context.Context, sock string) string {
	conn, err := net.DialTimeout("unix", sock, 3*time.Second)
	if err != nil {
		return ""
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(conn, "xp /4000bx 0xb8000\n")
	// Read until the monitor goes quiet — a single Read can return a
	// partial dump and silently lose most of the text buffer.
	var buf []byte
	tmp := make([]byte, 32*1024)
	for {
		n, err := conn.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil || n == 0 {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	}
	var chars []byte
	for _, line := range strings.Split(string(buf), "\n") {
		if !strings.Contains(line, "0x") {
			continue
		}
		for _, f := range strings.Fields(line) {
			v, err := strconv.ParseUint(strings.TrimPrefix(f, "0x"), 16, 16)
			if err != nil || v > 0xff {
				continue
			}
			chars = append(chars, byte(v))
		}
	}
	// VGA text cells are char,attribute — keep even bytes only.
	var b strings.Builder
	for i := 0; i+1 < len(chars); i += 2 {
		c := chars[i]
		switch {
		case c == 0:
			b.WriteByte(' ')
		case c >= 32 && c < 127:
			b.WriteByte(c)
		default:
			b.WriteByte('.')
		}
	}
	text := b.String()
	// The buffer is a flat 2000-char stream; slice into 80-col rows
	// and keep non-blank ones — all of them: firmware scrollback sits
	// at the top and guest output lands below, so truncating early
	// would hide exactly the evidence we need.
	var kept []string
	for off := 0; off+80 <= len(text); off += 80 {
		row := strings.TrimRight(text[off:off+80], " .")
		if strings.TrimSpace(row) != "" {
			kept = append(kept, row)
		}
	}
	return strings.Join(kept, " | ")
}

// ppmStats decodes a screendump and returns non-black pixel count,
// distinct colour count and a cheap content hash for change detection.
func ppmStats(path string) (pixels, colors int, hash uint64, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, 0, err
	}
	img, err := ppmDecode(raw)
	if err != nil {
		return 0, 0, 0, err
	}
	b := img.Bounds()
	seen := map[uint32]bool{}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			lum := (r>>8 + g>>8 + bl>>8) / 3
			if lum > 24 {
				pixels++
			}
			seen[uint32(r>>8)<<16|uint32(g>>8)<<8|uint32(bl>>8)] = true
			hash = hash*31 + uint64(r>>8)<<16 + uint64(g>>8)<<8 + uint64(bl>>8)
		}
	}
	return pixels, len(seen), hash, nil
}

// vomHasBiosText reports whether the VGA text carries SeaBIOS/BIOS
// boot strings (case-insensitive substring match).
func vomHasBiosText(vga string) bool {
	low := strings.ToLower(vga)
	for _, m := range vomBiosMarkers {
		if strings.Contains(low, strings.ToLower(m)) {
			return true
		}
	}
	return false
}

// vomGuestText strips firmware-owned rows from the VGA dump and
// returns what remains — the guest-visible evidence. Rows are the
// " | "-joined lines vomVgaText emits; a row carrying a BIOS marker
// is firmware scrollback, not guest output.
func vomGuestText(vga string) string {
	var kept []string
	for _, row := range strings.Split(vga, " | ") {
		low := strings.ToLower(row)
		bios := false
		for _, m := range vomBiosMarkers {
			if strings.Contains(low, strings.ToLower(m)) {
				bios = true
				break
			}
		}
		if !bios && strings.TrimSpace(row) != "" {
			kept = append(kept, row)
		}
	}
	return strings.TrimSpace(strings.Join(kept, " | "))
}

// vomTextPlausible reports whether the guest-visible VGA text looks
// like a real character cell stream rather than pixel data decoded
// as text. vomVgaText maps non-printable bytes to '.' — a guest in
// graphics mode (or CGA 4-colour, under the >32-colour graphics
// threshold) fills 0xb8000 with pixels, roughly half of which decode
// to dots. Real text is almost dot-free — except dot RUNS, which are
// legitimate boot progress ("Loading.....OK") and text-mode rules,
// so runs longer than two collapse before the ratio is taken.
func vomTextPlausible(vga string) bool {
	text := vomGuestText(vga)
	if text == "" {
		return false
	}
	var b strings.Builder
	dotRun := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '.' {
			dotRun++
			if dotRun <= 2 {
				b.WriteByte('.')
			}
			continue
		}
		dotRun = 0
		b.WriteByte(text[i])
	}
	clean := b.String()
	dots, total := 0, 0
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if c == '|' || c == ' ' {
			continue
		}
		total++
		if c == '.' {
			dots++
		}
	}
	return total > 0 && float64(dots)/float64(total) < 0.4
}

// vomUniformFill returns the fraction of the most common character in
// the guest-visible text. A guest that fills the screen with one
// repeated glyph (display init gone sideways, a memory-test pattern)
// decodes as "text" but carries no OS-level evidence — the classifier
// downgrades those to guest-active instead of os-booted.
func vomUniformFill(vga string) float64 {
	text := vomGuestText(vga)
	var counts [128]int
	total := 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '|' || c == ' ' || c == '.' {
			continue
		}
		if c < 128 {
			counts[c]++
			total++
		}
	}
	if total < 100 {
		return 0
	}
	max := 0
	for _, n := range counts {
		if n > max {
			max = n
		}
	}
	return float64(max) / float64(total)
}

// vomOsLevelText reports whether plausible guest text carries
// OS-level evidence rather than bare boot-loader output. A lone
// "Loading.....OK" proves the boot sector ran but says nothing about
// the OS — that is guest-active, not os-booted. Rich multi-row text
// or interactive markers (prompts, login) qualify as booted.
func vomOsLevelText(vga string) bool {
	text := vomGuestText(vga)
	compact := 0
	for i := 0; i < len(text); i++ {
		if text[i] != '|' && text[i] != ' ' {
			compact++
		}
	}
	if compact >= 60 {
		return true
	}
	low := strings.ToLower(text)
	for _, m := range []string{">", "login", "password", "shell",
		"prompt", "command", "c:\\", "d:\\", "a:\\"} {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

// vomGuestError returns the first fatal-error marker found in the
// guest-visible text, or "" when the guest shows no fatal message.
func vomGuestError(vga string) string {
	low := strings.ToLower(vomGuestText(vga))
	for _, m := range vomGuestErrorMarkers {
		if strings.Contains(low, m) {
			return m
		}
	}
	return ""
}

// vomClassifyProbe reduces the sample series to one verdict. The bar
// for os-booted is deliberately high: either the VGA text shows
// plausible, non-uniform guest output, or the display carries
// graphics-mode content. Guest fatal errors get their own verdict —
// a kernel panic proves the guest ran but did NOT boot. Ambiguous
// states (uniform fills, pixel churn without text) stay honest as
// guest-active rather than being promoted to os-booted.
func vomClassifyProbe(samples []vomProbeSample) (verdict, detail string) {
	if len(samples) == 0 {
		return "qemu-error", "no samples collected"
	}
	for _, s := range samples {
		if s.Status == "shutdown" {
			return "shutdown", "guest triple-faulted or powered off"
		}
	}
	last := samples[len(samples)-1]
	// Graphics-mode content: BIOS text mode never exceeds its 16-colour
	// palette; a guest OS in a graphics mode shows hundreds of colours.
	graphics := last.Colors > 32
	osText := vomGuestText(last.VGA) != "" && vomTextPlausible(last.VGA)
	uniform := osText && vomUniformFill(last.VGA) > 0.85
	guestErr := vomGuestError(last.VGA)
	changed := false
	for i := 1; i < len(samples); i++ {
		if samples[i].Changed {
			changed = true
		}
	}
	switch {
	case guestErr != "":
		return "guest-error", "guest fatal: " + guestErr
	case osText && !uniform && vomOsLevelText(last.VGA):
		return "os-booted", "guest text on VGA console"
	case graphics:
		return "os-booted", "guest graphics mode active"
	case osText && !uniform:
		return "guest-active", "minimal guest output on VGA"
	case osText && uniform:
		return "guest-active", "guest owns display (uniform fill)"
	case vomHasBiosText(last.VGA):
		// Firmware still owns the console — pixel churn is BIOS
		// noise (countdowns, reboot loops), not guest activity.
		return "bios-only", "firmware still owns the boot screen"
	case changed && last.Pixels > 2000:
		return "guest-active", "display kept changing after boot"
	case last.Pixels == 0 && last.VGA == "":
		return "inconclusive", "no display or text evidence"
	default:
		return "inconclusive", fmt.Sprintf("static display (%d px, %d colours)",
			last.Pixels, last.Colors)
	}
}
