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

// provider_serial_casper.go — *buntu calamares flavours -> installed
// system, driven over the serial console like parrot-live.
//
// lubuntu, kubuntu ≥24.04, ubuntu-unity, ubuntudde, ubuntusway and
// ubuntustudio's 20.10–23.04 window all ship a casper-layout live ISO
// whose installer is Calamares — no unattended mode. The live
// squashfs IS the installed system though, so the provider clones it:
// init=/bin/sh gives a PID-1 root shell, the script partitions the
// disk, unsquashfs's the pristine rootfs, purges the live/calamares
// packages, creates the run user and grafts the EFI bootloader.
// Unlike parrot (Debian-live + sshd in the squashfs), desktop
// squashfs lacks openssh-server — the script brings the QEMU user
// net up statically and apt-installs it inside the chroot.
type casperClone struct{}

func (p *casperClone) id() string            { return "casper-clone" }
func (p *casperClone) needsSecondBoot() bool { return true }
func (p *casperClone) interactive() bool     { return false }
func (p *casperClone) completion() completion {
	return completion{kind: completePoweroff}
}
func (p *casperClone) postInstallFiles() []string { return nil }
func (p *casperClone) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (p *casperClone) sshUser(pf *Profile) string { return pf.Identity.Username }

func (p *casperClone) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a casper ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractCasperBootfiles(iso, r.vmDir)
	if err != nil {
		return fmt.Errorf("casper boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderCasperInstall(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got["vmlinuz"]
	edits["initrd"] = got["initrd"]
	// boot=casper runs the casper initramfs scripts, which mount the
	// ISO medium and assemble the overlay; init=/bin/sh then replaces
	// the session init with a serial root shell inside it.
	edits["boot_args"] = "boot=casper hostname=" +
		r.p.Identity.Hostname + " console=ttyS0 net.ifnames=0 init=/bin/sh"
	return confSet(r.confPath, edits)
}

// driveInstall mirrors parrotLive: wait for the PID-1 shell, push the
// script in tty-safe base64 chunks, run it, sysrq-poweroff on done.
func (p *casperClone) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	// Same guard as parrotLive: a bare "/bin/sh" alternative matches
	// the kernel cmdline echo (init=/bin/sh) seconds into boot and the
	// script would be typed before any shell exists.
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
	r.e.progress("await-install", "casper squashfs-clone install running")
	line, err := r.waitSerialMatch(ctx,
		`__CASPER_INSTALL_DONE__|__CASPER_INSTALL_FAIL__`, timeout)
	if err != nil {
		return err
	}
	if strings.Contains(line, "__CASPER_INSTALL_FAIL__") {
		return fmt.Errorf("casper install failed: %s", strings.TrimSpace(line))
	}
	if err := r.ser.write("sync; echo 1 > /proc/sys/kernel/sysrq; " +
		"echo o > /proc/sysrq-trigger\n"); err != nil {
		return fmt.Errorf("serial poweroff: %w", err)
	}
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
}

// renderCasperInstall emits the guest install script. Differences from
// parrot's: casper squashfs paths, static QEMU user-net for the apt
// fetch of openssh-server (desktop squashfs doesn't ship it), purge of
// the casper/calamares live packages before initramfs rebuild, and
// removal of the uid-999 live-session user.
func renderCasperInstall(p *Profile, hash string, keys []string) string {
	u := p.Identity.Username
	var b strings.Builder
	emitCasperBase(&b, p)
	emitCasperIdentity(&b, u, hash, keys)
	return b.String()
}

