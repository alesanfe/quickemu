package main

import (
	"fmt"
	"os"
	"strings"
)

// --- Arch Linux pacstrap script -------------------------------------

// renderArchInstall writes the script the serial console fetches and
// runs inside the live ISO. pacstrap rather than archinstall: no
// config schema to chase across releases. Boot firmware is detected
// at runtime — bootctl for EFI guests, grub+msdos for SeaBIOS. The
// trailing poweroff is the completion signal; a failure before it
// leaves the run to time out with the serial log as evidence.
func renderArchInstall(p *Profile, hash string, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	locale := p.Locale.Lang
	if locale == "" {
		locale = "en_US.UTF-8"
	}
	return `#!/bin/sh
set -ex
# Partition scheme follows the firmware: bootctl under OVMF needs a
# real GPT ESP (a bare ext4 disk boots nothing under EFI, and dos
# tables get "not on a GPT partition table" — nixos proved both live);
# SeaBIOS keeps a plain dos/ext4 disk for i386-pc grub. The
# partition/blkid probe races on fast KVM — mount retry until the
# fresh signatures are visible.
if [ -d /sys/firmware/efi ]; then
  printf 'label: gpt\n,512M,U\n,,L\n' | sfdisk /dev/vda
  mkfs.vfat -F32 /dev/vda1
  mkfs.ext4 -F /dev/vda2
  i=0; until mount /dev/vda2 /mnt; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
  mkdir -p /mnt/boot
  i=0; until mount /dev/vda1 /mnt/boot; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
else
  printf 'label: dos\n,,L,*\n' | sfdisk /dev/vda
  mkfs.ext4 -F /dev/vda1
  i=0; until mount /dev/vda1 /mnt; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
fi
# -K (keep-going) exists only in newer pacman — parabola's live ISO
# ships an older pacstrap that rejects it outright (real KVM:
# "pacstrap: invalid option -- 'K'"). Probe once, use when present.
KFLAG=
if pacstrap -K --version >/dev/null 2>&1; then KFLAG=-K; fi
pacstrap $KFLAG /mnt base linux linux-firmware openssh sudo dhcpcd grub
# qga rides separately — a repo without it (parabola fork skew) must
# not kill the base install; the enable below is already guarded.
pacstrap $KFLAG /mnt qemu-guest-agent 2>/dev/null || true
# pacstrap does not run openssh's keygen scriptlet reliably — without
# host keys sshd.service exits immediately (real KVM: wait-ssh saw
# connection resets, no banner ever).
arch-chroot /mnt ssh-keygen -A
genfstab -U /mnt >> /mnt/etc/fstab
# firmware-aware bootloader: bootctl on EFI, grub on SeaBIOS
if [ -d /sys/firmware/efi ]; then
  arch-chroot /mnt bootctl --path=/boot install
  printf 'default arch\ntimeout 3\n' > /mnt/boot/loader/loader.conf
else
  arch-chroot /mnt grub-install --target=i386-pc /dev/vda
  # Serial on the INSTALLED system: console=ttyS0 for the kernel AND
  # serial terminals for GRUB itself — real KVM showed the second
  # boot hang forever in GRUB's gfxterm video init on -display none
  # (black VGA, CPU spinning, zero serial output). Appended last so
  # the values win when grub-mkconfig sources the file.
  cat >> /mnt/etc/default/grub <<'GRUBEOF'
GRUB_CMDLINE_LINUX_DEFAULT="console=ttyS0"
GRUB_TERMINAL_INPUT="serial console"
GRUB_TERMINAL_OUTPUT="serial console"
GRUB_SERIAL_COMMAND="serial --unit=0 --speed=115200"
GRUB_PRELOAD_MODULES="serial"
GRUBEOF
  arch-chroot /mnt grub-mkconfig -o /boot/grub/grub.cfg
fi
echo ` + host + ` > /mnt/etc/hostname
ln -sf /usr/share/zoneinfo/` + tz + ` /mnt/etc/localtime
sed -i 's/^#\(` + locale + `\)/\1/' /mnt/etc/locale.gen
arch-chroot /mnt locale-gen
echo 'LANG=` + locale + `' > /mnt/etc/locale.conf
arch-chroot /mnt useradd -m -G wheel -s /bin/bash ` + user + `
arch-chroot /mnt usermod -p '` + hash + `' ` + user + `
mkdir -p /mnt/etc/sudoers.d /mnt/home/` + user + `/.ssh
echo '` + user + ` ALL=(ALL) NOPASSWD:ALL' > /mnt/etc/sudoers.d/` + user + `
chmod 440 /mnt/etc/sudoers.d/` + user + `
cat > /mnt/home/` + user + `/.ssh/authorized_keys <<'KEYS'
` + joinKeys(keys) + `KEYS
chmod 700 /mnt/home/` + user + `/.ssh
chmod 600 /mnt/home/` + user + `/.ssh/authorized_keys
arch-chroot /mnt chown -R ` + user + `:` + user + ` /home/` + user + `/.ssh
# preset-all materializes default wants (logind, gettys, sockets) —
# pacstrap does not run it, without it the installed boot can come up
# with almost nothing enabled.
arch-chroot /mnt systemctl preset-all
systemctl --root=/mnt enable sshd dhcpcd qemu-guest-agent || {
  mkdir -p /mnt/etc/systemd/system/multi-user.target.wants
  for s in sshd dhcpcd qemu-guest-agent; do
    ln -sf /usr/lib/systemd/system/$s.service /mnt/etc/systemd/system/multi-user.target.wants/$s.service
  done
}
# poweroff is the completion signal — make it unconditional: plain
# poweroff can be a no-op in the live env (systemd's "not booted with
# systemd"), and reboot -f is WRONG here — it restarts, not powers
# off. Each attempt is || true so set -e cannot skip the fallbacks;
# the perl reboot(2) syscall is the deterministic last resort
# (RB_POWER_OFF, proven on mageia's identical chroot problem).
sync; sleep 1
poweroff -f 2>/dev/null || true
sleep 2
echo o > /proc/sysrq-trigger 2>/dev/null || true
sleep 1
perl -e 'syscall(169,0xfee1dead,672274793,0x4321fedc,0)' 2>/dev/null || true
`
}

// joinKeys renders authorized_keys content for the heredoc.
func joinKeys(keys []string) string {
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(strings.TrimSpace(k) + "\n")
	}
	return b.String()
}

// --- Proxmox unattended (VE, PBS, PMG, PDM) ---------------------------

