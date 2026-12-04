package main

// diskboot.go — direct-kernel boot of an installed aarch64 disk.
//
// aarch64 installs driven through QEMU's -kernel stub boot run with
// no UEFI runtime services (/sys/firmware/efi absent), so installers
// pick their non-EFI disk layout — alpine's setup-disk wrote an MBR
// disk with extlinux on an ext4 /boot and NO ESP (verified: vda1
// ext4+extlinux, vda2 swap, vda3 root). AAVMF then finds nothing
// bootable and the second boot sits silent until wait-ssh times out
// (alpine-v3-22-arm64, 20min burned on a guest that never ran).
//
// The fix re-uses the direct-kernel path for the second boot: dump
// the kernel+initrd the installer wrote out of the disk image and
// put kernel=/initrd=/boot_args= back into the conf — quickemu-
// launch's directKernel wiring then skips pflash and the stub loads
// the REAL installed kernel. Verified live end-to-end: root mounts,
// OpenRC runs, sshd answers the run key.
//
// Host-side forensics only: qemu-img dd slices partitions out of the
// image, debugfs (e2fsprogs) reads the ext filesystem, mdir (mtools)
// probes FAT ESP candidates. Every tool is optional — a miss leaves
// the firmware boot in place, never worse than today.

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// diskPart is one partition-table row. typeID is the MBR type byte
// (0 under GPT); guid is the GPT type GUID (zero under MBR); esp is
// resolved on type alone — FAT payloads are probed separately.
type diskPart struct {
	typeID  byte
	guid    [16]byte
	lba     uint64
	sectors uint64
	esp     bool
}

// gptESP is the EFI System Partition type GUID, stored on disk in
// GPT's mixed-endian form (first three fields little-endian).
var gptESP = [16]byte{0x28, 0x23, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11,
	0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b}

// parseParts reads the partition table from the first bytes of a
// disk image — MBR first, GPT when a protective 0xEE entry exists.
// The head slice must cover the GPT entry array (LBA2+, ~16KiB), so
// callers pass ≥1MiB.
func parseParts(head []byte) []diskPart {
	if len(head) < 512 || head[510] != 0x55 || head[511] != 0xAA {
		return nil
	}
	var parts []diskPart
	gpt := false
	for i := 0; i < 4; i++ {
		e := head[0x1BE+i*16:]
		t := e[4]
		lba := uint64(binary.LittleEndian.Uint32(e[8:12]))
		n := uint64(binary.LittleEndian.Uint32(e[12:16]))
		if t == 0xEE {
			gpt = true
			continue
		}
		if t == 0 || lba == 0 || n == 0 {
			continue
		}
		parts = append(parts, diskPart{typeID: t, lba: lba, sectors: n,
			esp: t == 0xEF})
	}
	if !gpt {
		return parts
	}
	// GPT: header at LBA1, entries at the LBA it names.
	if len(head) < 1024 || string(head[512:520]) != "EFI PART" {
		return parts
	}
	entryLBA := binary.LittleEndian.Uint64(head[512+72 : 512+80])
	num := binary.LittleEndian.Uint32(head[512+80 : 512+84])
	entsz := binary.LittleEndian.Uint32(head[512+84 : 512+88])
	if entsz < 128 || entsz > 1024 || num > 1024 {
		return parts
	}
	off := int(entryLBA * 512)
	for i := uint32(0); i < num; i++ {
		p := off + int(i)*int(entsz)
		if p+128 > len(head) {
			break
		}
		e := head[p:]
		var guid [16]byte
		copy(guid[:], e[0:16])
		if guid == [16]byte{} {
			continue
		}
		first := binary.LittleEndian.Uint64(e[32:40])
		last := binary.LittleEndian.Uint64(e[40:48])
		if last < first {
			continue
		}
		parts = append(parts, diskPart{guid: guid, lba: first,
			sectors: last - first + 1, esp: guid == gptESP})
	}
	return parts
}

