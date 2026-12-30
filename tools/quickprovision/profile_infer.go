package main

import (
	"os"
	"strconv"
	"strings"
)

// inferProvider picks the install strategy for the OS when the
// profile does not pin one: the mainstream unattended-install paths
// first (edition-aware — only Fedora's Server ISO runs anaconda, the
// desktop spins are live images), then the catalog image_type —
// pre-imaged disks boot straight into a seeded system, everything
// else falls back to the "manual" error telling the user to pick a
// provider by hand.
func inferProvider(p *Profile) string {
	if provider, ok := gatedProvider(p); ok {
		return provider
	}
	if provider, ok := staticProviders[p.System.OS]; ok {
		return provider
	}
	if provider, ok := derivativeProviders[p.System.OS]; ok {
		return provider
	}
	// Pre-imaged disks only get nocloud when they actually boot
	// cloud-init: the *-cloud entries plus a small whitelist. Other
	// raw/qcow2 images (fedora-coreos Ignition, dietpi, openwrt,
	// appliances…) would silently produce an unreachable VM.
	os := p.System.OS
	if strings.HasSuffix(os, "-cloud") || os == "amazonlinux" || os == "cirros" {
		return "nocloud-image"
	}
	// Pre-imaged appliances: the download IS the installed system —
	// the run acquires, builds the conf and launches; it completes at
	// first boot, no installer to drive.
	switch catalogImageType(os) {
	case "raw", "qcow2", "ova", "vmdk":
		return "appliance-image"
	}
	// Everything else in the catalog is still useful: obtain the
	// image, build the conf and launch it for a visual install —
	// honest automation for calamares/live distros and self-booting
	// appliances alike. "manual" stays selectable for a hard stop.
	return "visual"
}

// derivativeProviders maps distros that ship a base family's installer
// unchanged to that family's provider — the same mechanism applies
// verbatim, only the branding differs. An entry is only safe when the
// distro literally runs the parent installer: calamares/own-installer
// derivatives must NOT inherit (a wrong preseed/kickstart is worse
// than an honest visual launch).
var derivativeProviders = map[string]string{
	// KDE neon moved to ubuntuFlavourProvider — its installer depends
	// on the channel (user=ubiquity, testing/unstable=subiquity), not
	// just the OS name.
	// LXLE respins Lubuntu 18.04 LTS — ubiquity era.
	"lxle": "ubiquity-preseed",
	// Ubuntu CE stays on the ubiquity-based 22.04 flavour stack.
	"ubuntuce": "ubiquity-preseed",
	// Funtoo is Gentoo by another name — the install is the same
	// stage3 tarball + chroot workflow the gentoo provider drives.
	"funtoo": "gentoo-stage3",
	// xcp-ng deliberately unmapped (VISTA-048): the ISO boots Xen
	// dom0 via multiboot2 — the installer TUI needs the Xen xc
	// interface (xc_interface_open) and the installed dom0 needs
	// the hypervisor to boot, so no unattended provider can drive
	// it under QEMU/KVM without nested virt + UEFI. Falls through
	// to "visual" — the honest launch-for-manual-install path.
}

