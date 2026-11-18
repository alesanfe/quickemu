package main

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// --- Flatcar: ignition + install script -------------------------------

// renderFlatcarIgnition writes the ignition.json flatcar-install
// embeds into the disk image — Container-Linux format: user, keys,
// hostname file.
func renderFlatcarIgnition(p *Profile, hash string, keys []string) string {
	var sb strings.Builder
	for _, k := range keys {
		if sb.Len() > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, "%q", strings.TrimSpace(k))
	}
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	return `{"ignition":{"version":"3.3.0"},
"passwd":{"users":[
{"name":"` + p.Identity.Username + `","passwordHash":"` + hash + `",
"groups":["sudo","wheel"],"sshAuthorizedKeys":[` + sb.String() + `]}]},
"storage":{"files":[
{"path":"/etc/hostname","contents":{"source":"data:,` + p.Identity.Hostname + `"}},
{"path":"/etc/localtime","contents":{"source":"data:,` + tz + `"}},
{"path":"/etc/sudoers.d/` + p.Identity.Username + `","mode":288,
"contents":{"source":"data:,` + p.Identity.Username + `%20ALL%3D(ALL)%20NOPASSWD%3AALL%0A"}}
]},
"systemd":{"units":[
{"name":"sshd.socket","enabled":true},
{"name":"qemu-guest-agent.service","enabled":true}
]}}`
}

// renderFlatcarInstall is the two-liner typed into the live env:
// fetch ignition, flatcar-install to disk, reboot.
func renderFlatcarInstall(port int) string {
	return `#!/bin/sh
set -e
curl -sf -o /tmp/ign.json http://10.0.2.2:` + itoa(port) + `/ignition.json
sudo flatcar-install -d /dev/vda -i /tmp/ign.json
sudo reboot
`
}

// --- Fedora CoreOS fw_cfg ignition -------------------------------------

// renderCoreOSIgnition is the Butane-free Ignition for the qcow2's
// first boot — same schema family as flatcar (Ignition v3), writing
// user/keys/hostname so wait-ssh and provision work like nocloud.
func renderCoreOSIgnition(p *Profile, hash string, keys []string) string {
	var sb strings.Builder
	for _, k := range keys {
		if sb.Len() > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, "%q", strings.TrimSpace(k))
	}
	return `{"ignition":{"version":"3.4.0"},
"passwd":{"users":[
{"name":"` + p.Identity.Username + `","passwordHash":"` + hash + `",
"groups":["wheel"],"sshAuthorizedKeys":[` + sb.String() + `],
"sshAuthorizedKeysManaged":false}]},
"storage":{"files":[
{"path":"/etc/hostname","contents":{"source":"data:,` + p.Identity.Hostname + `"}},
{"path":"/etc/sudoers.d/` + p.Identity.Username + `","mode":288,
"contents":{"source":"data:,` + p.Identity.Username + `%20ALL%3D(ALL)%20NOPASSWD%3AALL%0A"}}
]},
"systemd":{"units":[
{"name":"qemu-guest-agent.service","enabled":true}
]}}`
}

// --- Ubuntu desktop (ubuntu-desktop-bootstrap/subiquity) ----------

