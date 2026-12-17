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

// provider_serial_tklclone.go — TurnKey <=18.x (di-live) ISO ->
// installed system, driven entirely over the serial console.
//
// TurnKey 18.x boots a Debian-live ISO whose installer is di-live —
// a debconf component chain (42partman-base, 65live-installer,
// 73grub-installer, 89remove-pkgs, 90finalize) with interactive
// prompts and no unattended mode; upstream replaced it with
// tkl-installer in v19 for exactly this reason. The live rootfs IS
// the appliance though, so — like parrot-live — the provider clones
// it: boot the live media with init=/bin/sh, loop-mount the pristine
// 10root.squashfs and cp -a it onto an MBR/ext4 target, purge the
// live-boot packages, regenerate the initramfs without the live
// hooks, graft TurnKey's interactive first-boot wizard off
// (RUN_FIRSTBOOT=false), rewrite the squashfs-shipped SSH host keys,
// install grub-pc for the SeaBIOS boot the conf's boot="legacy"
// selects, and power off on the done marker.
type turnkeyClone struct{}

func (t *turnkeyClone) id() string                 { return "turnkey-clone" }
func (t *turnkeyClone) needsSecondBoot() bool      { return true }
func (t *turnkeyClone) interactive() bool          { return false }
func (t *turnkeyClone) completion() completion     { return completion{kind: completePoweroff} }
func (t *turnkeyClone) postInstallFiles() []string { return nil }
func (t *turnkeyClone) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (t *turnkeyClone) sshUser(p *Profile) string { return p.Identity.Username }

