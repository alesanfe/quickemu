// profile.go: MachineProfile — the declarative input a run resolves
// against the catalog. TOML, matching the .conf → TOML migration; the
// cloud-init user-data it produces is YAML but that is output, not
// input.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// Profile is the apiVersion-1 machine automation profile. Field names
// mirror the MachineProfile kind in the design doc; only the subset
// the engine actually consumes is modelled — unknown keys are ignored
// so profiles can grow ahead of the engine.
type Profile struct {
	sourcePath string // file the profile was loaded from (resume needs it)
	Profile    struct {
		Name        string `toml:"name"`
		Description string `toml:"description"`
	} `toml:"profile"`
	System struct {
		OS      string `toml:"os"`
		Release string `toml:"release"`
		Edition string `toml:"edition"`
		Arch    string `toml:"arch"`
	} `toml:"system"`
	Machine struct {
		CPUs     int    `toml:"cpus"`
		RAM      string `toml:"ram"`
		DiskSize string `toml:"disk_size"`
		SSHPort  int    `toml:"ssh_port"`
		Boot     string `toml:"boot"` // efi|legacy|secure — empty keeps the conf default
	} `toml:"machine"`
	Identity struct {
		Hostname          string   `toml:"hostname"`
		Username          string   `toml:"username"`
		Password          string   `toml:"password"`
		PasswordEnv       string   `toml:"password_env"`
		SSHKeyFile        string   `toml:"ssh_key_file"`
		SSHAuthorizedKeys []string `toml:"ssh_authorized_keys"`
		AllowPwAuth       bool     `toml:"allow_pw_auth"`
	} `toml:"identity"`
	Locale struct {
		Lang     string `toml:"lang"`
		Keyboard string `toml:"keyboard"`
		Timezone string `toml:"timezone"`
	} `toml:"locale"`
	Automation struct {
		Provider           string `toml:"provider"`
		InstallTimeoutMin  int    `toml:"install_timeout_min"`
		SSHTimeoutMin      int    `toml:"ssh_timeout_min"`
		AllowVisualInstall bool   `toml:"allow_visual_install"`
	} `toml:"automation"`
	Provision struct {
		Packages []string `toml:"packages"`
		Services []string `toml:"services"`
		Files    []struct {
			Source      string `toml:"source"`
			Destination string `toml:"destination"`
			Mode        string `toml:"mode"`
			Owner       string `toml:"owner"`
		} `toml:"files"`
		Commands []struct {
			Name string `toml:"name"`
			Run  string `toml:"run"`
			As   string `toml:"as"`
		} `toml:"commands"`
	} `toml:"provision"`
	Verify   []VerifyCheck `toml:"verify"`
	Finalize struct {
		Shutdown bool   `toml:"shutdown"`
		Snapshot string `toml:"snapshot"`
	} `toml:"finalize"`
}

// VerifyCheck is one post-installation check run over SSH. Type is
// "command" today — the fields below already express the typed model
// (severity, timeout, retry, dependencies) the UI check catalogue
// consumes.
type VerifyCheck struct {
	Name string `toml:"name"`
	// Type is "command" (default — run/expect) or a typed check the
	// engine compiles to a guest command: "service" (systemd state),
	// "file" (exists/contains/mode), "port" (TCP probe), "http" (curl).
	Type   string `toml:"type"`
	Run    string `toml:"run"`
	Expect string `toml:"expect"`
	// Typed parameters — only meaningful for their type.
	Service  string `toml:"service"`
	State    string `toml:"state"`    // active|enabled (service)
	Path     string `toml:"path"`     // file
	Contains string `toml:"contains"` // file content grep
	Mode     string `toml:"mode"`     // file octal mode, e.g. "600"
	Host     string `toml:"host"`     // port/http (default 127.0.0.1)
	Port     int    `toml:"port"`
	URL      string `toml:"url"`
	// Metric checks compare a numeric guest reading against a
	// threshold — metric names the reading (cpu-count, mem-total-mb,
	// mem-avail-mb, disk-free-pct, inode-free-pct, load1), op the
	// comparison (< <= > >= == !=) and value the threshold.
	Metric string  `toml:"metric"`
	Op     string  `toml:"op"`
	Value  float64 `toml:"value"`
	// platforms restricts the check to guest OS families
	// (linux|windows|macos); a check that doesn't match resolves to
	// "notApplicable" without executing.
	Platforms []string `toml:"platforms"`
	// severity drives run outcome: "required" (default) fails the
	// run, "warning" and "info" are reported but never fail it.
	Severity string `toml:"severity"`
	// timeout_sec bounds the remote command (default 60 — an
	// unbounded check could wedge the run); retries re-attempts a
	// failed check before it's declared failed/timedOut.
	TimeoutSec int `toml:"timeout_sec"`
	Retries    int `toml:"retries"`
	// needs names earlier checks that must pass before this one
	// runs — a failed/blocked dependency marks it "blocked", so a
	// dead ssh-alive doesn't report ten phantom failures.
	Needs []string `toml:"needs"`
}

