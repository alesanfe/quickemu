package main

import (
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
