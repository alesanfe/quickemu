package main

// iso_live_test.go — exercises the ISO-dependent helpers against real
// ISO9660 images built by the same diskfs writer the seed path uses.
// Covers volume-id/label reads, Debian-suite and Alpine-flavour
// detection, casper/NixOS bootfile extraction, isolinux APPEND parsing
// and entry-name hygiene — the paths the mutation report flagged as
// uncovered because they need a real image.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// newTestISOVolid is NewTestISO with a caller-chosen volume label —
// needed because isoVolumeID/isoLabel read the on-disc identifier.
func newTestISOVolid(t *testing.T, volid string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	mapped := map[string]string{}
	for inIso, content := range files {
		src := filepath.Join(dir, "src"+strings.ReplaceAll(inIso, "/", "_"))
		if err := os.WriteFile(src, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		mapped[inIso] = src
	}
	out := filepath.Join(dir, "test.iso")
	if err := writeFilesISO(out, volid, mapped); err != nil {
		t.Fatal(err)
	}
	return out
}

// newTestISORockRidge builds an ISO with genisoimage -R — required for
// fixtures whose names exceed ISO9660's 8.3 limit (vmlinuz-virt,
// initramfs-virt). writeFilesISO cannot substitute: go-diskfs writes a
// malformed SUSP CE record (both-endian fields with a zeroed LSB half),
// so kdomanski/iso9660 never sees the ER entry that enables Rock Ridge
// name resolution and reports mangled ISO9660 names instead. Seed ISOs
// are unaffected in production — guests read them with the kernel's
// tolerant RR parser — but quickprovision's own ISO reader needs a
// conformant image. Skips when genisoimage is absent.
func newTestISORockRidge(t *testing.T, volid string, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("genisoimage"); err != nil {
		t.Skip("genisoimage not available")
	}
	src := t.TempDir()
	for inIso, content := range files {
		p := filepath.Join(src, inIso)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "rr.iso")
	cmd := exec.Command("genisoimage", "-quiet", "-R", "-V", volid, "-o", out, src)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("genisoimage: %v\n%s", err, b)
	}
	return out
}

func TestISOVolumeIDAndLabel(t *testing.T) {
	iso := newTestISOVolid(t, "MY_LABEL_2026", map[string]string{
		"isolinux.cfg": "DEFAULT x\n",
	})
	id, err := isoVolumeID(iso)
	if err != nil {
		t.Fatalf("isoVolumeID: %v", err)
	}
	if id != "MY_LABEL_2026" {
		t.Fatalf("volume id = %q, want MY_LABEL_2026", id)
	}
	label, err := isoLabel(iso)
	if err != nil {
		t.Fatalf("isoLabel: %v", err)
	}
	if label == "" {
		t.Fatal("isoLabel returned empty label")
	}
}

func TestISOVolumeIDErrors(t *testing.T) {
	// Not an ISO at all.
	bad := filepath.Join(t.TempDir(), "x.iso")
	if err := os.WriteFile(bad, []byte("not an iso"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := isoVolumeID(bad); err == nil {
		t.Fatal("expected error on non-ISO input")
	}
	if _, err := isoLabel(bad); err == nil {
		t.Fatal("expected error on non-ISO input")
	}
	if _, err := isoVolumeID(filepath.Join(t.TempDir(), "missing.iso")); err == nil {
		t.Fatal("expected error on missing file")
	}
}

func TestISODebianSuite(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{
			name: "bookworm release",
			files: map[string]string{
				"dists/bookworm/Release":                    "Suite: bookworm\n",
				"dists/bookworm/main/binary-amd64/Packages": "x\n",
			},
			want: "bookworm",
		},
		{
			name: "inrelease only",
			files: map[string]string{
				"dists/bullseye/InRelease": "x\n",
			},
			want: "bullseye",
		},
		{
			name: "newest suite wins",
			files: map[string]string{
				"dists/bookworm/Release": "x\n",
				"dists/trixie/Release":   "x\n",
			},
			want: "trixie",
		},
		{
			name: "unknown suite only",
			files: map[string]string{
				"dists/forky-custom/Release": "x\n",
			},
			want: "",
		},
		{
			name:  "no dists",
			files: map[string]string{"isolinux.cfg": "x\n"},
			want:  "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isoDebianSuite(NewTestISO(t, tc.files)); got != tc.want {
				t.Fatalf("isoDebianSuite = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAlpineKernelFlavorLive(t *testing.T) {
	// Flavor names exceed ISO9660's 8.3 limit, so the positive case
	// needs a conformant Rock Ridge image (genisoimage -R); the
	// negative cases run on the hermetic diskfs fixture.
	t.Run("virt pair", func(t *testing.T) {
		iso := newTestISORockRidge(t, "alpine-virt-3.21.0-x86_64", map[string]string{
			"boot/vmlinuz-virt":   "k",
			"boot/initramfs-virt": "i",
		})
		// alpineKernelFlavor/alpineRelease read the basename.
		renamed := filepath.Join(filepath.Dir(iso), "alpine-virt-3.21.0-x86_64.iso")
		if err := os.Rename(iso, renamed); err != nil {
			t.Fatal(err)
		}
		f, err := alpineKernelFlavor(renamed)
		if err != nil {
			t.Fatalf("alpineKernelFlavor: %v", err)
		}
		if f != "virt" {
			t.Fatalf("flavour = %q, want virt", f)
		}
		if got := alpineRelease(renamed); got != "v3.21" {
			t.Fatalf("alpineRelease = %q, want v3.21", got)
		}
	})

	t.Run("unpaired kernel", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{
			"boot/vmlinuz": "k",
		})
		if _, err := alpineKernelFlavor(iso); err == nil {
			t.Fatal("expected error without initramfs pair")
		}
	})

	t.Run("no boot dir", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{"isolinux.cfg": "x\n"})
		if _, err := alpineKernelFlavor(iso); err == nil {
			t.Fatal("expected error without boot/ contents")
		}
	})

	t.Run("release fallback", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{"x": "y"})
		if got := alpineRelease(iso); got != "latest-stable" {
			t.Fatalf("alpineRelease = %q, want latest-stable", got)
		}
	})
}

