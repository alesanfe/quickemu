package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// provider_serial_solus.go — Solus live ISO -> installed system,
// serial-driven clone (turnkey-clone pattern applied to Solus's
// Calamares-only media).
//
// WIP — pending a real ISO debug cycle before registration.
// Confirmed from Solus-4.4-Budgie.iso (partial download, ISO9660+RR):
//   - kernel=/boot/kernel, initrd=/boot/initrd.img, volid=SolusLiveBudgie
//   - squashfs=/LiveOS/squashfs.img (dracut dmsquash-live layout)
// Still to verify on a real boot:
//   - dracut live honours init= post-switch_root → PID1 shell inside
//     the live rootfs (expected: dracut execs "$init" via switch_root)
//   - clr-boot-manager inside the chroot installs grub for SeaBIOS;
//     grub-install fallback if the live payload lacks i386-pc modules
//   - eopkg is NOT needed at install (repos are remote-only)
//
// Until validated it stays OUT of providerCtors/staticProviders —
// solus continues to resolve to visual rather than pretending a
// path exists.

type solusClone struct{}

func (s *solusClone) id() string                 { return "solus-clone" }
func (s *solusClone) needsSecondBoot() bool      { return true }
func (s *solusClone) interactive() bool          { return false }
func (s *solusClone) completion() completion     { return completion{kind: completePoweroff} }
func (s *solusClone) postInstallFiles() []string { return nil }
func (s *solusClone) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso", "keep_media"}
}
func (s *solusClone) sshUser(p *Profile) string { return p.Identity.Username }

func (s *solusClone) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Solus ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractCandidates(iso, r.vmDir, [][]string{
		// Confirmed on Solus-4.4-Budgie.iso (Rock Ridge): the kernel
		// ships as /boot/kernel with no extension; initrd is
		// /boot/initrd.img. isolinux.cfg is unreachable on partial
		// downloads (sector ~200M) but the loader pair is fixed.
		{"boot", "kernel", "initrd.img"},
		{"isolinux", "kernel", "initrd.img"},
	})
	if err != nil {
		return fmt.Errorf("solus boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderSolusCloneInstall(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = firstOf(got, "kernel", "vmlinuz")
	edits["initrd"] = firstOf(got, "initrd.img", "initrd")
	// Dracut dmsquash-live honours init= as the *post-switch_root*
	// init, so init=/bin/sh lands a PID1 shell inside the live
	// rootfs — full Solus userland (useradd, mkfs, eopkg) without
	// needing a chroot for tools. The medium stays mounted under
	// /run/initramfs/live.
	// Mirrors the real isolinux append on Solus-4.4-Budgie.iso:
	//   initrd=/boot/initrd.img root=live:CDLABEL=<volid> ro rd.luks=0
	//   rd.md=0 rd.live.overlay.overlayfs=1 quiet splash --
	// console=ttyS0 + init=/bin/sh swap the GUI boot for a serial PID1
	// shell inside the live rootfs.
	bootArgs := "console=ttyS0 init=/bin/sh"
	if label, lerr := isoLabel(iso); lerr == nil && label != "" {
		// rd.retry keeps dracut polling for the CDLABEL device
		// instead of dropping to the curl-less emergency shell on
		// slow QEMU cdrom enumeration (observed flake run1-vs-run2).
		bootArgs = "root=live:CDLABEL=" + label +
			" ro rd.luks=0 rd.md=0 rd.live.overlay.overlayfs=1 rd.retry=90 " + bootArgs + " --"
	}
	edits["boot_args"] = bootArgs
	// keep_media: the launcher strips iso= when the disk already
	// holds a filesystem ("used" probe) — right for normal VMs but it
	// removes the live medium dracut needs on RETRIED installs over a
	// partially-written clone disk (observed: second run booted with
	// no cdrom, dracut timed out on /dev/disk/by-label/SolusLiveBudgie).
	edits["keep_media"] = "on"
	// Solus live media is dual-mode but the cloned system's
	// bootloader path is unverified — SeaBIOS until proven otherwise.
	if r.p.Machine.Boot == "" {
		edits["boot"] = "legacy"
	}
	return confSet(r.confPath, edits)
}

func (s *solusClone) driveInstall(ctx context.Context, r *runCtx) error {
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint:  `\[rootfs ~\]#|emergency|login:`,
		loginReply: "exit\n",
		prompt:     `sh-[0-9.]+# |# `,
		pre: "export PATH=/usr/sbin:/usr/bin:/sbin:/bin; " +
			"for q in eth0 ens3 enp0s3 enp1s0; do ip link set $q up 2>/dev/null && break; done; " +
			"ip addr add 10.0.2.15/24 dev $q 2>/dev/null; " +
			"ip route add default via 10.0.2.2 dev $q 2>/dev/null; " +
			"echo nameserver 10.0.2.3 > /etc/resolv.conf",
		doneMarker: `QP-SOLUS-DONE`,
		failMarker: `QP-SOLUS-FAILED rc=[0-9]+`,
	})
}

