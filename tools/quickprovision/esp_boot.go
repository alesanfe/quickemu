package main

// esp_boot.go — generated mini-ESP boot for aarch64 anaconda installs.
//
// QEMU's -kernel stub boots with no EFI runtime services, so
// /sys/firmware/efi never exists and anaconda's Storage module dies
// at import: bootloader/base.py → platform.py's get_platform() —
// is_efi() false, is_aarch64() never consulted — raises SystemError
// "Could not determine system architecture" (traceback captured via
// the inst.syslog sink on alma-9-boot-arm64; serial confirms the
// kernel logging "efi: UEFI not found" at t=0). fw_cfg
// QemuLoadImageLib does NOT apply on aarch64 — even AAVMF + -kernel
// prints the same line — so the only path to a real EFI runtime is
// booting AAVMF into an ESP the firmware can chain-load.
//
// The image assembled here is a DOS-partitioned disk whose type-0xEF
// partition carries a FAT32 with the installer's own EFI chain
// (BOOTAA64.EFI + grubaa64.efi out of the ISO's EFI/BOOT), the
// pxeboot kernel+initrd at the filesystem root, and a grub.cfg that
// re-roots onto this ESP and feeds the kernel the same args the
// -kernel stub would have had appended. A bare FAT image is NOT
// enough: UEFI treats a virtio-blk device as fixed media, and fixed
// media without an MBR/GPT partition is never a boot candidate —
// verified live, the firmware stalls after its banner on a
// superfloppy image. It rides into the guest as a read-only
// virtio-blk disk with bootindex=0 (launcher bootESPArgs) — ahead of
// the installer CD (1) and the system disk (2).
//
// Post-install nothing changes by accident: reconfigure() drops
// boot_esp (anacondaKickstart.dropConfKeys) and removes the image
// (postInstallFiles), and the installed disk carries a real ESP of
// its own — directBootInstalled's no-ESP extraction stays dormant.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// espGrubCfg is the whole menu the generated ESP needs: re-root onto
// the device holding a root-level /vmlinuz (only our ESP qualifies —
// the installer's pxeboot tree keeps its kernel under /images), then
// chain the args the direct-kernel stub would have appended. The
// serial console + inst.* flags arrive verbatim in %s. Bare
// linux/initrd lines without a menuentry only leave a loaded kernel
// sitting at the grub> prompt — timeout=0 + default=0 selects the
// entry immediately.
const espGrubCfg = `set default=0
set timeout=0
insmod part_gpt
insmod fat
insmod gzio
search --no-floppy --file --set=root /vmlinuz
menuentry 'quickprovision install' {
linux /vmlinuz %s
initrd /initrd.img
}
`

// espFile is one file destined for the FAT image: guest path → host
// source.
type espFile struct {
	dst, src string
}

// espPartOffset is where the type-0xEF partition begins — 2048
// sectors of 512B, the alignment every partitioner defaults to.
const espPartOffset = 1048576

// buildAnacondaESP assembles the partitioned FAT32 image in vmDir and
// returns its path for the boot_esp conf key. Degrades honestly:
// missing host tools or an ISO with no aarch64 EFI chain return an
// error and the caller keeps the -kernel boot (no worse than today).
func buildAnacondaESP(r *runCtx, iso, kernPath, initPath, args string) (string, error) {
	for _, tool := range []string{"sfdisk", "mformat", "mcopy", "mmd"} {
		if _, err := exec.LookPath(tool); err != nil {
			return "", fmt.Errorf("host lacks %s", tool)
		}
	}
	staging := filepath.Join(r.vmDir, ".esp-staging")
	_ = os.RemoveAll(staging)
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	// The ISO's EFI/BOOT tree ships the EFI executables — the dir
	// prefix gates the pick so a stray same-named file can't win.
	// grubaa64.efi is installed AS BOOTAA64.EFI: booting grub
	// directly skips the shim→grub hop (SecureBoot is off in the VM
	// anyway, and shim's crypto under TCG is pure cost).
	efi, err := extractBootfiles(iso, "EFI/BOOT", staging,
		[]string{"grubaa64.efi"})
	if err != nil {
		return "", fmt.Errorf("no aarch64 EFI chain on media: %w", err)
	}
	files := []espFile{
		{"vmlinuz", kernPath},
		{"initrd.img", initPath},
		{"EFI/BOOT/BOOTAA64.EFI", efi["grubaa64.efi"]},
	}
	// fixupSerialConsole retargets conf boot_args AFTER prepare — the
	// ESP cfg is already rendered by then, so the same ttyS0→ttyAMA0
	// swap must happen here or the kernel logs into a dead port.
	args = strings.ReplaceAll(args, "console=ttyS0", "console=ttyAMA0")
	cfgPath := filepath.Join(staging, "grub.cfg")
	if err := os.WriteFile(cfgPath,
		[]byte(fmt.Sprintf(espGrubCfg, args)), 0o644); err != nil {
		return "", err
	}
	files = append(files, espFile{"EFI/BOOT/grub.cfg", cfgPath})

	var total int64
	for _, f := range files {
		if st, err := os.Stat(f.src); err == nil {
			total += st.Size()
		}
	}
	// Partition data + ~16MiB of filesystem slack, whole-MiB aligned —
	// initrd-heavy payloads land around 240MiB.
	sizeB := espPartOffset + total + 16*1024*1024
	sizeB = (sizeB + 1024*1024 - 1) / (1024 * 1024) * (1024 * 1024)
	img := filepath.Join(r.vmDir, "anaconda-esp.img")
	_ = os.Remove(img)
	f, err := os.OpenFile(img, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	if err := f.Truncate(sizeB); err != nil {
		f.Close()
		return "", err
	}
	f.Close()
	sfdiskScript := "label: dos\n1: start=2048, type=ef, bootable\n"
	cmd := exec.Command("sfdisk", img)
	cmd.Stdin = strings.NewReader(sfdiskScript)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("sfdisk: %w (%s)", err, tailLines(string(out), 2))
	}
	off := fmt.Sprintf("%s@@%d", img, espPartOffset)
	if out, err := exec.Command("mformat", "-i", off,
		"-F", "-v", "QPESP", "::").CombinedOutput(); err != nil {
		return "", fmt.Errorf("mformat: %w (%s)", err, tailLines(string(out), 2))
	}
	if out, err := exec.Command("mmd", "-i", off,
		"::EFI", "::EFI/BOOT").CombinedOutput(); err != nil {
		return "", fmt.Errorf("mmd: %w (%s)", err, tailLines(string(out), 2))
	}
	for _, f := range files {
		if out, err := exec.Command("mcopy", "-i", off, f.src,
			"::"+f.dst).CombinedOutput(); err != nil {
			return "", fmt.Errorf("mcopy %s: %w (%s)", f.dst, err,
				tailLines(string(out), 2))
		}
	}
	r.e.progress("prepare", fmt.Sprintf(
		"aarch64 ESP boot: %s (%dMiB, grub+cfg)", filepath.Base(img), sizeB/1024/1024))
	return img, nil
}
