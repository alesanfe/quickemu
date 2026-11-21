package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The automated entry prepare-iso emits boots with proxauto but no
// console args — serialPatchGrubCfg must append ttyS0 to exactly that
// linux line and leave every other entry (and non-grub content)
// untouched.
func TestSerialPatchGrubCfg(t *testing.T) {
	cfg := `set default=0
if [ -f auto-installer-mode.toml ]; then
    set timeout=10
    menuentry 'Automated Installation' {
        echo 'Loading ...'
        linux /boot/linux26 ro ramdisk_size=16777216 rw quiet splash=silent proxmox-start-auto-installer
        initrd /boot/initrd.img
    }
fi
menuentry 'Terminal UI, Serial Console' {
    linux /boot/linux26 ro proxtui console=ttyS0,115200
    initrd /boot/initrd.img
}
`
	out, changed := serialPatchGrubCfg(cfg)
	if !changed {
		t.Fatal("expected the automated linux line to be patched")
	}
	if !strings.Contains(out,
		"proxmox-start-auto-installer console=ttyS0,115200") {
		t.Fatalf("patched line missing serial arg:\n%s", out)
	}
	// The already-serial entry must not gain a second console arg.
	if strings.Count(out, "console=ttyS0") != 2 {
		t.Fatalf("expected exactly 2 console args, got:\n%s", out)
	}
	// Idempotence: a second pass changes nothing.
	if again, ch := serialPatchGrubCfg(out); ch || again != out {
		t.Fatal("patch must be idempotent")
	}
}

// A grub.cfg without the automated entry (stock ISO layout) reports
// no change so the caller can warn instead of writing garbage.
func TestSerialPatchGrubCfgNoAutoEntry(t *testing.T) {
	cfg := "menuentry 'Graphical' {\n linux /boot/linux26 ro quiet\n}\n"
	if out, changed := serialPatchGrubCfg(cfg); changed || out != cfg {
		t.Fatal("stock menu must not be patched")
	}
}