// loadProfile reads + validates a TOML profile, applying defaults for
// anything omitted. Validation only rejects what would make a run
// nonsensical — capability checks (does this OS support the provider)
// happen at plan time when the catalog is consulted.
func loadProfile(path string) (*Profile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p Profile
	if err := toml.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if abs, err := filepath.Abs(path); err == nil {
		p.sourcePath = abs
	}
	if p.System.OS == "" {
		return nil, fmt.Errorf("system.os is required")
	}
	if p.System.Release == "" {
		return nil, fmt.Errorf("system.release is required")
	}
	if p.System.Arch == "" {
		p.System.Arch = "amd64"
	}
	if p.Profile.Name == "" {
		p.Profile.Name = p.System.OS + "-" + p.System.Release
	}
	if p.Identity.Hostname == "" {
		p.Identity.Hostname = p.Profile.Name
	}
	// Always scrub — an explicit hostname= in the TOML reaches shell
	// (proxmox firstboot), Nix (nixos config) and XML renderers;
	// safeHostname keeps only DNS-safe chars so "a; rm -rf /" or a
	// quote/backtick can't inject into the guest.
	p.Identity.Hostname = safeHostname(p.Identity.Hostname)
	if p.Identity.Username == "" {
		p.Identity.Username = "quickemu"
	}
	// Same rule as the hostname: the name lands unquoted in shell
	// (useradd, preseed late_command), Nix attrnames, sudoers paths
	// and JSON — keep only the POSIX-login subset everywhere.
	p.Identity.Username = safeUsername(p.Identity.Username)
	// Locale fields reach shell (zoneinfo ln -sf), YAML answer files,
	// Nix strings, kickstart and the quickemu conf — all unquoted.
	// Restrict each to its real-world charset (QP-SEC-004/005).
	p.Locale.Lang = safeLocale(p.Locale.Lang)
	p.Locale.Keyboard = safeKeymap(p.Locale.Keyboard)
	p.Locale.Timezone = safeZone(p.Locale.Timezone)
	p.Machine.RAM = safeAlnum(p.Machine.RAM)
	p.Machine.DiskSize = safeAlnum(p.Machine.DiskSize)
	p.Machine.Boot = safeAlnum(p.Machine.Boot)
	// A password is typed verbatim into serial dialogs (vyos,
	// routeros) — CR/LF would inject extra answers into the
	// conversation. No legitimate password needs them here.
	p.Identity.Password = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, p.Identity.Password)
	// authorized_keys lines support leading OPTIONS (command=, env=,
	// from=) — a crafted "key" could smuggle `command="…"` into every
	// guest's authorized_keys. Keep only the strict
	// "type base64 [comment]" shape (QP-SEC-004).
	p.Identity.SSHAuthorizedKeys = cleanSSHKeys(p.Identity.SSHAuthorizedKeys)
	// GUEST-06: password_env keeps secrets out of the TOML — the
	// value is resolved from the process environment at load time so
	// answer-file rendering stays unchanged.
	if p.Identity.Password == "" && p.Identity.PasswordEnv != "" {
		p.Identity.Password = os.Getenv(p.Identity.PasswordEnv)
	}
	if p.Machine.CPUs <= 0 {
		p.Machine.CPUs = 2
	}
	if p.Machine.RAM == "" {
		p.Machine.RAM = "4G"
	}
	if p.Automation.Provider == "" || p.Automation.Provider == "auto" {
		p.Automation.Provider = inferProvider(&p)
	}
	if p.Automation.InstallTimeoutMin <= 0 {
		p.Automation.InstallTimeoutMin = 45
	}
	if p.Automation.SSHTimeoutMin <= 0 {
		p.Automation.SSHTimeoutMin = 15
	}
	if err := validateProfile(&p); err != nil {
		return nil, err
	}
	return &p, nil
}

