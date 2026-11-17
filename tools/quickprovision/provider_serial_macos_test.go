package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPPMInfo(t *testing.T) {
	hdr := []byte("P6\n800 600\n255\n")
	pix := make([]byte, 800*600*3)
	b := append(hdr, pix...)
	w, h, off, ok := ppmInfo(b)
	if !ok || w != 800 || h != 600 {
		t.Fatalf("ppmInfo = %dx%d ok=%v, want 800x600", w, h, ok)
	}
	if off != len(hdr) {
		t.Fatalf("pixel offset %d, want %d", off, len(hdr))
	}
	if _, _, _, ok := ppmInfo([]byte("not a ppm")); ok {
		t.Fatal("ppmInfo accepted non-PPM data")
	}
}

func TestRegionChanged(t *testing.T) {
	w, h := 800, 600
	mk := func(fill byte) []byte {
		b := []byte("P6\n800 600\n255\n")
		pix := make([]byte, w*h*3)
		for i := range pix {
			pix[i] = fill
		}
		return append(b, pix...)
	}
	if regionChanged(mk(0), mk(0)) {
		t.Fatal("regionChanged true on identical frames")
	}
	if !regionChanged(mk(0), mk(200)) {
		t.Fatal("regionChanged false on fully different frames")
	}
}

func TestMacEraseInstallCommand(t *testing.T) {
	cmd := macEraseInstallCommand("137.4")
	for _, want := range []string{
		"diskutil list",
		"t='137.4'",
		"diskutil eraseDisk APFS MACOS",
		"startosinstall",
		"--nointeraction",
		"/Volumes/MACOS",
		"--agreetolicense",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("erase command missing %q:\n%s", want, cmd)
		}
	}
	// The generated one-liner must parse under bash 3.2 (recoveryOS).
	f := filepath.Join(t.TempDir(), "erase.sh")
	if err := os.WriteFile(f, []byte("#!/bin/bash\n"+cmd+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("bash", "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("erase command fails bash -n: %v\n%s", err, out)
	}
	if strings.Contains(cmd, "disk0") {
		t.Errorf("erase command hardcodes disk0:\n%s", cmd)
	}
	if strings.Contains(cmd, "/Applications/") {
		t.Error("erase command references /Applications — recovery has no such path")
	}
}

func TestRenderMacSetupPlaceholders(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "tester"
	p.Identity.Password = "s3cret"
	p.Identity.Hostname = "mac1"
	out := renderMacSetup(p, "ssh-ed25519 AAAAC3 fake")
	for _, bad := range []string{"{{", "}}", "__HOST__", "__USER__"} {
		if strings.Contains(out, bad) {
			t.Errorf("rendered script still contains placeholder %q", bad)
		}
	}
	for _, want := range []string{"tester", "mac1", "ssh-ed25519 AAAAC3 fake",
		".AppleSetupDone", "launchd", "Remote Login"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered script missing %q", want)
		}
	}
	// The embedded script must parse under bash (recoveryOS ships
	// bash 3.2 — no associative arrays, no \\n in ${} etc.).
	f := filepath.Join(t.TempDir(), "macsetup.sh")
	if err := os.WriteFile(f, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("bash", "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("rendered script fails bash -n: %v\n%s", err, b)
	}
}

func TestTypeTextMapping(t *testing.T) {
	for _, ch := range []rune{'/', '.', '-', '_', ' ', '$', '"', '\'', '(', ')', '*', '='} {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' {
			continue
		}
		if _, ok := macCharMap[ch]; !ok {
			t.Errorf("macCharMap missing %q", ch)
		}
	}
}