func (t *turnkeyClone) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a TurnKey ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractBootfiles(iso, "live", r.vmDir,
		[]string{"vmlinuz", "initrd.gz"})
	if err != nil {
		return fmt.Errorf("turnkey boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderTurnkeyCloneInstall(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got["vmlinuz"]
	edits["initrd"] = got["initrd.gz"]
	// init=/bin/sh skips systemd — PID-1 shell on ttyS0 with the live
	// rootfs already mounted by live-boot. net.ifnames=0 keeps the
	// eth0 naming /etc/network/interfaces expects.
	edits["boot_args"] = "boot=live root=/dev/ram rw noeject " +
		"net.ifnames=0 console=ttyS0 init=/bin/sh"
	// The <=18.x squashfs ships grub-pc only — no x86_64-efi modules,
	// no efibootmgr, and the ISO itself is BIOS-only (El Torito has a
	// single BIOS image). The installed disk must boot SeaBIOS.
	edits["boot"] = "legacy"
	return confSet(r.confPath, edits)
}

// driveInstall waits for the PID-1 shell, pushes install.sh as chunked
// base64 (the guest tty is canonical — a single >4KiB line is
// truncated), runs it and powers the guest off on the done marker.
func (t *turnkeyClone) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	if err := r.waitSerialPattern(ctx,
		`can't access tty|/bin/sh|# `, 15*time.Minute); err != nil {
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
	r.e.progress("await-install", "turnkey squashfs-clone install running")
	line, err := r.waitSerialMatch(ctx,
		`__TKL_CLONE_DONE__|__TKL_CLONE_FAIL__`, timeout)
	if err != nil {
		return err
	}
	if strings.Contains(line, "__TKL_CLONE_FAIL__") {
		return fmt.Errorf("turnkey clone install failed: %s", strings.TrimSpace(line))
	}
	// PID-1 /bin/sh has no systemd — sysrq poweroff, then wait for the
	// qemu exit the completion watcher expects.
	if err := r.ser.write("sync; echo 1 > /proc/sys/kernel/sysrq; " +
		"echo o > /proc/sysrq-trigger\n"); err != nil {
		return fmt.Errorf("serial poweroff: %w", err)
	}
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
}

// renderTurnkeyCloneInstall emits the install script run inside the
// live rootfs. Everything profile-specific (user, password hash, keys,
// hostname) is interpolated host-side — the script itself contains no
// secrets beyond the already-hashed password.
func renderTurnkeyCloneInstall(p *Profile, hash string, keys []string) string {
	u := p.Identity.Username
	var b strings.Builder
	b.WriteString(`#!/bin/sh
# TurnKey <=18.x (di-live) -> installed system clone (see
# provider_serial_tklclone.go). set -e on the clone path: a
# half-written filesystem must fail the run, not produce a marker and
# an unbootable disk.
set -ex
# Any abort under set -e must still surface a machine-readable
# failure — otherwise the driver waits out the whole install timeout
# on a half-written disk. The marker is built via $TM so the trap
# line itself never carries the literal token: set -x echoes the
# trap definition verbatim at startup and a literal __TKL_CLONE_FAIL__
# there would read as an instant failure before the clone even runs.
TM="__TKL_CLONE_"
trap 'rc=$?; [ $rc -ne 0 ] && echo "${TM}FAIL__ rc=$rc"' EXIT
# Maintainer scripts below (dpkg/apt purge, update-initramfs) can hit
# debconf or conffile prompts — there is no tty to answer them.
export DEBIAN_FRONTEND=noninteractive DEBIAN_PRIORITY=critical
mount -t proc proc /proc 2>/dev/null || true
mount -t sysfs sysfs /sys 2>/dev/null || true
mount -t devtmpfs devtmpfs /dev 2>/dev/null || true
mount -t devpts devpts /dev/pts 2>/dev/null || true

# --- pristine squashfs on the live medium --------------------------
# live-boot keeps the ISO mounted under /run/live/medium (or the
# legacy /lib/live/mount/medium); di-live also loop-mounts the rootfs
# at /run/live/rootfs — we want the FILE so we can re-mount it clean.
SQ=""
for c in /run/live/medium/live/10root.squashfs \
         /lib/live/mount/medium/live/10root.squashfs \
         /run/initramfs/live/medium/live/10root.squashfs \
         /cdrom/live/10root.squashfs \
         /run/live/medium/live/filesystem.squashfs \
         /lib/live/mount/medium/live/filesystem.squashfs \
         /cdrom/live/filesystem.squashfs; do
  [ -f "$c" ] && SQ="$c" && break
done
if [ -z "$SQ" ]; then
  mkdir -p /mnt/iso
  mount -o ro /dev/sr0 /mnt/iso 2>/dev/null || mount -o ro /dev/cdrom /mnt/iso || true
  for c in /mnt/iso/live/10root.squashfs /mnt/iso/live/filesystem.squashfs; do
    [ -f "$c" ] && SQ="$c" && break
  done
fi
echo "SQ=$SQ"
if [ -z "$SQ" ] || [ ! -f "$SQ" ]; then
  echo "__TKL_CLONE_FAIL__ nosquashfs"; exit 1
fi

# --- disk: MBR + ext4 root ------------------------------------------
# grub-pc (i386-pc) is the only bootloader payload in the squashfs —
# MBR keeps core.img in the post-MBR gap, no ESP/bios_grub needed.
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
printf 'label: dos\n, ,83,*\n' | sfdisk -f "$DISK"
blockdev --rereadpt "$DISK" 2>/dev/null || true
sleep 2
# No udev runs under init=/bin/sh — the kernel registers vda1 but
# nothing guarantees the /dev node exists yet (devtmpfs may lag or be
# absent). Create it from sysfs when missing; harmless if present.
if [ ! -b "${DISK}1" ]; then
  DMJ=$(cat "/sys/class/block/$(basename "${DISK}1")/dev" 2>/dev/null)
  [ -n "$DMJ" ] && mknod "${DISK}1" b ${DMJ/:/ }
fi
[ -b "${DISK}1" ] || { echo "__TKL_CLONE_FAIL__ nopart"; exit 1; }
mkfs.ext4 -F -L turnkeyroot "${DISK}1"

# --- clone the live rootfs ------------------------------------------
# The live env has no unsquashfs — loop-mount the pristine squashfs
# file and cp -a the tree (kernel-side decompress; preserves xattrs,
# ACLs and hardlinks, unlike a mounted-squashfs recursive copy which
# would also drag in the live overlay's runtime junk).
mkdir -p /mnt/src /mnt/dst
mount -o loop,ro "$SQ" /mnt/src
mount "${DISK}1" /mnt/dst
cp -a /mnt/src/. /mnt/dst/ || { echo "__TKL_CLONE_FAIL__ cp"; exit 1; }
sync
umount /mnt/src

# --- chroot fixups ---------------------------------------------------
mkdir -p /mnt/dst/boot /mnt/dst/proc /mnt/dst/sys /mnt/dst/dev/pts
mount --bind /dev /mnt/dst/dev
mount -t proc proc /mnt/dst/proc
mount -t sysfs sysfs /mnt/dst/sys
mount -t devpts devpts /mnt/dst/dev/pts

ROOTUUID=$(blkid -s UUID -o value "${DISK}1")
cat > /mnt/dst/etc/fstab <<EOF
UUID=$ROOTUUID / ext4 defaults 0 1
EOF

echo ` + p.Identity.Hostname + ` > /mnt/dst/etc/hostname
HOST=` + p.Identity.Hostname + `
grep -q "$HOST" /mnt/dst/etc/hosts || echo "127.0.1.1 $HOST" >> /mnt/dst/etc/hosts
__mid=$(cat /proc/sys/kernel/random/uuid | tr -d '-')
printf '%s\n' "$__mid" > /mnt/dst/etc/machine-id
chmod 444 /mnt/dst/etc/machine-id
printf '%s\n' "$__mid" > /mnt/dst/var/lib/dbus/machine-id 2>/dev/null || true

# The squashfs ships one SSH host-key set for every TurnKey 18.x
# install — regenerate or all clones share host identity.
rm -f /mnt/dst/etc/ssh/ssh_host_*

# The first-boot wizard (root password prompt, hostname, reboot,
# init-fence) is interactive by design — pin it off; the fixups below
# cover what the wizard would have done non-interactively.
sed -i 's/^RUN_FIRSTBOOT=.*/RUN_FIRSTBOOT=false/' \
  /mnt/dst/etc/default/inithooks

# serial console survives into the installed system — the image ships
# GRUB_CMDLINE_LINUX="net.ifnames=0 "; keep it and add ttyS0.
if ! grep -q 'console=ttyS0' /mnt/dst/etc/default/grub; then
  sed -i 's/^GRUB_CMDLINE_LINUX="\(.*\)"$/GRUB_CMDLINE_LINUX="\1 console=ttyS0"/' \
    /mnt/dst/etc/default/grub
fi

# chroot starts a fresh shell — DISK must be exported or the
# grub-install target inside resolves empty.
export DISK
chroot /mnt/dst /bin/bash -s <<'CHROOT'
set -ex
export DEBIAN_FRONTEND=noninteractive DEBIAN_PRIORITY=critical
ssh-keygen -A
`)
	if u != "root" {
		fmt.Fprintf(&b, "useradd -m -s /bin/bash %s 2>/dev/null || true\n", u)
	}
	fmt.Fprintf(&b, "usermod -p '%s' %s\n", hash, u)
	fmt.Fprintf(&b, "usermod -p '%s' root\n", hash)
	fmt.Fprintf(&b, "mkdir -p /home/%s/.ssh /root/.ssh\n", u)
	// sshd_config.d/turnkey.conf references /root/.ssh/banner for root
	// logins — the inithooks flow normally creates it; keep sshd happy.
	b.WriteString(`touch /root/.ssh/banner
`)
	fmt.Fprintf(&b, "cat > /home/%s/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", u, strings.Join(keys, "\n"))
	fmt.Fprintf(&b, "cat > /root/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", strings.Join(keys, "\n"))
	fmt.Fprintf(&b, "chmod 700 /home/%s/.ssh /root/.ssh\n", u)
	fmt.Fprintf(&b, "chmod 600 /home/%s/.ssh/authorized_keys /root/.ssh/authorized_keys\n", u)
	fmt.Fprintf(&b, "chown -R %s:%s /home/%s/.ssh\n", u, u, u)
	fmt.Fprintf(&b, "chown -R root:root /root/.ssh\n")
	if u != "root" {
		b.WriteString(`mkdir -p /etc/sudoers.d
echo '` + u + ` ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/` + u + `
chmod 440 /etc/sudoers.d/` + u + `
`)
	}
	b.WriteString(`# TurnKey's own first-boot flow purges these before handing the
# appliance over — di-live's 89remove-pkgs removes the same set. The
# initramfs hooks must go too or the regenerated initrd still carries
# live-boot and the installed system hunts for live media.
dpkg --force-confdef --force-confold --purge \
  di-live live-boot live-tools live-boot-initramfs-tools 2>/dev/null \
  || apt-get -o Dpkg::Options::="--force-confdef" \
       -o Dpkg::Options::="--force-confold" \
       purge -y di-live live-boot live-tools live-boot-initramfs-tools \
       2>/dev/null || true
rm -f /usr/share/initramfs-tools/hooks/live \
      /usr/share/initramfs-tools/scripts/live
/usr/sbin/update-initramfs.orig.initramfs-tools -u -k all 2>&1 | tail -5 || true
# Guest agent for clean host-side shutdown/status — best-effort since
# the clone may have no route to the debian mirrors.
apt-get install -y qemu-guest-agent 2>&1 | tail -3 || true
systemctl enable qemu-guest-agent 2>/dev/null || true
# bootloader: grub-pc only exists for i386-pc in this image — the conf
# boots this disk with boot="legacy" so SeaBIOS finds the MBR bootimg.
# $DISK is the detected root disk (vda under virtio, sda otherwise) —
# the old hardcoded /dev/vda + || true installed nowhere on non-virtio
# guests and still read as success.
grub-install --target=i386-pc "$DISK" 2>&1 | tail -8 || \
  { echo "__TKL_CLONE_FAIL__ grubinstall"; exit 1; }
update-grub 2>&1 | tail -5 || grub-mkconfig -o /boot/grub/grub.cfg 2>&1 | tail -3 || true
[ -s /boot/grub/grub.cfg ] || { echo "__TKL_CLONE_FAIL__ nogrubcfg"; exit 1; }
# A cfg with no linux entry (memtest-only or stale) boots nowhere —
# same D23-class check casper-clone already runs.
grep -q 'vmlinuz' /boot/grub/grub.cfg || { echo "__TKL_CLONE_FAIL__ nolinuxentry"; exit 1; }
sync
CHROOT

echo "__TKL_CLONE_DONE__"
sync
umount /mnt/dst/dev/pts /mnt/dst/dev /mnt/dst/proc /mnt/dst/sys /mnt/dst 2>/dev/null || true
`)
	return b.String()
}