// staticProviders maps OSes whose install strategy is unconditional
// to their provider. Release/edition-dependent OSes live in
// gatedProvider below so the mapping stays visible at a glance.
var staticProviders = map[string]string{
	"ubuntu-server": "ubuntu-autoinstall",
	// Flavours on the shared flutter/subiquity installer take the
	// same autoinstall path; calamares flavours (kubuntu ≥24.04,
	// lubuntu, ubuntudde, unity) take casper-clone instead.
	"ubuntu":   "ubuntu-desktop-autoinstall",
	"edubuntu": "ubuntu-desktop-autoinstall",
	// Still on ubiquity — Cinnamon held back from the flutter
	// migration; mint, zorin, bodhi and the Ubuntu/Mint-derived
	// respins never shipped the new one.
	"linuxmint":      "ubiquity-preseed",
	"zorin":          "ubiquity-preseed",
	"bodhi":          "ubiquity-preseed",
	"ubuntucinnamon": "ubiquity-preseed",
	// mythbuntu is Ubuntu 16.04-era ubiquity — its live-CD-installer
	// service never completes headless (verified live: the systemd
	// job spins >1h waiting on a display ubiquity can't get on
	// serial). Clone the casper squashfs like the Calamares
	// flavours instead; the provider's firmware-aware bootloader
	// covers its BIOS-only media.
	"mythbuntu": "casper-clone",
	// Photon OS ships photon-os-installer, which reads a JSON
	// kickstart off the ks= kernel parameter — the same seed-boot
	// mechanism as anaconda's inst.ks=.
	"photonos": "photon-kickstart",
	// Solus only ships Calamares live media — clone the dracut
	// dmsquash-live rootfs exactly like the turnkey/casper lanes
	// instead of driving a GUI installer.
	"solus":    "solus-clone",
	"backbox":  "ubiquity-preseed",
	"hamonikr": "ubiquity-preseed",
	// Linux Lite 7.x ships Calamares on casper live media — the
	// automatic-ubiquity args are dead text there (the real lane
	// reached a getty and stalled). Same clone path lubuntu takes.
	"linuxlite": "casper-clone",
	// All ship a Debian-Installer ISO. OMV/Yunohost's own media
	// bakes their preseed in — ours installs the Debian base and
	// the appliance layer belongs to the provision stage.
	"kali":       "debian-preseed",
	"debian-edu": "debian-preseed",
	// Parrot's ISO is a Debian-live image with Calamares — no
	// unattended mode exists, so the provider clones the live
	// squashfs onto the target disk over serial instead.
	"parrotsec":      "parrot-live",
	"canaima":        "debian-preseed",
	"bosslinux":      "debian-preseed",
	"openmediavault": "debian-preseed",
	"yunohost":       "debian-preseed",
	// Calamares flavours on casper live media — no unattended mode, so
	// the provider clones the live squashfs over serial instead. The
	// same mechanism turnkey-clone/parrot-live proved on Debian-live.
	"lubuntu":        "casper-clone",
	"ubuntu-unity":   "casper-clone",
	"ubuntudde":      "casper-clone",
	"ubuntusway":     "casper-clone",
	"turnkey":        "turnkey-live",
	"turnkeylinux":   "turnkey-live",
	"windows":        "windows-autounattend",
	"windows-server": "windows-autounattend",
	// The Qubes installer is anaconda with documented kickstart
	// support.
	"qubes": "anaconda-kickstart",
	// The whole RHEL-family tree runs anaconda — kickstart is
	// distro-agnostic, only the ISO layout is shared. Ultramarine's
	// resolver prefers the -anaconda ISO variant over readymade.
	// Fedora Core 1-6 predates the family but runs the same
	// installer; Security Onion ships an Oracle-Linux anaconda.
	"alma":          "anaconda-kickstart",
	"centos":        "anaconda-kickstart",
	"centos-stream": "anaconda-kickstart",
	"rockylinux":    "anaconda-kickstart",
	"oraclelinux":   "anaconda-kickstart",
	"tencentos":     "anaconda-kickstart",
	"anolis":        "anaconda-kickstart",
	"eurolinux":     "anaconda-kickstart",
	"opencloudos":   "anaconda-kickstart",
	"openeuler":     "anaconda-kickstart",
	"springdale":    "anaconda-kickstart",
	"nethserver":    "anaconda-kickstart",
	"ovirt-node":    "anaconda-kickstart",
	"koozali":       "anaconda-kickstart",
	"ultramarine":   "ultramarine-live",
	"risios":        "ultramarine-live",
	"securityonion": "anaconda-kickstart",
	"freepbx":       "anaconda-kickstart",
	"elastix":       "anaconda-kickstart",
	"issabel":       "anaconda-kickstart",
	"fedoracore":    "anaconda-kickstart",
	// OpenStack-Cloud qcow2 — the only MicroOS variant with
	// cloud-init (NoCloud datasource included). The kvm-and-xen
	// combustion path was implemented but firstboot.target does
	// not fire on the current image (verified via fw_cfg and
	// config-drive boots: straight to login, no dev user).
	"opensuse-microos":           "nocloud-image",
	"proxmox-ve":                 "proxmox-autoinstall",
	"proxmox-backup-server":      "proxmox-autoinstall",
	"proxmox-mail-gateway":       "proxmox-autoinstall",
	"proxmox-datacenter-manager": "proxmox-autoinstall",
	"openbsd":                    "openbsd-autoinstall",
	// HardenedBSD's bsdinstall scriptedpart segfaults and its
	// bsddialog menus eat serial arrow keys — the loader's single-user
	// entry gives a root shell where gpart/tar do the install.
	"freebsd":     "freebsd-shell",
	"hardenedbsd": "hardenedbsd-shell",
	"void":        "void-xbps",
	"gentoo":      "gentoo-stage3",
	"flatcar":     "flatcar-ignition",
	// qcow2 + ignition via -fw_cfg — no install boot at all.
	// (fedoracore is legacy Fedora Core 1-6 — anaconda, handled
	// with the RHEL family above.)
	"fedora-coreos": "coreos-ignition",
	// Elemental install ISO — config_url datasource carries a cloud
	// config with install.auto; the agent AutoInstalls unattended.
	"kairos": "kairos-configurl",
	// Same elemental datasource chain — mode=install writes only the
	// hypervisor (no VIP/cluster), root gets the run key.
	"harvester": "harvester-configurl",
	// cloud-init url datasource → write_files rc.local runs
	// `ros install -f --no-reboot` once (sr0-guarded), ROS_RC on
	// ttyS0, poweroff; install.yaml persists to the state partition.
	"rancheros": "rancheros-configurl",
	// Live root shell — serial-driven nixos-install.
	"nixos": "nixos-serial",
	// No answer file exists — serial-driven pacstrap instead.
	// Parabola's ISO is an archiso twin whose pacstrap pulls its
	// own libre repos.
	"archlinux": "arch-pacstrap",
	"parabola":  "arch-pacstrap",
	// Root shell on the install media + installpkg — serial.
	"slackware": "slackware-live",
	// basestrap is pacstrap's artix twin — serial.
	"artixlinux":      "artix-basestrap",
	"calculate-linux": "calculate-clinstall",
	// Same class as NixOS: declarative `guix system init` driven
	// over the serial root shell — kernel/initrd live under
	// /gnu/store paths parsed out of the ISO's grub.cfg.
	"guix": "guix-serial",
	// Serial sysinst on the boot-com companion ISO → shell →
	// manual set extraction (the documented headless path).
	"netbsd": "netbsd-sets",
	// `install image` is a fixed question sequence — the live
	// config (dhcp+ssh+key) is copied into the installed image.
	"vyos": "vyos-live",
	// Raw image, already-installed — serial console gives a root
	// shell; first-boot config (dropbear+dhcp) is driven there.
	"openwrt": "openwrt-serial",
	// recoveryOS has no serial console — the HMP monitor drives the
	// OpenCore picker, recovery Terminal (eraseDisk+startosinstall),
	// the install reboots and a second recovery pass that writes the
	// user/SSH/.AppleSetupDone payload before first boot.
	"macos": "macos-recovery",
	// Pre-imaged SSH-ready golden qcow2 (cocoon-macos) lives inside
	// macos as golden-<release> variants — gatedProvider routes them.
	// CHR ships serial console — the first-login dialog is fixed;
	// ssh key + dhcp + identity land via a fetched .rsc.
	"mikrotik-chr": "routeros-chr",
	// ----------------------------------------------------------------
	// live-clone: Linux live media whose installer (calamares/miso/
	// alterator/own) has no unattended mode — the live rootfs IS the
	// installed system, so the provider clones it onto the target
	// disk over serial. NOT mapped: non-Linux systems (haiku,
	// kolibrios, reactos, redoxos, openindiana, ghostbsd, furybsd,
	// android/lineageos/remixos — no POSIX userspace for wait-ssh),
	// amnesic-by-design tails, frugal tinycore, ostree media
	// (endless, bazzite, fedora atomic spins — a cloned rootfs
	// cannot boot the rpm-ostree chain), appliance daphile,
	// meta-distro t2sde and the supergrub2 rescue tool — those stay
	// visual as an honest gap, documented in docs/provisioning.md.
	// archiso-family (merged-root clone via autologin shell):
	"manjaro":        "live-clone",
	"garuda":         "live-clone",
	"cachyos":        "live-clone",
	"archman":        "live-clone",
	"arch-linux-gui": "live-clone",
	"antergos":       "live-clone",
	"biglinux":       "live-clone",
	"eznixos":        "live-clone",
	"nemesis":        "live-clone",
	"nyarch":         "live-clone",
	"hefftorlinux":   "live-clone",
	"justbrowsing":   "live-clone",
	// debian-live family (boot=live + init=/bin/sh):
	"deepin":       "live-clone",
	"openkylin":    "live-clone",
	"pardus":       "live-clone",
	"pureos":       "live-clone",
	"siduction":    "live-clone",
	"solydxk":      "live-clone",
	"sparkylinux":  "live-clone",
	"spirallinux":  "live-clone",
	"syslinuxos":   "live-clone",
	"emmabuntus":   "live-clone",
	"lliurex":      "live-clone",
	"loc-os":       "live-clone",
	"lmde":         "live-clone",
	"minios":       "live-clone",
	"q4os":         "live-clone",
	"predator-os":  "live-clone",
	"peppermint":   "live-clone",
	"peppermintos": "live-clone",
	"lernstick":    "live-clone",
	"grml":         "live-clone",
	"finnix":       "live-clone",
	// Abora OS is a NixOS remaster — its ISO is stock NixOS media
	// (NIX_STORE.SQUASHFS + /boot/nix/store kernel pair, VERSION.TXT
	// carries the Abora release). There is no cloneable rootfs
	// squashfs, so live-clone died at prepare looking for vmlinuz
	// (abora-latest-cosmic FAIL_PROVIDER). nixos-serial is
	// the pipeline's real install path for this media family.
	"abora":     "nixos-serial",
	"robolinux": "live-clone",
	// dracut/dmsquash family (init=/bin/sh into the live rootfs):
	"nobara":       "live-clone",
	"openmandriva": "live-clone",
	"rosa":         "live-clone",
	"rosalinux":    "live-clone",
	"pclinuxos":    "live-clone",
	"mageia":       "live-clone",
	"fuduntu":      "live-clone",
	// openSUSE-kiwi live family:
	"geckolinux": "live-clone",
	"kamarada":   "live-clone",
	"regataos":   "live-clone",
	"vicibox":    "live-clone",
	"grommunio":  "kiwi-raw",
	// antiX/modular slackware + misc linux lives:
	"antix":        "live-clone",
	"mxlinux":      "live-clone",
	"slackel":      "live-clone",
	"slax":         "live-clone",
	"porteus":      "live-clone",
	"adelie":       "live-clone",
	"chimeralinux": "live-clone",
	"mocaccinoos":  "live-clone",
	"pentoo":       "live-clone",
	"altlinux":     "live-clone",
	"pisilinux":    "live-clone",
	"clearndr":     "live-clone",
	"armbian":      "live-clone",
	// knoppix's cloop+minirt layout has no shared-extractor spelling —
	// dedicated serial poor-man's-install provider.
	"knoppix": "knoppix-clone",
	// k3os: documented k3os.install.* cmdline contract + config.yaml
	// url — same shape as rancheros-configurl.
	"k3os": "k3os-configurl",
	// historic ubuntu/debian respins — same clone contract, kept
	// because an archived ISO can still provision.
	"gnulinex":      "live-clone",
	"guadalinex":    "live-clone",
	"hannahmontana": "live-clone",
	"kurumin":       "live-clone",
	"molinux":       "live-clone",
	"minino":        "live-clone",
	"nova":          "live-clone",
	"cuerdos":       "live-clone",
	// casper-clone: Ubuntu casper live media (same contract as
	// lubuntu/ubuntu-unity — the clone path already proven there).
	"popos":       "casper-clone",
	"rhino-linux": "casper-clone",
	"rescuezilla": "casper-clone",
	"galliumos":   "casper-clone",
	"gecos":       "casper-clone",
	"pinguy":      "casper-clone",
	"caelinux":    "casper-clone",
	"caine":       "casper-clone",
	// elementary 8.x: textbook casper media — /casper carries
	// filesystem.squashfs + initrd.lz + vmlinuz. (probe-verified
	// ISO9660, 2026-11-23). Its own installer is GUI-only; the
	// casper squashfs IS the installed system.
	"elementary": "casper-clone",
	// ----------------------------------------------------------------
	// Probe-verified additions (remote ISO9660 layout check, 2026-11):
	// every entry below was confirmed to ship the matching live/installer
	// layout — the provider's prepare step re-validates it on the real
	// ISO and fails honestly if a respin changes the layout.
	//
	// archiso family — kernel+initramfs under */boot/x86_64 (the fuzzy
	// dirMatch accepts custom basedirs like blackarch//instos/):
	"endeavouros":   "live-clone",
	"archbang":      "live-clone",
	"archcraft":     "live-clone",
	"archstrike":    "live-clone",
	"crystal-linux": "live-clone",
	"nwg-shell":     "live-clone",
	"ctlos":         "live-clone",
	"blackarch":     "live-clone",
	"instantos":     "live-clone",
	// casper/ dir — Debian-family by definition, so casper-clone's
	// apt-based chroot works; its dir-scan covers initrd/initrd.gz/lz.
	"wubuntu":        "casper-clone",
	"rebeccablackos": "casper-clone",
	"vitalinux":      "casper-clone",
	"linkat":         "casper-clone",
	"primtux":        "casper-clone",
	"blackbuntu":     "casper-clone",
	"osgeolive":      "casper-clone",
	"boot-repair":    "casper-clone",
	"openartist":     "casper-clone",
	"apodio":         "casper-clone",
	"drweb":          "casper-clone",
	"nodezero":       "casper-clone",
	// feren-os has a casper/ dir but is Fedora-based — live-clone's
	// casper family is package-manager agnostic (casper-clone is apt-only).
	"feren-os": "live-clone",
	// debian-live family — /live/vmlinuz + /live/initrd.img, boot=live:
	"bunsenlabs":   "live-clone",
	"crunchbang++": "live-clone",
	"gparted-live": "live-clone",
	"xebian":       "live-clone",
	"matriux":      "live-clone",
	"blankon":      "live-clone",
	"dynebolic":    "live-clone",
	"septor":       "live-clone",
	"metamorphose": "live-clone",
	// Astra Linux CE is Debian-derived but its installer is the
	// alterator front-end, NOT d-i — preseed/url is ignored entirely
	// and the run parks on the EULA dialog forever
	// (astralinux-latest await-install 1h30m). Same class as
	// altlinux server → visual, the honest manual-install path.
	"astralinux": "visual",
	// ----------------------------------------------------------------
	// Second probe-verified batch — same evidence rule: the ISO9660
	// layout was read off the real media before mapping.
	//
	// archiso respins — standard names (rebornos) or single
	// flavour-suffixed pairs the extractLivePair fallback resolves
	// (omarchy t2, ultimate-edition zen, athenaos aegis).
	"omarchy":          "live-clone",
	"ultimate-edition": "live-clone",
	"athenaos":         "live-clone",
	"rebornos":         "live-clone",
	// sysresccd ships vmlinuz + sysresccd.img under its own basedir —
	// liveBootCands names it and isoLiveBasedir feeds archisobasedir.
	"systemrescue": "live-clone",
	// debian-live /live/ + boot=live — raspbian-desktop and vanillaos
	// carry the versioned kernel/initrd twins; exact wants still win.
	"raspberrypios-desktop": "live-clone",
	"neptune":               "live-clone",
	"vanillaos":             "live-clone",
	// amogos keeps the antiX modular stack under /linux/boot/.
	"amogos": "live-clone",
	// ----------------------------------------------------------------
	// Third probe-verified batch (ISO9660 range-request layout check,
	// 2026-11-23 — prov-e2e/iso-layout-probe.py + iso-dir-ls.py):
	// every entry ships the live rootfs its provider clones.
	//
	// debian-live /live/ + boot=live — kernel/initrd pairs verified
	// inside /live (versioned twins resolved by extractLivePair):
	"mofolinux":   "live-clone", // antiX-family, vmlinuz.+initrd.img exact
	"extix":       "live-clone", // vmlinuz.+initrd.img exact
	"jatayuos":    "live-clone", // deb13 pair vmlinuz_6_12*/initrd_img_6_12*
	"makulu":      "live-clone", // vmlinuz.+initrd.img exact
	"drbl":        "live-clone", // diskless-boot cluster live, exact pair
	"clonezilla":  "live-clone", // live pair + freedos/ipxe payloads
	"rescatux":    "live-clone", // antiX respin, vmlinuz_4_19*_amd64 pair
	"refracta":    "live-clone", // refracta8.3 isohybrid, exact pair
	"redo-rescue": "live-clone", // pair at ISO root + /live squashfs
	// casper-layout media with kernel under /boot named
	// kernel./initramfs. — live-clone's casper family boot=casper
	// finds the /casper squashfs (provider candidate added).
	"netrunner": "live-clone",
	"nitrux":    "live-clone",
	// antiX modular stack: /antix/{vmlinuz.,initrd.gz,linuxfs.}
	// — same shape the "antiX" modular candidate already matches.
	"avlinux": "live-clone",
}