// renderProxmoxAnswer writes the answer.toml the proxmox installer
// fetches in auto-installer mode. The schema is the one
// proxmox-auto-install-assistant validate-answer enforces: [global]
// requires fqdn; keyboard/reboot-mode/first-boot.ordering take enum
// values that differ from the X11 keymap / shell-verb spellings a
// profile naturally carries ("us"→"en-us", "poweroff"→"power-off",
// "after-network"→"network-online"). Completion is the
// post-installation-webhook POST to /done; reboot-mode=power-off is
// the fallback for versions that honour it.
func renderProxmoxAnswer(p *Profile, hash string, keys []string, port int) string {
	kbd := proxmoxKeyboard(p.Locale.Keyboard)
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	// country steers the debian mirror pool — take it from the locale.
	country := "us"
	if parts := strings.SplitN(p.Locale.Lang, "_", 2); len(parts) == 2 {
		country = strings.ToLower(strings.SplitN(parts[1], ".", 2)[0])
	}
	// fqdn is required; a single-label hostname gets the .local
	// suffix, an already-qualified one passes through. Profiles
	// default the hostname, but a hand-built Profile may not.
	fqdn := p.Identity.Hostname
	if fqdn == "" {
		fqdn = "quickprovision"
	}
	if !strings.Contains(fqdn, ".") {
		fqdn += ".local"
	}
	var sb strings.Builder
	sb.WriteString("[global]\n")
	fmt.Fprintf(&sb, "fqdn = %q\n", fqdn)
	fmt.Fprintf(&sb, "keyboard = %q\ncountry = %q\ntimezone = %q\n", kbd, country, tz)
	sb.WriteString("mailto = \"root@localhost\"\n")
	fmt.Fprintf(&sb, "root-password-hashed = %q\n", hash)
	sb.WriteString("root-ssh-keys = [\n")
	for _, k := range keys {
		fmt.Fprintf(&sb, "  %q,\n", strings.TrimSpace(k))
	}
	sb.WriteString("]\n")
	sb.WriteString("reboot-mode = \"power-off\"\n")
	sb.WriteString("\n[network]\nsource = \"from-dhcp\"\n")
	sb.WriteString("\n[disk-setup]\nfilesystem = \"ext4\"\ndisk-list = [\"vda\"]\n")
	sb.WriteString("\n[first-boot]\n")
	// from-iso: prepare-iso embeds firstboot.sh into the media itself
	// (--on-first-boot), so the hook needs no HTTP fetch — the seed
	// server is already closed by the time the installed system
	// reaches its first boot (reconfigure runs before launch-installed).
	sb.WriteString("source = \"from-iso\"\nordering = \"network-online\"\n")
	sb.WriteString("\n[post-installation-webhook]\n")
	fmt.Fprintf(&sb, "url = \"http://10.0.2.2:%d/done\"\n", port)
	return sb.String()
}

// proxmoxKeyboard maps a profile keymap (X11/console spelling, e.g.
// "us", "de-latin1-nodeadkeys") onto the proxmox answer-file keyboard
// enum. Console-layout decorations ("-latin1", "-nodeadkeys") are
// peeled off the tail until an enum member remains; common aliases
// cover names outside the enum. Anything unmapped falls back to
// en-us — the installer rejects unknown variants outright, so a
// wrong guess must never reach the file.
func proxmoxKeyboard(kbd string) string {
	k := strings.ToLower(strings.TrimSpace(kbd))
	for k != "" {
		if proxmoxKeyboards[k] {
			return k
		}
		i := strings.LastIndexByte(k, '-')
		if i < 0 {
			break
		}
		k = k[:i]
	}
	switch k {
	case "us":
		return "en-us"
	case "gb", "uk":
		return "en-gb"
	case "br":
		return "pt-br"
	case "sv":
		return "se"
	case "ch":
		return "de-ch"
	case "ca":
		// Catalan: closest enum member is Spanish — fr-ca would be
		// Canadian French, a different layout entirely.
		return "es"
	}
	return "en-us"
}

// proxmoxKeyboards is the keyboard enum proxmox-auto-install-assistant
// validate-answer accepts (proxmox-installer-common ≥ 8.x).
var proxmoxKeyboards = map[string]bool{
	"de": true, "de-ch": true, "dk": true, "en-gb": true,
	"en-us": true, "es": true, "fi": true, "fr": true,
	"fr-be": true, "fr-ca": true, "fr-ch": true, "hu": true,
	"is": true, "it": true, "jp": true, "lt": true, "mk": true,
	"nl": true, "no": true, "pl": true, "pt": true,
	"pt-br": true, "se": true, "si": true, "tr": true,
}

// renderProxmoxFirstboot is the script fetched by the [first-boot]
// hook: root is the login, so it plants the run key (belt and braces
// with root-ssh-keys, which older answer-file versions may ignore),
// sets the hostname and makes sure sshd is up for wait-ssh.
func renderProxmoxFirstboot(p *Profile, keys []string) string {
	return `#!/bin/sh
mkdir -p /root/.ssh
cat > /root/.ssh/authorized_keys <<'KEYS'
` + joinKeys(keys) + `KEYS
chmod 700 /root/.ssh
chmod 600 /root/.ssh/authorized_keys
hostnamectl set-hostname '` + p.Identity.Hostname + `' 2>/dev/null || echo '` + p.Identity.Hostname + `' > /etc/hostname
systemctl enable --now ssh 2>/dev/null || systemctl enable --now sshd 2>/dev/null || true
`
}

// --- NixOS serial-driven nixos-install --------------------------------

// renderNixosConfig writes the target configuration.nix fetched into
// the installed system before nixos-install: declarative user, sudo,
// sshd and qemu-guest in one file — NixOS is the one distro where the
// answer file IS the whole system definition.
func renderNixosConfig(p *Profile, hash string, keys []string, efi bool) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	locale := p.Locale.Lang
	if locale == "" {
		locale = "en_US.UTF-8"
	}
	var sb strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&sb, "      %q\n", strings.TrimSpace(k))
	}
	// The installed system's bootloader must match the VM firmware —
	// a real OVMF lane installed grub to the MBR, powered off and the
	// disk was simply unbootable (firmware fell through to PXE).
	// UEFI gets systemd-boot on the ESP; SeaBIOS gets grub on the MBR.
	bootloader := `  boot.loader.grub.device = "/dev/vda";
  boot.loader.grub.extraConfig = ''
    serial --speed=115200 --unit=0 --word=8 --parity=no --stop=1
    terminal_input serial
    terminal_output serial
  '';
`
	if efi {
		bootloader = `  boot.loader.systemd-boot.enable = true;
  boot.loader.efi.canTouchEfiVariables = true;
`
	}
	return `{ config, pkgs, ... }:
{
  imports = [ ./hardware-configuration.nix ];
` + bootloader + `  # Serial console survives into the installed system — the same
  # headless-gfxterm hang arch hit applies to NixOS on
  # -display none, so console=ttyS0 rides the kernel cmdline.
  boot.kernelParams = [ "console=ttyS0" ];
  networking.hostName = "` + host + `";
  networking.networkmanager.enable = true;
  time.timeZone = "` + tz + `";
  i18n.defaultLocale = "` + locale + `";
  users.users.` + user + ` = {
    isNormalUser = true;
    extraGroups = [ "wheel" ];
    hashedPassword = "` + hash + `";
    openssh.authorizedKeys.keys = [
` + sb.String() + `    ];
  };
  security.sudo.wheelNeedsPassword = false;
  services.openssh.enable = true;
  services.qemuGuest.enable = true;
  system.stateVersion = "24.11";
}
`
}