func TestRamGiB(t *testing.T) {
	for in, want := range map[string]int{
		"8G": 8, "8192M": 8, "4G": 4, "": 0, "abc": 0,
	} {
		if got := ramGiB(in); got != want {
			t.Errorf("ramGiB(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestMacosModernRecoveryNav(t *testing.T) {
	for _, rel := range []string{"ventura", "sonoma", "sequoia", "tahoe",
		"Ventura", "SONOMA"} {
		if !macosModernRecoveryNav(rel) {
			t.Errorf("macosModernRecoveryNav(%q) = false, want true", rel)
		}
	}
	for _, rel := range []string{"high-sierra", "mojave", "catalina",
		"big-sur", "monterey", "sierra", "elcapitan", "yosemite",
		"mavericks", "mountainlion", "lion", ""} {
		if macosModernRecoveryNav(rel) {
			t.Errorf("macosModernRecoveryNav(%q) = true, want false", rel)
		}
	}
}

func TestTerminalNavCandidates(t *testing.T) {
	// Modern releases reuse the proven fixed path verbatim.
	modern := terminalNavCandidates("sonoma")
	if len(modern) != 1 {
		t.Fatalf("modern candidates = %d, want 1", len(modern))
	}
	if strings.Join(modern[0], ",") != strings.Join(terminalNav, ",") {
		t.Fatalf("modern candidate != terminalNav: %v", modern[0])
	}

	// Legacy releases lead with a type-ahead candidate on the most
	// likely Utilities position (right x4) that spells out "terminal".
	legacy := terminalNavCandidates("high-sierra")
	if len(legacy) < 2 {
		t.Fatalf("legacy candidates = %d, want >=2", len(legacy))
	}
	first := legacy[0]
	wantHead := []string{"ctrl-f2", "right", "right", "right", "right",
		"down", "t", "e", "r", "m", "i", "n", "a", "l", "ret"}
	if strings.Join(first, ",") != strings.Join(wantHead, ",") {
		t.Fatalf("first legacy candidate = %v, want %v", first, wantHead)
	}
	// Every type-ahead candidate must select with "ret" and contain the
	// full "terminal" type-ahead; blind down-counts follow as fallback.
	ta, blind := 0, 0
	for _, c := range legacy {
		joined := strings.Join(c, ",")
		if strings.Contains(joined, ",t,e,r,m,i,n,a,l,") {
			ta++
		} else {
			blind++
		}
		if c[len(c)-1] != "ret" {
			t.Errorf("candidate does not end in ret: %v", c)
		}
	}
	if ta == 0 || blind == 0 {
		t.Fatalf("legacy candidates lack type-ahead (%d) or blind (%d)", ta, blind)
	}
}

func TestPPMTextEdges(t *testing.T) {
	w, h := 200, 100
	mk := func(textRows map[int]bool) []byte {
		b := []byte("P6\n200 100\n255\n")
		pix := make([]byte, w*h*3)
		// Default solid mid-grey.
		for i := range pix {
			pix[i] = 128
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				o := (y*w + x) * 3
				if textRows[y] {
					// Alternating black/white → many luminance edges.
					v := byte(0)
					if x%2 == 0 {
						v = 255
					}
					pix[o], pix[o+1], pix[o+2] = v, v, v
				}
			}
		}
		return append(b, pix...)
	}
	solid := mk(map[int]bool{})
	if n := ppmTextEdges(solid); n != 0 {
		t.Fatalf("ppmTextEdges(solid) = %d, want 0", n)
	}
	// Text band y=10..29 step2 → rows 10,12,...,28 = 10 counted rows.
	band := map[int]bool{}
	for y := 10; y < 30; y++ {
		band[y] = true
	}
	if n := ppmTextEdges(mk(band)); n < 8 {
		t.Fatalf("ppmTextEdges(text band) = %d, want >=8", n)
	}
}

func TestConfDiskSizeGB(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	// 128 GiB → 137.4 GB (GiB × 1.073741824, one decimal)
	if err := os.WriteFile(conf, []byte(`disk_size="128G"`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := confDiskSizeGB(conf); got != "137.4" {
		t.Fatalf("128G → %s, want 137.4", got)
	}
	// Missing key → default 128G.
	if err := os.WriteFile(conf, []byte("name=\"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := confDiskSizeGB(conf); got != "137.4" {
		t.Fatalf("default → %s, want 137.4", got)
	}
}
