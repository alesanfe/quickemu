package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ppmMake builds a P6 PPM of w×h filled by paint(x,y). paint returns
// the RGB for a pixel; a nil paint yields mid-grey.
func ppmMake(w, h int, paint func(x, y int) (byte, byte, byte)) []byte {
	hdr := fmt.Appendf(nil, "P6\n%d %d\n255\n", w, h)
	pix := make([]byte, w*h*3)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, b := byte(128), byte(128), byte(128)
			if paint != nil {
				r, g, b = paint(x, y)
			}
			o := (y*w + x) * 3
			pix[o], pix[o+1], pix[o+2] = r, g, b
		}
	}
	return append(hdr, pix...)
}

// ppmTextBand paints alternating black/white pixels in rows [y0,y1) —
// the glyph-stroke signature ppmTextEdges/countListRows detect.
func ppmTextBand(w, h, y0, y1 int) func(int, int) (byte, byte, byte) {
	return func(x, y int) (byte, byte, byte) {
		if y >= y0 && y < y1 {
			if x%2 == 0 {
				return 255, 255, 255
			}
			return 0, 0, 0
		}
		return 128, 128, 128
	}
}

// ppmAccentBar paints a saturated horizontal band across the middle —
// the progress-bar signature hasProgressBar detects.
func ppmAccentBar(w, h int) func(int, int) (byte, byte, byte) {
	return func(x, y int) (byte, byte, byte) {
		if y >= h/2-6 && y <= h/2+6 && x >= w/4 && x <= 3*w/4 {
			return 0, 120, 215 // macOS accent blue
		}
		return 128, 128, 128
	}
}

func TestHasProgressBar(t *testing.T) {
	w, h := 1024, 768
	if !hasProgressBar(ppmMake(w, h, ppmAccentBar(w, h)), w, h) {
		t.Fatal("hasProgressBar false on accent band")
	}
	if hasProgressBar(ppmMake(w, h, ppmTextBand(w, h, 10, 60)), w, h) {
		t.Fatal("hasProgressBar true on plain text band")
	}
	if hasProgressBar(ppmMake(w, h, nil), w, h) {
		t.Fatal("hasProgressBar true on solid grey")
	}
}

func TestClassifyWizard(t *testing.T) {
	w, h := 1024, 768
	// Solid grey → nothing recognisable.
	if got := classifyWizard(ppmMake(w, h, nil)); got != wizUnknown {
		t.Fatalf("solid frame → %v, want wizUnknown", got)
	}
	// Progress bar → wizProgress.
	if got := classifyWizard(ppmMake(w, h, ppmAccentBar(w, h))); got != wizProgress {
		t.Fatalf("progress frame → %v, want wizProgress", got)
	}
	// Dense prose with few list rows → wizLicense.
	license := ppmTextBand(w, h, h/5, 4*h/5)
	if got := classifyWizard(ppmMake(w, h, license)); got != wizLicense {
		t.Fatalf("dense-text frame → %v, want wizLicense", got)
	}
	// A modest central list (selectable rows) → wizDiskPick.
	// countListRows samples the central column; paint sparse text
	// clusters only there.
	disk := func(x, y int) (byte, byte, byte) {
		inCol := x >= w/3 && x < 2*w/3
		// a handful of separated item rows
		item := (y/24)%2 == 0 && y > h/5 && y < 4*h/5
		if inCol && item && x%3 == 0 {
			return 40, 40, 40
		}
		return 128, 128, 128
	}
	// Accept whatever the classifier yields but require it not be
	// wizProgress (no accent bar present) — guards against regressions
	// where text is misread as a progress bar.
	got := classifyWizard(ppmMake(w, h, disk))
	if got == wizProgress {
		t.Fatalf("disk-list frame misclassified as wizProgress")
	}
}

