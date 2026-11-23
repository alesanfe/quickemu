package main

// Self-generated VOM screenshots: boot a downloaded museum machine under
// QEMU headless and pull frames off the monitor `screendump` command.
// The museum ships no screenshots for ~320 of its 395 pcx86 machines, so
// captures are the only preview source for them. Provenance stays honest:
// the JSON marks captured shots with "generated": true, they land in the
// same cache dir deb-extracted shots use, and only machines whose museum
// boot_script names a qemu_* launcher are eligible — 86box/pcem/bochs/
// pce/mame images are not expected to run under QEMU and a BIOS error
// frame would be a misleading "screenshot".

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// vomCaptureMedia is the subset of the generated .conf the capture needs.
type vomCaptureMedia struct {
	disk      string
	extra     []vomExtraDisk
	floppy    string
	iso       string
	kernel    string
	initrd    string
	bootArgs  string
	bootOrder string
	ram       string
}

// vomExtraDisk is one extra_disks entry: the conf stores them as
// "path[:format]" (format suffix supported since hdb payloads).
type vomExtraDisk struct {
	path   string
	format string
}

// parseVomConf reads key="value" lines out of a generated .conf — same
// loose parsing the launcher shell does (quotes stripped, # comments).
func parseVomConf(confPath, vmDir string) (*vomCaptureMedia, error) {
	f, err := os.Open(confPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := &vomCaptureMedia{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if v != "" && !filepath.IsAbs(v) && strings.ContainsAny(v, "/") {
			v = filepath.Join(vmDir, v)
		}
		switch strings.TrimSpace(k) {
		case "disk_img":
			m.disk = v
		case "extra_disks":
			for _, d := range strings.Fields(v) {
				path, format, _ := strings.Cut(d, ":")
				if !filepath.IsAbs(path) {
					path = filepath.Join(vmDir, path)
				}
				m.extra = append(m.extra, vomExtraDisk{path, format})
			}
		case "floppy":
			m.floppy = v
		case "iso":
			m.iso = v
		case "kernel":
			m.kernel = v
		case "initrd":
			m.initrd = v
		case "boot_args":
			m.bootArgs = v
		case "boot_order":
			m.bootOrder = v
		case "ram":
			m.ram = v
		}
	}
	return m, sc.Err()
}

// vomFindVM locates a downloaded machine's .conf: any *.conf in cwd or
// one level below whose own name or parent dir mentions the slug.
func vomFindVM(slug string) (confPath, vmDir string) {
	for _, pat := range []string{"*.conf", "*/*.conf"} {
		for _, c := range mustGlob(pat) {
			base := filepath.Base(c)
			dir := filepath.Base(filepath.Dir(c))
			if strings.Contains(base, slug) || strings.Contains(dir, slug) {
				return c, filepath.Dir(c)
			}
		}
	}
	return "", ""
}

func mustGlob(pat string) []string {
	g, _ := filepath.Glob(pat)
	return g
}

// driveFormat picks an explicit -drive format so QEMU never probes:
// qcow2/vmdk keep their container, anything else is raw.
func driveFormat(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".qcow2":
		return "qcow2"
	case ".vmdk":
		return "vmdk"
	default:
		return "raw"
	}
}

// qemuMediaArgs translates the conf's media block into -drive/-boot
// flags. Boot order follows the museum's boot_order= when present,
// else the media set: disk > cdrom > floppy.
func (m *vomCaptureMedia) qemuMediaArgs() []string {
	var args []string
	idx := 0
	if m.disk != "" {
		args = append(args, "-drive", fmt.Sprintf("file=%s,if=ide,index=%d,media=disk,format=%s",
			m.disk, idx, driveFormat(m.disk)))
		idx++
	}
	for _, d := range m.extra {
		format := d.format
		if format == "" {
			format = driveFormat(d.path)
		}
		args = append(args, "-drive", fmt.Sprintf("file=%s,if=ide,index=%d,media=disk,format=%s",
			d.path, idx, format))
		idx++
	}
	if m.floppy != "" {
		args = append(args, "-drive", "file="+m.floppy+",if=floppy,format=raw")
	}
	if m.iso != "" {
		args = append(args, "-drive", "file="+m.iso+",media=cdrom,format=raw")
	}
	if m.kernel != "" {
		args = append(args, "-kernel", m.kernel)
		if m.initrd != "" {
			args = append(args, "-initrd", m.initrd)
		}
		if m.bootArgs != "" {
			args = append(args, "-append", m.bootArgs)
		}
	}
	order := m.bootOrder
	if order == "" {
		switch {
		case m.disk != "":
			order = "c"
		case m.iso != "":
			order = "d"
		case m.floppy != "":
			order = "a"
		}
	}
	if order != "" {
		args = append(args, "-boot", "order="+order)
	}
	return args
}

