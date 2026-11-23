package main

import (
	"strings"
)

// envchecks_family.go — OS→family mapping and the desktop-
// expectation heuristics keyed off edition tokens.

// osFamily maps every catalog OS in the provision matrix to its
// package/ecosystem family. "none" = no conventional package
// manager or no POSIX shell (boot tools, firmwares, hobby kernels,
// appliances) — those cases still get the universal + svc checks
// whenever a shell channel exists; the map must cover every matrix
// OS so the absence is a decision, not an omission.
var osFamily = map[string]string{
	// apt — Debian/Ubuntu and the derivative blob
	"abora": "apt", "academix": "apt", "amogos": "apt", "antix": "apt",
	"aosc": "apt", "apodio": "apt", "armbian": "apt", "astralinux": "apt",
	"avlinux": "apt", "backbox": "apt", "backtrack": "apt", "biebian": "apt",
	"blackbuntu": "apt", "blankon": "apt", "bodhi": "apt", "boot-repair": "apt",
	"bosslinux": "apt", "bunsenlabs": "apt", "caelinux": "apt", "caine": "apt",
	"canaima": "apt", "clearndr": "apt", "clonezilla": "apt", "cuerdos": "apt",
	"cyborghawk": "apt", "damn-small-linux": "apt", "debian": "apt",
	"debian-cloud": "apt", "debian-edu": "apt", "deepin": "apt", "devuan": "apt",
	"dietpi": "apt", "dragonos": "apt", "drauger-os": "apt", "drbl": "apt",
	"drweb": "apt", "educaandos": "apt", "edubuntu": "apt", "elementary": "apt",
	"emmabuntus": "apt", "extix": "apt", "eznixos": "apt", "feren-os": "apt",
	"finnix": "apt", "freedombox": "apt", "galliumos": "apt", "gecos": "apt",
	"gnulinex": "apt", "gnu-hurd": "apt", "gparted-live": "apt", "grml": "apt",
	"guadalinex": "apt", "guadalinexedu": "apt", "hamonikr": "apt",
	"hannahmontana": "apt", "jatayuos": "apt", "kali": "apt", "kdeneon": "apt",
	"kicksecure": "apt", "knoppix": "apt", "kubuntu": "apt", "kurumin": "apt",
	"lernstick": "apt", "linuxfx": "apt", "linuxlite": "apt", "linuxmint": "apt",
	"lliurex": "apt", "lmde": "apt", "loc-os": "apt", "lubuntu": "apt",
	"lxle": "apt", "makulu": "apt", "mangaka": "apt", "matriux": "apt",
	"maxlinux": "apt", "metamorphose": "apt", "minino": "apt", "minios": "apt",
	"mobian": "apt", "mofolinux": "apt", "molinux": "apt", "mxlinux": "apt",
	"mythbuntu": "apt", "neptune": "apt", "netrunner": "apt", "nitrux": "apt",
	"nodezero": "apt", "nova": "apt", "openartist": "apt", "openkylin": "apt",
	"openmediavault": "apt", "osgeolive": "apt", "pardus": "apt",
	"parrotsec": "apt", "peppermint": "apt", "peppermintos": "apt",
	"pinguy": "apt", "popos": "apt", "predator-os": "apt", "primtux": "apt",
	"proxmox-backup-server": "apt", "proxmox-datacenter-manager": "apt",
	"proxmox-mail-gateway": "apt", "proxmox-ve": "apt", "pureos": "apt",
	"q4os": "apt", "raspberrypios-desktop": "apt", "redo-rescue": "apt",
	"refracta": "apt", "rescatux": "apt", "rescuezilla": "apt",
	"rhino-linux": "apt", "risios": "apt", "robolinux": "apt", "septor": "apt",
	"siduction": "apt", "slax": "apt", "solydxk": "apt", "sparkylinux": "apt",
	"spirallinux": "apt", "subgraph": "apt", "syslinuxos": "apt", "tails": "apt",
	"tinkeros": "apt", "trisquel": "apt", "truenas-scale": "apt", "tsurugi": "apt",
	"turnkey": "apt", "turnkeylinux": "apt", "tuxedo-os": "apt", "ubuntu": "apt",
	"ubuntu-budgie": "apt", "ubuntuce": "apt", "ubuntucinnamon": "apt",
	"ubuntu-cloud": "apt", "ubuntudde": "apt", "ubuntukylin": "apt",
	"ubuntu-mate": "apt", "ubuntu-server": "apt", "ubuntustudio": "apt",
	"ubuntusway": "apt", "ubuntu-unity": "apt", "ultimate-edition": "apt",
	"umbrelos": "apt", "uwuntu": "apt", "vanillaos": "apt", "vitalinux": "apt",
	"voyager": "apt", "vyos": "apt", "wattos": "apt", "whonix": "apt",
	"wubuntu": "apt", "xebian": "apt", "yunohost": "apt", "zentyal": "apt",
	"zimaos": "apt", "zorin": "apt",
	// dnf — Fedora/RHEL and the yum/dnf/tdnf family
	"alma": "dnf", "alma-cloud": "dnf", "amazonlinux": "dnf", "anolis": "dnf",
	"azurelinux": "dnf", "centos": "dnf", "centos-stream": "dnf",
	"centos-stream-cloud": "dnf", "elastix": "dnf", "endian": "dnf",
	"eurolinux": "dnf", "fedora": "dnf", "fedora-cloud": "dnf",
	"freepbx": "dnf", "fuduntu": "dnf", "issabel": "dnf", "koozali": "dnf",
	"nethserver": "dnf", "nobara": "dnf", "nst": "dnf", "opencloudos": "dnf",
	"openeuler": "dnf", "openmamba": "dnf", "openmandriva": "dnf",
	"oraclelinux": "dnf", "ovirt-node": "dnf", "photonos": "dnf",
	"qubes": "dnf", "rocky-cloud": "dnf", "rockylinux": "dnf",
	"securityonion": "dnf", "springdale": "dnf", "tencentos": "dnf",
	"ultramarine": "dnf", "xcp-ng": "dnf",
	// zypper — openSUSE/SLE family
	"easynas": "zypper", "geckolinux": "zypper", "grommunio": "zypper",
	"harvester": "zypper", "kairos": "zypper", "kamarada": "zypper",
	"life": "zypper", "linkat": "zypper", "openmandriva-rock": "zypper",
	"opensuse": "zypper", "opensuse-aeon": "zypper", "opensuse-cloud": "zypper",
	"opensuse-microos": "zypper", "opensuse-slowroll": "zypper",
	"regataos": "zypper", "vicibox": "zypper",
	// pacman — Arch family
	"antergos": "pacman", "arch-cloud": "pacman", "archbang": "pacman",
	"archcraft": "pacman", "archlinux": "pacman", "arch-linux-gui": "pacman",
	"archman": "pacman", "archstrike": "pacman", "artixlinux": "pacman",
	"athenaos": "pacman", "bbqlinux": "pacman", "biglinux": "pacman",
	"blackarch": "pacman", "blendos": "pacman", "cachyos": "pacman",
	"chimeraos": "pacman", "crystal-linux": "pacman", "ctlos": "pacman",
	"ezarcher": "pacman", "garuda": "pacman", "graphite": "pacman",
	"hefftorlinux": "pacman", "instantos": "pacman", "kaos": "pacman",
	"kdelinux": "pacman", "kiro": "pacman", "mabox": "pacman",
	"maboxlinux": "pacman", "manjaro": "pacman", "nemesis": "pacman",
	"nwg-shell": "pacman", "nyarch": "pacman", "omarchy": "pacman",
	"parabola": "pacman", "rebeccablackos": "pacman", "rebornos": "pacman",
	"steamos": "pacman", "systemrescue": "pacman",
	// apk — Alpine family
	"adelie": "apk", "alpine": "apk", "alpine-cloud": "apk",
	"chimeralinux": "apk", "postmarketos": "apk",
	// everything with its own ecosystem
	"void": "xbps", "calculate-linux": "emerge", "gentoo": "emerge",
	"pentoo": "emerge", "nixos": "nix", "guix": "guix", "solus": "eopkg",
	"altlinux": "aptrpm", "pclinuxos": "aptrpm", "mageia": "urpmi",
	"rosa": "urpmi", "rosalinux": "urpmi", "porteus": "slack",
	"salix": "slack", "slackel": "slack", "slackware": "slack",
	"slint": "slack", "wifislax": "slack", "zenwalk": "slack",
	"openwrt": "opkg", "bastillebsd": "bsdpkg", "bsdrp": "bsdpkg",
	"dragonflybsd": "bsdpkg", "freebsd": "bsdpkg", "freenas": "bsdpkg",
	"furybsd": "bsdpkg", "ghostbsd": "bsdpkg", "hardenedbsd": "bsdpkg",
	"hellosystem": "bsdpkg", "m0n0wall": "bsdpkg", "midnightbsd": "bsdpkg",
	"nomadbsd": "bsdpkg", "opnsense": "bsdpkg", "pfsense": "bsdpkg",
	"t1n1wall": "bsdpkg", "truenas-core": "bsdpkg", "xigmanas": "bsdpkg",
	"openbsd": "openbsd", "minix": "netbsd", "netbsd": "netbsd",
	"omnios": "ips", "openindiana": "ips", "smartos": "ips",
	"tribblix": "ips", "slitaz": "tazpkg", "tinycore": "tce",
	"easyos": "petget", "fatdog64": "petget", "puppylinux": "petget",
	"ubuntu-core": "snap", "bazzite": "ostree", "coreos": "ostree",
	"endless": "ostree", "fedoracore": "ostree", "fedora-coreos": "ostree",
	"gnomeos": "ostree", "haiku": "haiku", "aerynos": "moss",
	"pisilinux": "pisi", "mocaccinoos": "luet", "crux": "crux",
	"gobolinux": "gobo", "ipfire": "pakfire",
	"windows": "windows", "windows-server": "windows",
	"macos": "macos", "macos-golden": "macos",
	// Late additions from the coverage test.
	"xubuntu": "apt", "crunchbang++": "apt", "endeavouros": "pacman",
	"funtoo": "emerge",
	// "none" — no conventional package manager or no POSIX shell:
	// boot tools (memtest86plus, ipxe, ventoy, supergrub2, dban,
	// shredos, ploplinux, hirens, justbrowsing, netboot), exotic
	// kernels (9front/9legacy/plan9/harvey, helenos, toaruos, jnode,
	// kolibrios, menuetos, templeos, shrine, syllable, redoxos,
	// moros, vinix, sortix, asterinas, fiwix, rou2exos, os2warp,
	// aros, sculpt-os, beos, cervus, freedos, reactos, ponyos,
	// recreomatic, lateralus, esfera, vom), Android-likes, live
	// appliances (batocera, lakka, libreelec, daphile, haos,
	// minikube, k3os, rancheros, taloslinux, ubuntu-touch,
	// webos-ose, sailfish-x86, mikrotik-chr, openfiler, smoothwall,
	// peropesis, kaspersky-rescue, t2sde, paldo, openfyde,
	// dahliaos, dynebolic, dragora, 4mlinux, phoenix-os, primeos,
	// remixos, lineageos, openthos) and tiny/bare systems
	// (cirros, flatcar) — universal + svc checks still apply
	// whenever a shell channel exists.
	"4mlinux": "none", "9front": "none", "9legacy": "none",
	"android": "none", "android-x86": "none", "aros": "none",
	"asterinas": "none", "batocera": "none", "beos": "none",
	"blissos": "none", "cervus": "none", "cirros": "none",
	"dahliaos": "none", "daphile": "none", "dban": "none",
	"dragora": "none", "dynebolic": "none", "esfera": "none",
	"fiwix": "none", "flatcar": "none", "freedos": "none",
	"haos": "none", "harvey": "none", "helenos": "none",
	"hirens": "none", "ipxe": "none", "jnode": "none",
	"justbrowsing": "none", "k3os": "none", "kaspersky-rescue": "none",
	"kolibrios": "none", "lakka": "none", "lateralus": "none",
	"libreelec": "none", "lineageos": "none", "memtest86plus": "none",
	"menuetos": "none", "mikrotik-chr": "routeros", "minikube": "none",
	"moros": "none", "netboot": "none", "openfiler": "none",
	"openfyde": "none", "openthos": "none", "os2warp": "none",
	"paldo": "none", "peropesis": "none", "phoenix-os": "none",
	"plan9": "none", "ploplinux": "none", "ponyos": "none",
	"primeos": "none", "rancheros": "none", "reactos": "none",
	"recreomatic": "none", "redoxos": "none", "remixos": "none",
	"rou2exos": "none", "sailfish-x86": "none", "sculpt-os": "none",
	"shredos": "none", "shrine": "none", "smoothwall": "none",
	"sortix": "none", "supergrub2": "none", "syllable": "none",
	"t2sde": "none", "taloslinux": "none", "templeos": "none",
	"toaruos": "none", "ubuntu-touch": "none", "ventoy": "none",
	"vinix": "none", "vom": "none", "webos-ose": "none",
}