// emitCasperBase writes the clone pass — partition, rsync the live
// rootfs into /mnt/dst and mount the pseudo-fs the chroot needs.
func emitCasperBase(b *strings.Builder, p *Profile) {
	b.WriteString(`#!/bin/sh
# casper live -> installed system clone (see provider_serial_casper.go).
set -ex
mount -t proc proc /proc 2>/dev/null || true
mount -t sysfs sysfs /sys 2>/dev/null || true
mount -t devtmpfs devtmpfs /dev 2>/dev/null || true
mount -t devpts devpts /dev/pts 2>/dev/null || true

# --- QEMU user-net, static — desktop squashfs has no sshd, we must
# apt-fetch openssh-server inside the chroot below.
ip addr add 10.0.2.15/24 dev eth0 2>/dev/null || true
ip link set eth0 up 2>/dev/null || true
ip route add default via 10.0.2.2 2>/dev/null || true
# init=/bin/sh lands on the bare initramfs root — /etc is not
# guaranteed to exist until casper's own init runs (which we skip),
# and resolv.conf may be a dangling systemd-resolved symlink into
# /run/...; remove it and write a real file.
mkdir -p /etc
rm -f /etc/resolv.conf
echo "nameserver 10.0.2.3" > /etc/resolv.conf

# --- squashfs + ISO medium ------------------------------------------
SQ=""
for c in /cdrom/casper/filesystem.squashfs \
         /run/casper/medium/casper/filesystem.squashfs \
         /run/live/medium/casper/filesystem.squashfs \
         /lib/live/mount/medium/casper/filesystem.squashfs; do
  [ -f "$c" ] && SQ="$c" && break
done
if [ -z "$SQ" ]; then
  mkdir -p /mnt/iso
  mount -o ro /dev/sr0 /mnt/iso 2>/dev/null || mount -o ro /dev/cdrom /mnt/iso
  SQ=/mnt/iso/casper/filesystem.squashfs
fi
echo "SQ=$SQ"
[ -f "$SQ" ] || { echo "__CASPER_INSTALL_FAIL__ nosquashfs"; exit 1; }
ISO=$(dirname "$(dirname "$SQ")")
echo "ISO=$ISO"

# --- disk: EFI gets GPT+ESP+root, BIOS gets msdos+root ----------------
# Firmware is detected live: /sys/firmware/efi only exists under
# OVMF/AAVMF. mythbuntu 16.04 and other legacy-boot media need a
# grub-pc MBR install — an ESP-only layout would never boot SeaBIOS.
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
EFI=0
[ -d /sys/firmware/efi ] && EFI=1
ROOTPART="${DISK}2"
if [ "$EFI" = 1 ]; then
  parted -s "$DISK" mklabel gpt \
    mkpart ESP fat32 1MiB 513MiB set 1 esp on \
    mkpart root ext4 513MiB 100%
else
  ROOTPART="${DISK}1"
  # 1MiB offset leaves the post-MBR gap grub-pc needs for core.img.
  parted -s "$DISK" mklabel msdos mkpart primary ext4 1MiB 100%
fi
partprobe "$DISK" 2>/dev/null || blockdev --rereadpt "$DISK"
sleep 2
if [ "$EFI" = 1 ]; then mkfs.vfat -F32 -n ESP "${DISK}1"; fi
mkfs.ext4 -F -L casperroot "$ROOTPART"

mkdir -p /mnt/dst
mount "$ROOTPART" /mnt/dst
# squashfs-tools 4.3 (the xenial live env ships it) aborts a full-tree
# extract with "dir_scan: failed to make directory <dest>, because File
# exists" when <dest> already exists — and a mountpoint always does.
# Extract into a fresh leaf dir, then rename the tree up: same ext4, so
# mv is metadata-only. The dotfile loop tolerates an empty match.
rm -rf /mnt/dst/.rootfs
if command -v unsquashfs >/dev/null 2>&1; then
  unsquashfs -d /mnt/dst/.rootfs -processors "$(nproc 2>/dev/null || echo 4)" "$SQ" \
    || { echo "__CASPER_INSTALL_FAIL__ unsquashfs"; exit 1; }
  mv /mnt/dst/.rootfs/* /mnt/dst/ 2>/dev/null || true
  for f in /mnt/dst/.rootfs/.[!.]*; do [ -e "$f" ] && mv "$f" /mnt/dst/; done
  rm -rf /mnt/dst/.rootfs
else
  # Lives without squashfs-tools (osgeolive ships none): loop-mount
  # the image read-only and stream the tree across — same payload,
  # no extractor binary needed.
  mkdir -p /mnt/src
  mount -o loop,ro "$SQ" /mnt/src || { echo "__CASPER_INSTALL_FAIL__ sqmount"; exit 1; }
  tar -C /mnt/src -cf - . | tar -C /mnt/dst -xf - || \
    { umount /mnt/src 2>/dev/null; echo "__CASPER_INSTALL_FAIL__ sqcopy"; exit 1; }
  umount /mnt/src
fi
echo "unsquashfs done $(date +%s)"
sync

# The desktop squashfs carries /lib/modules but NO /boot/vmlinuz-* —
# on casper media the kernel sits next to the squashfs on the ISO and
# ubiquity copies it at install time. Skip the copy and update-grub
# writes a menu whose ONLY entry is memtest86+ (seen live on
# lubuntu-24.04: the installed guest booted Memtest86+ forever and
# wait-ssh could never pass). Name it vmlinuz-$KVER so grub's
# 10_linux pairs it with the initrd built below.
KVER=$(ls /mnt/dst/lib/modules 2>/dev/null | sort -V | tail -1)
[ -n "$KVER" ] || { echo "__CASPER_INSTALL_FAIL__ nokernel"; exit 1; }
mkdir -p /mnt/dst/boot
for kv in "$ISO/casper/vmlinuz" "$ISO/vmlinuz" "$ISO/casper/vmlinuz.efi"; do
  [ -f "$kv" ] && cp "$kv" "/mnt/dst/boot/vmlinuz-$KVER" && break
done
[ -f "/mnt/dst/boot/vmlinuz-$KVER" ] || { echo "__CASPER_INSTALL_FAIL__ nokernel"; exit 1; }
# Drop memtest86+ too: left in place it becomes grub entry 0 when no
# linux entry exists and masks the failure as a running memtest.
rm -f /mnt/dst/boot/memtest86+*

mkdir -p /mnt/dst/boot/efi /mnt/dst/proc /mnt/dst/sys /mnt/dst/dev/pts
# ESP only exists on the EFI layout — on BIOS ${DISK}1 is the root
# partition itself and mounting it at /boot/efi would shadow /boot.
[ "$EFI" = 1 ] && mount "${DISK}1" /mnt/dst/boot/efi
mount --bind /dev /mnt/dst/dev
mount -t proc proc /mnt/dst/proc
mount -t sysfs sysfs /mnt/dst/sys
mount -t devpts devpts /mnt/dst/dev/pts
# resolv.conf is a live-session symlink — replace with a real file so
# the chroot's apt can resolve.
rm -f /mnt/dst/etc/resolv.conf
cp /etc/resolv.conf /mnt/dst/etc/resolv.conf

ROOTUUID=$(blkid -s UUID -o value "$ROOTPART")
cat > /mnt/dst/etc/fstab <<EOF
UUID=$ROOTUUID / ext4 defaults 0 1
EOF
if [ "$EFI" = 1 ]; then
  ESPUUID=$(blkid -s UUID -o value "${DISK}1")
  echo "UUID=$ESPUUID /boot/efi vfat umask=0077 0 2" >> /mnt/dst/etc/fstab
fi

echo ` + p.Identity.Hostname + ` > /mnt/dst/etc/hostname
HOST=` + p.Identity.Hostname + `
grep -q "$HOST" /mnt/dst/etc/hosts || echo "127.0.1.1 $HOST" >> /mnt/dst/etc/hosts
cat /proc/sys/kernel/random/uuid | tr -d '-' > /mnt/dst/etc/machine-id 2>/dev/null || true
cp /mnt/dst/etc/machine-id /mnt/dst/var/lib/dbus/machine-id 2>/dev/null || true

mkdir -p /mnt/dst/etc/default
cat > /mnt/dst/etc/default/grub <<'EOF'
GRUB_DEFAULT=0
GRUB_TIMEOUT=3
GRUB_CMDLINE_LINUX_DEFAULT="quiet splash console=ttyS0"
GRUB_CMDLINE_LINUX=""
EOF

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

# chroot starts a fresh shell — DISK must be exported or the
# grub-install target inside resolves empty. ROOTUUID feeds the ESP
# chainload stubs written in the EFI branch.
export DISK
export ROOTUUID
chroot /mnt/dst /bin/bash -s <<'CHROOT'
set -ex
# Live-session plumbing out of the cloned system BEFORE the initramfs
# rebuild — the casper hook must be gone so the real boot doesn't go
# hunting for install media. dpkg --purge works offline; apt is only
# used afterwards for the networked package install.
# The *-installer-prompt packages (kubuntu-installer-prompt et al.)
# hard-depend on the calamares settings: leaving them installed breaks
# the dependency tree at the first apt pass, and apt --fix-broken then
# "heals" it by reinstalling calamares + its settings — so the live
# installer welcome autostarts inside the provisioned desktop session.
# Purging the prompts in the same pass keeps the tree consistent and
# the de-live complete.
for pkg in $(dpkg -l | awk '/^ii/ && ($2 ~ /^(casper|ubiquity|calamares|oem-config|live-boot|live-config|live-tools|toram)/ || $2 ~ /installer-prompt/) {print $2}'); do
  dpkg --purge --force-depends "$pkg" || true
done
# uid-999 live-session user (named 'ubuntu' on every flavour).
LIVEUSER=$(awk -F: '$3==999{print $1; exit}' /etc/passwd)
[ -n "$LIVEUSER" ] && userdel -r "$LIVEUSER" 2>/dev/null || true
`)
}

