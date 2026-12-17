package main

import (
	"strings"
)

// --- Debian-installer preseed (debian, kali) ------------------------

// debianSuite maps a catalog release to the archive codename the
// preseed mirror keys need.
func debianSuite(release string) string {
	switch {
	case strings.HasPrefix(release, "13"):
		return "trixie"
	case strings.HasPrefix(release, "12"):
		return "bookworm"
	case strings.HasPrefix(release, "11"):
		return "bullseye"
	}
	return "stable"
}

// trisquelSuite maps a trisquel release to its codename (the catalog
// carries numeric releases; d-i wants the suite name).
func trisquelSuite(release string) string {
	switch {
	case strings.HasPrefix(release, "12"):
		return "ecne"
	case strings.HasPrefix(release, "11"):
		return "aramis"
	case strings.HasPrefix(release, "10"):
		return "nabia"
	}
	return "aramis"
}

// renderPreseed writes a fully-automatic d-i preseed. It leans on the
// same contract as the autoinstall flow: the last d-i action powers
// the guest off, so the end of install is a qemu exit.
func renderPreseed(p *Profile, hash string, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	lang := p.Locale.Lang
	if lang == "" {
		lang = "en_US.UTF-8"
	}
	// Older d-i builds (bosslinux's buster) answer "Select a language"
	// from debian-installer/language, not the locale master key —
	// preseed both spellings so every vintage skips the dialog.
	lc := strings.SplitN(strings.SplitN(lang, ".", 2)[0], "_", 2)
	language, country := "en", "US"
	if lc[0] != "" {
		language = lc[0]
	}
	if len(lc) > 1 && lc[1] != "" {
		country = lc[1]
	}
	kbd := p.Locale.Keyboard
	if kbd == "" {
		kbd = "us"
	}
	// DebianDiskDev is stamped by debianPreseed.prepare from the conf's
	// storage= key; empty (profile rendered outside prepare, e.g. tests)
	// falls back to the virtio-blk default quickemu-launch emits.
	diskDev := p.System.DebianDiskDev
	if diskDev == "" {
		diskDev = "/dev/vda"
	}
	mirrorHost, mirrorDir, suite := "deb.debian.org", "/debian", debianSuite(p.System.Release)
	// extraPreseed carries distro-specific debconf answers — without
	// them the installer stops mid-run even with priority=critical.
	extraPreseed := ""
	switch p.System.OS {
	case "kali":
		mirrorHost, mirrorDir, suite = "http.kali.org", "/kali", "kali-rolling"
	case "devuan":
		// Devuan's catalog releases are already suite names
		// (daedalus/excalibur/chimaera) and it merges Debian repos.
		mirrorHost, mirrorDir, suite = "deb.devuan.org", "/merged", p.System.Release
		// Devuan's choose-init udeb stops d-i for an init selection —
		// both template spellings exist across suites; unknown keys
		// are inert, so answer both (sysvinit is the Devuan default).
		extraPreseed = "d-i choose-init/select_init select sysvinit\n" +
			"d-i choose-init/selected_init select sysvinit\n"
	case "trisquel":
		mirrorHost, mirrorDir, suite = "archive.trisquel.info", "/trisquel",
			trisquelSuite(p.System.Release)
	case "debian-edu":
		extraPreseed = "d-i debian-edu-install/profile select Minimal\n"
	case "bosslinux":
		// BOSS 8.0 is a Debian 10 buster respin — buster left the main
		// mirrors for archive.debian.org; stable is trixie now.
		mirrorHost, mirrorDir, suite = "archive.debian.org", "/debian", "buster"
	case "yunohost", "openmediavault":
		// YunoHost 12 / OMV 8 ship Debian 12 bookworm d-i — the
		// catalog's `stable` now resolves to trixie and the grub/
		// kernel mismatch kills the install at the bootloader step.
		suite = "bookworm"
	case "freepbx":
		// SNGDEB PBX17 is Debian 12.13 — same stable→trixie
		// mismatch as yunohost/OMV: d-i rejects the mirror with
		// "Bad archive mirror … does not support the correct
		// Debian version".
		suite = "bookworm"
	case "elastix":
		// Elastix's renamed netinst is Debian 10 buster (kernel
		// 4.19.0-18, built 2021) — EOL, so the suite lives on
		// archive.debian.org like bosslinux's.
		mirrorHost, mirrorDir, suite = "archive.debian.org",
			"/debian", "buster"
	case "canaima":
		// Canaima 9 "Kavanayen" tracks Debian testing — its d-i
		// defaults to the distro repo, not deb.debian.org, and the
		// CD pool lacks openssh-server. Point at the official
		// repository (http 301s to https — answer the protocol too).
		mirrorHost, mirrorDir, suite = "repositorio.softwarelibre.gob.ve",
			"/canaima", "kavanayen"
		extraPreseed = "d-i mirror/protocol select https\n"
	}
	// prepare() may stamp the suite detected on the ISO itself —
	// respins rebase d-i silently (OMV 8.3.1 → trixie). It only ever
	// returns real Debian codenames, so deb.debian.org/debian stays
	// the right mirror for every distro that reaches this point.
	if p.System.DebianSuite != "" {
		suite = p.System.DebianSuite
	}
	var k strings.Builder
	for _, key := range keys {
		// printf '%s\n' args — one authorized_keys line per key.
		// A space-joined echo would collapse them into a single
		// (broken) line, and an embedded newline in a key element
		// corrupts the preseed directive stream itself (debconf
		// lookup_directive abort → late_command loops forever).
		k.WriteString(`"` + strings.TrimSpace(key) + `" `)
	}
	return `d-i debian-installer/locale string ` + lang + `
d-i debian-installer/language string ` + language + `
d-i debian-installer/country string ` + country + `
d-i keyboard-configuration/xkb-keymap select ` + kbd + `
d-i netcfg/get_hostname string ` + host + `
d-i netcfg/get_domain string local
d-i netcfg/choose_interface select auto
d-i mirror/country string manual
# Older d-i builds (bosslinux 8.0) may default mirror/protocol to
# https, which busybox wget cannot speak — every Release fetch then
# fails and the run stalls at "Bad archive mirror". http is the most
# compatible choice; distros needing https override it in
# extraPreseed (later preseed lines win).
d-i mirror/protocol select http
d-i mirror/http/hostname string ` + mirrorHost + `
d-i mirror/http/directory string ` + mirrorDir + `
d-i mirror/suite string ` + suite + `
d-i mirror/codename string ` + suite + `
` + extraPreseed + `d-i apt-setup/non-free-firmware boolean true
d-i apt-setup/contrib boolean true
d-i apt-setup/non-free boolean true
# Empty security host disables the -security suite entirely: when the
# security mirror is unreachable d-i stops on an interactive
# "Cannot access repository … <Go Back> <Continue>" dialog that no
# preseed answers (seen live on elastix — security.debian.org fetch
# failed mid-install and the run stalled 20min on the prompt).
d-i apt-setup/security_host string
d-i apt-setup/security_path string
d-i clock-setup/utc boolean true
d-i time/zone string ` + tz + `
d-i passwd/root-login boolean false
d-i passwd/user-fullname string ` + user + `
d-i passwd/username string ` + user + `
d-i passwd/user-password-crypted password ` + hash + `
d-i user-setup/allow-password-weak boolean true
d-i partman-auto/method string regular
d-i partman-auto/disk string ` + diskDev + `
d-i partman-auto/choose_recipe select atomic
d-i partman/confirm_write_new_label boolean true
d-i partman/choose_partition select finish
d-i partman/confirm boolean true
d-i partman/confirm_nooverwrite boolean true
d-i pkgsel/include string openssh-server sudo curl qemu-guest-agent
d-i pkgsel/upgrade select safe-upgrade
popularity-contest popularity-contest/participate boolean false
d-i grub-installer/only_debian boolean true
d-i grub-installer/bootdev string ` + diskDev + `
d-i grub-installer/with_other_os boolean false
d-i grub-installer/force-efi-removable boolean true
d-i finish-install/reboot_in_progress note
d-i debian-installer/exit/poweroff boolean true
d-i debian-installer/add-kernel-opts string console=ttyS0
d-i preseed/late_command string in-target sh -c 'echo "` + host + `" > /etc/hostname; systemctl enable ssh.service qemu-guest-agent.service >/dev/null 2>&1 || true; if [ -d /boot/efi/EFI ] && [ ! -f /boot/efi/EFI/BOOT/BOOTX64.EFI ]; then mkdir -p /boot/efi/EFI/BOOT; for e in /boot/efi/EFI/*/; do if [ -f "${e}shimx64.efi" ]; then cp "${e}shimx64.efi" /boot/efi/EFI/BOOT/BOOTX64.EFI; break; fi; if [ -f "${e}grubx64.efi" ]; then cp "${e}grubx64.efi" /boot/efi/EFI/BOOT/BOOTX64.EFI; break; fi; done; for e in /boot/efi/EFI/*/; do for f in grubx64.efi mmx64.efi fbx64.efi; do [ -f "${e}${f}" ] && [ ! -f "/boot/efi/EFI/BOOT/${f}" ] && cp "${e}${f}" "/boot/efi/EFI/BOOT/${f}"; done; done; fi; echo "` + user + ` ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/` + user + ` && chmod 440 /etc/sudoers.d/` + user + ` && mkdir -p /home/` + user + `/.ssh && printf "%s\n" ` + k.String() + `> /home/` + user + `/.ssh/authorized_keys && chmod 700 /home/` + user + `/.ssh && chmod 600 /home/` + user + `/.ssh/authorized_keys && chown -R ` + user + `:` + user + ` /home/` + user + `/.ssh; mkdir -p /etc/systemd/network && printf "[Match]\nName=en*\n[Network]\nDHCP=yes\n" > /etc/systemd/network/99-qp-dhcp.network && systemctl enable systemd-networkd.service >/dev/null 2>&1 || true; find /etc -maxdepth 3 \( -name "*.dpkg-new" -o -name "*.dpkg-dist" -o -name "*.ucf-dist" -o -name "*.rpmnew" -o -name "*.rpmsave" -o -name "*.pacnew" -o -name "*.pacsave" -o -name "*.apk-new" \) -delete 2>/dev/null || true'
`
}