// renderDesktopAutoinstall is the desktop installer's schema — a
// narrower autoinstall subset than the server's (no late-commands,
// no shutdown directive). Install completion is detected on the
// serial console instead (curtin's "Installation finished").
func renderDesktopAutoinstall(p *Profile, hash, keysYAML string) string {
	var sb strings.Builder
	sb.WriteString("#cloud-config\nautoinstall:\n  version: 1\n  interactive-sections: []\n")
	sb.WriteString("  identity:\n")
	fmt.Fprintf(&sb, "    hostname: %s\n    username: %s\n    password: %s\n",
		p.Identity.Hostname, p.Identity.Username, yamlQ(hash))
	if p.Locale.Lang != "" {
		fmt.Fprintf(&sb, "  locale: %s\n", p.Locale.Lang)
	}
	if p.Locale.Keyboard != "" {
		fmt.Fprintf(&sb, "  keyboard:\n    layout: %s\n", p.Locale.Keyboard)
	}
	if p.Locale.Timezone != "" {
		fmt.Fprintf(&sb, "  timezone: %s\n", p.Locale.Timezone)
	}
	sb.WriteString("  ssh:\n    install-server: true\n")
	fmt.Fprintf(&sb, "    allow-pw: %v\n", p.Identity.AllowPwAuth || p.Identity.Password != "")
	sb.WriteString("    authorized-keys:\n")
	sb.WriteString(keysYAML)
	sb.WriteString("  storage:\n    layout:\n      name: direct\n")
	// The desktop bootstrap schema has no late-commands/packages —
	// user-data is its supported extension point: a cloud-config body
	// the installer hands to the installed system's cloud-init. It
	// runs on first boot, which is exactly when the grub/agent bits
	// need to land.
	sb.WriteString("  user-data:\n")
	sb.WriteString("    packages:\n      - qemu-guest-agent\n")
	sb.WriteString("    runcmd:\n")
	sb.WriteString("      - sed -i 's/^GRUB_CMDLINE_LINUX_DEFAULT=\"/&console=ttyS0 /' /etc/default/grub\n")
	sb.WriteString("      - update-grub\n")
	return sb.String()
}

// --- Guix -------------------------------------------------------------
//
// renderGuixInstall runs inside the live image (before cow-store): it
// partitions, mounts, pulls the rendered config.scm + authorized keys
// over slirp, then hands the target to guix system init. The efi/bios
// split picks which rendered config it asks for.
func renderGuixInstall(port int) string {
	return `#!/bin/sh
set -e
dhclient 2>/dev/null || true
if [ -d /sys/firmware/efi ]; then
  parted -s /dev/vda mklabel gpt
  parted -s /dev/vda mkpart ESP fat32 1MiB 513MiB
  parted -s /dev/vda set 1 esp on
  parted -s /dev/vda mkpart root ext4 513MiB 100%
  mkfs.fat -F32 /dev/vda1
  mkfs.ext4 -F -L guix-root /dev/vda2
  mount /dev/vda2 /mnt
  mkdir -p /mnt/boot/efi
  mount /dev/vda1 /mnt/boot/efi
  CFG=config-efi.scm
else
  parted -s /dev/vda mklabel msdos
  parted -s /dev/vda mkpart primary ext4 1MiB 100%
  parted -s /dev/vda set 1 boot on
  mkfs.ext4 -F -L guix-root /dev/vda1
  mount /dev/vda1 /mnt
  CFG=config-bios.scm
fi
mkdir -p /mnt/etc /mnt/root
curl -sf -o /mnt/etc/config.scm http://10.0.2.2:` + itoa(port) + `/$CFG
curl -sf -o /mnt/root/keys.pub http://10.0.2.2:` + itoa(port) + `/keys.pub
herd start cow-store /mnt
guix system init /mnt/etc/config.scm /mnt
poweroff
`
}

// renderGuixConfig emits the declarative operating-system form the live
// image installs verbatim — the bootloader variant switches on firmware.
func renderGuixConfig(p *Profile, hash string, efi bool) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	lang := p.Locale.Lang
	if lang == "" {
		lang = "en_US.utf8"
	}
	bl := `(bootloader grub-bootloader)
                (targets '("/dev/vda"))`
	fses := `(file-system (device (file-system-label "guix-root"))
                         (mount-point "/") (type "ext4"))`
	if efi {
		bl = `(bootloader grub-efi-bootloader)
                (targets '("/boot/efi"))`
		fses += `
                       (file-system (device "/dev/vda1")
                         (mount-point "/boot/efi") (type "vfat"))`
	}
	return `(use-modules (gnu) (gnu system nss))
(use-service-modules networking ssh virtualization)
(operating-system
  (host-name "` + host + `")
  (timezone "` + tz + `")
  (locale "` + lang + `")
  (bootloader (bootloader-configuration
                ` + bl + `))
  (file-systems (cons* ` + fses + `
                       %base-file-systems))
  (users (cons* (user-account (name "` + user + `") (group "users")
                  (supplementary-groups '("wheel" "netdev"))
                  (password "` + hash + `"))
                %base-user-accounts))
  (services (cons* (service openssh-service-type
                     (openssh-configuration
                       (authorized-keys
                         ` + "`" + `(("` + user + `" ,(local-file "/root/keys.pub"))))))
                   (service dhcp-client-service-type)
                   ;; Serial console + qemu guest agent on the installed
                   ;; system — %base-services only puts agetty on the
                   ;; console the kernel cmdline names, and the live
                   ;; console=ttyS0 does not carry over to the installed
                   ;; bootloader's default entry.
                   (service agetty-service-type
                     (agetty-configuration
                       (tty "ttyS0") (term "vt100")))
                   (service qemu-guest-agent-service-type)
                   %base-services))))
`
}