// renderNixosInstall is the script typed-into the live ISO: partition,
// mount, generate the hardware config, pull the declarative
// configuration from the embedded server and nixos-install. The
// trailing poweroff is the completion signal. The layout always
// carries an ESP — OVMF can't boot a bare MBR and BIOS grub doesn't
// mind an unused FAT partition; the configuration variant is picked
// by /sys/firmware/efi at install time.
func renderNixosInstall(p *Profile, port int) string {
	return `#!/bin/sh
set -e
# Partition scheme follows the firmware: systemd-boot (EFI path)
# hard-requires a GPT ESP — "not on a GPT partition table" on dos —
# while the BIOS path keeps a plain dos/ext4 disk for i386-pc grub.
# The partition/blkid probe races on fast KVM — mount retry until the
# fresh signatures are visible (real KVM: nixos died mounting a
# stale-probed vda1 — "FAT-fs: bogus number of reserved sectors").
if [ -d /sys/firmware/efi ]; then
  C=configuration-efi.nix
  printf 'label: gpt\n,512M,U\n,,L\n' | sfdisk /dev/vda
  mkfs.vfat -F32 /dev/vda1
  mkfs.ext4 -F /dev/vda2
  i=0; until mount /dev/vda2 /mnt; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
  mkdir -p /mnt/boot
  i=0; until mount /dev/vda1 /mnt/boot; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
else
  C=configuration-bios.nix
  printf 'label: dos\n,,L,*\n' | sfdisk /dev/vda
  mkfs.ext4 -F /dev/vda1
  i=0; until mount /dev/vda1 /mnt; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
fi
nixos-generate-config --root /mnt
curl -sf -o /mnt/etc/nixos/configuration.nix http://10.0.2.2:` + itoa(port) + `/$C
nixos-install --no-root-passwd --no-channel-copy
poweroff
`
}

// itoa avoids importing strconv for the two spots that need it.
func itoa(n int) string { return fmt.Sprintf("%d", n) }

// --- OpenBSD install.conf ------------------------------------------

// renderOpenBSDConf writes the response file OpenBSD's autoinstall
// fetches over HTTP. Answers key on the installer's question text —
// the documented autoinstall(8) format. Keys land via the "Public
// ssh key" answers; root password is left locked (bcrypt $2b$ hashes
// aren't what we generate, and sshd only takes keys for root anyway).
func renderOpenBSDConf(p *Profile, keys []string, keysPort int) string {
	user := p.Identity.Username
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "System hostname = %s\n", p.Identity.Hostname)
	sb.WriteString("Which network interface = vio0\n")
	sb.WriteString("IPv4 address for vio0 = dhcp\n")
	fmt.Fprintf(&sb, "Password for root = %s\n", strings.Repeat("*", 13))
	// Keep the serial console on the installed system — without it the
	// second boot goes silent on -display none and wait-ssh has no
	// console fallback. The question is asked BEFORE "Setup a user" in
	// install.sub, so the answer must sit here in the answer stream.
	sb.WriteString("Change the default console to com0 = yes\n")
	fmt.Fprintf(&sb, "Setup a user = %s\n", user)
	fmt.Fprintf(&sb, "Password for user %s = %s\n", user, strings.Repeat("*", 13))
	// The installer takes the first matching answer only — one line
	// can't list several keys, so the user's key answer is the URL of
	// the combined authorized_keys the prepare step serves (run key +
	// every profile key). Root stays a literal line: the run SSHes in
	// as root and a URL fetch failure would lose the whole channel.
	fmt.Fprintf(&sb, "Public ssh key for user %s = http://10.0.2.2:%d/authorized_keys\n",
		user, keysPort)
	fmt.Fprintf(&sb, "Public ssh key for root = %s\n", strings.TrimSpace(keys[0]))
	// OpenBSD ≥8.0 asks this and defaults to "no" — without an answer
	// the installed sshd_config hardcodes PermitRootLogin no and the
	// run's root SSH (the only escalation-free path, since no
	// /etc/doas.conf exists either) is refused at auth time.
	sb.WriteString("Allow root ssh login = prohibit-password\n")
	fmt.Fprintf(&sb, "What timezone = %s\n", tz)
	sb.WriteString("Which disk is the root disk = sd0\n")
	sb.WriteString("Use (W)hole disk or (E)dit the MBR = whole\n")
	sb.WriteString("Use (A)uto layout, (E)dit auto layout, or create (C)ustom layout = a\n")
	sb.WriteString("Location of sets = cd0\n")
	sb.WriteString("Set name(s) = -game*\n")
	sb.WriteString("Directory does not exist. Continue anyway = yes\n")
	sb.WriteString("Continue without verification = yes\n")
	return sb.String()
}

// --- FreeBSD Live-CD install script ----------------------------------

// renderFreeBSDInstall writes the script run inside the Live CD:
// gpart partition (BIOS/UEFI detected via machdep.bootmethod), the
// ISO's own dist tarballs extracted to /mnt, rc.conf for sshd+dhcp,
// pw for the run user, and pkg-installed sudo so provision works.
func renderFreeBSDInstall(p *Profile, hash string, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	return `#!/bin/sh
set -e
trap '[ $? -eq 0 ] || { echo INSTALL-FAILED; poweroff; }' EXIT
DISK=vtbd0
dhclient vtnet0 2>/dev/null || true
gpart destroy -F $DISK 2>/dev/null || true
gpart create -s gpt $DISK
if [ "$(sysctl -n machdep.bootmethod)" = "UEFI" ]; then
  gpart add -t efi -s 260m -l efisys $DISK
  gpart add -t freebsd-ufs -l rootfs $DISK
  newfs_msdos -F 32 -c 1 /dev/${DISK}p1
  newfs -U /dev/${DISK}p2
  mount /dev/${DISK}p2 /mnt
  mkdir -p /mnt/boot/efi
  mount -t msdosfs /dev/${DISK}p1 /mnt/boot/efi
  mkdir -p /mnt/boot/efi/efi/boot
  cp /boot/loader.efi /mnt/boot/efi/efi/boot/bootx64.efi
  ROOT=/dev/${DISK}p2
  EFIFS="/dev/${DISK}p1 /boot/efi msdosfs rw 2 2"
else
  gpart add -t freebsd-boot -s 512k -l gptboot $DISK
  gpart add -t freebsd-ufs -l rootfs $DISK
  gpart bootcode -b /boot/pmbr -p /boot/gptboot -i 1 $DISK
  newfs -U /dev/${DISK}p2
  mount /dev/${DISK}p2 /mnt
  ROOT=/dev/${DISK}p2
  EFIFS=""
fi
# FreeBSD 15 dropped the txz dist sets — the base system ships as
# packages in the media's offline repo (pkgbase). INSTALL_AS_USER
# keeps pkg from chrooting into the half-populated target to run
# package scripts.
env ASSUME_ALWAYS_YES=yes pkg -r /mnt \
  -o REPOS_DIR=/usr/freebsd-packages/repos \
  -o INSTALL_AS_USER=true \
  install -y -g 'FreeBSD-*'
echo "$ROOT / ufs rw 1 1" > /mnt/etc/fstab
[ -n "$EFIFS" ] && echo "$EFIFS" >> /mnt/etc/fstab
echo 'hostname="` + host + `"' >> /mnt/etc/rc.conf
echo 'sshd_enable="YES"' >> /mnt/etc/rc.conf
echo 'ifconfig_DEFAULT="DHCP"' >> /mnt/etc/rc.conf
echo 'qemu_guest_agent_enable="YES"' >> /mnt/etc/rc.conf
echo 'ntpd_enable="YES"' >> /mnt/etc/rc.conf
echo 'ntpd_sync_on_start="YES"' >> /mnt/etc/rc.conf
echo 'pf_enable="YES"' >> /mnt/etc/rc.conf
# sudo warns on every call when the hostname cannot resolve — the
# stock hosts file only carries localhost aliases.
echo '127.0.0.1 ` + host + ` ` + host + `.local' >> /mnt/etc/hosts
# Active-but-permissive pf: fw-stack checks only prove the firewall
# service is up; a deny-by-default ruleset would lock out provision.
echo 'pass' > /mnt/etc/pf.conf
chmod 644 /mnt/etc/pf.conf
# Serial console survives into the installed system — without it the
# second boot goes silent on -display none (hbsd does the same below).
echo 'console="comconsole"' > /mnt/boot/loader.conf
ln -sf /usr/share/zoneinfo/` + p.Locale.Timezone + ` /mnt/etc/localtime
pw -R /mnt useradd -n ` + user + ` -m -s /bin/sh -G wheel
echo '` + hash + `' | pw -R /mnt usermod -n ` + user + ` -H 0
mkdir -p /mnt/home/` + user + `/.ssh
cat > /mnt/home/` + user + `/.ssh/authorized_keys <<'KEYS'
` + joinKeys(keys) + `KEYS
chmod 700 /mnt/home/` + user + `/.ssh
chmod 600 /mnt/home/` + user + `/.ssh/authorized_keys
pw -R /mnt groupmod wheel -m ` + user + `
# pw has no chown — resolve the name inside the target via chroot.
chroot /mnt chown -R ` + user + ` /home/` + user + `/.ssh
# Bootstrap the real pkgng — the offline pkgbase repo only ships
# FreeBSD-pkg-bootstrap (the shim), so every pm-* probe would hit the
# interactive "not yet installed" prompt. pkg -r /mnt chroots into
# the target, which has no devfs — openssl/pkg die silently. Mount
# devfs and chroot instead (resolv.conf gives the chroot working DNS;
# errors stay visible in the serial log on purpose).
cp /etc/resolv.conf /mnt/etc/resolv.conf 2>/dev/null || true
mkdir -p /mnt/dev
mount -t devfs devfs /mnt/dev
chroot /mnt env ASSUME_ALWAYS_YES=yes pkg bootstrap -f
chroot /mnt env ASSUME_ALWAYS_YES=yes pkg install -y sudo qemu-guest-agent
mkdir -p /mnt/usr/local/etc/sudoers.d
echo '` + user + ` ALL=(ALL) NOPASSWD: ALL' > /mnt/usr/local/etc/sudoers.d/` + user + `
chmod 440 /mnt/usr/local/etc/sudoers.d/` + user + `
poweroff
`
}