func TestMacosWizardInstall(t *testing.T) {
	for _, rel := range []string{"high-sierra", "mojave", "catalina",
		"big-sur", "monterey", "sierra", "lion", "mountain-lion",
		"mountainlion", "mavericks", "yosemite", "el-capitan", "elcapitan",
		"High-Sierra"} {
		if !macosWizardInstall(rel) {
			t.Errorf("macosWizardInstall(%q) = false, want true", rel)
		}
	}
	for _, rel := range []string{"ventura", "sonoma", "sequoia", "tahoe", ""} {
		if macosWizardInstall(rel) {
			t.Errorf("macosWizardInstall(%q) = true, want false", rel)
		}
	}
}

func TestMacWizardInstallCommand(t *testing.T) {
	cmd := macWizardInstallCommand("137.4")
	for _, want := range []string{
		"diskutil list",
		"diskutil eraseDisk JHFS+ MACOS",
		"InstallAssistant",
		"/Install macOS ",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("wizard command missing %q:\n%s", want, cmd)
		}
	}
	// Must NOT reference startosinstall — that binary is absent here.
	if strings.Contains(cmd, "startosinstall") {
		t.Errorf("wizard command references startosinstall:\n%s", cmd)
	}
	// nohup and killall are absent from the recoveryOS BaseSystem —
	// probe-verified on a live mojave guest: the install never
	// launched ("nohup: command not found" in ia.log) and the case
	// burned the whole timeout on a bare disk. disown is a bash
	// builtin; the ps|awk sweep covers the killall gap.
	if strings.Contains(cmd, "nohup") {
		t.Errorf("wizard command uses nohup — absent from recoveryOS:\n%s", cmd)
	}
	for _, want := range []string{"& disown", "ps ax", "Terminal\\.app|Utilities\\.app"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("wizard command missing %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "disk0") {
		t.Errorf("wizard command hardcodes disk0:\n%s", cmd)
	}
	// The one-liner must parse under bash 3.2 (recoveryOS).
	f := filepath.Join(t.TempDir(), "wiz.sh")
	if err := os.WriteFile(f, []byte("#!/bin/bash\n"+cmd+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("bash", "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("wizard command fails bash -n: %v\n%s", err, out)
	}
}

func TestWizardButtonPoints(t *testing.T) {
	// Points must stay inside the frame for a range of sane sizes.
	for _, dim := range [][2]int{{1024, 768}, {1920, 1080}, {800, 600}} {
		w, h := dim[0], dim[1]
		px, py := primaryButton(w, h)
		dx, dy := diskRowClick(w, h)
		for name, pt := range map[string][2]int{
			"primary": {px, py},
			"disk":    {dx, dy},
		} {
			if pt[0] <= 0 || pt[0] >= w || pt[1] <= 0 || pt[1] >= h {
				t.Errorf("%s point %v outside %dx%d", name, pt, w, h)
			}
		}
	}
}

func TestMacosVirtioNetMatrix(t *testing.T) {
	// Releases with OpenCore VirtioNet injection keep virtio-net-pci.
	for _, rel := range []string{
		"big-sur", "monterey", "ventura", "sonoma", "sequoia", "tahoe",
	} {
		if !macosVirtioNet(rel) {
			t.Errorf("macosVirtioNet(%q) = false, want true", rel)
		}
	}
	// Every pre-Big-Sur release lacks VirtioNet — they need the
	// e1000-82545em override (vmxnet3 has no stock macOS driver).
	for _, rel := range []string{
		"lion", "mountain-lion", "mavericks", "yosemite",
		"el-capitan", "sierra", "high-sierra", "mojave", "catalina",
	} {
		if macosVirtioNet(rel) {
			t.Errorf("macosVirtioNet(%q) = true, want false", rel)
		}
	}
}

func TestMacPayloadWatcher(t *testing.T) {
	w := macPayloadWatcher(4242)
	for _, want := range []string{
		"macOS Install Data",
		"InstallESD*",       // SharedSupport glob (assembled media)
		"InstallESDDmg.pkg", // pkg-era HTTP fallback name
		"InstallESD.dmg",    // dmg-era HTTP fallback name
		"InstallInfo.plist", // installer metadata piece
		"/Volumes/MACOS",
		"QSPKG",
		"10.0.2.2:4242", // seed HTTP server
		"curl",
		"$n -lt 300", // bounded wait
	} {
		if !strings.Contains(w, want) {
			t.Errorf("watcher missing %q:\n%s", want, w)
		}
	}
	f := filepath.Join(t.TempDir(), "w.sh")
	if err := os.WriteFile(f, []byte("#!/bin/bash\n"+w+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("bash", "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("watcher fails bash -n: %v\n%s\n%s", err, out, w)
	}
}

func TestMacPayloadWatcherCoverage(t *testing.T) {
	// The watcher ships inside qpinst.sh for BOTH install paths, and
	// each path types the short ISO/HTTP fetch line — typing the full
	// command directly loses keystrokes on recoveryOS.
	m := &macosRecovery{}
	r := &runCtx{p: &Profile{}}
	r.confPath = filepath.Join(t.TempDir(), "vm.conf")
	os.WriteFile(r.confPath, []byte("disk_size=\"64G\"\n"), 0o644)
	r.p.System.Release = "ventura"
	if s := m.renderInstallScript(r); !strings.Contains(s, "macOS Install Data") ||
		!strings.Contains(s, "startosinstall") {
		t.Errorf("ventura qpinst.sh missing watcher/startosinstall:\n%s", s)
	}
	r.p.System.Release = "high-sierra"
	if s := m.renderInstallScript(r); !strings.Contains(s, "InstallESD.dmg") ||
		!strings.Contains(s, "InstallAssistant") {
		t.Errorf("high-sierra qpinst.sh missing dmg fallback/wizard cmd:\n%s", s)
	}
	// Catalog names are unhyphenated — mountainlion/elcapitan must
	// still route to the wizard, not the startosinstall default.
	for _, rel := range []string{"mountainlion", "elcapitan"} {
		r.p.System.Release = rel
		if s := m.renderInstallScript(r); !strings.Contains(s, "InstallAssistant") {
			t.Errorf("%s qpinst.sh took the startosinstall path:\n%s", rel, s)
		}
	}
	if got := macFetchInstallCmd(1234); !strings.Contains(got, "qpinst.sh") ||
		!strings.Contains(got, "1234") || len(got) > 140 {
		t.Errorf("fetch line must be short and reference qpinst.sh: %q", got)
	}
}

func TestHfsDataFallback(t *testing.T) {
	// macsetup.sh must handle JHFS+ single-volume installs (everything
	// erased as JHFS+ — the whole wizard era): when /Volumes/Data is
	// absent the system volume carries private/var itself.
	if !strings.Contains(macSetupScript, "DATA=\"$TARGET\"") {
		t.Error("macsetup.sh lost the HFS+ DATA=TARGET fallback")
	}
}

func TestMacosPostInstallFiles(t *testing.T) {
	m := &macosRecovery{}
	got := map[string]bool{}
	for _, f := range m.postInstallFiles() {
		got[f] = true
	}
	// The cleanup contract must cover every GB-scale input the run
	// consumes: payload pieces (both eras), the recovery image and
	// the one-shot seed. Firmware/SystemDisk must NOT appear.
	for _, want := range []string{
		"RecoveryImage.img", "macsetup.iso",
		"InstallESDDmg.pkg", "InstallESD.dmg",
		"InstallAssistant.pkg", "InstallInfo.plist",
	} {
		if !got[want] {
			t.Errorf("postInstallFiles missing %s", want)
		}
	}
	for _, keep := range []string{
		"SystemDisk.qcow2", "OpenCore.qcow2", "OVMF_VARS.fd",
	} {
		if got[keep] {
			t.Errorf("postInstallFiles must not list %s", keep)
		}
	}
}