// --- NetBSD -----------------------------------------------------------
//
// renderNetbsdInstall runs in the sysinst utility-menu shell: GPT
// wedges keep partitioning deterministic, sets untar straight off the
// mounted install CD (no network needed for payload), bootblocks and
// rc.conf/fstab/user finish the disk. The NAME=<wedge-label> fstab
// syntax survives device renumbering.
func renderNetbsdInstall(p *Profile, hash string, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	return `#!/bin/sh
set -e
trap '[ $? -eq 0 ] || { echo INSTALL-FAILED; poweroff; }' EXIT
# Root is the read-only boot-com CD — no mkdir on /. The catalog ISO
# rides along as a second CD (sets live under its amd64/binary/sets);
# the target root mounts at sysinst's own /targetroot dir. The system
# disk is virtio → ld0 (not wd0); pick the first real disk and the
# first CD that actually carries the sets tree.
DISK=$(sysctl -n hw.disknames | tr ' ' '\n' | grep -E '^(ld|sd|wd)[0-9]' | head -1)
for cd in cd1 cd2 cd0; do
  mount_cd9660 /dev/${cd}a /mnt2 2>/dev/null || mount_cd9660 /dev/${cd}d /mnt2 2>/dev/null || continue
  [ -d /mnt2/amd64/binary/sets ] && break
  umount /mnt2 2>/dev/null
done
SETS=/mnt2/amd64/binary/sets
[ -d "$SETS" ] || SETS=$(echo /mnt2/*/binary/sets | cut -d' ' -f1)
gpt destroy $DISK 2>/dev/null || true
gpt create -f $DISK
if [ -d /sys/firmware/efi ]; then
  gpt add -a 1m -s 128m -t efi -l ESP $DISK
fi
gpt add -a 1m -t ffs -l ROOT $DISK
# Wedges appear asynchronously once the GPT is written.
for i in 1 2 3 4 5; do
  RDK=$(dkctl $DISK listwedges | awk -F: '/ROOT/{print $1}' | head -1)
  EFIDK=$(dkctl $DISK listwedges | awk -F: '/ESP/{print $1}' | head -1)
  [ -n "$RDK" ] && break
  sleep 1
done
newfs -O2 /dev/r$(basename $RDK)
if [ -n "$EFIDK" ]; then
  newfs_msdos -F 32 /dev/r$(basename $EFIDK)
fi
mount /dev/$(basename $RDK) /targetroot
# The sets dir ships several kern-*.tar sets that all extract to
# ./netbsd — last one wins, leaving e.g. a Xen domU kernel that
# cannot boot on hardware (instant triple fault). Extract every set
# but the kernel variants, then GENERIC explicitly.
for f in $SETS/*.tar.xz $SETS/*.tgz; do
  [ -f "$f" ] || continue
  case ${f##*/} in kern-*) continue;; esac
  xz -dc "$f" 2>/dev/null | tar -xpf - -C /targetroot || \
    unxz -c "$f" 2>/dev/null | tar -xpf - -C /targetroot || \
    tar -xpf "$f" -C /targetroot || \
    gunzip -c "$f" | tar -xpf - -C /targetroot
done
for f in $SETS/kern-GENERIC.tar.xz $SETS/kern-GENERIC.tgz; do
  [ -f "$f" ] || continue
  xz -dc "$f" 2>/dev/null | tar -xpf - -C /targetroot || \
    gunzip -c "$f" | tar -xpf - -C /targetroot
done
mkdir -p /targetroot/etc
{
  echo 'rc_configured=YES'
  echo 'hostname=` + host + `'
  echo 'dhcpcd=YES'
  echo 'sshd=YES'
} >> /targetroot/etc/rc.conf
{
  echo 'NAME=ROOT / ffs rw 1 1'
  if [ -n "$EFIDK" ]; then echo 'NAME=ESP /efi msdos rw 1 2'; fi
  echo 'kernfs /kern kernfs rw'
  echo 'ptyfs /dev/pts ptyfs rw,noauto'
  echo 'procfs /proc procfs rw'
  echo 'tmpfs /var/shm tmpfs rw,-s=1g'
} > /targetroot/etc/fstab
mkdir -p /targetroot/kern /targetroot/proc /targetroot/var/shm
if [ -n "$EFIDK" ]; then
  mkdir -p /targetroot/efi
  mount -t msdos /dev/$(basename $EFIDK) /targetroot/efi
  mkdir -p /targetroot/efi/EFI/BOOT
  cp /targetroot/usr/mdec/bootx64.efi /targetroot/efi/EFI/BOOT/BOOTX64.EFI
else
  installboot -v -o timeout=5 /dev/r$(basename $RDK) /targetroot/usr/mdec/bootxx_ffsv2
  gpt biosboot -A -c /targetroot/usr/mdec/gptmbr.bin -L ROOT $DISK 2>/dev/null || \
    gpt biosboot -c /targetroot/usr/mdec/gptmbr.bin -i 1 $DISK || true
fi
# bootxx loads /boot (second stage) which reads boot.cfg; consdev=com0
# keeps the installed system on the serial tap.
cp /targetroot/usr/mdec/boot /targetroot/boot
echo 'consdev=com0' > /targetroot/boot.cfg
chroot /targetroot sh -c 'useradd -m -G wheel -s /bin/sh ` + user + `'
# usermod -p rejects the hash as "invalid password" under NetBSD's
# own scheme validation — write master.passwd directly and resync
# the pwd.db/spwd.db pair login actually reads. Single quotes keep
# the $6$…$ crypt magic literal; -i is not portable to NetBSD sed.
sed 's|^` + user + `:[^:]*:|` + user + `:` + hash + `:|' \
  /targetroot/etc/master.passwd > /targetroot/etc/master.passwd.new && \
  mv /targetroot/etc/master.passwd.new /targetroot/etc/master.passwd
chroot /targetroot pwd_mkdb /etc/master.passwd
mkdir -p /targetroot/home/` + user + `/.ssh
cat > /targetroot/home/` + user + `/.ssh/authorized_keys <<'KEYS'
` + joinKeys(keys) + `KEYS
chmod 700 /targetroot/home/` + user + `/.ssh
chmod 600 /targetroot/home/` + user + `/.ssh/authorized_keys
chroot /targetroot chown -R ` + user + `:users /home/` + user + `/.ssh
sync
poweroff 2>/dev/null || reboot 2>/dev/null || halt
`
}