// gatedProvider resolves providers for OSes whose strategy depends
// on the release or edition; ok=false falls through to the static
// map and the pre-imaged/visual fallbacks.

func gatedProvider(p *Profile) (provider string, ok bool) {
	if provider, hit := ubuntuFlavourProvider(p.System.OS, p.System.Release); hit {
		return provider, true
	}
	if p.System.OS == "macos" && strings.HasPrefix(p.System.Release, "golden-") {
		// Pre-imaged SSH-ready golden qcow2 (cocoon-macos) — no
		// install at all; a password bootstrap bridges the run key.
		return "macos-golden", true
	}
	switch p.System.OS {
	case "debian":
		// Only the installer ISOs run d-i; the DE editions are
		// calamares live images — clone the live rootfs instead.
		switch p.System.Edition {
		case "", "netinst", "standard":
			return "debian-preseed", true
		default:
			return "live-clone", true
		}
	case "debian-cloud":
		// Debian's "nocloud" edition is a cloud-init-less image by
		// upstream design ("mostly useful for testing the build
		// process itself"): verified on the debian-11 nocloud qcow2 —
		// no cloud-init, not even an sshd binary, serial root login
		// only. Seeding it with a NoCloud drive would burn the full
		// wait-ssh timeout on an unreachable VM; the honest ceiling is
		// acquire+launch. genericcloud carries cloud-init and takes
		// the NoCloud seed.
		if p.System.Edition == "nocloud" {
			return "appliance-image", true
		}
		return "nocloud-image", true
	case "devuan":
		// Only the netinstall ISO runs d-i; the desktop-live the
		// catalog defaults to is refractainstaller on a live rootfs.
		if p.System.Edition == "netinst" {
			return "debian-preseed", true
		}
		return "live-clone", true
	case "trisquel":
		// Only the netinst ISO runs d-i; the DE editions are live.
		if p.System.Edition == "netinst" {
			return "debian-preseed", true
		}
		return "live-clone", true
	case "canaima":
		// 8.4 ships the Debian-installer ISO (d-i + preseed); 9.0
		// moved to Fedora — the wakupe live media has no d-i at
		// all, so debian-preseed just boots the live session to a
		// login prompt with sshd never installed (canaima-9.0-gnome
		// died exactly there at wait-ssh). The Fedora LiveOS
		// squashfs/rootfs.img layout is already in live-clone's
		// hunt list.
		if strings.HasPrefix(p.System.Release, "9") {
			return "live-clone", true
		}
		return "debian-preseed", true
	case "fedora":
		// Spins/Workstation resolve to live media — only installer
		// ISOs run anaconda unattended: the Server DVD or the
		// Everything netinst. The atomic spins (Silverblue/Kinoite/
		// *-Atomic) are ostree images — cloning their live rootfs
		// yields a system with no working rpm-ostree boot chain.
		switch p.System.Edition {
		case "Server", "Everything":
			return "anaconda-kickstart", true
		case "Silverblue", "Kinoite", "Onyx", "Sericea", "COSMIC-Atomic",
			"Budgie-Atomic", "Sway-Atomic", "KDE_Mobile":
			return "visual", true
		default:
			return "live-clone", true
		}
	case "mageia":
		// Only the classic DVD runs drakx auto_inst; the Live media
		// is a dracut live rootfs the clone lane handles.
		if p.System.Edition == "DVD" {
			return "mageia-autoinst", true
		}
		return "live-clone", true
	case "gentoo":
		// The livegui DVD is a full live rootfs — clone it; minimal/""
		// fall through to the static gentoo-stage3 mapping.
		if p.System.Edition == "livegui" {
			return "live-clone", true
		}
	case "voyager":
		// The Debian edition is a debian-live medium; the LTS tracks
		// Xubuntu's casper layout.
		if p.System.Edition == "debian" {
			return "live-clone", true
		}
		return "casper-clone", true
	case "altlinux":
		// ALT's server ISO is an alterator installer-only image —
		// no live rootfs to clone. Workstation/simply/kworkstation/
		// education ship live media.
		if p.System.Edition == "server" {
			return "visual", true
		}
	case "rosa":
		// ROSA.FRESH "server" is NOT an anaconda netinst — the ISO
		// is dracut live media (LIVEOS/SQUASHFS.IMG + vmlinuz0/
		// initrd0.img at root, verified over HTTP range on 13.0).
		// anaconda-kickstart died looking for images/pxeboot
		// (rosa-13-0-server FAIL_PROVIDER); route it to the same
		// live-clone the desktop editions already get.
		if p.System.Edition == "server" {
			return "live-clone", true
		}
	case "opensuse", "opensuse-slowroll":
		// MicroOS needs combustion, a different mechanism.
		if p.System.Release != "microos" {
			return "opensuse-autoyast", true
		}
	case "alpine":
		// The unattended ssh_key URL param needs mkinitfs ≥ ~3.19.
		if alpineReleaseOK(p.System.Release) {
			return "alpine-unattended", true
		}
	case "turnkey", "turnkeylinux":
		// ≤18.x ships di-live — debconf-driven, no unattended mode —
		// so the provider clones the live squashfs like parrot-live.
		// 19+ has tkl-installer --unattended → static turnkey-live.
		// Unknown tags ("latest", "") count as current → 19 path.
		if !releaseAtLeast(p.System.Release, 19, 0) {
			return "turnkey-clone", true
		}
	case "freepbx":
		// PBX17 moved to Sangoma's Debian (SNGDEB) media — d-i takes
		// our preseed; 15/16 are still CentOS anaconda.
		if p.System.Release == "17" {
			return "debian-preseed", true
		}
	case "elastix":
		// Elastix's current download IS debian-amd64-netinst renamed —
		// anaconda can never run on it; the elastix stack itself is a
		// post-install package layer.
		return "debian-preseed", true
	}
	return "", false
}