// partScanCap bounds the partition image extraction: a kernel never
// lives gigabytes into a filesystem, but debugfs needs the whole fs —
// skip partitions too large to slice out cheaply.
const partScanCap = 4 << 30

// qemuImgSlice copies a byte range out of a qemu image into a raw
// file. skip/count are in bs units, matching qemu-img dd semantics.
func qemuImgSlice(img, out string, skip, count uint64) error {
	if out_, err := exec.Command("qemu-img", "dd",
		"if="+img, "of="+out, "bs=512",
		fmt.Sprintf("skip=%d", skip), fmt.Sprintf("count=%d", count)).
		CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img dd: %w: %s", err, tailLines(string(out_), 3))
	}
	return nil
}

// debugfsRun runs one debugfs -R command on a filesystem image and
// returns stdout. rc!=0 (non-ext fs, missing file) yields the error.
func debugfsRun(img, cmd string) (string, error) {
	bin, err := exec.LookPath("debugfs")
	if err != nil {
		if b, e2 := exec.LookPath("/usr/sbin/debugfs"); e2 == nil {
			bin = b
		} else {
			return "", fmt.Errorf("debugfs not found")
		}
	}
	out, err := exec.Command(bin, "-R", cmd, img).Output()
	if err != nil {
		return "", fmt.Errorf("debugfs %s: %w", cmd, err)
	}
	return string(out), nil
}

// debugfsFiles lists names in a directory of an ext image. debugfs
// pads columns to fixed widths, so several entries share a line:
// each "<inode> (<reclen>) <name>" triple is extracted separately.
var debugfsEntRe = regexp.MustCompile(`\d+\s+\(\d+\)\s+(\S+)`)