// vomBootScript returns the museum's boot_script for the slug via the
// catalog tool — the launcher gate ("qemu_*" only).
func vomBootScript(slug string) string {
	cat, err := qelib.FindTool("quickget-catalog")
	if err != nil {
		return ""
	}
	out, err := execCommand(cat, "machine-info", slug).Output()
	if err != nil {
		return ""
	}
	var info struct {
		BootScript string `json:"boot_script"`
	}
	if json.Unmarshal(out, &info) != nil {
		return ""
	}
	return info.BootScript
}

// qemuBinary prefers the 64-bit system emulator (a superset for capture
// purposes) and falls back to the 32-bit one.
func qemuBinary() string {
	for _, b := range []string{"qemu-system-x86_64", "qemu-system-i386"} {
		if p, err := exec.LookPath(b); err == nil {
			return p
		}
	}
	return ""
}

// ppmDecode parses a P6 PPM (the only format `screendump` emits) into an
// image.Image. Header comments (# …) and arbitrary whitespace are legal.
func ppmDecode(data []byte) (image.Image, error) {
	var w, h, maxv int
	pos := 0
	tok := func() (string, error) {
		for pos < len(data) {
			c := data[pos]
			if c == '#' {
				for pos < len(data) && data[pos] != '\n' {
					pos++
				}
				continue
			}
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				pos++
				continue
			}
			break
		}
		start := pos
		for pos < len(data) && data[pos] != ' ' && data[pos] != '\t' &&
			data[pos] != '\r' && data[pos] != '\n' {
			pos++
		}
		if start == pos {
			return "", fmt.Errorf("ppm: truncated header")
		}
		return string(data[start:pos]), nil
	}
	magic, err := tok()
	if err != nil || magic != "P6" {
		return nil, fmt.Errorf("ppm: not P6")
	}
	for _, f := range []*int{&w, &h, &maxv} {
		t, err := tok()
		if err != nil {
			return nil, err
		}
		if *f, err = strconv.Atoi(t); err != nil {
			return nil, fmt.Errorf("ppm: bad header %q", t)
		}
	}
	if maxv != 255 || w <= 0 || h <= 0 {
		return nil, fmt.Errorf("ppm: %dx%d max %d unsupported", w, h, maxv)
	}
	pos++ // single whitespace after maxval
	raster := data[pos:]
	if len(raster) < w*h*3 {
		return nil, fmt.Errorf("ppm: raster %d < %d", len(raster), w*h*3)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		row := raster[y*w*3:]
		off := y * img.Stride
		for x := 0; x < w; x++ {
			i := off + x*4
			img.Pix[i] = row[x*3]
			img.Pix[i+1] = row[x*3+1]
			img.Pix[i+2] = row[x*3+2]
			img.Pix[i+3] = 255
		}
	}
	return img, nil
}

// ppmToPNGFile converts a screendump .ppm on disk to a .png beside it.
func ppmToPNGFile(ppmPath, pngPath string) error {
	raw, err := os.ReadFile(ppmPath)
	if err != nil {
		return err
	}
	img, err := ppmDecode(raw)
	if err != nil {
		return err
	}
	out, err := os.Create(pngPath)
	if err != nil {
		return err
	}
	defer out.Close()
	return png.Encode(out, img)
}

// vomScreendump asks the QEMU human monitor on sockPath for a screendump
// into ppmPath and waits for the file to materialise.
func vomScreendump(ctx context.Context, sockPath, ppmPath string) error {
	conn, err := net.DialTimeout("unix", sockPath, 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "screendump %s\n", ppmPath); err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := os.Stat(ppmPath); err == nil && st.Size() > 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("screendump timed out")
}

// parseWaitList accepts "30,60,120" or a bare "30" into sorted seconds.
func parseWaitList(s string) ([]int, error) {
	var out []int
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSuffix(p, "s"))
		if err != nil || n <= 0 || n > 3600 {
			return nil, fmt.Errorf("bad wait %q", p)
		}
		out = append(out, n)
	}
	sort.Ints(out)
	return out, nil
}