// --- Ubiquity preseed (mint, zorin, xubuntu, mate) -------------------
//
// renderUbiquityPreseed answers ubiquity's debconf questions — a
// d-i-shaped preseed but without mirror keys (the squashfs is the
// payload) and with the ubiquity/* questions that keep the wizard
// from stopping. `ubiquity/poweroff true` ends in shutdown.
func renderUbiquityPreseed(p *Profile, hash string, keys []string, artPort int) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	lang := p.Locale.Lang
	if lang == "" {
		lang = "en_US.UTF-8"
	}
	kbd := p.Locale.Keyboard
	if kbd == "" {
		kbd = "us"
	}
	_ = keys // keys ride qp-plant.sh now — the preseed's only hook
	// is early_command (see renderUbiquityPlant).
	return `d-i debian-installer/locale string ` + lang + `
d-i keyboard-configuration/xkb-keymap select ` + kbd + `
d-i keyboard-configuration/layoutcode string ` + kbd + `
d-i console-setup/ask_detect boolean false
ubiquity language/language string ` + strings.SplitN(lang, ".", 2)[0] + `
ubiquity localechooser/shortlist select ` + lang + `
d-i netcfg/get_hostname string ` + host + `
d-i netcfg/get_domain string local
ubiquity timezone select ` + tz + `
d-i time/zone string ` + tz + `
d-i passwd/root-login boolean false
d-i passwd/user-fullname string ` + user + `
d-i passwd/username string ` + user + `
d-i passwd/user-password-crypted password ` + hash + `
d-i user-setup/allow-password-weak boolean true
ubiquity user-setup/encrypt-home boolean false
d-i partman-auto/method string regular
d-i partman-auto/choose_recipe select atomic
d-i partman/confirm_write_new_label boolean true
d-i partman/choose_partition select finish
d-i partman/confirm boolean true
d-i partman/confirm_nooverwrite boolean true
ubiquity ubiquity/use_nonfree boolean false
ubiquity ubiquity/download_updates boolean false
ubiquity ubiquity/minimal_install boolean false
d-i finish-install/reboot_in_progress note
ubiquity ubiquity/poweroff boolean true
ubiquity ubiquity/reboot boolean false
ubiquity ubiquity/summary string {}
d-i preseed/early_command string chroot /root sh -c 'wget -q -O /usr/local/bin/qp-plant.sh http://10.0.2.2:` + itoa(artPort) + `/qp-plant.sh && chmod +x /usr/local/bin/qp-plant.sh; printf "%s\n" "[Unit]" "Description=quickprovision target plant" "[Service]" "Type=simple" "ExecStart=/usr/local/bin/qp-plant.sh" "[Install]" "WantedBy=multi-user.target" > /etc/systemd/system/qp-plant.service; mkdir -p /etc/systemd/system/multi-user.target.wants; ln -sf /etc/systemd/system/qp-plant.service /etc/systemd/system/multi-user.target.wants/qp-plant.service; echo QP-EARLY-OK > /dev/ttyS0'
`
}