// ubuntuFlavourProvider resolves the *buntu desktop flavours, whose
// installer changed mid-stream between ubiquity, Calamares and the
// flutter/subiquity autoinstaller.

func ubuntuFlavourProvider(os, release string) (provider string, ok bool) {
	switch os {
	case "ubuntu-budgie", "xubuntu", "ubuntu-mate", "ubuntukylin":
		// These flavours switched installer mid-stream: ubiquity up to
		// 23.04, the flutter/subiquity installer from 23.10.
		if releaseAtLeast(release, 23, 10) {
			return "ubuntu-desktop-autoinstall", true
		}
		return "ubiquity-preseed", true
	case "ubuntustudio":
		// Studio ran Calamares (KDE era, 20.10–23.04) between the
		// Xfce-era Ubiquity and the flutter installer — that window
		// is not automatable.
		if releaseAtLeast(release, 23, 10) {
			return "ubuntu-desktop-autoinstall", true
		}
		if releaseAtLeast(release, 20, 10) {
			// Calamares window — casper live media, clone the squashfs.
			return "casper-clone", true
		}
		return "ubiquity-preseed", true
	case "kubuntu":
		// Ubiquity through 23.10, Calamares from 24.04 — never the
		// flutter installer.
		if releaseAtLeast(release, 24, 4) {
			return "casper-clone", true
		}
		return "ubiquity-preseed", true
	case "kdeneon":
		// The user channel still rides the 22.04 LTS base (ubiquity);
		// testing/unstable track current Ubuntu development where
		// subiquity replaced ubiquity — automatic-ubiquity is a dead
		// cmdline there and the live session just idles at a getty
		// (seen live on kdeneon-testing-bigscreen: zero disk writes,
		// casper preseed fetch dies on the preseed/url= token).
		if release == "testing" || release == "unstable" {
			return "ubuntu-desktop-autoinstall", true
		}
		return "ubiquity-preseed", true
	}
	return "", false
}