func TestPickAlpineFlavorTable(t *testing.T) {
	cases := []struct {
		names   []string
		isoBase string
		want    string
		ok      bool
	}{
		{[]string{"vmlinuz-virt", "initramfs-virt"}, "alpine-virt-3.21.iso", "virt", true},
		// Rock Ridge names as listISODir returns them (lowercase,
		// version/;N stripped) — the '-' survives RR so dirNorm sees
		// the flavour suffix.
		{[]string{"vmlinuz-virt", "initramfs-virt"}, "alpine-virt-3.21.iso", "virt", true},
		{[]string{"vmlinuz-lts", "initramfs-lts", "vmlinuz-virt", "initramfs-virt"}, "alpine-x.iso", "lts", true},
		// Filename preference wins over sort order when several pairs.
		{[]string{"vmlinuz-lts", "initramfs-lts", "vmlinuz-virt", "initramfs-virt"}, "alpine-virt-x.iso", "virt", true},
		// Without Rock Ridge "initramfs-*" truncates to "initramf"
		// under ISO9660 8.3 — no pair can form (real alpine media
		// always ships RR, so this only guards the fold).
		{[]string{"vmlinuz_virt", "initramf"}, "alpine.iso", "", false},
		{[]string{"vmlinuz"}, "alpine.iso", "", false},
		{[]string{"initramfs-lts"}, "alpine.iso", "", false},
		{nil, "alpine.iso", "", false},
	}
	for _, tc := range cases {
		got, ok := pickAlpineFlavor(tc.names, tc.isoBase)
		if got != tc.want || ok != tc.ok {
			t.Errorf("pickAlpineFlavor(%v,%q) = %q,%v want %q,%v",
				tc.names, tc.isoBase, got, ok, tc.want, tc.ok)
		}
	}
}

func TestExtractCasperBootfilesLive(t *testing.T) {
	t.Run("initrd.gz pair", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{
			"casper/vmlinuz":   "KERNEL",
			"casper/initrd.gz": "INITRD",
		})
		got, err := extractCasperBootfiles(iso, t.TempDir())
		if err != nil {
			t.Fatalf("extractCasperBootfiles: %v", err)
		}
		if got["vmlinuz"] == "" || got["initrd"] == "" {
			t.Fatalf("missing keys: %v", got)
		}
		for _, p := range got {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("extracted file %s: %v", p, err)
			}
		}
	})

	t.Run("bare initrd", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{
			"casper/vmlinuz": "KERNEL",
			"casper/initrd":  "INITRD",
		})
		got, err := extractCasperBootfiles(iso, t.TempDir())
		if err != nil {
			t.Fatalf("extractCasperBootfiles: %v", err)
		}
		if got["initrd"] == "" {
			t.Fatalf("missing initrd: %v", got)
		}
	})

	t.Run("missing initrd", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{
			"casper/vmlinuz": "KERNEL",
		})
		if _, err := extractCasperBootfiles(iso, t.TempDir()); err == nil {
			t.Fatal("expected error without initrd")
		}
	})

	t.Run("no casper dir", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{"isolinux.cfg": "x\n"})
		if _, err := extractCasperBootfiles(iso, t.TempDir()); err == nil {
			t.Fatal("expected error without casper/")
		}
	})
}

func TestNixosBootArgsLive(t *testing.T) {
	t.Run("isolinux append", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{
			"isolinux.cfg": "DEFAULT x\nAPPEND init=/nix/store/abc-init root=live console=ttyS0\n",
		})
		got := nixosBootArgs(iso)
		if !strings.Contains(got, "init=/nix/store/abc-init") {
			t.Fatalf("nixosBootArgs = %q", got)
		}
	})

	t.Run("grub linux line", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{
			"boot/grub/grub.cfg": "set default=0\nlinux /bzImage ${isoboot} init=/nix/store/def root=fstab\n",
		})
		got := nixosBootArgs(iso)
		if !strings.Contains(got, "init=/nix/store/def") {
			t.Fatalf("nixosBootArgs = %q", got)
		}
		if strings.Contains(got, "${") {
			t.Fatalf("boot var leaked into args: %q", got)
		}
	})

	t.Run("fallback", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{"x": "y"})
		if got := nixosBootArgs(iso); got != "root=fstab" {
			t.Fatalf("nixosBootArgs = %q, want root=fstab", got)
		}
	})
}