// --- HardenedBSD dist-set install script ------------------------------

// renderHardenedBSDInstall writes the script run inside the ISO's
// single-user shell. bsdinstall's scriptedpart segfaults on HBSD 14
// after creating the partitions, so the script does the equivalent by
// hand: GPT layout (EFI+UFS for UEFI, gptboot+UFS for BIOS), dist-set
// extraction from /usr/freebsd-dist, the ESP loader copy bootconfig
// would do, and the rc.conf/fstab/ssh config. Extraction happens
// before the ESP is mounted so tar never writes into FAT. Root login
// carries keys AND the profile user gets a wheel account — there is
// no sudo in base and no offline pkg repo to pull it from, so wheel
// su(1) is the privilege path.
func renderHardenedBSDInstall(p *Profile, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	return `#!/bin/sh
set -e
trap '[ $? -eq 0 ] || { echo __HBSD_INSTALL_FAIL__; sync; poweroff; }' EXIT
DISK=vtbd0
gpart destroy -F $DISK 2>/dev/null || true
gpart create -s gpt $DISK
if [ "$(sysctl -n machdep.bootmethod)" = "UEFI" ]; then
  gpart add -t efi -s 260m -l efisys $DISK
  gpart add -t freebsd-ufs -l rootfs $DISK
  newfs_msdos -F 32 -c 1 /dev/${DISK}p1
  newfs -U /dev/${DISK}p2
  mount /dev/${DISK}p2 /mnt
  ROOT=/dev/${DISK}p2
  EFIFS="/dev/${DISK}p1 /boot/efi msdosfs rw 2 2"
else
  gpart add -t freebsd-boot -s 512k -l gptboot $DISK
  gpart add -t freebsd-ufs -l rootfs $DISK
  gpart bootcode -b /boot/pmbr -p /boot/gptboot -i 1 $DISK
  newfs -U /dev/${DISK}p2
  mount /dev/${DISK}p2 /mnt
  ROOT=/dev/${DISK}p2
  EFIFS=""
fi
# dist sets straight off the ISO — kernel.txz brings kernel+modules,
# base.txz the userland incl. /boot/loader.efi and rc.d/sshd.
tar -xf /usr/freebsd-dist/base.txz -C /mnt
tar -xf /usr/freebsd-dist/kernel.txz -C /mnt
if [ -n "$EFIFS" ]; then
  mount -t msdosfs /dev/${DISK}p1 /mnt/boot/efi
  # mkdir must run ON the mounted FAT — doing it before the mount
  # leaves the dirs hidden under the filesystem.
  mkdir -p /mnt/boot/efi/efi/boot
  # removable-media path is the only entry OVMF will find
  cp /mnt/boot/loader.efi /mnt/boot/efi/efi/boot/bootx64.efi
fi
echo "$ROOT / ufs rw 1 1" > /mnt/etc/fstab
echo "devfs /dev devfs rw 0 0" >> /mnt/etc/fstab
[ -n "$EFIFS" ] && echo "$EFIFS" >> /mnt/etc/fstab
echo 'hostname="` + host + `"' >> /mnt/etc/rc.conf
echo 'sshd_enable="YES"' >> /mnt/etc/rc.conf
echo 'ifconfig_vtnet0="DHCP"' >> /mnt/etc/rc.conf
echo 'ifconfig_DEFAULT="DHCP"' >> /mnt/etc/rc.conf
echo 'PermitRootLogin prohibit-password' >> /mnt/etc/ssh/sshd_config
ln -sf /usr/share/zoneinfo/` + tz + ` /mnt/etc/localtime
mkdir -p /mnt/root/.ssh
cat > /mnt/root/.ssh/authorized_keys <<'KEYS'
` + joinKeys(keys) + `KEYS
chmod 700 /mnt/root/.ssh
chmod 600 /mnt/root/.ssh/authorized_keys
# Profile user too — root ssh works either way, but a provisioned VM
# should expose the requested account. wheel membership gives su(1);
# there is no sudo in base and no offline pkg repo to pull it from.
pw -R /mnt useradd -n ` + user + ` -m -s /bin/sh -G wheel
mkdir -p /mnt/home/` + user + `/.ssh
cat > /mnt/home/` + user + `/.ssh/authorized_keys <<'KEYS'
` + joinKeys(keys) + `KEYS
chmod 700 /mnt/home/` + user + `/.ssh
chmod 600 /mnt/home/` + user + `/.ssh/authorized_keys
chroot /mnt chown -R ` + user + `:` + user + ` /home/` + user + `/.ssh
# serial console survives into the installed system — invaluable when
# a headless boot misbehaves and free for SSH-only operation.
echo 'console="comconsole"' > /mnt/boot/loader.conf
sync
echo __HBSD_INSTALL_DONE__
poweroff
`
}