// emitCasperIdentity writes the provisioned user, password and SSH
// authorized_keys into the cloned system.
func emitCasperIdentity(b *strings.Builder, u, hash string, keys []string) {
	fmt.Fprintf(b, "useradd -m -s /bin/bash %s 2>/dev/null || true\n", u)
	fmt.Fprintf(b, "usermod -p '%s' %s\n", hash, u)
	fmt.Fprintf(b, "mkdir -p /home/%s/.ssh\n", u)
	fmt.Fprintf(b, "cat > /home/%s/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", u, strings.Join(keys, "\n"))
	fmt.Fprintf(b, "chmod 700 /home/%s/.ssh\nchmod 600 /home/%s/.ssh/authorized_keys\n", u, u)
	fmt.Fprintf(b, "chown -R %s:%s /home/%s/.ssh\n", u, u, u)
	b.WriteString(`getent group sudo >/dev/null && usermod -aG sudo ` + u + ` || true
echo '` + u + ` ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/` + u + `
chmod 440 /etc/sudoers.d/` + u + `

# openssh-server + guest agent are NOT in the desktop squashfs — the
# provision stage needs sshd, so fetch it now while the run still owns
# the guest. The static 10.0.2.x config above reaches the QEMU nat.
export DEBIAN_FRONTEND=noninteractive
# Live media ship a deb cdrom:[...] source whose pool has no Release
# file — apt-get update exits 100 on the Err line forever (caine/
# linuxlite noble). The entry is useless anyway: packages come from
# the archive. Drop cdrom: lines before touching the network.
sed -i '/cdrom:/d' /etc/apt/sources.list /etc/apt/sources.list.d/*.list 2>/dev/null || true
# EOL suites vanish from archive./security.ubuntu.com — apt-get update
# dies on the codename flip under set -e before any package can land
# (rhino-linux mantic→tenacious, vitalinux bionic PPAs). old-releases
# still serves every EOL suite: rewrite once and retry; dead PPAs
# stay dead but the main archive revives.
# qupdate: --allow-releaseinfo-change accepts repos whose Release
# file moved codename/suite under the live media's feet (rhino's
# ./devel mantic→tenacious — old-releases can't serve devel, only
# the live archive can). Old apt lacks the flag → plain update.
# http(s)::Timeout bounds dead-repo stalls: distros ship 20+ repos
# and each dead one otherwise burns Retries×120s inside the 45min
# install window (vitalinux).
qupdate() { apt-get --allow-releaseinfo-change "$@" update 2>/dev/null || apt-get "$@" update; }
# Install FIRST: the squashfs already ships apt lists, so the common
# case never touches the network at all — a repo-heavy distro's
# update otherwise burns the whole install window fetching lists
# (vitalinux: ~20 repos, still reading Packages at the 90min cap).
# Update runs only as the fallback when the stale lists can't
# satisfy the transaction.
# The desktop squashfs ships an older openssh-client than the mirror's
# openssh-server needs — plain 'install' holds the installed client
# back and fails the whole transaction (seen live on lubuntu-24.04:
# server wanted 13.20, client pinned 13.19). Naming the client
# explicitly lets apt upgrade the pair coherently; fix-broken is the
# retry for other point-release index skew.
# grub-*-bin too: desktop squashfs ships one grub variant but not
# necessarily the modules for the running firmware — grub-install dies
# with "modinfo.sh doesn't exist" (seen live on lubuntu-24.04). Pick the
# package matching /sys/firmware/efi, which the chroot still sees.
CHROOT_EFI=0
[ -d /sys/firmware/efi ] && CHROOT_EFI=1
if [ "$CHROOT_EFI" = 1 ]; then GRUBPKG=grub-efi-amd64-bin; else GRUBPKG=grub-pc; fi
# --allow-downgrades: the reverse skew also exists — the squashfs can
# carry a NEWER point release than the repo's candidate (boot-repair:
# client 1:8.9p1-3ubuntu0.1 installed, server pinned =1:8.9p1-3), and
# apt refuses the transaction without it ("held broken packages").
apt-get install -y --allow-downgrades --no-install-recommends openssh-client openssh-server qemu-guest-agent "$GRUBPKG" || {
  qupdate -o Acquire::Retries=3 -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 || {
    sed -i -e 's|archive\.ubuntu\.com|old-releases.ubuntu.com|g' \
           -e 's|security\.ubuntu\.com|old-releases.ubuntu.com|g' \
           /etc/apt/sources.list /etc/apt/sources.list.d/*.list 2>/dev/null || true
    qupdate -o Acquire::Retries=3 -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 -o Acquire::Check-Valid-Until=false || true
  }
  apt-get install -y --allow-downgrades --no-install-recommends openssh-client openssh-server qemu-guest-agent "$GRUBPKG" ||
  { apt-get -y --fix-broken install &&
    apt-get install -y --allow-downgrades --no-install-recommends openssh-client openssh-server qemu-guest-agent "$GRUBPKG"; }
} || { echo "__CASPER_INSTALL_FAIL__ apt"; exit 1; }
systemctl enable ssh.service ssh.socket NetworkManager qemu-guest-agent 2>/dev/null || true

if [ "$CHROOT_EFI" = 1 ]; then
  grub-install --target=x86_64-efi --efi-directory=/boot/efi \
    --removable --bootloader-id=ubuntu --no-nvram 2>&1 | tail -8 || true
  [ -f /boot/efi/EFI/BOOT/BOOTX64.EFI ] || { echo "__CASPER_INSTALL_FAIL__ nobootloader"; exit 1; }
  # grub-probe inside the bind-mounted chroot can mis-resolve which
  # device backs /boot/grub: the BOOTX64.EFI then embeds a prefix of
  # (hd0,gpt1)/boot/grub — the ESP itself, where no grub.cfg exists —
  # and every boot drops to the grub prompt with "file '/boot/' not
  # found" (seen live on kubuntu-24.04.5: prefix confirmed at the
  # interactive prompt while ls (hd0,gpt2)/ listed the rootfs fine).
  # Signed-shim chains look for grub.cfg in additional locations, none
  # of which grub-install populates either. Write uuid-search chainload
  # stubs at every location any member of the boot chain consults; each
  # re-roots onto the real rootfs and loads the genuine config, so boot
  # is deterministic whether the embedded prefix is right or wrong.
  mkdir -p /boot/efi/EFI/ubuntu /boot/efi/EFI/BOOT /boot/efi/boot/grub
  for stub in /boot/efi/EFI/ubuntu/grub.cfg /boot/efi/EFI/BOOT/grub.cfg /boot/efi/boot/grub/grub.cfg; do
    cat > "$stub" <<STUBEOF
search --no-floppy --fs-uuid --set=rootfs $ROOTUUID
set prefix=(\$rootfs)/boot/grub
configfile (\$rootfs)/boot/grub/grub.cfg
STUBEOF
  done
else
  # BIOS: grub-pc embeds core.img in the post-MBR gap and writes the
  # stage files under /boot/grub on the root filesystem. The chroot's
  # /dev is bind-mounted — $DISK is the detected root disk (vda under
  # virtio, sda otherwise); hardcoding vda installed the bootloader
  # nowhere on non-virtio guests and || true hid it.
  grub-install --target=i386-pc "$DISK" 2>&1 | tail -8 || \
    { echo "__CASPER_INSTALL_FAIL__ grubinstall"; exit 1; }
fi
# initrd.img-$KVER must exist BEFORE update-grub: 10_linux only emits
# an initrd line when the file is there, and without a linux entry at
# all grub boots whatever remains (memtest). -c (not -u): nothing was
# ever generated for this version.
KVER=$(ls /lib/modules 2>/dev/null | sort -V | tail -1)
[ -n "$KVER" ] || { echo "__CASPER_INSTALL_FAIL__ nokernel"; exit 1; }
# Remove any pre-existing initrd first — the squashfs can ship the
# LIVE image's ramdisk, and a silent update-initramfs failure would
# leave it passing the existence check below while still carrying
# casper/live-boot hooks that expect the medium (D24/D25 class).
rm -f "/boot/initrd.img-$KVER"
# -c's exit status matters: a failed mkinitramfs can still leave a
# truncated file behind, and the old tail/|| true pipeline hid that —
# the existence check then passed on a ramdisk that cannot boot.
if ! update-initramfs -c -k "$KVER" > /tmp/qp-ir.log 2>&1; then
  tail -5 /tmp/qp-ir.log
  rm -f "/boot/initrd.img-$KVER"
  echo "__CASPER_INSTALL_FAIL__ noinitrd"; exit 1
fi
tail -5 /tmp/qp-ir.log
[ -s "/boot/initrd.img-$KVER" ] || { echo "__CASPER_INSTALL_FAIL__ noinitrd"; exit 1; }
update-grub 2>&1 | tail -5 || grub-mkconfig -o /boot/grub/grub.cfg 2>&1 | tail -3 || true
[ -s /boot/grub/grub.cfg ] || { echo "__CASPER_INSTALL_FAIL__ nogrubcfg"; exit 1; }
grep -q 'vmlinuz' /boot/grub/grub.cfg || { echo "__CASPER_INSTALL_FAIL__ nolinuxentry"; exit 1; }
sync
CHROOT

echo "__CASPER_INSTALL_DONE__"
sync
umount /mnt/dst/dev/pts /mnt/dst/dev /mnt/dst/proc /mnt/dst/sys /mnt/dst/boot/efi /mnt/dst 2>/dev/null || true
`)
}
