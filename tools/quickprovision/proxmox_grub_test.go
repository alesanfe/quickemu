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

// Live check (QP_PATCH_LIVE=1, needs xorriso): build a real ISO9660
// carrying an automated-entry grub.cfg, run the full patch path and
// read the file back — proves the iso9660 walk + xorriso -map
// round-trip on actual media, not just string surgery.
func TestPatchProxmoxSerialConsoleLive(t *testing.T) {
	if os.Getenv("QP_PATCH_LIVE") == "" {
		t.Skip("set QP_PATCH_LIVE=1")
	}
	if _, err := exec.LookPath("xorriso"); err != nil {
		t.Skip("xorriso not installed")
	}
	dir := t.TempDir()
	cfg := `set default=0
menuentry 'Automated Installation' {
    echo 'Loading ...'
    linux /boot/linux26 ro proxmox-start-auto-installer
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
}