func debugfsFiles(img, dir string) []string {
	out, err := debugfsRun(img, "ls "+dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, m := range debugfsEntRe.FindAllStringSubmatch(out, -1) {
		if m[1] != "." && m[1] != ".." {
			names = append(names, m[1])
		}
	}
	return names
}

func debugfsCat(img, path string) string {
	out, err := debugfsRun(img, "cat "+path)
	if err != nil {
		return ""
	}
	return out
}

func debugfsDump(img, src, dst string) error {
	_, err := debugfsRun(img, "dump "+src+" "+dst)
	return err
}

// kernelFileRe/initrdFileRe match the boot payloads distros drop in
// / or /boot — alpine's vmlinuz-virt/initramfs-virt plus the common
// lts/dracut/u-boot spellings.
var (
	kernelFileRe = regexp.MustCompile(
		`(?i)^(vmlinuz|image|bzimage|kernel|zimage|uimage)`)
	initrdFileRe = regexp.MustCompile(
		`(?i)^(initramfs|initrd|ramdisk|uramdisk)`)
)

// loaderCfgPaths are the configs carrying the installed kernel's
// root=/modules= args — tried in order, first hit wins.
var loaderCfgPaths = []string{
	"/extlinux/extlinux.conf", "/boot/extlinux/extlinux.conf",
	"/extlinux.conf", "/boot/extlinux.conf",
	"/boot/grub/grub.cfg", "/boot/grub2/grub.cfg",
	"/grub/grub.cfg", "/boot/grub.cfg",
}

// loaderArgs pulls the kernel cmdline out of a loader config: the
// first extlinux `append` line or the first grub `linux` entry's
// argument tail.
var (
	extlinuxAppendRe = regexp.MustCompile(`(?im)^\s*append\s+(.+?)\s*$`)
	instGrubLinuxRe  = regexp.MustCompile(`(?im)^\s*linux(?:efi)?\s+\S+\s+(.+?)\s*$`)
)

func loaderArgs(cfg string) string {
	if m := extlinuxAppendRe.FindStringSubmatch(cfg); m != nil {
		return m[1]
	}
	if m := instGrubLinuxRe.FindStringSubmatch(cfg); m != nil {
		return m[1]
	}
	return ""
}

// installedBootArgs polishes an installed loader's cmdline for the
// second boot: sanitizeBootArgs drops shell-active tokens (the conf
// still lands them inside a double-quoted value), visual-quiet flags
// go away, and a serial console is guaranteed on the arch's real
// UART — aarch64's virt machine exposes a PL011 at ttyAMA0, never
// ttyS0.
func installedBootArgs(args, consoleDev string) string {
	var keep []string
	haveConsole := false
	for _, t := range strings.Fields(sanitizeBootArgs(args)) {
		switch {
		case t == "quiet" || t == "splash" || t == "rhgb":
		case strings.HasPrefix(t, "console="):
			haveConsole = true
			keep = append(keep, t)
		case strings.HasPrefix(t, "loglevel="):
		default:
			keep = append(keep, t)
		}
	}
	if !haveConsole && consoleDev != "" {
		keep = append(keep, "console="+consoleDev)
	}
	return strings.Join(keep, " ")
}

// consoleDevFor maps the guest arch to its serial UART.
func consoleDevFor(arch string) string {
	switch strings.ToLower(arch) {
	case "aarch64", "arm64":
		return "ttyAMA0"
	}
	return "ttyS0"
}

// isARM64Conf reports whether the conf targets the aarch64 virt
// machine — the only shape that needs installed-disk kernel rescue.
func isARM64Conf(confPath string) bool {
	switch strings.ToLower(confGet(confPath, "arch")) {
	case "aarch64", "arm64":
		return true
	}
	return false
}

// confDisk resolves the VM's disk image from conf keys.
func confDisk(confPath string) string {
	for _, k := range []string{"disk_img", "img"} {
		if d := confGet(confPath, k); d != "" {
			if p := resolveConfPath(confPath, d); fileExists(p) {
				return p
			}
		}
	}
	return ""
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// diskHasESP reports whether the installed disk carries a partition
// AAVMF can boot: an MBR 0xEF / GPT-ESP entry, or a FAT partition
// holding /EFI/BOOT/BOOTAA64.EFI (probed with mdir — a distro that
// files the loader under a non-ESP type still counts).
func diskHasESP(disk string, parts []diskPart, workDir string) bool {
	for _, p := range parts {
		if p.esp {
			return true
		}
	}
	// FAT partitions that lost their ESP type: look for the actual
	// loader inside. mdir can't read qcow2 — slice the partition out.
	for i, p := range parts {
		if !fatPart(p) || p.sectors*512 > partScanCap {
			continue
		}
		img := filepath.Join(workDir, fmt.Sprintf(".esp-probe-%d.raw", i))
		if err := qemuImgSlice(disk, img, p.lba, p.sectors); err != nil {
			continue
		}
		ok := false
		if bin, err := exec.LookPath("mdir"); err == nil {
			out, err := exec.Command(bin, "-i", img,
				"::/EFI/BOOT/BOOTAA64.EFI").CombinedOutput()
			ok = err == nil && len(out) > 0
		}
		_ = os.Remove(img)
		if ok {
			return true
		}
	}
	return false
}

func fatPart(p diskPart) bool {
	switch p.typeID {
	case 0x01, 0x04, 0x06, 0x0B, 0x0C, 0x0E:
		return true
	}
	// GPT Microsoft basic-data GUID is a common ESP carrier too.
	msBasic := [16]byte{0xa2, 0xa0, 0xd0, 0xeb, 0xe5, 0xb9, 0x33, 0x44,
		0x87, 0xc0, 0x68, 0xb6, 0xb7, 0x26, 0x99, 0xc7}
	return p.guid == msBasic
}

// extractInstalledBoot pulls the kernel+initrd+cmdline out of the
// first partition that has them. Partitions are tried smallest-first
// — a dedicated /boot is both the likeliest carrier and the cheapest
// to slice.
type instBoot struct {
	kernel, initrd, args string
}

func extractInstalledBoot(disk string, parts []diskPart, workDir string) (*instBoot, error) {
	var cand []diskPart
	for _, p := range parts {
		if p.esp || p.sectors == 0 || p.sectors*512 > partScanCap {
			continue
		}
		cand = append(cand, p)
	}
	sort.Slice(cand, func(i, j int) bool { return cand[i].sectors < cand[j].sectors })
	for i, p := range cand {
		img := filepath.Join(workDir, fmt.Sprintf(".bootfs-%d.raw", i))
		if err := qemuImgSlice(disk, img, p.lba, p.sectors); err != nil {
			continue
		}
		b := &instBoot{}
		var files []string
		for _, dir := range []string{"/", "/boot"} {
			for _, n := range debugfsFiles(img, dir) {
				full := dir + "/" + n
				if dir == "/" {
					full = "/" + n
				}
				files = append(files, full)
			}
		}
		for _, f := range files {
			base := filepath.Base(f)
			if b.kernel == "" && kernelFileRe.MatchString(base) {
				b.kernel = f
			}
			if b.initrd == "" && initrdFileRe.MatchString(base) {
				b.initrd = f
			}
		}
		if b.kernel == "" || b.initrd == "" {
			_ = os.Remove(img)
			continue
		}
		for _, c := range loaderCfgPaths {
			if cfg := debugfsCat(img, c); cfg != "" {
				if args := loaderArgs(cfg); args != "" {
					b.args = args
					break
				}
			}
		}
		if b.args == "" {
			// No loader args → root= unknowable; keep looking —
			// another partition may carry the full set.
			_ = os.Remove(img)
			continue
		}
		kOut := filepath.Join(workDir, "installed-"+filepath.Base(b.kernel))
		iOut := filepath.Join(workDir, "installed-"+filepath.Base(b.initrd))
		if err := debugfsDump(img, b.kernel, kOut); err != nil {
			_ = os.Remove(img)
			continue
		}
		if err := debugfsDump(img, b.initrd, iOut); err != nil {
			_ = os.Remove(img)
			continue
		}
		_ = os.Remove(img)
		b.kernel, b.initrd = kOut, iOut
		return b, nil
	}
	return nil, fmt.Errorf("no partition yielded kernel+initrd+args")
}

// directBootInstalled rewrites the conf for a direct-kernel second
// boot when an aarch64 install left no ESP. Never fatal: every miss
// keeps the firmware launch, which is exactly today's behaviour.
func (r *runCtx) directBootInstalled() error {
	if !isARM64Conf(r.confPath) {
		return nil
	}
	disk := confDisk(r.confPath)
	if disk == "" {
		return nil
	}
	tmpDir := r.artDir
	head := filepath.Join(tmpDir, ".diskhead.raw")
	if err := qemuImgSlice(disk, head, 0, 2048); err != nil {
		r.e.progress("launch-installed",
			"aarch64 disk probe: "+err.Error()+" — keeping firmware boot")
		return nil
	}
	hb, err := os.ReadFile(head)
	_ = os.Remove(head)
	if err != nil {
		return nil
	}
	parts := parseParts(hb)
	if len(parts) == 0 {
		r.e.progress("launch-installed",
			"aarch64: no partition table parsed — keeping firmware boot")
		return nil
	}
	if diskHasESP(disk, parts, tmpDir) {
		return nil
	}
	r.e.progress("launch-installed",
		"aarch64: installed disk has no ESP — extracting kernel for direct boot")
	b, err := extractInstalledBoot(disk, parts, r.vmDir)
	if err != nil {
		r.e.progress("launch-installed",
			"aarch64 kernel extract failed: "+err.Error()+" — keeping firmware boot")
		return nil
	}
	args := installedBootArgs(b.args, consoleDevFor(confGet(r.confPath, "arch")))
	r.e.progress("launch-installed", fmt.Sprintf(
		"aarch64: direct boot %s (args: %s)", filepath.Base(b.kernel), args))
	return confSet(r.confPath, map[string]string{
		"kernel":    b.kernel,
		"initrd":    b.initrd,
		"boot_args": args,
	})
}