// renderOpenwrtConfig is the first-boot script typed into the serial
// root shell: hostname, root credential, dropbear key, lan→dhcp so
// slirp can reach sshd on the configured image.
func renderOpenwrtConfig(p *Profile, hash string, keys []string) string {
	return "#!/bin/ash\n" +
		"set -e\n" +
		"uci set system.@system[0].hostname='" + p.Identity.Hostname + "'\n" +
		"uci commit system\n" +
		"# root credential — sed the hash into /etc/shadow (no interactive passwd)\n" +
		"sed -i 's|^root:[^:]*:|root:" + hash + ":|' /etc/shadow\n" +
		"mkdir -p /etc/dropbear\n" +
		"cat > /etc/dropbear/authorized_keys <<'KEYS'\n" +
		joinKeys(keys) +
		"KEYS\n" +
		"chmod 700 /etc/dropbear\n" +
		"chmod 600 /etc/dropbear/authorized_keys\n" +
		"/etc/init.d/dropbear enable\n" +
		"# stock lan is static 192.168.1.1 — unreachable behind slirp; dhcp gets 10.0.2.15\n" +
		"uci set network.lan.proto='dhcp'\n" +
		"uci -q delete network.lan.ipaddr\n" +
		"uci -q delete network.lan.netmask\n" +
		"uci commit network\n" +
		"sync\n" +
		"poweroff\n"
}