// fitGrubCfg must return exactly size bytes: padding with an
// ignorable comment when the patch shrank the file, stripping
// cosmetic --class args when it overflowed, and refusing when even
// that cannot fit.
func TestFitGrubCfg(t *testing.T) {
	base := "menuentry 'x' {\n    linux /b ro proxauto console=ttyS0,115200\n}\n"
	// Exact fit: returned unchanged.
	if out, err := fitGrubCfg([]byte(base), len(base)); err != nil ||
		string(out) != base {
		t.Fatalf("exact fit: %v", err)
	}
	// Short content: padded to size with a comment tail.
	short := []byte("a\n")
	out, err := fitGrubCfg(short, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 10 {
		t.Fatalf("padded size %d != 10", len(out))
	}
	if !strings.HasPrefix(string(out), "a\n#") {
		t.Fatalf("padding must be a comment line: %q", out)
	}
	// Overflow with --class args to strip: fits after compaction.
	filler := strings.Repeat(" --class debian --class gnu-linux --class gnu --class os", 3)
	big := []byte(base[:len(base)-2] + filler + "\n}\n")
	out, err = fitGrubCfg(big, len(base)+40)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(base)+40 {
		t.Fatalf("stripped+padded size %d", len(out))
	}
	if strings.Contains(string(out), "--class") {
		t.Fatal("--class args must be stripped on overflow")
	}
	// Overflow that cannot fit even stripped: error.
	huge := []byte(strings.Repeat("x", 5000) + "\n")
	if _, err := fitGrubCfg(huge, 100); err == nil {
		t.Fatal("expected fit error for oversized content")
	}
}

// stripGrubClassArgs removes every ` --class <word>` token.
func TestStripGrubClassArgs(t *testing.T) {
	in := "menuentry 'x' --class debian --class gnu-linux --class os {\n linux /b ro\n}\n"
	out := stripGrubClassArgs(in)
	if strings.Contains(out, "--class") {
		t.Fatalf("class args remain: %q", out)
	}
	if !strings.Contains(out, "menuentry 'x' {") {
		t.Fatalf("unexpected strip result: %q", out)
	}
	// Idempotent on clean input.
	if stripGrubClassArgs(out) != out {
		t.Fatal("strip must be idempotent")
	}
}

// parseReportLBA reads lba+size out of the xorriso report_lba line
// and rejects foreign paths / non-matching lines.
func TestParseReportLBA(t *testing.T) {
	line := "File data lba:  0 ,     5839 ,        4 ,     6479 , '/boot/grub/grub.cfg'"
	lba, sz, ok := parseReportLBA(line, "/boot/grub/grub.cfg")
	if !ok || lba != 5839 || sz != 6479 {
		t.Fatalf("parse: %d %d %v", lba, sz, ok)
	}
	// Directory or other path must not match.
	if _, _, ok := parseReportLBA(line, "/efi/boot/grub.cfg"); ok {
		t.Fatal("wrong basename must not match")
	}
	if _, _, ok := parseReportLBA("Directory lba:  0 , 1 , 2 , 3 , '/x'", "x"); ok {
		t.Fatal("non-file line must not match")
	}
}

// Live check (QP_PATCH_LIVE=1, needs xorriso): build a real ISO9660
// carrying an automated-entry grub.cfg, run the full patch path and
// read the file back — proves the report_lba + extent-overwrite
// round-trip on actual media, not just string surgery.
func TestPatchProxmoxSerialConsoleLive(t *testing.T) {
	// Runs by default — ~1s with genisoimage+xorriso; QP_PATCH_LIVE=0
	// force-skips on hosts without the ISO toolchain.
	if os.Getenv("QP_PATCH_LIVE") == "0" {
		t.Skip("QP_PATCH_LIVE=0")
	}
	if _, err := exec.LookPath("xorriso"); err != nil {
		t.Skip("xorriso not installed")
	}
	dir := t.TempDir()
	// Realistic grub.cfg: --class args give fitGrubCfg room to
	// compact when the serial flag grows the file past its extent.
	cfg := `# GRUB configuration
set default=0
menuentry 'Automated Installation' --class proxmox --class installer {
    echo 'Loading Proxmox VE Automatic Installer ...'
    linux /boot/linux26 ro ramdisk_size=16777216 rw quiet splash=silent proxmox-start-auto-installer
    initrd /boot/initrd.img
}
menuentry 'Terminal UI' --class proxmox {
    echo 'Loading terminal UI ...'
    linux /boot/linux26 ro proxtui
    initrd /boot/initrd.img
}
`
	cfgPath := filepath.Join(dir, "grub.cfg")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(dir, "test.iso")
	if err := writeFilesISO(iso, "TESTVOL", map[string]string{
		"/boot/grub/grub.cfg": cfgPath,
	}); err != nil {
		t.Fatal(err)
	}
	if err := patchProxmoxSerialConsole(iso); err != nil {
		t.Fatalf("patch: %v", err)
	}
	extract := filepath.Join(dir, "out.cfg")
	cmd := exec.Command("xorriso", "-indev", iso, "-osirrox", "on",
		"-extract", "/boot/grub/grub.cfg", extract)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("xorriso extract: %v\n%s", err, out)
	}
	body, err := os.ReadFile(extract)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body),
		"proxmox-start-auto-installer console=ttyS0,115200") {
		t.Fatalf("patched grub.cfg not found in ISO:\n%s", body)
	}
	// Idempotent: a second patch finds console=ttyS already present
	// and leaves the file alone (no double-append).
	if err := patchProxmoxSerialConsole(iso); err != nil {
		t.Fatalf("re-patch: %v", err)
	}
	cmd = exec.Command("xorriso", "-indev", iso, "-osirrox", "on",
		"-extract", "/boot/grub/grub.cfg", extract)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("xorriso re-extract: %v\n%s", err, out)
	}
	body, _ = os.ReadFile(extract)
	if n := strings.Count(string(body), "console=ttyS0"); n != 1 {
		t.Fatalf("console=ttyS0 appears %d times after re-patch", n)
	}
}