// validateProfile enforces the semantic contract AUT-TOML-004 asks
// for — syntax-level problems the TOML parser can't see. Sanitization
// above already ran, so values here are canonical.
func validateProfile(p *Profile) error {
	// machine.boot is a closed enum; anything else would silently keep
	// the conf default and surprise the user who asked for legacy.
	switch p.Machine.Boot {
	case "", "efi", "legacy", "secure":
	default:
		return fmt.Errorf("machine.boot must be efi, legacy or secure (got %q)",
			p.Machine.Boot)
	}
	if p.Machine.SSHPort < 0 || p.Machine.SSHPort > 65535 {
		return fmt.Errorf("machine.ssh_port must be 0 (auto) or 1-65535 (got %d)",
			p.Machine.SSHPort)
	}
	// password_env names an environment variable — anything outside
	// the POSIX identifier set can never resolve.
	if p.Identity.PasswordEnv != "" &&
		!regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(p.Identity.PasswordEnv) {
		return fmt.Errorf("identity.password_env %q is not a valid variable name",
			p.Identity.PasswordEnv)
	}
	// provision.files: destination is a guest-absolute path, mode an
	// octal permission, and no two entries may claim the same target.
	seenDest := map[string]bool{}
	modeRe := regexp.MustCompile(`^[0-7]{3,4}$`)
	for i, f := range p.Provision.Files {
		if f.Source == "" {
			return fmt.Errorf("provision.files[%d].source is required", i)
		}
		if !strings.HasPrefix(f.Destination, "/") {
			return fmt.Errorf("provision.files[%d].destination %q must be an absolute guest path",
				i, f.Destination)
		}
		if f.Destination == "/" {
			return fmt.Errorf("provision.files[%d].destination refuses to target /", i)
		}
		if seenDest[f.Destination] {
			return fmt.Errorf("provision.files[%d].destination %q is declared twice",
				i, f.Destination)
		}
		seenDest[f.Destination] = true
		if f.Mode != "" && !modeRe.MatchString(f.Mode) {
			return fmt.Errorf("provision.files[%d].mode %q must be octal (e.g. 0644)",
				i, f.Mode)
		}
		// owner lands inside `chown <owner> <dest>` on the guest —
		// user[:group] with POSIX name chars only, nothing shell-ish.
		if f.Owner != "" &&
			!regexp.MustCompile(`^[A-Za-z0-9_.-]+(:[A-Za-z0-9_.-]+)?$`).
				MatchString(f.Owner) {
			return fmt.Errorf("provision.files[%d].owner %q must be user[:group]",
				i, f.Owner)
		}
	}
	// provision.commands: name is the event/log identity — required
	// and unique; run is the payload — empty commands are dead weight.
	seenCmd := map[string]bool{}
	for i, c := range p.Provision.Commands {
		if strings.TrimSpace(c.Name) == "" {
			return fmt.Errorf("provision.commands[%d].name is required", i)
		}
		if seenCmd[c.Name] {
			return fmt.Errorf("provision.commands[%d].name %q is declared twice",
				i, c.Name)
		}
		seenCmd[c.Name] = true
		if strings.TrimSpace(c.Run) == "" {
			return fmt.Errorf("provision.commands[%d] (%s) has an empty run",
				i, c.Name)
		}
		// `as` becomes `sudo -u <as>` — a bare account name, never a
		// flag or expression.
		if c.As != "" &&
			!regexp.MustCompile(`^[A-Za-z0-9_.-]+$`).MatchString(c.As) {
			return fmt.Errorf("provision.commands[%d] (%s) as %q is not a valid account name",
				i, c.Name, c.As)
		}
	}
	// verify: a check without a name can't be reported; expect is a
	// substring match (documented), so only emptiness of `run` matters.
	seenChk := map[string]bool{}
	for i, v := range p.Verify {
		if strings.TrimSpace(v.Name) == "" {
			return fmt.Errorf("verify[%d].name is required", i)
		}
		if seenChk[v.Name] {
			return fmt.Errorf("verify[%d].name %q is declared twice", i, v.Name)
		}
		seenChk[v.Name] = true
		switch v.Type {
		case "", "command":
			if strings.TrimSpace(v.Run) == "" {
				return fmt.Errorf("verify[%d] (%s) has an empty run", i, v.Name)
			}
		case "manual":
			// Human review point — never executed, never fails; run
			// may carry instructions for the operator.
		case "metric":
			if metricCmd(v.Metric) == "" {
				return fmt.Errorf("verify[%d] (%s) unknown metric %q — cpu-count|mem-total-mb|mem-avail-mb|disk-free-pct|inode-free-pct|load1",
					i, v.Name, v.Metric)
			}
			switch v.Op {
			case "<", "<=", ">", ">=", "==", "!=":
			default:
				return fmt.Errorf("verify[%d] (%s) metric needs op < <= > >= == !=", i, v.Name)
			}
			if v.Value == 0 && v.Op != "!=" {
				return fmt.Errorf("verify[%d] (%s) metric needs a nonzero value= threshold", i, v.Name)
			}
		case "service":
			if v.Service == "" || (v.State != "" && v.State != "active" && v.State != "enabled") {
				return fmt.Errorf("verify[%d] (%s) type service needs service= and state active|enabled", i, v.Name)
			}
		case "file":
			if v.Path == "" {
				return fmt.Errorf("verify[%d] (%s) type file needs path=", i, v.Name)
			}
		case "port":
			if v.Port <= 0 || v.Port > 65535 {
				return fmt.Errorf("verify[%d] (%s) type port needs port= 1-65535", i, v.Name)
			}
		case "http":
			if v.URL == "" && v.Port <= 0 {
				return fmt.Errorf("verify[%d] (%s) type http needs url= or port=", i, v.Name)
			}
		default:
			return fmt.Errorf("verify[%d] (%s) unknown type %q — command|service|file|port|http|manual|metric",
				i, v.Name, v.Type)
		}
		for _, pl := range v.Platforms {
			switch pl {
			case "linux", "windows", "macos":
			default:
				return fmt.Errorf("verify[%d] (%s) unknown platform %q — linux|windows|macos",
					i, v.Name, pl)
			}
		}
		switch v.Severity {
		case "", "required", "warning", "info":
		default:
			return fmt.Errorf("verify[%d] (%s) severity %q is not required|warning|info",
				i, v.Name, v.Severity)
		}
		if v.TimeoutSec < 0 {
			return fmt.Errorf("verify[%d] (%s) timeout_sec %d is negative", i, v.Name, v.TimeoutSec)
		}
		if v.Retries < 0 {
			return fmt.Errorf("verify[%d] (%s) retries %d is negative", i, v.Name, v.Retries)
		}
		// Deps must name an EARLIER check — that makes the profile
		// order already topological, so verify() can walk it linearly
		// and cycles are impossible by construction.
		for _, dep := range v.Needs {
			if !seenChk[dep] {
				return fmt.Errorf("verify[%d] (%s) needs %q — must name an earlier check",
					i, v.Name, dep)
			}
		}
	}
	return nil
}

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
	case "raw", "qcow2", "ova":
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
	// KDE neon is Ubuntu LTS + packages and still ships ubiquity —
	// the same installer the ubiquity-preseed provider drives.
	"kdeneon": "ubiquity-preseed",
	// LXLE respins Lubuntu 18.04 LTS — ubiquity era.
	"lxle": "ubiquity-preseed",
	// Ubuntu CE stays on the ubiquity-based 22.04 flavour stack.
	"ubuntuce": "ubiquity-preseed",
	// Funtoo is Gentoo by another name — the install is the same
	// stage3 tarball + chroot workflow the gentoo provider drives.
	"funtoo": "gentoo-stage3",
	// XCP-ng documents anaconda answerfile installs (the XenServer
	// kickstart format) — same mechanism as the RHEL family.
	"xcp-ng": "anaconda-kickstart",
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
	"mythbuntu":      "ubiquity-preseed",
	"backbox":        "ubiquity-preseed",
	"hamonikr":       "ubiquity-preseed",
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
	"nobara":        "anaconda-kickstart",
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
	// Pre-imaged SSH-ready golden qcow2 (cocoon-macos) — no install at
	// all; a password bootstrap bridges the run key, then the normal
	// provision/verify/seal pipeline runs.
	"macos-golden": "macos-golden",
	// CHR ships serial console — the first-login dialog is fixed;
	// ssh key + dhcp + identity land via a fetched .rsc.
	"mikrotik-chr": "routeros-chr",
}