// desktopOnlyOS marks OSes whose every variant is a graphical end
// state; DE-named editions reach the same conclusion through the
// token sets below, and a server/minimal/cloud token always wins.
var desktopOnlyOS = map[string]bool{
	"ubuntu": true, "kubuntu": true, "xubuntu": true, "lubuntu": true,
	"ubuntu-mate": true, "ubuntu-budgie": true, "ubuntu-unity": true,
	"ubuntudde": true, "ubuntusway": true, "ubuntukylin": true,
	"ubuntustudio": true, "edubuntu": true, "mythbuntu": true,
	"elementary": true, "zorin": true, "popos": true, "linuxmint": true,
	"deepin": true, "kdeneon": true, "openkylin": true, "hamonikr": true,
	"feren-os": true, "linuxfx": true, "makulu": true, "lxle": true,
	"peppermint": true, "peppermintos": true, "q4os": true,
	"voyager": true, "wattos": true, "wubuntu": true, "xebian": true,
	"uwuntu": true, "ultimate-edition": true, "bodhi": true,
	"steamos": true, "chimeraos": true, "windows": true,
	"windows-server": true, "macos": true, "macos-golden": true,
	"reactos": true, "haiku": true,
}

var desktopTokens = map[string]bool{
	"kde": true, "plasma": true, "gnome": true, "xfce": true,
	"lxqt": true, "lxde": true, "mate": true, "cinnamon": true,
	"budgie": true, "pantheon": true, "dde": true, "ukui": true,
	"cosmic": true, "phosh": true, "sway": true, "hyprland": true,
	"i3": true, "enlightenment": true, "trinity": true, "openbox": true,
	"icewm": true, "fluxbox": true, "jwm": true, "pekwm": true,
	"qtile": true, "awesome": true, "bspwm": true, "dwm": true,
	"labwc": true, "river": true, "wayfire": true, "weston": true,
	"niri": true, "lumina": true, "cde": true, "cutefish": true,
	"lomiri": true, "unity": true, "desktop": true, "workstation": true,
	"graphical": true, "gui": true, "x11": true, "wayland": true,
	"deepin": true, "gnomeos": true, "gamescope": true,
}

var nonDesktopTokens = map[string]bool{
	"server": true, "minimal": true, "netinst": true, "cloud": true,
	"cloudimg": true, "core": true, "cli": true, "headless": true,
	"rescue": true, "docker": true, "container": true, "node": true,
	"iot": true, "embedded": true, "appliance": true, "base": true,
	"boot": true, "console": true, "text": true, "micro": true,
	"jeos": true, "atomic": true, "initrd": true, "pxe": true,
}

func editionTokens(s string) []string {
	f := func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return ' '
	}
	return strings.Fields(strings.Map(f, strings.ToLower(s)))
}

// desktopExpected decides whether the case's honest end state is a
// running graphical session — needed to gate the desktop checks.
func desktopExpected(osName, edition string) bool {
	toks := editionTokens(edition)
	for _, t := range toks {
		if desktopTokens[t] {
			return true
		}
	}
	if !desktopOnlyOS[osName] {
		return false
	}
	for _, t := range toks {
		if nonDesktopTokens[t] {
			return false
		}
	}
	return true
}
