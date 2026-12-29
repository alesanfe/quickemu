// boot.go: boot-variant arg builders — vm_boot_media, vm_boot_fileshare,
// vm_boot_passthru, vm_boot_channels from vm.sh.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func bootMediaArgs(c Conf, dir string) []string {
	var a []string
	iso := c.get("iso", "")
	osn := c.get("guest_os", "")
	// vm_boot_media: boot-order tweaks are per-guest, not per-boot-mode.
	a = bootOrderArgs(a, c, dir, iso, osn)
	if c.get("floppy", "") != "" {
		a = append(a, "-drive", "if=floppy,format=raw,file="+qemuOptEsc(joinConf(dir, c["floppy"])))
	}
	// aarch64: virt machine has no IDE — CD-ROMs hang off virtio-scsi.
	// Bash clears iso for kolibrios/reactos before this check, so the
	// controller only appears when the generic cd0 emit will follow.
	a64 := c.get("arch", "x86_64") == "aarch64"
	genISO := c.get("iso", "") != "" && osn != "kolibrios" && osn != "reactos"
	if a64 && (genISO || c.get("fixed_iso", "") != "") {
		a = append(a, "-device", "virtio-scsi-pci,id=scsi0")
	}
	// vm_boot_media emits kolibrios/reactos ISOs at index=2 (phantom-
	// iso workaround, handled above); the generic emit must skip them.
	if d := c.get("iso", ""); d != "" && genISO {
		if a64 {
			// bootindex=1: UEFI boots the installer before the disk.
			a = append(a, "-device", "scsi-cd,drive=cd0,bus=scsi0.0,bootindex=1",
				"-drive", "id=cd0,if=none,format=raw,media=cdrom,readonly=on,file="+qemuOptEsc(joinConf(dir, d)))
		} else if osn == "openbsd" {
			// OpenBSD 7.3+ install kernels panic mid-extraction when the
			// ISO rides the piix3-IDE cdrom under KVM — wdc_atapi_start:
			// not ready, then a fatal protection fault (documented
			// openbsd-bugs May-2023, Wesley Moore Sep-2023; reproduced
			// live: base80.tgz died at 71% with that exact signature).
			// The documented workaround is a SATA cdrom — ahci(4)
			// handles ATAPI without the wdc layer entirely.
			a = append(a,
				"-device", "ahci,id=qecd",
				"-device", "ide-cd,drive=cd0,bus=qecd.0",
				"-drive", "id=cd0,if=none,format=raw,media=cdrom,readonly=on,file="+qemuOptEsc(joinConf(dir, d)))
		} else {
			// index=2 (the AHCI cdrom → guest /dev/sr0): index=0 lands
			// the media on ide0-cd0 while QEMU still creates an empty
			// ide2-cd0 — whichever the guest probes first wins sr0, so
			// the installer intermittently sees "No medium found"
			// (verified live: ubuntu-server autoinstall stalled at the
			// casper prompt until the ISO was moved to ide2-cd0).
			// Same slot kolibrios/reactos/windows already use.
			a = append(a, "-drive", "media=cdrom,index=2,file="+qemuOptEsc(joinConf(dir, d)))
		}
	}
	if d := c.get("fixed_iso", ""); d != "" {
		if a64 {
			a = append(a, "-device", "scsi-cd,drive=cd1,bus=scsi0.0,bootindex=3",
				"-drive", "id=cd1,if=none,format=raw,media=cdrom,readonly=on,file="+qemuOptEsc(joinConf(dir, d)))
		} else {
			a = append(a, "-drive", "media=cdrom,index=1,file="+qemuOptEsc(joinConf(dir, d)))
		}
	}
	// driver_iso removed: no Bash counterpart and virtio-cdrom is not a
	// real QEMU device — a conf using it would abort the launch.
	return a
}

// bootESPArgs attaches the generated mini-ESP image conf boot_esp=
// names as the first boot target — bootindex=0, ahead of the
// installer CD's 1 and the system disk's 2. quickprovision builds it
// for aarch64 anaconda installs: QEMU's -kernel stub boots with no
// EFI runtime (/sys/firmware/efi absent — verified live: the kernel
// logs "efi: UEFI not found"), and anaconda's Storage module dies at
// import in platform.py's get_platform() — is_efi() fails, so the
// unrecognised-platform SystemError fires before is_aarch64() is
// even consulted. AAVMF booting this ESP's shim+grub restores the
// runtime services the installer probes for.
func bootESPArgs(c Conf, dir string) []string {
	d := c.get("boot_esp", "")
	if d == "" {
		return nil
	}
	p := joinConf(dir, d)
	if _, err := os.Stat(p); err != nil {
		fmt.Printf(" - WARNING! boot_esp=%s unreadable: %v\n", d, err)
		return nil
	}
	return []string{
		"-device", "virtio-blk-pci,drive=BootESP,bootindex=0",
		"-drive", "id=BootESP,if=none,format=raw,readonly=on,file=" + qemuOptEsc(p),
	}
}