// renderRouterosConfig is the .rsc /import'd on the serial CLI: ssh key
// for admin, dhcp client on ether1, ssh service up, identity set.
// dhcp add is on-error-guarded — CHR images already ship a client on
// some releases.
func renderRouterosConfig(p *Profile) string {
	return "/user ssh-keys import public-key-file=qp.pub user=admin\n" +
		"/ip service set ssh disabled=no\n" +
		":do { /ip dhcp-client add disabled=no interface=ether1 } on-error={}\n" +
		"/system identity set name=\"" + p.Identity.Hostname + "\"\n"
}

// --- Alpine setup-alpine (apkovl overlay) ------------------------------
//
// The alpine ISO has no answer-file mechanism of its own: the
// canonical unattended path is an apkovl — a gzipped tar overlaid on
// the live rootfs by the initramfs when `apkovl=` is on the kernel
// cmdline. The overlay below carries a setup-alpine answer file and a
// local.d script enabled in the default runlevel that runs
// `setup-alpine -ef` and powers off (the runner's completion signal).

// renderAlpineAnswers emits the shell-sourced answer file consumed by
// `setup-alpine -ef`. DISKOPTS sys-installs onto the virtio disk; the
// erase confirmation is bypassed by ERASE_DISKS, which setup-disk
// reads from its environment — the runner script exports it because
// variables sourced from an answer file are not exported.
//
// APKREPOSOPTS carries literal repositories: setup-apkrepos writes
// positional arguments verbatim, which avoids the mirrors.txt fetch
// (guest HTTPS through slirp is unreliable — apk still reaches the
// CDN over plain HTTP).
func renderAlpineAnswers(p *Profile, pubkeys, release string) string {
	return "# generated by quickprovision — alpine unattended install\n" +
		"KEYMAPOPTS=none\n" +
		"HOSTNAMEOPTS=" + p.Identity.Hostname + "\n" +
		"DEVDOPTS=mdev\n" +
		"INTERFACESOPTS=\"auto lo\n" +
		"iface lo inet loopback\n" +
		"\n" +
		"auto eth0\n" +
		"iface eth0 inet dhcp\"\n" +
		"DNSOPTS=none\n" +
		"TIMEZONEOPTS=UTC\n" +
		"PROXYOPTS=none\n" +
		"APKREPOSOPTS=\"" + alpineRepos(release) + "\"\n" +
		"SSHDOPTS=openssh\n" +
		"ROOTSSHKEY=\"" + pubkeys + "\"\n" +
		"USEROPTS=\"-a -u -g audio,input,video,netdev " + p.Identity.Username + "\"\n" +
		"USERSSHKEY=\"" + pubkeys + "\"\n" +
		"NTPOPTS=none\n" +
		"DISKOPTS=\"-m sys /dev/vda\"\n" +
		"LBUOPTS=none\n" +
		"APKCACHEOPTS=none\n"
}

// alpineRepos returns the repository list written into the live and
// installed /etc/apk/repositories: the CDN over plain HTTP. The
// alpine-virt ISO ships NO /media/cdrom/apks tree (verified on the
// 3.24 serial log — every section warned "No such file or directory"
// and apk fell back to the network anyway), so the local path is
// omitted: it is dead weight that spams warnings and may confuse
// apk trigger scripts running inside the target.
func alpineRepos(release string) string {
	if release == "" {
		release = "latest-stable"
	}
	return "http://dl-cdn.alpinelinux.org/alpine/" + release + "/main " +
		"http://dl-cdn.alpinelinux.org/alpine/" + release + "/community"
}