// alpineReleaseOK gates the unattended provider to the verified
// range. Lower bound: mkinitfs ≥ v3.19 for the apkovl flow. Upper
// bound: v3.23+ BREAKS inside setup-alpine — apk trigger scripts
// die with "fchdir: Not a directory"/error 127 on real KVM runs
// (v3.22 installs cleanly end-to-end, v3.23 and v3.24 both rc=1).
// Until upstream is re-verified, newer releases fall back to visual
// rather than burn a download on a guaranteed failure.

func alpineReleaseOK(release string) bool {
	r := strings.TrimPrefix(release, "v")
	parts := strings.SplitN(r, ".", 3)
	if len(parts) < 2 {
		return release == "" || release == "latest"
	}
	minor, err := strconv.Atoi(parts[1])
	return parts[0] == "3" && err == nil && minor >= 19 && minor <= 22
}

// releaseAtLeast parses the leading "N.N[.P]" of a release tag and
// reports whether it is ≥ major.minor — used to gate flavours that
// swapped installers mid-history. Unknown tags ("latest", "") count
// as current, i.e. the newest installer.

func releaseAtLeast(release string, major, minor int) bool {
	parts := strings.SplitN(release, ".", 3)
	if len(parts) < 2 {
		return true
	}
	a, errA := strconv.Atoi(parts[0])
	b, errB := strconv.Atoi(parts[1])
	if errA != nil || errB != nil {
		return true
	}
	return a > major || (a == major && b >= minor)
}

// catalogImageType resolves the entry's declared image_type from the
// shipped catalog — DataFile walks dev-tree and packaged layouts.

func catalogImageType(osName string) string {
	type entry struct {
		OS        string `json:"os"`
		ImageType string `json:"image_type"`
	}
	var cat struct {
		Entries []entry `json:"entries"`
	}
	b, err := os.ReadFile(dataFile("catalog", "data", "catalog.json"))
	if err != nil {
		return ""
	}
	if jsonUnmarshal(b, &cat) != nil {
		return ""
	}
	for _, e := range cat.Entries {
		if e.OS == osName {
			return e.ImageType
		}
	}
	return ""
}
