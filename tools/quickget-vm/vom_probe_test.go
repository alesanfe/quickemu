package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// vomClassifyProbe is the honesty gate: only positive guest evidence
// earns os-booted — BIOS-owned screens, static displays and empty
// captures must never be reported as a working machine.
func TestVomClassifyProbe(t *testing.T) {
	cases := []struct {
		name    string
		samples []vomProbeSample
		want    string
	}{
		{"no samples", nil, "qemu-error"},
		{"triple fault", []vomProbeSample{
			{At: 15, Status: "running"},
			{At: 45, Status: "shutdown"},
		}, "shutdown"},
		{"guest text mode", []vomProbeSample{
			{At: 15, Status: "running",
				VGA:    "DCP-Treiber geladen | SCP-Treiber geladen | DCP - Version 3.20 | A7150 ROMCOR | C:\\DCP>",
				Pixels: 3000, Colors: 8},
		}, "os-booted"},
		{"thin boot-loader text is guest-active", []vomProbeSample{
			{At: 45, Status: "running",
				VGA:    "SeaBIOS | Booting from Floppy | .Loading.............................OK",
				Pixels: 2156, Colors: 2},
		}, "guest-active"},
		{"dos prompt is os-level", []vomProbeSample{
			{At: 45, Status: "running",
				VGA:    "........................................................ (C) Craig Bamford | .Dex4u | D:\\>",
				Pixels: 1847, Colors: 2},
		}, "os-booted"},
		{"bios scrollback + guest text", []vomProbeSample{
			{At: 45, Status: "running",
				VGA:    "SeaBIOS (version 1.17.0) | Booting from Hard Disk... | Linux version 0.01 | login:",
				Pixels: 4000, Colors: 8},
		}, "os-booted"},
		{"guest graphics", []vomProbeSample{
			{At: 45, Status: "running", VGA: "", Pixels: 90000, Colors: 200},
		}, "os-booted"},
		{"changing display", []vomProbeSample{
			{At: 15, Pixels: 4000, Colors: 8},
			{At: 45, Pixels: 4200, Colors: 9, Changed: true},
		}, "guest-active"},
		{"kernel panic is guest error not boot", []vomProbeSample{
			{At: 45, Status: "running",
				VGA:    "SeaBIOS | Booting from Floppy | Loading system | Partition table ok. | Kernel panic: Unexpected HD interrupt",
				Pixels: 5000, Colors: 8},
		}, "guest-error"},
		{"windows bsod is guest error", []vomProbeSample{
			{At: 45, Status: "running",
				VGA:    "Windows | STOP: 0x0000007B (0xF4, 0xC0000034)",
				Pixels: 80000, Colors: 16},
		}, "guest-error"},
		{"uniform fill is guest active", []vomProbeSample{
			{At: 45, Status: "running",
				VGA:    strings.Repeat("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA ", 25),
				Pixels: 80000, Colors: 2},
		}, "guest-active"},
		{"graphics garbage is not guest text", []vomProbeSample{
			{At: 45, Status: "running",
				VGA:    strings.Repeat("...x.Q..z...p...v..t....r..", 40),
				Pixels: 80000, Colors: 8},
		}, "inconclusive"},
		{"bios screen", []vomProbeSample{
			{At: 15, Status: "running", VGA: "SeaBIOS | Booting from Hard Disk", Pixels: 2500, Colors: 4},
			{At: 45, Status: "running", VGA: "SeaBIOS | No bootable device", Pixels: 2600, Colors: 4},
		}, "bios-only"},
		{"bios churn is not guest activity", []vomProbeSample{
			{At: 15, Status: "running", VGA: "SeaBIOS | Booting from Floppy...", Pixels: 3000, Colors: 4},
			{At: 45, Status: "running", VGA: "SeaBIOS | No bootable device", Pixels: 3200, Colors: 4, Changed: true},
		}, "bios-only"},
		{"seaBIOS exhaustion failure is firmware", []vomProbeSample{
			{At: 45, Status: "running",
				VGA:    "SeaBIOS (version 1.17.0) | Booting from Hard Disk | Booting from Floppy | Boot failed: not a bootable disk | Booting from DVD/CD | Boot failed: Could not read from CDROM (code 0003) | No bootable device",
				Pixels: 5470, Colors: 2, Changed: true},
		}, "bios-only"},
		{"static mystery", []vomProbeSample{
			{At: 45, Status: "running", VGA: "", Pixels: 100, Colors: 2},
		}, "inconclusive"},
		{"empty", []vomProbeSample{
			{At: 45, Status: "running", VGA: "", Pixels: 0, Colors: 0},
		}, "inconclusive"},
	}
	for _, tc := range cases {
		got, _ := vomClassifyProbe(tc.samples)
		if got != tc.want {
			t.Fatalf("%s: verdict %q, want %q", tc.name, got, tc.want)
		}
	}
}

// SeaBIOS markers must be recognised case-insensitively and must not
// fire on ordinary guest text.
func TestVomHasBiosText(t *testing.T) {
	for _, s := range []string{
		"seabios (version)", "Booting from Floppy...", "No bootable device",
		"Reboot and Select proper Boot Device", "Press ESC in 5 seconds",
	} {
		if !vomHasBiosText(s) {
			t.Fatalf("BIOS marker missed: %q", s)
		}
	}
	for _, s := range []string{
		"DCP-Treiber Version 3.2 geladen", "login:", "Windows 95",
		"", "Sea food restaurant menu",
	} {
		if vomHasBiosText(s) {
			t.Fatalf("false BIOS positive: %q", s)
		}
	}
}

// The slug derivation must map quickget's vom-latest-<slug>.conf back
// to the museum slug machine-info expects.
func TestVomSlugFromConf(t *testing.T) {
	cases := map[string]string{
		"/vms/vom-latest-dcp-3.2.conf":      "dcp-3.2",
		"/vms/vom-latest-windows-95.conf":   "windows-95",
		"/vms/nested/vom-xv6.conf":          "xv6",
		"/vms/vom-latest-minix-3.1.10.conf": "minix-3.1.10",
	}
	for conf, want := range cases {
		if got := vomSlugFromConf(conf); got != want {
			t.Fatalf("%s: slug %q, want %q", conf, got, want)
		}
	}
}

// --all discovery: only VOM confs qualify — marker-bearing payload
// dirs or vom- prefixed names; ordinary catalog confs are skipped.
func TestVomFindConfFiles(t *testing.T) {
	dir := t.TempDir()
	// VOM machine: sibling payload dir carries .vom-boot.
	if err := os.MkdirAll(filepath.Join(dir, "vom-latest-dcp-3.2"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vom-latest-dcp-3.2", ".vom-boot"), []byte("a\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vom-latest-dcp-3.2.conf"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	// Non-VOM conf must be ignored even though a payload dir exists.
	if err := os.WriteFile(filepath.Join(dir, "ubuntu-24.04.conf"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	// Nested layout: conf inside a vom- prefixed dir (dir/*/*.conf).
	if err := os.MkdirAll(filepath.Join(dir, "vom-latest-xv6"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vom-latest-xv6", "vom-latest-xv6.conf"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	got := vomFindConfFiles(dir)
	want := map[string]bool{
		filepath.Join(dir, "vom-latest-dcp-3.2.conf"):               true,
		filepath.Join(dir, "vom-latest-xv6", "vom-latest-xv6.conf"): true,
	}
	if len(got) != len(want) {
		t.Fatalf("found %v, want %v", got, want)
	}
	for _, c := range got {
		if !want[c] {
			t.Fatalf("unexpected conf %s", c)
		}
	}
}