// alpineAutoStart is the local.d hook the overlay enables: stdin is
// closed so no answer can block, output is mirrored to the console
// (openrc swallows service output into its own log). Completion is
// the __ALPINE_SETUP_DONE__ serial marker printed ONLY on rc==0 —
// poweroff alone cannot be the signal because a failed
// setup-alpine must still power off (a hung installer would burn
// the whole timeout), and an unconditional poweroff made
// completePoweroff report success on an empty disk (real KVM run,
// alpine 3.24: setup-alpine rc=1 → powered off → "completed" →
// launch-installed found a 196KB disk). The 5s sleep gives the host
// poll loop time to consume the marker before QEMU exits.
// MIRRORS short-circuits setup-apkrepos' unconditional
// mirrors.txt fetch — repositories are positional.
const alpineAutoStart = `#!/bin/sh
exec 0<&-
exec >/dev/console 2>&1
export ERASE_DISKS=/dev/vda
export MIRRORS=x
setup-alpine -ef /etc/answers
rc=$?
echo "quickprovision: setup-alpine rc=$rc"
if [ "$rc" -eq 0 ]; then
	# Post-install config on the installed root: serial getty +
	# qemu-guest-agent. The sys disk layout varies by release —
	# probe partitions for an alpine rootfs rather than assuming.
	mkdir -p /mnt/tgt
	for d in /dev/vda*; do
		mount -o ro "$d" /mnt/tgt 2>/dev/null || continue
		[ -f /mnt/tgt/etc/alpine-release ] && break
		umount /mnt/tgt 2>/dev/null
	done
	if [ -f /mnt/tgt/etc/alpine-release ]; then
		umount /mnt/tgt && mount "$d" /mnt/tgt || mount -o remount,rw /mnt/tgt
		# getty on ttyS0 — inittab ships the line commented out.
		if grep -q '^#ttyS0' /mnt/tgt/etc/inittab; then
			sed -i 's|^#ttyS0|ttyS0|' /mnt/tgt/etc/inittab
		elif ! grep -q '^ttyS0' /mnt/tgt/etc/inittab; then
			echo 'ttyS0::respawn:/sbin/getty -L ttyS0 115200 vt100' >> /mnt/tgt/etc/inittab
		fi
		# kernel console too — extlinux append line carries it.
		sed -i '/APPEND/ s/$/ console=ttyS0/' /mnt/tgt/boot/extlinux.conf 2>/dev/null || true
		apk add --root /mnt/tgt --initdb qemu-guest-agent 2>/dev/null \
			&& chroot /mnt/tgt /sbin/rc-update add qemu-guest-agent default 2>/dev/null \
			|| echo "quickprovision: qemu-guest-agent not installed (no repo reach?)"
		sync
		umount /mnt/tgt 2>/dev/null
	fi
	echo "__ALPINE_SETUP_DONE__"
	sync
	sleep 5
fi
poweroff
`

// writeAlpineApkovl builds setup.apkovl — the overlay injected into
// the initramfs and referenced via `apkovl=<path>` — enabling
// networking+sshd+local in the live env and dropping the answers,
// apk repositories and driver script into place.
func writeAlpineApkovl(path string, p *Profile, pubkeys, release string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	addDir := func(name string) error {
		return tw.WriteHeader(&tar.Header{
			Name: name, Typeflag: tar.TypeDir, Mode: 0o755})
	}
	addFile := func(name, body string, mode int64) error {
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Typeflag: tar.TypeReg,
			Mode: mode, Size: int64(len(body))}); err != nil {
			return err
		}
		_, err := tw.Write([]byte(body))
		return err
	}
	addLink := func(name, target string) error {
		return tw.WriteHeader(&tar.Header{
			Name: name, Typeflag: tar.TypeSymlink, Linkname: target})
	}

	for _, d := range []string{
		"etc", "etc/apk", "etc/network", "etc/runlevels",
		"etc/runlevels/boot", "etc/runlevels/default", "etc/local.d",
		"root", "root/.ssh"} {
		if err := addDir(d); err != nil {
			return err
		}
	}
	// `.default_boot_services` plus the runlevel links mirror the
	// upstream headless.apkovl — networking must be live before
	// local.d runs so setup-alpine can reach the mirror and the
	// embedded HTTP server.
	if err := addFile("etc/.default_boot_services", "", 0o644); err != nil {
		return err
	}
	if err := addFile("etc/network/interfaces",
		"auto lo\niface lo inet loopback\n\n"+
			"auto eth0\niface eth0 inet dhcp\n", 0o644); err != nil {
		return err
	}
	if err := addFile("etc/apk/repositories",
		strings.ReplaceAll(alpineRepos(release), " ", "\n")+"\n",
		0o644); err != nil {
		return err
	}
	for _, link := range [][2]string{
		{"etc/runlevels/boot/networking", "/etc/init.d/networking"},
		{"etc/runlevels/default/sshd", "/etc/init.d/sshd"},
		{"etc/runlevels/default/local", "/etc/init.d/local"},
	} {
		if err := addLink(link[0], link[1]); err != nil {
			return err
		}
	}
	if err := addFile("etc/answers",
		renderAlpineAnswers(p, pubkeys, release), 0o644); err != nil {
		return err
	}
	if err := addFile("etc/local.d/auto-provision.start",
		alpineAutoStart, 0o755); err != nil {
		return err
	}
	if err := addFile("root/.ssh/authorized_keys", pubkeys, 0o600); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// apkovl must live inside artDir for the seed HTTP server — the
	// caller writes it there; keep the mode readable.
	return os.Chmod(filepath.Clean(path), 0o644)
}