// --- Void Linux xbps install script -----------------------------------

// renderVoidInstall writes the script run inside the live ISO:
// partition + xbps-install -r /mnt base-system straight off the void
// mirror (musl editions use the musl repo dir), then xchroot for the
// user/grub bits.
func renderVoidInstall(p *Profile, hash string, keys []string, musl bool) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	repo := "https://repo-default.voidlinux.org/current"
	if musl {
		repo += "/musl"
	}
	// Desktop editions pull the graphical stack in the same target
	// transaction — the matrix's void-xfce case can never pass the
	// desktopChecks otherwise: the base-system-only install left
	// session-up/de-apps failing structurally (evidence-verified on
	// the first end-to-end void run). Package names verified against
	// the live x86_64-repodata index: xfce4/xorg-minimal/lightdm/
	// mesa-dri/spice-vdagent/dejavu-fonts-ttf all exist; font-dejavu
	// and xf86-video-virtio do NOT (modesetting covers virtio-gpu).
	desktop := ""
	svcs := "sshd dhcpcd"
	if strings.Contains(p.System.Edition, "xfce") {
		desktop = " xfce4 xorg-minimal xorg-fonts lightdm lightdm-gtk-greeter" +
			" mesa-dri xdg-user-dirs pipewire wireplumber alsa-utils" +
			" spice-vdagent dejavu-fonts-ttf dbus elogind xf86-video-qxl"
		svcs += " dbus elogind lightdm"
	}
	return `#!/bin/sh
set -e
REPO=` + repo + `
# EF fat32 + ext4 on dos — OVMF boots only the ESP; BIOS grub ignores
# the FAT partition. A single ext4 disk is unbootable under EFI.
printf 'label: dos\n,512M,EF,*\n,,L\n' | sfdisk /dev/vda
mkfs.vfat -F32 /dev/vda1
mkfs.ext4 -F /dev/vda2
# The partition/blkid probe races on fast KVM — mount retry until the
# fresh ext4 signature is visible (real KVM: nixos died mounting a
# stale-probed vda1 — "FAT-fs: bogus number of reserved sectors").
i=0; until mount /dev/vda2 /mnt; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
mkdir -p /mnt/boot
i=0; until mount /dev/vda1 /mnt/boot; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
mkdir -p /mnt/var/db/xbps/keys
cp -a /var/db/xbps/keys/* /mnt/var/db/xbps/keys/
xbps-install -Sy -R $REPO -r /mnt base-system openssh sudo dhcpcd grub grub-x86_64-efi qemu-ga` + desktop + `
for d in dev proc sys run; do mount --rbind /$d /mnt/$d; done
cp /etc/resolv.conf /mnt/etc/ 2>/dev/null || true
echo 'nameserver ` + hostUpstreamDNS() + `' > /mnt/etc/resolv.conf
mkdir -p /mnt/etc/dhcp /mnt/etc/systemd/resolved.conf.d 2>/dev/null || true
printf 'supersede domain-name-servers ` + hostUpstreamDNS() + `;\n' > /mnt/etc/dhcp/dhclient.conf 2>/dev/null || true
printf '[Resolve]\nDNS=` + hostUpstreamDNS() + `\n' > /mnt/etc/systemd/resolved.conf.d/qp-dns.conf 2>/dev/null || true
chroot /mnt xbps-reconfigure -fa
# glibc's package intentionally ships no /etc/ld.so.cache and xbps has
# no general ldconfig trigger — minimal (non-python) installs otherwise
# keep an empty cache even though every dynamic binary is healthy.
chroot /mnt ldconfig 2>/dev/null || true
# Current void-runit prefers /etc/hostname; older releases read the
# lowercase rc.conf key. Write both so the name survives the post-install
# reboot instead of reverting to the live image's void-live default.
echo 'hostname=` + host + `' >> /mnt/etc/rc.conf
echo '` + host + `' > /mnt/etc/hostname
# The hostname must resolve locally — sudo/cron/mail warn loudly
# otherwise and net-selfname has nothing to find: void's base
# /etc/hosts carries only localhost.
printf '127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost\n127.0.1.1\t` + host + `\n' > /mnt/etc/hosts
# fstab must carry the ESP or it never mounts in the running system:
# kernel+initramfs install into /boot while it IS the mounted ESP, so
# an unmounted /boot leaves xbps-pkgdb reporting them missing forever
# (probe-verified live: pkgdb rc=1 unmounted, rc=0 once mounted).
# UUID= form, not /dev/vdaN — the fstab-uuid envcheck rejects bare
# device paths (v9 probe: the only fail left standing).
printf 'UUID=%s\t/\text4\tdefaults\t0 1\nUUID=%s\t/boot\tvfat\tdefaults\t0 2\n' \
  "$(blkid -s UUID -o value /dev/vda2)" "$(blkid -s UUID -o value /dev/vda1)" >> /mnt/etc/fstab
ln -sf /usr/share/zoneinfo/` + tz + ` /mnt/etc/localtime
chroot /mnt useradd -m -G wheel -s /bin/bash ` + user + `
chroot /mnt usermod -p '` + hash + `' ` + user + `
mkdir -p /mnt/etc/sudoers.d /mnt/home/` + user + `/.ssh
echo '` + user + ` ALL=(ALL) NOPASSWD:ALL' > /mnt/etc/sudoers.d/` + user + `
chmod 440 /mnt/etc/sudoers.d/` + user + `
cat > /mnt/home/` + user + `/.ssh/authorized_keys <<'KEYS'
` + joinKeys(keys) + `KEYS
chmod 700 /mnt/home/` + user + `/.ssh
chmod 600 /mnt/home/` + user + `/.ssh/authorized_keys
chroot /mnt chown -R ` + user + `:` + user + ` /home/` + user + `/.ssh
for s in ` + svcs + `; do ln -sf /etc/sv/$s /mnt/etc/runit/runsvdir/default/ 2>/dev/null; done
# void names the runit service qemu-ga on some releases,
# qemu-guest-agent on others — link whichever shipped.
for s in qemu-ga qemu-guest-agent spice-vdagentd spice-vdagent; do
  [ -d /mnt/etc/sv/$s ] && ln -sf /etc/sv/$s /mnt/etc/runit/runsvdir/default/
done
# Firmware-aware bootloader — the chroot's grub package ships both
# targets; a bare i386-pc install under OVMF left nixos unbootable.
if [ -d /sys/firmware/efi ]; then
  chroot /mnt grub-install --target=x86_64-efi --efi-directory=/boot --bootloader-id=void --removable
else
  chroot /mnt grub-install --target=i386-pc /dev/vda
fi
# serial terminals + console=ttyS0 for the installed system — see
# renderArchInstall: gfxterm video init hangs on headless displays.
cat >> /mnt/etc/default/grub <<'GRUBEOF'
GRUB_CMDLINE_LINUX_DEFAULT="console=ttyS0"
GRUB_TERMINAL_INPUT="serial console"
GRUB_TERMINAL_OUTPUT="serial console"
GRUB_SERIAL_COMMAND="serial --unit=0 --speed=115200"
GRUB_PRELOAD_MODULES="serial"
GRUBEOF
chroot /mnt grub-mkconfig -o /boot/grub/grub.cfg
poweroff
`
}