// Error paths of patchProxmoxSerialConsole: missing tool, ISO without
// grub.cfg, and grub.cfg without the auto-installer entry.
func TestPatchProxmoxSerialConsoleErrors(t *testing.T) {
	if _, err := exec.LookPath("xorriso"); err != nil {
		t.Skip("xorriso not installed")
	}
	dir := t.TempDir()
	// No grub.cfg anywhere.
	readme := filepath.Join(dir, "readme.txt")
	os.WriteFile(readme, []byte("hi"), 0o644)
	noGrub := filepath.Join(dir, "nogrub.iso")
	if err := writeFilesISO(noGrub, "TESTVOL", map[string]string{
		"/README": readme,
	}); err != nil {
		t.Fatal(err)
	}
	if err := patchProxmoxSerialConsole(noGrub); err == nil ||
		!strings.Contains(err.Error(), "no grub.cfg") {
		t.Fatalf("no-grub err = %v", err)
	}
	// grub.cfg exists but carries no automated entry.
	plain := filepath.Join(dir, "plain.cfg")
	os.WriteFile(plain, []byte("menuentry 'x' {\n linux /vmlinuz ro\n}\n"), 0o644)
	noAuto := filepath.Join(dir, "noauto.iso")
	if err := writeFilesISO(noAuto, "TESTVOL", map[string]string{
		"/boot/grub/grub.cfg": plain,
	}); err != nil {
		t.Fatal(err)
	}
	if err := patchProxmoxSerialConsole(noAuto); err == nil ||
		!strings.Contains(err.Error(), "automated-install entry") {
		t.Fatalf("no-auto err = %v", err)
	}
	// xorriso absent from PATH → named error, not a shell failure.
	iso := filepath.Join(dir, "x.iso")
	if err := writeFilesISO(iso, "TESTVOL", map[string]string{}); err != nil {
		t.Fatal(err)
	}
	oldPath := os.Getenv("PATH")
	os.Setenv("PATH", t.TempDir())
	defer os.Setenv("PATH", oldPath)
	if err := patchProxmoxSerialConsole(iso); err == nil ||
		!strings.Contains(err.Error(), "xorriso") {
		t.Fatalf("no-xorriso err = %v", err)
	}
}

// findISOFiles + isoFileExtent against a real image: basename match,
// quoted-path parsing, and extent arithmetic (lba*2048).
func TestFindISOFilesAndExtent(t *testing.T) {
	if _, err := exec.LookPath("xorriso"); err != nil {
		t.Skip("xorriso not installed")
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, "grub.cfg")
	os.WriteFile(cfg, []byte("menuentry 'a' {\n linux /vmlinuz proxauto\n}\n"), 0o644)
	other := filepath.Join(dir, "motd")
	os.WriteFile(other, []byte("hello world\n"), 0o644)
	iso := filepath.Join(dir, "t.iso")
	if err := writeFilesISO(iso, "TESTVOL", map[string]string{
		"/boot/grub/grub.cfg": cfg,
		"/etc/motd":           other,
	}); err != nil {
		t.Fatal(err)
	}
	paths, err := findISOFiles(iso, "grub.cfg")
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if len(paths) != 1 || paths[0] != "/boot/grub/grub.cfg" {
		t.Fatalf("paths = %v", paths)
	}
	if paths, _ := findISOFiles(iso, "nonexistent.bin"); len(paths) != 0 {
		t.Fatalf("absent name paths = %v", paths)
	}
	off, size, err := isoFileExtent(iso, "/boot/grub/grub.cfg")
	if err != nil {
		t.Fatalf("extent: %v", err)
	}
	if off%2048 != 0 || size <= 0 || off+size > mustStat(t, iso) {
		t.Fatalf("extent off=%d size=%d iso=%d", off, size, mustStat(t, iso))
	}
	// Bytes at the extent really are the file content.
	b, err := readISOExtent(iso, off, size)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "menuentry") {
		t.Fatalf("extent bytes = %.60q", b)
	}
	// Missing name → named error.
	if _, _, err := isoFileExtent(iso, "/nope"); err == nil {
		t.Fatal("missing extent should error")
	}
}

func mustStat(t *testing.T, p string) int64 {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}