// --- Kairos cloud config ----------------------------------------------

// renderKairosConfig writes the config.yaml served over slirp: the
// kairos agent installs when install.auto is set, powers off when
// done and lands the serial console on the installed system via
// grub_options. The boot stage drops passwordless sudo for the run
// user and makes sure sshd is up — hadron ships it disabled.
func renderKairosConfig(p *Profile, hash string, keys []string) string {
	var sb strings.Builder
	sb.WriteString("#cloud-config\n")
	sb.WriteString("debug: true\n")
	sb.WriteString("hostname: " + p.Identity.Hostname + "\n")
	sb.WriteString("install:\n")
	sb.WriteString("  auto: true\n")
	sb.WriteString("  device: \"/dev/vda\"\n")
	sb.WriteString("  poweroff: true\n")
	sb.WriteString("  grub_options:\n")
	sb.WriteString("    default_cmdline: \"console=ttyS0 console=tty1\"\n")
	sb.WriteString("users:\n")
	sb.WriteString("  - name: " + p.Identity.Username + "\n")
	sb.WriteString("    passwd: " + hash + "\n")
	// Kairos ≥3.3 refuses to install with no admin-group user —
	// `admin` is its sudo-capable group.
	sb.WriteString("    groups:\n      - admin\n")
	sb.WriteString("    ssh_authorized_keys:\n")
	for _, k := range keys {
		fmt.Fprintf(&sb, "      - %s\n", strings.TrimSpace(k))
	}
	sb.WriteString("stages:\n")
	sb.WriteString("  boot:\n")
	sb.WriteString("    - name: \"quickprovision ssh+sudo\"\n")
	sb.WriteString("      files:\n")
	sb.WriteString("        - path: /etc/sudoers.d/" + p.Identity.Username + "\n")
	sb.WriteString("          content: \"" + p.Identity.Username + " ALL=(ALL) NOPASSWD:ALL\"\n")
	sb.WriteString("          permission: 440\n")
	sb.WriteString("      commands:\n")
	sb.WriteString("        - systemctl enable --now sshd || systemctl enable --now ssh || true\n")
	return sb.String()
}

// --- Harvester OS config ----------------------------------------------

// renderHarvesterConfig writes the config.yaml served over slirp for
// harvester.install.config_url — scheme_version 1 with mode "install"
// (hypervisor only, no cluster/VIP) and root ssh keys in os.*.
// harvester wants the password in clear, not a hash.
func renderHarvesterConfig(p *Profile, hash string, keys []string) string {
	var sb strings.Builder
	pw := p.Identity.Password
	if pw == "" {
		pw = hash // opaque fallback — ssh keys are the real channel
	}
	sb.WriteString("scheme_version: 1\n")
	sb.WriteString("os:\n")
	sb.WriteString("  hostname: " + p.Identity.Hostname + "\n")
	sb.WriteString("  password: " + yamlQ(pw) + "\n")
	sb.WriteString("  ntp_servers: []\n")
	sb.WriteString("  dns_nameservers: []\n")
	sb.WriteString("  ssh_authorized_keys:\n")
	for _, k := range keys {
		fmt.Fprintf(&sb, "    - %s\n", strings.TrimSpace(k))
	}
	sb.WriteString("install:\n")
	sb.WriteString("  mode: install\n")
	sb.WriteString("  device: /dev/vda\n")
	// poweroff ends the install deterministically; persistent size is
	// left at the version's default (>=v1.3 floors at 150Gi, older
	// releases partition much lighter).
	sb.WriteString("  poweroff: true\n")
	return sb.String()
}