// --- Gentoo stage3 install script -------------------------------------

// renderGentooInstall writes the manual-install script: partition,
// stage3 tarball fetch from the distfiles mirror, chroot with binary
// kernel + grub. emerge --getbinpkg keeps it minutes not hours.
func renderGentooInstall(p *Profile, hash string, keys []string, stage3URL string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	locale := p.Locale.Lang
	if locale == "" {
		locale = "en_US.UTF-8"
	}
	return `#!/bin/sh
set -e
STAGE3=` + stage3URL + `
# EF fat32 + ext4 — OVMF only boots the ESP (nixos's bare-ext4 disk
# was unbootable); BIOS grub ignores the FAT partition.
printf 'label: dos\n,512M,EF,*\n,,L\n' | sfdisk /dev/vda
mkfs.vfat -F32 /dev/vda1
mkfs.ext4 -F /dev/vda2
# The partition/blkid probe races on fast KVM — mount retry until the
# fresh ext4 signature is visible (real KVM: nixos died mounting a
# stale-probed vda1 — "FAT-fs: bogus number of reserved sectors").
i=0; until mount /dev/vda2 /mnt; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
mkdir -p /mnt/boot
i=0; until mount /dev/vda1 /mnt/boot; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
cd /mnt
curl -fLO $STAGE3
tar xpf stage3-*.tar.xz --xattrs-include='*.*' --numeric-owner
rm stage3-*.tar.xz
for d in proc sys dev run; do mount --rbind /$d /mnt/$d; done
cp /etc/resolv.conf /mnt/etc/ 2>/dev/null || true
echo 'nameserver ` + hostUpstreamDNS() + `' > /mnt/etc/resolv.conf
mkdir -p /mnt/etc/dhcp /mnt/etc/systemd/resolved.conf.d 2>/dev/null || true
printf 'supersede domain-name-servers ` + hostUpstreamDNS() + `;\n' > /mnt/etc/dhcp/dhclient.conf 2>/dev/null || true
printf '[Resolve]\nDNS=` + hostUpstreamDNS() + `\n' > /mnt/etc/systemd/resolved.conf.d/qp-dns.conf 2>/dev/null || true
cat > /mnt/root/setup.sh <<'CHROOT'
set -e
emerge-webrsync -q || true
if [ -d /sys/firmware/efi ]; then
  echo 'GRUB_PLATFORMS="efi-64"' >> /etc/portage/make.conf
else
  echo 'GRUB_PLATFORMS="pc"' >> /etc/portage/make.conf
fi
echo 'USE="getbinpkg"' >> /etc/portage/make.conf
# autounmask: portage pauses for keyword/use changes interactively —
# write them and continue instead (seen on the real gento run:
# installkernel-70-r1 wanted a dracut unmask and emerge dropped to
# the live prompt, hanging wait-poweroff forever).
emerge --getbinpkg -q --autounmask-write --autounmask-continue \
  sys-kernel/gentoo-kernel-bin sys-boot/grub net-misc/openssh \
  app-admin/sudo net-misc/dhcpcd app-emulation/qemu-guest-agent || \
  { echo INSTALL-FAILED; poweroff; }
useradd -m -G wheel -s /bin/bash ` + user + `
usermod -p '` + hash + `' ` + user + `
mkdir -p /etc/sudoers.d /home/` + user + `/.ssh
echo '` + user + ` ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/` + user + `
chmod 440 /etc/sudoers.d/` + user + `
cat > /home/` + user + `/.ssh/authorized_keys <<'KEYS'
` + joinKeys(keys) + `KEYS
chmod 700 /home/` + user + `/.ssh
chmod 600 /home/` + user + `/.ssh/authorized_keys
chown -R ` + user + `:` + user + ` /home/` + user + `/.ssh
# Host keys are not generated by emerge — sshd exits at boot without
# them. console=ttyS0 + serial terminals keep the second boot
# diagnosable on serial (and avoid the gfxterm headless hang).
ssh-keygen -A
cat >> /etc/default/grub <<'GRUBEOF'
GRUB_CMDLINE_LINUX_DEFAULT="console=ttyS0"
GRUB_TERMINAL_INPUT="serial console"
GRUB_TERMINAL_OUTPUT="serial console"
GRUB_SERIAL_COMMAND="serial --unit=0 --speed=115200"
GRUB_PRELOAD_MODULES="serial"
GRUBEOF
if [ -d /sys/firmware/efi ]; then
  grub-install --target=x86_64-efi --efi-directory=/boot --removable
else
  grub-install --target=i386-pc /dev/vda
fi
grub-mkconfig -o /boot/grub/grub.cfg
systemctl enable sshd dhcpcd qemu-guest-agent
CHROOT
chroot /mnt /bin/bash /root/setup.sh
echo '` + host + `' > /mnt/etc/hostname
ln -sf ../usr/share/zoneinfo/` + tz + ` /mnt/etc/localtime
echo 'LANG=` + locale + `' > /mnt/etc/env.d/02locale
echo '/dev/vda1 / ext4 defaults 0 1' > /mnt/etc/fstab
poweroff
`
}

// --- Flatcar: ignition + install script -------------------------------
// --- Slackware install script -----------------------------------------

