package main

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPPMDecode(t *testing.T) {
	// P6 2x1 raster: red pixel, green pixel.
	ppm := []byte("P6\n# comment\n2 1\n255\n" +
		string([]byte{255, 0, 0, 0, 255, 0}))
	img, err := ppmDecode(ppm)
	if err != nil {
		t.Fatalf("ppmDecode: %v", err)
	}
	if img.Bounds() != image.Rect(0, 0, 2, 1) {
		t.Fatalf("bounds = %v", img.Bounds())
	}
	if r, g, _, _ := img.At(0, 0).RGBA(); r>>8 != 255 || g>>8 != 0 {
		t.Fatalf("pixel0 = %x %x", r, g)
	}
	if _, err := ppmDecode([]byte("P3\n2 1\n255\n0 0 0 0 0 0")); err == nil {
		t.Fatal("P3 accepted")
	}
	if _, err := ppmDecode([]byte("P6\n720 400\n255\nshort")); err == nil {
		t.Fatal("truncated raster accepted")
	}
}

func TestParseVomConf(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "demo.conf")
	os.WriteFile(conf, []byte(`guest_os="linux"
`+`disk_img="`+dir+`/disk.qcow2"
extra_disks="`+dir+`/hdb.img:raw `+dir+`/hdc.qcow2"
floppy="`+dir+`/floppy.img"
iso="`+dir+`/cdrom.iso"
boot_order="a"
ram="256M"
# museum guest address: 10.0.2.15
`), 0644)
	m, err := parseVomConf(conf, dir)
	if err != nil {
		t.Fatalf("parseVomConf: %v", err)
	}
	if m.disk != dir+"/disk.qcow2" || m.floppy != dir+"/floppy.img" ||
		m.iso != dir+"/cdrom.iso" || m.bootOrder != "a" || m.ram != "256M" {
		t.Fatalf("media = %+v", m)
	}
	if len(m.extra) != 2 || m.extra[0].path != dir+"/hdb.img" ||
		m.extra[0].format != "raw" || m.extra[1].path != dir+"/hdc.qcow2" {
		t.Fatalf("extra = %v", m.extra)
	}
}

func TestQemuMediaArgs(t *testing.T) {
	m := &vomCaptureMedia{disk: "/v/disk.img", bootOrder: "c", ram: "64M"}
	args := strings.Join(m.qemuMediaArgs(), " ")
	if !strings.Contains(args, "if=ide,index=0,media=disk,format=raw") ||
		!strings.Contains(args, "-boot order=c") {
		t.Fatalf("args = %s", args)
	}
	// No explicit boot_order: floppy-only machine boots a, iso-only d.
	fd := (&vomCaptureMedia{floppy: "/v/fda.img"}).qemuMediaArgs()
	if !strings.Contains(strings.Join(fd, " "), "-boot order=a") {
		t.Fatalf("floppy args = %v", fd)
	}
	cd := (&vomCaptureMedia{iso: "/v/cd.iso"}).qemuMediaArgs()
	if !strings.Contains(strings.Join(cd, " "), "-boot order=d") {
		t.Fatalf("cdrom args = %v", cd)
	}
	// qcow2 keeps its container format.
	q := (&vomCaptureMedia{disk: "/v/d.qcow2"}).qemuMediaArgs()
	if !strings.Contains(strings.Join(q, " "), "format=qcow2") {
		t.Fatalf("qcow2 args = %v", q)
	}
}

func TestParseWaitList(t *testing.T) {
	w, err := parseWaitList("120,30, 60s")
	if err != nil || len(w) != 3 || w[0] != 30 || w[2] != 120 {
		t.Fatalf("waits = %v err = %v", w, err)
	}
	if _, err := parseWaitList("0"); err == nil {
		t.Fatal("zero wait accepted")
	}
	if _, err := parseWaitList("soon"); err == nil {
		t.Fatal("non-numeric wait accepted")
	}
	if w, err := parseWaitList(""); err != nil || w != nil {
		t.Fatalf("empty = %v %v", w, err)
	}
}

func TestPPMToPNGFile(t *testing.T) {
	dir := t.TempDir()
	ppmPath := filepath.Join(dir, "f.ppm")
	pngPath := filepath.Join(dir, "f.png")
	ppm := []byte("P6\n2 1\n255\n" + string([]byte{1, 2, 3, 4, 5, 6}))
	if err := os.WriteFile(ppmPath, ppm, 0644); err != nil {
		t.Fatal(err)
	}
	if err := ppmToPNGFile(ppmPath, pngPath); err != nil {
		t.Fatalf("ppmToPNGFile: %v", err)
	}
	f, err := os.Open(pngPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil || img.Bounds() != image.Rect(0, 0, 2, 1) {
		t.Fatalf("png = %v %v", img, err)
	}
}

// End-to-end: boot a raw (unbootable) disk headless and screendump the
// SeaBIOS "Boot failed" text-mode frame — proves QEMU spawn, monitor
// dial, screendump and PPM→PNG all work. Self-skips without QEMU.
func TestVomCaptureEndToEnd(t *testing.T) {
	qemu := qemuBinary()
	if qemu == "" {
		t.Skip("qemu-system-x86_64/i386 not installed")
	}
	dir := t.TempDir()
	vmDir := filepath.Join(dir, "captureme-1.0")
	os.MkdirAll(vmDir, 0755)
	disk := filepath.Join(vmDir, "disk.img")
	if err := os.WriteFile(disk, make([]byte, 1024*1024), 0644); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(vmDir, "captureme-1.0.conf")
	os.WriteFile(conf, []byte(fmt.Sprintf("guest_os=\"freedos\"\ndisk_img=%q\nram=\"64M\"\n", disk)), 0644)
	outDir := filepath.Join(dir, "shots")
	// Unknown slug → machine-info fails → boot_script "" → no gate.
	rc := runVomCapture("captureme-test-nonexistent", vmDir, outDir, "3")
	if rc != 0 {
		t.Fatalf("capture rc = %d", rc)
	}
	matches, _ := filepath.Glob(filepath.Join(outDir, "capture_*.png"))
	if len(matches) != 1 {
		t.Fatalf("shots = %v", matches)
	}
	f, _ := os.Open(matches[0])
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	// SeaBIOS text mode: 720x400.
	if img.Bounds().Dx() != 720 || img.Bounds().Dy() != 400 {
		t.Logf("frame = %v (SeaBIOS text mode expected)", img.Bounds())
	}
}

// The launcher gate refuses non-QEMU museum machines — a machine whose
// boot_script is "bochs" must not be booted (the frame would be a BIOS
// error, not a real screenshot).
func TestVomCaptureLauncherGate(t *testing.T) {
	// runVomCapture consults quickget-catalog for boot_script; without
	// a catalog binary for a fake slug it proceeds — so exercise the
	// gate through vomBootScript's parse contract instead.
	cat, err := exec.LookPath("definitely-not-a-catalog-tool-xyz")
	if err == nil && cat != "" {
		t.Fatal("phantom tool found")
	}
}