func passthruArgs(c Conf) []string {
	// usb_devices passthrough is emitted by usbArgs (hostpass stack).
	// gpu_passthrough (vm_boot_passthru): space-separated PCI BDFs bound
	// to vfio-pci; warn (never fatal) on missing IOMMU or wrong driver.
	var a []string
	gp := c.get("gpu_passthrough", "")
	if gp == "" {
		return a
	}
	if entries, err := os.ReadDir("/sys/kernel/iommu_groups"); err != nil || len(entries) == 0 {
		fmt.Printf(" - WARNING! No IOMMU groups found. Enable IOMMU (intel_iommu=on / amd_iommu=on) for GPU passthrough.\n")
	}
	for _, dev := range strings.Fields(gp) {
		if link, err := os.Readlink("/sys/bus/pci/devices/" + dev + "/driver"); err == nil {
			if drv := filepath.Base(link); drv != "vfio-pci" {
				fmt.Printf(" - WARNING! %s is bound to '%s', not vfio-pci.\n", dev, drv)
			}
		}
		fmt.Printf(" - GPU:      Passthrough %s\n", dev)
		a = append(a, "-device", "vfio-pci,host="+qemuOptEsc(dev))
	}
	return a
}

// channelArgs removed: Bash has no agent/guest_agent conf keys — the
// qemu-vdagent chardev was orphaned (no device referenced qga0) and
// the virtserialport duplicated com.redhat.spice.0 from the SPICE
// block. The guest-agent channel now emits for every display mode
// (qga.go, qga="off" to disable).

// bootOrderArgs: per-guest boot-order/media emit — freedos gets
// order=dc, kolibrios index=2 (phantom-iso workaround), reactos an
// IDE cdrom, windows a probed unattended.iso. The generic
// boot_order= conf key overrides all of them: it carries the
// curator-intended first-boot device (vom museum machines map their
// Boot-Script qemu_hd/qemu_fd/qemu_cd onto it at mkconf time).
func bootOrderArgs(a []string, c Conf, dir, iso, osn string) []string {
	if o := c.get("boot_order", ""); o != "" {
		if validBootOrder(o) {
			return append(a, "-boot", "order="+o)
		}
		fmt.Printf(" - WARNING! Ignoring invalid boot_order=%q (want [abcdn]+)\n", o)
	}
	switch {
	case iso != "" && osn == "freedos":
		return append(a, "-boot", "order=dc")
	case iso != "" && osn == "kolibrios":
		// cdrom index=2 avoids the phantom-iso bug
		return append(a, "-drive", "media=cdrom,index=2,file="+qemuOptEsc(joinConf(dir, iso)))
	case iso != "" && osn == "reactos":
		return append(a, "-boot", "order=d",
			"-drive", "if=ide,index=2,media=cdrom,file="+qemuOptEsc(joinConf(dir, iso)))
	case iso != "" && strings.HasPrefix(osn, "windows"):
		// unattended.iso is runtime media: quickget/quickprovision drop
		// it next to the disk image (the _vmdir), which differs from the
		// conf dir under quickget's flat <name>.conf + <name>/ layout.
		// An explicit unattended_iso= conf key wins — it names the exact
		// file the provider wrote, so the attach never depends on the
		// _vmdir/conf-dir stat guessing the right directory. The stat
		// probe stays as the fallback for quickget's --unattended flow,
		// which writes the ISO beside the disk without a conf key.
		// index=3: index=2 is the install ISO's slot — a second drive
		// there makes QEMU refuse the whole launch ("drive with
		// bus=2, unit=0 exists"), and a missed stat leaves Setup
		// interactive forever. index=3 is a free cdrom slot.
		if p := existingFile(c.get("unattended_iso", "")); p != "" {
			return append(a, "-drive", "media=cdrom,index=3,file="+qemuOptEsc(p))
		}
		vd := c.get("_vmdir", dir)
		for _, d := range []string{vd, dir} {
			p := filepath.Join(d, "unattended.iso")
			if _, err := os.Stat(p); err == nil {
				return append(a, "-drive", "media=cdrom,index=3,file="+qemuOptEsc(p))
			}
		}
	}
	return a
}

// validBootOrder accepts only QEMU's documented -boot order letters
// (a/b floppy, c first hard disk, d CD-ROM, n network) so a hand-edited
// conf cannot smuggle extra -boot arguments through the value.
func validBootOrder(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch r {
		case 'a', 'b', 'c', 'd', 'n':
		default:
			return false
		}
	}
	return true
}

// existingFile returns path when it names a real file — conf keys that
// point at runtime media go stale after the file is cleaned up, and a
// -drive arg for a missing file would abort the whole launch.
func existingFile(path string) string {
	if path == "" {
		return ""
	}
	if st, err := os.Stat(path); err == nil && !st.IsDir() {
		return path
	}
	return ""
}