// renderSlackwareInstall writes the typed-in script for the install
// media's root shell: partition, installpkg every series from the CD
// (full install — Slackware's own recommendation), then lilo/elilo,
// fstab, HOSTNAME, DHCP, sshd and the run user — none of the dialog
// tools (setup, liloconfig, netconfig) are needed when the config
// files are written directly.
func renderSlackwareInstall(p *Profile, hash string, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	return `#!/bin/sh
set -e
# Completion is the serial marker, not the poweroff: trap guarantees
# the guest dies on ANY exit (a hung install would otherwise sit at
# the root prompt until the run timeout), while __SLACKWARE_SETUP_DONE__
# is echoed only after every step below succeeded — same contract as
# alpine's __ALPINE_SETUP_DONE__.
trap 'poweroff' EXIT
mkdir -p /cdrom /mnt
mount /dev/sr0 /cdrom
SERIES=slackware64
[ -d /cdrom/slackware ] && SERIES=slackware
[ -d /cdrom/slackware64 ] && SERIES=slackware64
printf 'label: dos\n, , L, *\n' | sfdisk /dev/vda
mkfs.ext4 -F /dev/vda1
# The partition/blkid probe races on fast KVM — mount retry until the
# fresh ext4 signature is visible (real KVM: nixos died mounting a
# stale-probed vda1 — "FAT-fs: bogus number of reserved sectors").
i=0; until mount /dev/vda1 /mnt; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
# The chroot'ed tools need the live pseudo-filesystems: without the
# /dev bind, lilo died with "Fatal: raid_setup: stat(/dev/vda)"
# on the real KVM run — found only after a full installpkg pass.
mkdir -p /mnt/dev /mnt/proc /mnt/sys
mount --bind /dev /mnt/dev
mount --bind /proc /mnt/proc
mount --bind /sys /mnt/sys
for d in /cdrom/$SERIES/*/; do
  installpkg --root /mnt --terse "$d"*.t?z
done
mkdir -p /mnt/etc
echo '/dev/vda1 / ext4 defaults 1 1' > /mnt/etc/fstab
echo '` + host + `' > /mnt/etc/HOSTNAME
# DHCP on the virtio nic via rc.inet1.
sed -i 's/^USE_DHCP\[0\]=""/USE_DHCP[0]="yes"/' /mnt/etc/rc.d/rc.inet1.conf
chmod +x /mnt/etc/rc.d/rc.sshd
mkdir -p /mnt/etc/sudoers.d /mnt/home/` + user + `/.ssh
useradd --root /mnt -m -g users -G wheel -s /bin/bash ` + user + ` || \
  chroot /mnt useradd -m -g users -G wheel -s /bin/bash ` + user + `
echo '` + user + `:` + hash + `' | chpasswd --root /mnt -e || \
  chroot /mnt sh -c 'echo "` + user + `:` + hash + `" | chpasswd -e'
echo '` + user + ` ALL=(ALL) NOPASSWD: ALL' > /mnt/etc/sudoers.d/` + user + `
chmod 440 /mnt/etc/sudoers.d/` + user + `
cat > /mnt/home/` + user + `/.ssh/authorized_keys <<'KEYS'
` + joinKeys(keys) + `KEYS
chmod 700 /mnt/home/` + user + `/.ssh
chmod 600 /mnt/home/` + user + `/.ssh/authorized_keys
chroot /mnt chown -R ` + user + `:users /home/` + user + `/.ssh
if [ -d /sys/firmware/efi ]; then
  mkdir -p /mnt/boot/efi/EFI/Slackware
  cp /mnt/boot/vmlinuz-huge-* /mnt/boot/efi/EFI/Slackware/vmlinuz 2>/dev/null || \
    cp /mnt/boot/vmlinuz /mnt/boot/efi/EFI/Slackware/
  cat > /mnt/boot/efi/EFI/Slackware/elilo.conf <<'ELILO'
image=vmlinuz
label=slackware
root=/dev/vda1
read-only
ELILO
else
  # LILO cannot drive virtio-blk — the real KVM run died with
  # "Fatal: Linux experimental device 0xfd00 needs to be defined"
  # and left the disk unbootable. GRUB2 ships in the 'ap' series
  # and handles virtio disks under BIOS boot; console=ttyS0 keeps
  # the second boot diagnosable on the captured serial log.
  sed -i 's/^GRUB_CMDLINE_LINUX_DEFAULT=""/GRUB_CMDLINE_LINUX_DEFAULT="console=ttyS0"/' \
    /mnt/etc/default/grub
  chroot /mnt grub-install --target=i386-pc /dev/vda
  chroot /mnt grub-mkconfig -o /boot/grub/grub.cfg
fi
echo __SLACKWARE_SETUP_DONE__
sync
sleep 2
poweroff
`
}

// --- Artix basestrap script -------------------------------------------

// renderArtixInstall mirrors the arch script with artix's basestrap:
// openrc stack (ISOs ship per-init editions but the base repos carry
// all init pkgs), fstabgen, artix-chroot for user/grub/rc-update.
func renderArtixInstall(p *Profile, hash string, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	locale := p.Locale.Lang
	if locale == "" {
		locale = "en_US.UTF-8"
	}
	return `#!/bin/sh
set -ex
# Runs as PID1-child sh under init=/bin/sh: env -i leaves no PATH,
# openrc never ran (no mounts, no dhcp), and any early exit returns
# to the PID1 prompt — trace FAILED so the driver aborts instead of
# waiting out the timeout on a dead install.
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
trap 'echo QP-ARTIX-FAILED rc=$?' EXIT
[ "$(id -u)" = 0 ] || { echo 'install needs root'; exit 1; }
mount -t proc proc /proc 2>/dev/null || true
mount -t sysfs sys /sys 2>/dev/null || true
mount -t devtmpfs dev /dev 2>/dev/null || true
mount -t tmpfs tmp /run 2>/dev/null || true
# devtmpfs mounts share one backing fs but ship WITHOUT pts/shm
# dirs — basestrap's chroot_setup mounts a fresh devtmpfs at
# $mnt/dev then needs pts+shm inside it; create them once here and
# every later devtmpfs mount exposes them.
mkdir -p /dev/pts /dev/shm
# slirp user-net is deterministic: guest .15, host .2, dns .3 —
# no dhcpcd exists to bring the link up in this boot mode.
# Interface names are not enumerable ahead of time — QEMU presents
# ens10/enp0s10 on some profiles and a fixed eth0/ens3 list strands
# the link DOWN. First non-lo iface that accepts ip link set up.
for qpif in $(ls /sys/class/net | grep -v '^lo$'); do
	ip link set "$qpif" up 2>/dev/null && break
done
ip addr add 10.0.2.15/24 dev "$qpif" 2>/dev/null || true
ip route add default via 10.0.2.2 dev "$qpif" 2>/dev/null || true
rm -f /etc/resolv.conf; echo 'nameserver ` + hostUpstreamDNS() + `' > /etc/resolv.conf || true
# EF fat32 + ext4 — the efi grub-install below needs a real ESP;
# a bare ext4 disk is unbootable under OVMF (nixos, real KVM).
printf 'label: dos\n,512M,EF,*\n,,L\n' | sfdisk /dev/vda
mkfs.vfat -F32 /dev/vda1
mkfs.ext4 -F /dev/vda2
# The partition/blkid probe races on fast KVM — mount retry until the
# fresh ext4 signature is visible (real KVM: nixos died mounting a
# stale-probed vda1 — "FAT-fs: bogus number of reserved sectors").
i=0; until mount /dev/vda2 /mnt; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
mkdir -p /mnt/boot
i=0; until mount /dev/vda1 /mnt/boot; do i=$((i+1)); [ "$i" -ge 6 ] && exit 1; sleep 2; done
# The other api-fs mountpoints live on the fresh ext4 itself —
# same "dir must pre-exist" rule, but there is no shared fs to
# seed them from, so create them on the target directly.
mkdir -p /mnt/dev /mnt/proc /mnt/sys /mnt/run /mnt/tmp
pacman-key --init 2>/dev/null || true
pacman-key --populate artix 2>/dev/null || true
yes "" | basestrap /mnt base base-devel openrc elogind-openrc linux linux-firmware \
  openssh openssh-openrc dhcpcd dhcpcd-openrc sudo grub os-prober \
  qemu-guest-agent qemu-guest-agent-openrc 2>/dev/null || \
yes "" | basestrap /mnt base base-devel openrc elogind-openrc linux linux-firmware \
  openssh openssh-openrc dhcpcd dhcpcd-openrc sudo grub os-prober qemu-guest-agent
# basestrap skips openssh's host-key generation — sshd dies at boot
# without them (same real-KVM failure as arch-pacstrap).
artix-chroot /mnt ssh-keygen -A
fstabgen -U /mnt >> /mnt/etc/fstab
echo '` + host + `' > /mnt/etc/hostname
sed -i 's/^#\(` + locale + `\)/\1/' /mnt/etc/locale.gen
artix-chroot /mnt locale-gen
echo 'LANG=` + locale + `' > /mnt/etc/locale.conf
artix-chroot /mnt useradd -m -G wheel -s /bin/bash ` + user + `
artix-chroot /mnt usermod -p '` + hash + `' ` + user + `
mkdir -p /mnt/etc/sudoers.d /mnt/home/` + user + `/.ssh
echo '` + user + ` ALL=(ALL) NOPASSWD:ALL' > /mnt/etc/sudoers.d/` + user + `
chmod 440 /mnt/etc/sudoers.d/` + user + `
cat > /mnt/home/` + user + `/.ssh/authorized_keys <<'KEYS'
` + joinKeys(keys) + `KEYS
chmod 700 /mnt/home/` + user + `/.ssh
chmod 600 /mnt/home/` + user + `/.ssh/authorized_keys
artix-chroot /mnt chown -R ` + user + `:` + user + ` /home/` + user + `/.ssh
for s in sshd dhcpcd qemu-guest-agent; do artix-chroot /mnt rc-update add $s default 2>/dev/null || true; done
if [ -d /sys/firmware/efi ]; then
  artix-chroot /mnt grub-install --target=x86_64-efi --efi-directory=/boot --bootloader-id=artix --removable
else
  artix-chroot /mnt grub-install --target=i386-pc /dev/vda
fi
# console=ttyS0 + serial GRUB terminals on the installed system —
# see renderArchInstall: gfxterm video init hangs on headless
# displays, and appended-last wins when grub-mkconfig sources the file.
cat >> /mnt/etc/default/grub <<'GRUBEOF'
GRUB_CMDLINE_LINUX_DEFAULT="console=ttyS0"
GRUB_TERMINAL_INPUT="serial console"
GRUB_TERMINAL_OUTPUT="serial console"
GRUB_SERIAL_COMMAND="serial --unit=0 --speed=115200"
GRUB_PRELOAD_MODULES="serial"
GRUBEOF
artix-chroot /mnt grub-mkconfig -o /boot/grub/grub.cfg
# unconditional poweroff — see renderArchInstall: set -e must not be
# able to skip the fallbacks, and reboot -f restarts instead of
# powering off (wrong completion signal). The DONE marker must print
# before the trap disarms so an early poweroff never fakes success.
trap - EXIT
echo QP-ARTIX-DONE
sync; sleep 1
poweroff -f 2>/dev/null || true
sleep 2
echo o > /proc/sysrq-trigger 2>/dev/null || true
sleep 1
perl -e 'syscall(169,0xfee1dead,672274793,0x4321fedc,0)' 2>/dev/null || true
`
}