// renderUbiquityPlant is served to the live session and run as a
// oneshot service: it waits for ubiquity's /target to appear, then
// plants a qp-setup.service + script that does ALL provisioning at
// the installed system's first boot (apt sshd/qga, enable units,
// sudoers, keys, serial console). Casper's 24preseed runs
// preseed/early_command verbatim, and early_command's chroot plants
// this service — the only hook channel mint's ubiquity honors
// (verified: success_command/late_command never fired on mint 22,
// install completed stock with no sshd).
func renderUbiquityPlant(p *Profile, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	var k strings.Builder
	for _, key := range keys {
		k.WriteString(strings.TrimSpace(key) + "\\n")
	}
	return `#!/bin/sh
# Live-env watcher: plant qp-setup into /target as soon as ubiquity
# creates it, long before plugininstall unmounts it.
echo QP-PLANT-START > /dev/ttyS0 2>/dev/null
for i in $(seq 1 900); do
  [ -d /target/etc/systemd ] && break
  sleep 2
done
T=/target
if ! mountpoint -q $T || [ ! -d $T/etc ]; then echo QP-PLANT-NOTARGET > /dev/ttyS0 2>/dev/null; exit 1; fi
mkdir -p $T/etc/systemd/system $T/etc/systemd/system/multi-user.target.wants $T/usr/local/sbin
cat > $T/etc/systemd/system/qp-setup.service <<'UNIT'
[Unit]
Description=quickprovision guest setup
After=network-online.target
Wants=network-online.target
[Service]
Type=oneshot
ExecStart=/bin/sh /usr/local/sbin/qp-setup.sh
RemainAfterExit=no
[Install]
WantedBy=multi-user.target
UNIT
ln -sf /etc/systemd/system/qp-setup.service $T/etc/systemd/system/multi-user.target.wants/qp-setup.service
cat > $T/usr/local/sbin/qp-setup.sh <<'EOS'
#!/bin/sh
exec >>/var/log/qp-setup.log 2>&1
echo QP-SETUP-BEGIN | tee /dev/ttyS0
systemctl disable --now casper-md5check.service 2>/dev/null || true
systemctl reset-failed casper-md5check.service 2>/dev/null || true
rm -f /etc/resolv.conf; echo nameserver ` + hostUpstreamDNS() + ` > /etc/resolv.conf
mkdir -p /etc/systemd/resolved.conf.d /etc/dhcp
printf '[Resolve]\nDNS=` + hostUpstreamDNS() + `\n' > /etc/systemd/resolved.conf.d/qp-dns.conf 2>/dev/null
printf 'supersede domain-name-servers "` + hostUpstreamDNS() + `";\n' > /etc/dhcp/dhclient.conf 2>/dev/null
sed -i '/cdrom:/d' /etc/apt/sources.list /etc/apt/sources.list.d/*.list 2>/dev/null
for i in $(seq 60); do apt-get update -qq && break; sleep 5; done
DEBIAN_FRONTEND=noninteractive apt-get install -y --allow-downgrades openssh-server qemu-guest-agent sudo
systemctl enable --now ssh.service || systemctl enable --now sshd.service || true
systemctl enable serial-getty@ttyS0.service 2>/dev/null || true
mkdir -p /etc/sudoers.d /home/` + user + `/.ssh
echo "` + user + ` ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/` + user + `
chmod 440 /etc/sudoers.d/` + user + `
printf '` + k.String() + `' > /home/` + user + `/.ssh/authorized_keys
chmod 700 /home/` + user + `/.ssh
chmod 600 /home/` + user + `/.ssh/authorized_keys
chown -R ` + user + `:` + user + ` /home/` + user + `/.ssh
grep -q " ` + host + `" /etc/hosts 2>/dev/null || echo "127.0.1.1 ` + host + `" >> /etc/hosts
sed -i 's/^GRUB_CMDLINE_LINUX_DEFAULT="/&console=ttyS0 /' /etc/default/grub 2>/dev/null
update-grub 2>/dev/null || true
echo QP-SETUP-END | tee /dev/ttyS0
EOS
chmod +x $T/usr/local/sbin/qp-setup.sh
echo QP-PLANTED > /dev/ttyS0 2>/dev/null
`
}