// gatedProvider resolves providers for OSes whose strategy depends
// on the release or edition; ok=false falls through to the static
// map and the pre-imaged/visual fallbacks.
func gatedProvider(p *Profile) (provider string, ok bool) {
	if provider, hit := ubuntuFlavourProvider(p.System.OS, p.System.Release); hit {
		return provider, true
	}
	switch p.System.OS {
	case "debian":
		// Only the installer ISOs run d-i; the DE editions are
		// calamares live images.
		switch p.System.Edition {
		case "", "netinst", "standard":
			return "debian-preseed", true
		}
	case "devuan":
		// Only the netinstall ISO runs d-i; the desktop-live the
		// catalog defaults to is refractainstaller.
		if p.System.Edition == "netinst" {
			return "debian-preseed", true
		}
	case "trisquel":
		// Only the netinst ISO runs d-i; the DE editions are live.
		if p.System.Edition == "netinst" {
			return "debian-preseed", true
		}
	case "fedora":
		// Spins/Workstation resolve to live media — only installer
		// ISOs run anaconda unattended: the Server DVD or the
		// Everything netinst.
		if p.System.Edition == "Server" || p.System.Edition == "Everything" {
			return "anaconda-kickstart", true
		}
	case "mageia":
		// Only the classic DVD runs drakx auto_inst; the Live media
		// has its own installer.
		if p.System.Edition == "DVD" {
			return "mageia-autoinst", true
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

// safeHostname mirrors quickget-vm's hostname scrubbing: hostnames
// must be DNS-safe or cloud-init/subiquity reject them.
func safeHostname(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r == '_', r == ' ', r == '.':
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// safeUsername keeps the POSIX login-name subset [a-z_][a-z0-9_-]{0,31}
// — the only charset that is simultaneously safe unquoted in shell
// words, Nix identifiers, sudoers filenames and JSON strings. A digit
// first char gets an "u" prefix; separators map to '-' like
// safeHostname; anything else is dropped. Empty collapses to "user".
func safeUsername(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '.':
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "user"
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = "u" + out
	}
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}

// safeAlnum keeps only [A-Za-z0-9] — for values like machine.ram
// ("4G") that land inside quickemu's key="value" conf lines where a
// quote, backslash or newline would corrupt the file.
func safeAlnum(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if out := b.String(); len(out) > 32 {
		return out[:32]
	} else {
		return out
	}
}

// safeZone keeps the zoneinfo charset [A-Za-z0-9_+./-] — "UTC",
// "Europe/Madrid", "Etc/GMT+3" all survive; shell/YAML metachars die.
func safeZone(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '+' ||
			r == '.' || r == '/' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// safeKeymap keeps [a-z0-9_-] — console keymaps are lowercase
// ("us", "es", "de-latin1-nodeadkeys").
func safeKeymap(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// safeLocale keeps [A-Za-z0-9_.@-] — covers "en_US.UTF-8", "C",
// "POSIX" and modifiers like "ca_ES.UTF-8@valencia" while stripping
// quotes/newlines that would break YAML/Nix/shell contexts.
func safeLocale(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '.' ||
			r == '@' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sshKeyShapeRe is the only authorized_keys form quickprovision
// emits: "<type> <base64> [comment]" — no leading options, no
// whitespace tricks, single line. The comment charset excludes every
// shell/perl/XML metachar (quotes, $, `, \, ;, &, <>) because renderers
// re-interpolate the key into double-quoted shell, perl single-quoted
// and XML contexts — "user@host" and "deploy key (prod)" pass, a
// quote or $ in the comment drops the whole line.
var sshKeyShapeRe = regexp.MustCompile(
	`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp256|ecdsa-sha2-nistp384|` +
		`ecdsa-sha2-nistp521|sk-ssh-ed25519@openssh.com|` +
		`sk-ecdsa-sha2-nistp256@openssh.com) [A-Za-z0-9+/=]+` +
		`( [A-Za-z0-9 ._@:+/()=-]+)?$`)

// cleanSSHKeys drops any authorized_keys line that isn't the strict
// key shape — option prefixes (command=, environment=, from=) and
// embedded newlines are rejected outright (QP-SEC-004).
func cleanSSHKeys(keys []string) []string {
	out := keys[:0]
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if sshKeyShapeRe.MatchString(k) {
			out = append(out, k)
		}
	}
	return out
}