// runVomCapture implements `vom-shots --capture <slug> [waits]`: boot the
// downloaded VM headless under QEMU and screendump a frame at each wait
// point, PNG-encoded into the shots cache dir.
func runVomCapture(slug, vmDir, outdir, waitArg string) int {
	// Launcher gate: only museum machines meant for QEMU produce a
	// meaningful frame — the rest need their own emulator.
	launcher := vomBootScript(slug)
	if launcher != "" && !strings.HasPrefix(launcher, "qemu") {
		fmt.Fprintf(os.Stderr, "vom-capture: %q boots under %s, not QEMU — cannot capture\n", slug, launcher)
		return 1
	}
	confPath := ""
	if vmDir == "" {
		confPath, vmDir = vomFindVM(slug)
	} else {
		confPath = filepath.Join(vmDir, filepath.Base(vmDir)+".conf")
		if _, err := os.Stat(confPath); err != nil {
			matches, _ := filepath.Glob(filepath.Join(vmDir, "*.conf"))
			if len(matches) > 0 {
				confPath = matches[0]
			}
		}
	}
	if confPath == "" {
		fmt.Fprintf(os.Stderr, "vom-capture: no downloaded VM for %q in cwd (run `quickget vom %s` first, or pass --vm)\n", slug, slug)
		return 1
	}
	media, err := parseVomConf(confPath, vmDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vom-capture:", err)
		return 1
	}
	if media.disk == "" && media.floppy == "" && media.iso == "" {
		fmt.Fprintf(os.Stderr, "vom-capture: %s carries no bootable media\n", confPath)
		return 1
	}
	waits, err := parseWaitList(waitArg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vom-capture:", err)
		return 2
	}
	if len(waits) == 0 {
		waits = []int{45}
	}
	qemu := qemuBinary()
	if qemu == "" {
		fmt.Fprintln(os.Stderr, "vom-capture: qemu-system-x86_64/i386 not on PATH")
		return 1
	}
	if outdir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintln(os.Stderr, "vom-capture: no home dir:", err)
			return 1
		}
		outdir = filepath.Join(home, ".cache", "quickemu", "vom-shots", slug)
	}
	if err := os.MkdirAll(outdir, 0755); err != nil {
		fmt.Fprintln(os.Stderr, "vom-capture:", err)
		return 1
	}
	tmp, err := os.MkdirTemp("", "vom-capture-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "vom-capture:", err)
		return 1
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
	ctx, cancel := context.WithTimeout(context.Background(),
		time.Duration(waits[len(waits)-1]+30)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, qemu, args...)
	var qerr strings.Builder
	cmd.Stdout, cmd.Stderr = &qerr, &qerr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "vom-capture:", err)
		return 1
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			fmt.Fprintln(os.Stderr, "vom-capture: monitor socket never appeared:", strings.TrimSpace(qerr.String()))
			return 1
		}
		time.Sleep(100 * time.Millisecond)
	}
	start := time.Now()
	var shots []string
	for _, w := range waits {
		if d := time.Until(start.Add(time.Duration(w) * time.Second)); d > 0 {
			timer := time.NewTimer(d)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
			}
		}
		ppm := filepath.Join(tmp, fmt.Sprintf("shot-%d.ppm", w))
		if err := vomScreendump(ctx, sock, ppm); err != nil {
			fmt.Fprintf(os.Stderr, "vom-capture: screendump@%ds: %v\n", w, err)
			continue
		}
		pngPath := filepath.Join(outdir, fmt.Sprintf("capture_%03ds.png", w))
		if err := ppmToPNGFile(ppm, pngPath); err != nil {
			fmt.Fprintf(os.Stderr, "vom-capture: %v\n", err)
			continue
		}
		shots = append(shots, pngPath)
	}
	if len(shots) == 0 {
		fmt.Fprintln(os.Stderr, "vom-capture: no frames captured — VM may have failed to boot:",
			strings.TrimSpace(qerr.String()))
		return 1
	}
	out, _ := json.Marshal(map[string]any{
		"slug": slug, "shots": shots, "captured": len(shots),
		"dir": outdir, "generated": true, "launcher": launcher,
	})
	fmt.Println(string(out))
	return 0
}