func TestExtractNixosBootfilesLive(t *testing.T) {
	iso := NewTestISO(t, map[string]string{
		"boot/nix/store/aaa-linux-6.12.1/bzimage": "KERNEL",
		"boot/nix/store/aaa-linux-6.12.1/initrd":  "INITRD",
	})
	got, err := extractNixosBootfiles(iso, t.TempDir())
	if err != nil {
		t.Fatalf("extractNixosBootfiles: %v", err)
	}
	if got["bzImage"] == "" || got["initrd"] == "" {
		t.Fatalf("missing keys: %v", got)
	}
	for _, p := range got {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("extracted file %s: %v", p, err)
		}
	}

	t.Run("no pair", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{
			"boot/nix/store/aaa-linux-6.12.1/bzimage": "KERNEL",
		})
		if _, err := extractNixosBootfiles(iso, t.TempDir()); err == nil {
			t.Fatal("expected error without initrd pair")
		}
	})
}

func TestExtractBootfilesLive(t *testing.T) {
	iso := NewTestISO(t, map[string]string{
		"EFI/BOOT/vmlinuz": "K",
		"EFI/BOOT/initrd":  "I",
	})
	got, err := extractBootfiles(iso, "EFI/BOOT", t.TempDir(), []string{"vmlinuz", "initrd"})
	if err != nil {
		t.Fatalf("extractBootfiles: %v", err)
	}
	if got["vmlinuz"] == "" || got["initrd"] == "" {
		t.Fatalf("got = %v", got)
	}

	t.Run("missing wanted file", func(t *testing.T) {
		iso := NewTestISO(t, map[string]string{
			"EFI/BOOT/vmlinuz": "K",
		})
		if _, err := extractBootfiles(iso, "EFI/BOOT", t.TempDir(), []string{"vmlinuz", "initrd"}); err == nil {
			t.Fatal("expected error when wanted file absent")
		}
	})
}

func TestListISODirLive(t *testing.T) {
	// Names stay within ISO9660 8.3 so the hermetic diskfs fixture
	// round-trips them unchanged (RR names >8.3 need genisoimage).
	iso := NewTestISO(t, map[string]string{
		"boot/aaa.bin":  "k",
		"boot/bbb.cfg":  "i",
		"other/ccc.dat": "y",
	})
	names, err := listISODir(iso, "boot")
	if err != nil {
		t.Fatalf("listISODir: %v", err)
	}
	joined := strings.Join(names, ",")
	for _, want := range []string{"aaa", "bbb"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("names %v missing %q", names, want)
		}
	}
	if strings.Contains(joined, "ccc") {
		t.Fatalf("foreign dir leaked into boot listing: %v", names)
	}
}

func TestISOEntryNameTable(t *testing.T) {
	bad := []string{"", ".", "..", "a/b", "a\\b", "../x", "x\x00y", "/abs"}
	for _, n := range bad {
		if got, ok := isoEntryName(n); ok {
			t.Errorf("isoEntryName(%q) = %q,true want reject", n, got)
		}
	}
	good := []string{"vmlinuz", "initrd.gz", "foo.bar", " spaced "}
	for _, n := range good {
		if got, ok := isoEntryName(n); !ok || got != n {
			t.Errorf("isoEntryName(%q) = %q,%v want %q,true", n, got, ok, n)
		}
	}
}

func TestDirNormDirMatchTable(t *testing.T) {
	dirNormCases := map[string]string{
		"VMLINUZ-VIRT.;1": "vmlinuzvirt1",
		"initrd.gz":       "initrdgz",
		"Casper":          "casper",
		"a/b\\c":          "abc",
		"":                "",
	}
	for in, want := range dirNormCases {
		if got := dirNorm(in); got != want {
			t.Errorf("dirNorm(%q) = %q want %q", in, got, want)
		}
	}
	matchCases := []struct {
		disc, prefix string
		want         bool
	}{
		{"casper", "casper", true},
		{"CASPER.;1", "casper", true},
		{"dists-bookworm", "dists/bookworm", true},
		{"bookworm", "dists/bookworm", true}, // containment either way
		{"other", "dists", false},
		{"anything", "", true},  // empty prefix matches all
		{"zzz", "dists", false}, // no containment either way
	}
	for _, tc := range matchCases {
		if got := dirMatch(tc.disc, tc.prefix); got != tc.want {
			t.Errorf("dirMatch(%q,%q) = %v want %v", tc.disc, tc.prefix, got, tc.want)
		}
	}
}
