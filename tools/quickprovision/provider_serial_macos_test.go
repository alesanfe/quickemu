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
		"137\\.4 GB",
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
