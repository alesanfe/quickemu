package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// provider_serial_parrot.go — Parrot live ISO -> installed system,
// driven entirely over the serial console.
//
// Parrot 7.x ships a Debian-live ISO whose installer is Calamares —
// which has no unattended mode. The live rootfs IS the installed
// system though (kernel, NetworkManager, openssh-server, grub-common
// all inside the squashfs), so the provider clones it: boot the live
// media with init=/bin/sh for a root shell, unsquashfs the pristine
// filesystem onto a GPT/ESP target, graft the ISO's own
// x86_64-efi grub modules in (the exact payload grub-efi-amd64-bin
// installs), drop a removable-path BOOTX64.EFI on the ESP and hand
// grub a generated config. No network access is needed at any point.
type parrotLive struct{}

func (p *parrotLive) id() string                 { return "parrot-live" }
func (p *parrotLive) needsSecondBoot() bool      { return true }
func (p *parrotLive) interactive() bool          { return false }
func (p *parrotLive) completion() completion     { return completion{kind: completePoweroff} }
func (p *parrotLive) postInstallFiles() []string { return nil }
func (p *parrotLive) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (p *parrotLive) sshUser(pf *Profile) string { return pf.Identity.Username }

func (p *parrotLive) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Parrot ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractBootfiles(iso, "live", r.vmDir,
		[]string{"vmlinuz", "initrd.img"})
	if err != nil {
		return fmt.Errorf("parrot boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderParrotInstall(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got["vmlinuz"]
	edits["initrd"] = got["initrd.img"]
	// init=/bin/sh skips systemd — PID-1 shell on ttyS0 with the live
	// rootfs already mounted by live-boot. net.ifnames=0 pins eth0 so
	// the script's static config is deterministic (only used if a
	// fallback path needs it; the clone itself is network-free).
	edits["boot_args"] = "boot=live components hostname=" +
		r.p.Identity.Hostname + " console=ttyS0 net.ifnames=0 init=/bin/sh"
	return confSet(r.confPath, edits)
}

// driveInstall waits for the PID-1 shell, pushes install.sh as chunked
// base64 (the guest tty is canonical — a single >4KiB line is
// truncated), runs it and powers the guest off on the done marker.
func (p *parrotLive) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	// The prompt wait must not match the kernel's own cmdline echo —
	// `init=/bin/sh` in the "Command line:" banner contains "/bin/sh",
	// which fired the wait 3s into boot and typed install.sh into a
	// kernel with no shell yet. "can't access tty" is the busybox
	// PID-1 banner; the bare "# " prompt is anchored to line start.
	if err := r.waitSerialPattern(ctx,
		`can't access tty|(^|\n)# `, 15*time.Minute); err != nil {
		return err
	}
	time.Sleep(2 * time.Second)
	script, err := os.ReadFile(filepath.Join(r.artDir, "install.sh"))
	if err != nil {
		return fmt.Errorf("install.sh: %w", err)
	}
	enc := base64.StdEncoding.EncodeToString(script)
	// Chunk under the tty's 4095-char canonical line limit; a short
	// pause between chunks keeps the n_tty read buffer from dropping
	// input while the shell is still echoing the previous line.
	if err := r.ser.write("rm -f /tmp/install.b64 /tmp/install.sh\n"); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	for i := 0; i < len(enc); i += 3000 {
		op := ">"
		if i > 0 {
			op = ">>"
		}
		if err := r.ser.write("echo '" + enc[i:min(i+3000, len(enc))] + "' " + op + " /tmp/install.b64\n"); err != nil {
			return fmt.Errorf("serial send: %w", err)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err := r.ser.write("base64 -d /tmp/install.b64 > /tmp/install.sh\n"); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	if err := r.ser.write("sh /tmp/install.sh\n"); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "parrot squashfs-clone install running")
	line, err := r.waitSerialMatch(ctx,
		`__PARROT_INSTALL_DONE__|__PARROT_INSTALL_FAIL__`, timeout)
	if err != nil {
		return err
	}
	if strings.Contains(line, "__PARROT_INSTALL_FAIL__") {
		return fmt.Errorf("parrot install failed: %s", strings.TrimSpace(line))
	}
	// PID-1 /bin/sh has no systemd — sysrq poweroff, then wait for the
	// qemu exit the completion watcher expects.
	if err := r.ser.write("sync; echo 1 > /proc/sys/kernel/sysrq; " +
		"echo o > /proc/sysrq-trigger\n"); err != nil {
		return fmt.Errorf("serial poweroff: %w", err)
	}
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
}

// renderParrotInstall emits the install script run inside the live
// rootfs. Everything profile-specific (user, password hash, keys,
// hostname) is interpolated host-side — the script itself contains no
// secrets beyond the already-hashed password.
func renderParrotInstall(p *Profile, hash string, keys []string) string {
	u := p.Identity.Username
	var b strings.Builder
	b.WriteString(`#!/bin/sh
# Parrot live -> installed system clone (see provider_serial_parrot.go).
# set -e on the clone path: a half-written filesystem must fail the run,
# not produce a marker and an unbootable disk.
set -ex
mount -t proc proc /proc 2>/dev/null || true
mount -t sysfs sysfs /sys 2>/dev/null || true
mount -t devtmpfs devtmpfs /dev 2>/dev/null || true
mount -t devpts devpts /dev/pts 2>/dev/null || true

# --- pristine squashfs + the ISO carrying the grub modules ---------
SQ=""
for c in /run/live/medium/live/filesystem.squashfs \
         /lib/live/mount/medium/live/filesystem.squashfs \
         /cdrom/live/filesystem.squashfs; do
  [ -f "$c" ] && SQ="$c" && break
done
if [ -z "$SQ" ]; then
  mkdir -p /mnt/iso
  mount -o ro /dev/sr0 /mnt/iso 2>/dev/null || mount -o ro /dev/cdrom /mnt/iso
  SQ=/mnt/iso/live/filesystem.squashfs
fi
echo "SQ=$SQ"
[ -f "$SQ" ] || { echo "__PARROT_INSTALL_FAIL__ nosquashfs"; exit 1; }
# The ISO tree carries the pool .debs we graft below; live-boot mounts
# it at /run/live/medium (or /lib/live/mount/medium).
ISO=/run/live/medium
[ -f "$ISO/live/filesystem.squashfs" ] || ISO=/lib/live/mount/medium
[ -f "$ISO/live/filesystem.squashfs" ] || ISO=/mnt/iso
echo "ISO=$ISO"

# --- disk: GPT, ESP + root ------------------------------------------
# Bare initramfs shells can lack /dev nodes for the target disk
# (galliumos baytrail: neither vda nor sda existed — the devtmpfs
# mount silently failed). Probe the usual names, then /sys/block
# with mknod for whatever devtmpfs never populated.
DISK=
for n in vda sda hda nvme0n1 mmcblk0; do
  [ -b "/dev/$n" ] && { DISK="/dev/$n"; break; }
done
if [ -z "$DISK" ]; then
  for e in /sys/block/*/dev; do
    n=$(basename "$(dirname "$e")")
    case "$n" in sr*|loop*|ram*|fd*|zram*|dm-*) continue;; esac
    [ -b "/dev/$n" ] || mknod "/dev/$n" b $(cat "$e" | tr ':' ' ') 2>/dev/null || true
    [ -b "/dev/$n" ] && { DISK="/dev/$n"; break; }
  done
fi
[ -n "$DISK" ] || DISK=/dev/vda
wipefs -a "$DISK" 2>/dev/null || true
parted -s "$DISK" mklabel gpt \
  mkpart ESP fat32 1MiB 513MiB set 1 esp on \
  mkpart root ext4 513MiB 100%
partprobe "$DISK" 2>/dev/null || blockdev --rereadpt "$DISK"
sleep 2
mkfs.vfat -F32 -n ESP "${DISK}1"
mkfs.ext4 -F -L parrotroot "${DISK}2"

# --- clone the live filesystem --------------------------------------
# unsquashfs -processors parallelises the xz decompress across cores —
# a mounted-squashfs cp -a decompresses single-threaded in-kernel and
# is ~4x slower on this ~22GiB-uncompressed image.
mkdir -p /mnt/dst
mount "${DISK}2" /mnt/dst
# squashfs-tools 4.3 aborts a full-tree extract when <dest> already
# exists ("dir_scan: ... File exists") — a mountpoint always does.
# Extract into a fresh leaf dir, then rename up (same fs, no copy).
rm -rf /mnt/dst/.rootfs
unsquashfs -d /mnt/dst/.rootfs -processors "$(nproc 2>/dev/null || echo 4)" "$SQ" \
  || { echo "__PARROT_INSTALL_FAIL__ unsquashfs"; exit 1; }
mv /mnt/dst/.rootfs/* /mnt/dst/ 2>/dev/null || true
for f in /mnt/dst/.rootfs/.[!.]*; do [ -e "$f" ] && mv "$f" /mnt/dst/; done
rm -rf /mnt/dst/.rootfs
echo "unsquashfs done $(date +%s)"
sync

# The live squashfs ships grub2-common but no EFI platform modules —
# the ISO pool carries the exact-version 2.14-2parrot3 binaries, so
# graft them in with dpkg -x (no dependency resolution needed).
for deb in grub-efi-amd64-bin grub-efi-amd64-unsigned; do
  f=$(ls "$ISO"/pool/main/g/grub2/${deb}_*.deb 2>/dev/null | head -1)
  if [ -n "$f" ]; then
    dpkg -x "$f" /mnt/dst && echo "grafted $f"
  fi
done
mkdir -p /mnt/dst/boot/grub
[ -f /mnt/dst/usr/lib/grub/x86_64-efi/modinfo.sh ] \
  || { echo "__PARROT_INSTALL_FAIL__ nogrubmods"; exit 1; }

# --- chroot fixups ---------------------------------------------------
mkdir -p /mnt/dst/boot/efi /mnt/dst/proc /mnt/dst/sys /mnt/dst/dev/pts
mount "${DISK}1" /mnt/dst/boot/efi
mount --bind /dev /mnt/dst/dev
mount -t proc proc /mnt/dst/proc
mount -t sysfs sysfs /mnt/dst/sys
mount -t devpts devpts /mnt/dst/dev/pts

ROOTUUID=$(blkid -s UUID -o value "${DISK}2")
ESPUUID=$(blkid -s UUID -o value "${DISK}1")
cat > /mnt/dst/etc/fstab <<EOF
UUID=$ROOTUUID / ext4 defaults 0 1
UUID=$ESPUUID /boot/efi vfat umask=0077 0 2
EOF

echo ` + p.Identity.Hostname + ` > /mnt/dst/etc/hostname
HOST=` + p.Identity.Hostname + `
grep -q "$HOST" /mnt/dst/etc/hosts || echo "127.0.1.1 $HOST" >> /mnt/dst/etc/hosts
cat /proc/sys/kernel/random/uuid | tr -d '-' > /mnt/dst/etc/machine-id 2>/dev/null || true
cp /mnt/dst/etc/machine-id /mnt/dst/var/lib/dbus/machine-id 2>/dev/null || true

# serial console survives into the installed system — the image ships
# no /etc/default/grub, so write a complete one.
mkdir -p /mnt/dst/etc/default
cat > /mnt/dst/etc/default/grub <<'EOF'
GRUB_DEFAULT=0
GRUB_TIMEOUT=3
GRUB_DISTRIBUTOR=Parrot
GRUB_CMDLINE_LINUX_DEFAULT="console=ttyS0"
GRUB_CMDLINE_LINUX=""
EOF

# headless DHCP: NetworkManager keyfile, interface-name agnostic —
# the installed system uses predictable names (enp0sX), not eth0.
mkdir -p /mnt/dst/etc/NetworkManager/system-connections
cat > /mnt/dst/etc/NetworkManager/system-connections/quickprovision.nmconnection <<'EOF'
[connection]
id=quickprovision
uuid=1b6f8a2c-9d4e-4f7a-b2c1-3e5f7a9b0d2c
type=ethernet
autoconnect=true
autoconnect-priority=10

[ethernet]

[ipv4]
method=auto

[ipv6]
method=auto
EOF
chmod 600 /mnt/dst/etc/NetworkManager/system-connections/quickprovision.nmconnection

# ROOTUUID feeds the ESP chainload stubs written in the chroot.
export ROOTUUID
chroot /mnt/dst /bin/bash -s <<'CHROOT'
set -ex
`)
	fmt.Fprintf(&b, "useradd -m -s /bin/bash %s 2>/dev/null || true\n", u)
	fmt.Fprintf(&b, "usermod -p '%s' %s\n", hash, u)
	fmt.Fprintf(&b, "mkdir -p /home/%s/.ssh\n", u)
	fmt.Fprintf(&b, "cat > /home/%s/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", u, strings.Join(keys, "\n"))
	fmt.Fprintf(&b, "chmod 700 /home/%s/.ssh\nchmod 600 /home/%s/.ssh/authorized_keys\n", u, u)
	fmt.Fprintf(&b, "chown -R %s:%s /home/%s/.ssh\n", u, u, u)
	b.WriteString(`getent group sudo >/dev/null && usermod -aG sudo ` + u + ` || true
echo '` + u + ` ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/` + u + `
chmod 440 /etc/sudoers.d/` + u + `
systemctl enable ssh.service ssh.socket NetworkManager qemu-guest-agent 2>/dev/null || true
# bootloader: EFI modules grafted from the ISO's grub-efi-amd64-bin .deb
grub-install --target=x86_64-efi --efi-directory=/boot/efi \
  --removable --bootloader-id=parrot --no-nvram 2>&1 | tail -8 || true
# the ESP fallback image is the only thing OVMF will find — no
# BOOTX64.EFI means an unbootable disk, fail loudly instead.
[ -f /boot/efi/EFI/BOOT/BOOTX64.EFI ] || { echo "__PARROT_INSTALL_FAIL__ nobootloader"; exit 1; }
# Same grub-probe chroot mis-resolution class as casper-clone
# (kubuntu-24.04.5: embedded prefix pointed at the ESP itself, boot
# died at the grub prompt with the rootfs perfectly readable). Write
# uuid-search chainload stubs at every location any boot-chain member
# consults — boot is deterministic whether the prefix is right or wrong.
mkdir -p /boot/efi/EFI/parrot /boot/efi/EFI/BOOT /boot/efi/boot/grub
for stub in /boot/efi/EFI/parrot/grub.cfg /boot/efi/EFI/BOOT/grub.cfg /boot/efi/boot/grub/grub.cfg; do
  cat > "$stub" <<STUBEOF
search --no-floppy --fs-uuid --set=rootfs $ROOTUUID
set prefix=(\$rootfs)/boot/grub
configfile (\$rootfs)/boot/grub/grub.cfg
STUBEOF
done
update-grub 2>&1 | tail -5 || grub-mkconfig -o /boot/grub/grub.cfg 2>&1 | tail -3 || true
[ -s /boot/grub/grub.cfg ] || { echo "__PARROT_INSTALL_FAIL__ nogrubcfg"; exit 1; }
# A cfg with no linux entry (memtest-only or stale) boots nowhere.
grep -q 'vmlinuz' /boot/grub/grub.cfg || { echo "__PARROT_INSTALL_FAIL__ nolinuxentry"; exit 1; }
# normal initramfs: the live wrapper disables itself off live media —
# call the real initramfs-tools script underneath it.
/usr/sbin/update-initramfs.orig.initramfs-tools -u -k all 2>&1 | tail -5 || true
sync
CHROOT

echo "__PARROT_INSTALL_DONE__"
sync
umount /mnt/dst/dev/pts /mnt/dst/dev /mnt/dst/proc /mnt/dst/sys /mnt/dst/boot/efi /mnt/dst 2>/dev/null || true
`)
	return b.String()
}