// renderSolusCloneInstall mirrors renderTurnkeyCloneInstall for the
// Solus live rootfs: mount the squashfs, cp -a onto ext4, chroot
// fixups (user/keys/sshd/hostname), bootloader. eopkg is not needed
// at install time — the live rootfs already contains the desktop.
func renderSolusCloneInstall(p *Profile, hash string, keys []string) string {
	u := p.Identity.Username
	var b strings.Builder
	b.WriteString(`#!/bin/sh
# Solus live rootfs -> installed system clone. Same contract as the
# turnkey path: set -e + a self-constructed fail marker so a partial
# clone can never read as success.
set -ex
TM="QP-SOLUS-"
trap 'rc=$?; [ $rc -ne 0 ] && echo "${TM}FAILED rc=$rc"' EXIT
mount -t proc proc /proc 2>/dev/null || true
mount -t sysfs sysfs /sys 2>/dev/null || true
mount -t devtmpfs devtmpfs /dev 2>/dev/null || true
mount -t devpts devpts /dev/pts 2>/dev/null || true
mkdir -p /dev/shm 2>/dev/null || true

# --- locate the squashfs on the live medium -------------------------
SQ=""
for c in /run/initramfs/live/LiveOS/squashfs.img \
         /run/initramfs/squashfs/LiveOS/squashfs.img \
         /run/live/medium/LiveOS/squashfs.img \
         /cdrom/LiveOS/squashfs.img \
         /mnt/iso/LiveOS/squashfs.img; do
  [ -f "$c" ] && SQ="$c" && break
done
if [ -z "$SQ" ]; then
  mkdir -p /mnt/iso
  mount -o ro /dev/sr0 /mnt/iso 2>/dev/null || mount -o ro /dev/cdrom /mnt/iso || true
  for c in /mnt/iso/LiveOS/squashfs.img /mnt/iso/live/filesystem.squashfs; do
    [ -f "$c" ] && SQ="$c" && break
  done
fi
echo "SQ=$SQ"
[ -n "$SQ" ] && [ -f "$SQ" ] || { echo "${TM}FAILED nosquashfs"; exit 1; }

DISK=/dev/vda
[ -b "$DISK" ] || DISK=/dev/sda
wipefs -a "$DISK" 2>/dev/null || true
printf 'label: dos\n, ,83,*\n' | sfdisk -f "$DISK"
blockdev --rereadpt "$DISK" 2>/dev/null || true
sleep 2
if [ ! -b "${DISK}1" ]; then
  DMJ=$(cat "/sys/class/block/$(basename "${DISK}1")/dev" 2>/dev/null)
  [ -n "$DMJ" ] && mknod "${DISK}1" b ${DMJ/:/ }
fi
[ -b "${DISK}1" ] || { echo "${TM}FAILED nopart"; exit 1; }
mkfs.ext4 -F -L solusroot "${DISK}1"

# Fedora-style live layout: the squashfs only holds LiveOS/rootfs.img —
# the actual root filesystem is the nested ext4 image inside it.
mkdir -p /mnt/src /mnt/root /mnt/dst
mount -o loop,ro "$SQ" /mnt/src || { echo "${TM}FAILED sqmount"; exit 1; }
SRC=/mnt/src
if [ -f /mnt/src/LiveOS/rootfs.img ]; then
  mount -o loop,ro /mnt/src/LiveOS/rootfs.img /mnt/root || { echo "${TM}FAILED rootfsmount"; exit 1; }
  SRC=/mnt/root
fi
mount "${DISK}1" /mnt/dst
# tar-pipe clone: cp -a segfaults inside the Solus live env on
# xattr-carrying files (libc crash observed mid-copy on 4.4 Budgie);
# tar preserves mode/symlinks/mtimes without touching libattr paths.
tar -C "$SRC" -cf - . | tar -C /mnt/dst -xf - || { echo "${TM}FAILED cp"; exit 1; }
sync
[ "$SRC" = /mnt/root ] && umount /mnt/root
umount /mnt/src

mkdir -p /mnt/dst/boot /mnt/dst/proc /mnt/dst/sys /mnt/dst/dev/pts
mount --bind /dev /mnt/dst/dev
mount -t proc proc /mnt/dst/proc
mount -t sysfs sysfs /mnt/dst/sys
mount -t devpts devpts /mnt/dst/dev/pts

ROOTUUID=$(blkid -s UUID -o value "${DISK}1")
cat > /mnt/dst/etc/fstab <<EOF
UUID=$ROOTUUID / ext4 defaults 0 1
EOF
`)
	fmt.Fprintf(&b, "echo %s > /mnt/dst/etc/hostname\n", p.Identity.Hostname)
	fmt.Fprintf(&b, "grep -q %[1]s /mnt/dst/etc/hosts || echo '127.0.1.1 %[1]s' >> /mnt/dst/etc/hosts\n",
		p.Identity.Hostname)
	b.WriteString(`cat /proc/sys/kernel/random/uuid > /mnt/dst/etc/machine-id 2>/dev/null || true
rm -f /mnt/dst/etc/ssh/ssh_host_*

chroot /mnt/dst /bin/bash -s <<'CHROOT'
set -ex
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
ssh-keygen -A
`)
	if u != "root" {
		fmt.Fprintf(&b, "useradd -m -s /bin/bash %s 2>/dev/null || true\n", u)
	}
	fmt.Fprintf(&b, "usermod -p '%s' %s\n", hash, u)
	fmt.Fprintf(&b, "usermod -p '%s' root\n", hash)
	fmt.Fprintf(&b, "mkdir -p /home/%s/.ssh /root/.ssh\n", u)
	fmt.Fprintf(&b, "cat > /home/%s/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", u, strings.Join(keys, "\n"))
	fmt.Fprintf(&b, "cat > /root/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", strings.Join(keys, "\n"))
	fmt.Fprintf(&b, "chmod 700 /home/%s/.ssh /root/.ssh; chmod 600 /home/%s/.ssh/authorized_keys /root/.ssh/authorized_keys\n", u, u)
	fmt.Fprintf(&b, "chown -R %s:%s /home/%s/.ssh; chown -R root:root /root/.ssh\n", u, u, u)
	if u != "root" {
		fmt.Fprintf(&b, "mkdir -p /etc/sudoers.d; echo '%s ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/%s; chmod 440 /etc/sudoers.d/%s\n", u, u, u)
	}
	b.WriteString(`systemctl enable sshd NetworkManager systemd-networkd 2>/dev/null || true
# Serial console on the installed system — clr-boot-manager reads
# /etc/kernel/cmdline.d/*.conf, grub reads GRUB_CMDLINE_LINUX_DEFAULT.
mkdir -p /etc/kernel/cmdline.d
echo 'console=ttyS0' > /etc/kernel/cmdline.d/qp-serial.conf
[ -f /etc/default/grub ] && ! grep -q 'console=ttyS0' /etc/default/grub && \
  sed -i 's/GRUB_CMDLINE_LINUX_DEFAULT="\(.*\)"/GRUB_CMDLINE_LINUX_DEFAULT="\1 console=ttyS0"/' /etc/default/grub || true
# Solus-native bootloader: clr-boot-manager generates the grub.cfg
# (and syncs kernels into /boot) for legacy boots, but it never
# writes MBR boot code inside a chroot — a disk cloned this way had
# a valid partition table and an all-zero boot sector (observed:
# "Booting from Hard Disk" hang). grub-install is therefore
# UNCONDITIONAL: it embeds i386-pc core.img into the post-MBR gap
# and leaves CBM's grub.cfg in place. If i386-pc modules are absent
# the whole install fails loud — a silent unbootable disk is worse.
clr-boot-manager update 2>&1 | tail -8 || true
GRUBDEV=/dev/vda; [ -b /dev/vda ] || GRUBDEV=/dev/sda
grub-install --target=i386-pc "$GRUBDEV" 2>&1 | tail -8
[ -s /boot/grub/grub.cfg ] || grub-mkconfig -o /boot/grub/grub.cfg 2>&1 | tail -3
# Fail loudly if the MBR boot code (first 440 bytes) is still zero.
dd if="$GRUBDEV" bs=440 count=1 2>/dev/null | od -An -vtx1 | tr -d ' \n' | grep -q '[1-9a-f]' \
  || { echo "${TM}FAILED nobootcode"; exit 1; }
[ -s /boot/grub/grub.cfg ] || { echo "${TM}FAILED nogrubcfg"; exit 1; }
sync
CHROOT

echo "QP-SOLUS-DONE"
sync
umount /mnt/dst/dev/pts /mnt/dst/dev /mnt/dst/proc /mnt/dst/sys /mnt/dst 2>/dev/null || true
poweroff -f 2>/dev/null || echo o > /proc/sysrq-trigger
`)
	return b.String()
}