// --- Calculate cl-install script ---------------------------------------

// renderCalculateInstall drives Calculate's scriptable installer:
// `cl-install -d` does a whole-disk install from the live image, then
// the script chroots for user/sshd/network defaults.
func renderCalculateInstall(p *Profile, hash string, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	return `#!/bin/sh
set -e
cl-install -d /dev/vda -u root || cl-install --disk /dev/vda
mount /dev/vda1 /mnt 2>/dev/null || mount /dev/vda3 /mnt
for d in proc sys dev run; do mount --rbind /$d /mnt/$d; done
chroot /mnt ssh-keygen -A 2>/dev/null || true
cp /etc/resolv.conf /mnt/etc/ 2>/dev/null || true
echo 'nameserver ` + hostUpstreamDNS() + `' > /mnt/etc/resolv.conf
mkdir -p /mnt/etc/dhcp /mnt/etc/systemd/resolved.conf.d 2>/dev/null || true
printf 'supersede domain-name-servers ` + hostUpstreamDNS() + `;\n' > /mnt/etc/dhcp/dhclient.conf 2>/dev/null || true
printf '[Resolve]\nDNS=` + hostUpstreamDNS() + `\n' > /mnt/etc/systemd/resolved.conf.d/qp-dns.conf 2>/dev/null || true
chroot /mnt useradd -m -G wheel -s /bin/bash ` + user + ` || true
chroot /mnt usermod -p '` + hash + `' ` + user + `
mkdir -p /mnt/etc/sudoers.d /mnt/home/` + user + `/.ssh
echo '` + user + ` ALL=(ALL) NOPASSWD:ALL' > /mnt/etc/sudoers.d/` + user + `
chmod 440 /mnt/etc/sudoers.d/` + user + `
cat > /mnt/home/` + user + `/.ssh/authorized_keys <<'KEYS'
` + joinKeys(keys) + `KEYS
chmod 700 /mnt/home/` + user + `/.ssh
chmod 600 /mnt/home/` + user + `/.ssh/authorized_keys
chroot /mnt chown -R ` + user + `:` + user + ` /home/` + user + `/.ssh
echo 'hostname="` + host + `"' >> /mnt/etc/conf.d/hostname 2>/dev/null || \
  echo '` + host + `' > /mnt/etc/hostname
chroot /mnt rc-update add sshd default 2>/dev/null || true
chroot /mnt rc-update add dhcpcd default 2>/dev/null || true
# Guest agent — calculate's binhost usually carries it; never let a
# missing binary package fail the install (the || guard above is for
# the rc-update call only).
chroot /mnt emerge -q --getbinpkg --autounmask-write --autounmask-continue \
  app-emulation/qemu-guest-agent 2>/dev/null \
  && chroot /mnt rc-update add qemu-guest-agent default 2>/dev/null \
  || true
# cl-install's grub.cfg defaults to gfxterm — same headless hang as
# arch's second boot (real KVM). Regenerate with serial terminals +
# console=ttyS0 when grub-mkconfig is available; harmless otherwise.
if [ -f /mnt/etc/default/grub ] || [ -x /mnt/usr/bin/grub-mkconfig ] || \
   [ -x /mnt/usr/sbin/grub-mkconfig ] || [ -x /mnt/sbin/grub-mkconfig ]; then
cat >> /mnt/etc/default/grub <<'GRUBEOF'
GRUB_CMDLINE_LINUX_DEFAULT="console=ttyS0"
GRUB_TERMINAL_INPUT="serial console"
GRUB_TERMINAL_OUTPUT="serial console"
GRUB_SERIAL_COMMAND="serial --unit=0 --speed=115200"
GRUB_PRELOAD_MODULES="serial"
GRUBEOF
  for gm in grub-mkconfig /usr/bin/grub-mkconfig /usr/sbin/grub-mkconfig \
            /sbin/grub-mkconfig; do
    chroot /mnt $gm -o /boot/grub/grub.cfg 2>/dev/null && break
  done
fi
poweroff
`
}

// hostUpstreamDNS returns the host's real upstream resolver — the
// link-level DNS systemd-resolved proxies to (/run/.../resolv.conf),
// falling back to /etc/resolv.conf and slirp's built-in 10.0.2.3.
// A loopback stub (127.0.0.53) is unreachable from the guest, so
// guests must be handed a routable upstream, not the stub.
func hostUpstreamDNS() string {
	for _, f := range []string{"/run/systemd/resolve/resolv.conf", "/etc/resolv.conf"} {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(b), "\n") {
			f2 := strings.Fields(l)
			if len(f2) == 2 && f2[0] == "nameserver" &&
				!strings.HasPrefix(f2[1], "127.") && f2[1] != "::1" &&
				!strings.Contains(f2[1], ":") {
				// v4 only — slirp guests have no v6 route, so a v6
				// upstream would be repair-theater.
				return f2[1]
			}
		}
	}
	return "10.0.2.3"
}
