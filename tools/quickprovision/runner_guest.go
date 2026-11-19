package main

import (
	"fmt"
	"golang.org/x/crypto/ssh"
	"os"
	"strings"
)

// runner_guest.go: guest-side helpers — package-manager detect,
// privilege escalation, install command shaping and small file utils.

// --- guest helpers -----------------------------------------------------

// guestCapsProbe is ONE POSIX-sh payload that resolves every guest
// capability provision needs — package manager, init system and
// escalation tool — in a single SSH round-trip, replacing ~30
// sequential `command -v` execs. Output shape: "pm:X svc:Y esc:Z".
// Any value may be empty; a guest whose shell can't parse the loop
// (RouterOS console) just yields garbage and callers fall back to
// the sequential detectors.
const guestCapsProbe = `PM=""; for p in "apt-get:apt" "apk:apk" "dnf:dnf" "zypper:zypper" "pacman:pacman" "xbps-install:xbps" "pkg:pkg" "pkgin:pkgin" "pkg_add:pkg_add" "brew:brew" "opkg:opkg" "eopkg:eopkg" "emerge:emerge" "nix-env:nix-env" "guix:guix" "slackpkg:slackpkg" "urpmi:urpmi" "tdnf:tdnf" "swupd:swupd"; do b=${p%%:*}; command -v "$b" >/dev/null 2>&1 && { PM=${p##*:}; break; }; done; echo -n "pm:${PM:--} svc:"; if command -v systemctl >/dev/null 2>&1 && test -d /run/systemd/system; then echo -n systemd; elif command -v rc-service >/dev/null 2>&1; then echo -n openrc; elif test -d /etc/sv && command -v sv >/dev/null 2>&1; then echo -n runit; elif command -v sysrc >/dev/null 2>&1; then echo -n rc.d; elif command -v rcctl >/dev/null 2>&1; then echo -n rcctl; elif test -x /sbin/procd; then echo -n procd; elif command -v launchctl >/dev/null 2>&1; then echo -n launchd; elif command -v herd >/dev/null 2>&1; then echo -n shepherd; elif command -v svcadm >/dev/null 2>&1; then echo -n smf; elif command -v service >/dev/null 2>&1; then echo -n sysv; else echo -n "-"; fi; echo -n " esc:"; if command -v sudo >/dev/null 2>&1; then echo -n sudo; elif command -v doas >/dev/null 2>&1; then echo -n doas; else echo -n "-"; fi; echo`

// probeGuestCaps runs the one-shot probe and fills the run cache;
// returns false when the output doesn't parse as caps (foreign
// shell) so callers can fall back to the sequential detectors.
func (r *runCtx) probeGuestCaps(c *ssh.Client) bool {
	if r.capsProbed {
		return true
	}
	out, rc, err := sshExec(c, guestCapsProbe)
	if err != nil || rc != 0 {
		return false
	}
	var pm, svc, esc string
	if _, err := fmt.Sscanf(out, "pm:%s svc:%s esc:%s", &pm, &svc, &esc); err != nil {
		return false
	}
	if pm == "-" {
		pm = ""
	}
	if svc == "-" {
		svc = ""
	}
	if esc == "-" || esc == "" {
		esc = "sudo" // honest failure — `sudo: not found` beats a silent no-op
	}
	r.pkgMgrName, r.svcMgrName, r.privPrefix = pm, svc, esc+" "
	r.capsProbed = true
	r.escProbed = true
	return true
}

// probeCaps resolves pm+svc+escalation once per run — the one-shot
// probe first, sequential detectors only when the payload didn't
// parse (a non-POSIX guest shell).
func (r *runCtx) probeCaps(c *ssh.Client) {
	r.detectMu.Lock()
	defer r.detectMu.Unlock()
	if r.capsProbed {
		return
	}
	if !r.probeGuestCaps(c) {
		r.pkgMgrName = detectPkgMgr(c)
		r.svcMgrName = detectSvcMgr(c)
		r.capsProbed = true
		r.escProbed = true
	}
}

// detectPkgMgr sniffs the guest for a supported package manager.
// Ordered: the common distro managers first, then the long tail —
// each probe is one SSH round-trip on every provision, so a guest
// stops at its first hit and never pays for the rest.
func detectPkgMgr(c *ssh.Client) string {
	for _, pm := range []struct{ name, probe string }{
		{"apt", "command -v apt-get"},
		{"apk", "command -v apk"},
		{"dnf", "command -v dnf"},
		{"zypper", "command -v zypper"},
		{"pacman", "command -v pacman"},
		{"xbps", "command -v xbps-install"}, // void
		{"pkg", "command -v pkg"},           // freebsd/hardenedbsd/dragonfly
		{"pkgin", "command -v pkgin"},       // netbsd binary pkgsrc — preferred when present
		{"pkg_add", "command -v pkg_add"},   // openbsd / netbsd base pkgsrc
		{"brew", "command -v brew"},         // macOS — user-level, unprivileged
		{"opkg", "command -v opkg"},         // openwrt
		{"eopkg", "command -v eopkg"},       // solus
		{"emerge", "command -v emerge"},     // gentoo/calculate
		{"nix-env", "command -v nix-env"},   // nixos imperative profile
		{"guix", "command -v guix"},         // guix system user profile
		{"slackpkg", "command -v slackpkg"}, // slackware full installs
		{"urpmi", "command -v urpmi"},       // mageia ≤8 / fallback
		{"tdnf", "command -v tdnf"},         // photon
		{"swupd", "command -v swupd"},       // clear linux — bundles
	} {
		if _, rc, err := sshExec(c, pm.probe); err == nil && rc == 0 {
			return pm.name
		}
	}
	return ""
}

// pkgMgrPrivileged reports whether the install command needs the priv
// prefix — brew and guix run per-user by design (brew actively refuses
// root); everything else installs system-wide.
func pkgMgrPrivileged(pm string) bool {
	switch pm {
	case "brew", "guix", "nix-env":
		return false
	}
	return true
}

// priv returns the privilege prefix for guest commands — providers
// that log in as root (alpine unattended) need none; everyone else
// escalates through sudo where it exists, doas where it doesn't
// (Alpine ships doas, OpenBSD prefers it), falling back to "sudo "
// so a guest with neither fails honestly as `sudo: not found`.
// Probed once per run and cached — the answer can't change mid-run.
func (r *runCtx) priv(c *ssh.Client) string {
	if r.prov.sshUser(r.p) == "root" {
		return ""
	}
	r.detectMu.Lock()
	defer r.detectMu.Unlock()
	if !r.escProbed {
		if !r.probeGuestCaps(c) {
			if _, rc, _ := sshExec(c, "command -v sudo >/dev/null"); rc == 0 {
				r.privPrefix = "sudo "
			} else if _, rc, _ := sshExec(c, "command -v doas >/dev/null"); rc == 0 {
				r.privPrefix = "doas "
			} else {
				r.privPrefix = "sudo "
			}
			r.escProbed = true
		}
	}
	return r.privPrefix
}

func pkgInstallCmd(pm, pkg, priv string) (string, error) {
	if !pkgMgrPrivileged(pm) {
		priv = ""
	}
	q := shellQ(pkg)
	switch pm {
	case "apt":
		// DPkg::Lock::Timeout: unattended-upgrades/cloud-init hold the
		// dpkg lock well past 'cloud-init status --wait' on Debian.
		lock := " -o DPkg::Lock::Timeout=600 "
		return priv + "DEBIAN_FRONTEND=noninteractive apt-get" + lock + "install -y " + q +
			" || (" + priv + "apt-get" + lock + "update && " + priv + "DEBIAN_FRONTEND=noninteractive apt-get" + lock + "install -y " + q + ")", nil
	case "apk":
		return priv + "apk add " + q, nil
	case "dnf":
		return priv + "dnf install -y " + q, nil
	case "zypper":
		return priv + "zypper --non-interactive install " + q, nil
	case "pacman":
		return priv + "pacman -S --noconfirm " + q, nil
	case "xbps":
		return priv + "xbps-install -y " + q, nil
	case "pkg":
		// ASSUME_ALWAYS_YES keeps pkg non-interactive without -y on
		// every subcommand.
		return priv + "env ASSUME_ALWAYS_YES=yes pkg install -y " + q, nil
	case "pkg_add":
		return priv + "pkg_add -I " + q, nil
	case "pkgin":
		// A cold pkgsrc db makes install report "no packages found" —
		// update runs every time, cheap and idempotent.
		return priv + "pkgin -y update 2>/dev/null; " + priv + "pkgin -y install " + q, nil
	case "brew":
		// brew refuses root outright — runs as the SSH user.
		return "brew install " + q, nil
	case "opkg":
		return priv + "opkg update >/dev/null 2>&1; " + priv + "opkg install " + q, nil
	case "eopkg":
		return priv + "eopkg -y install " + q, nil
	case "emerge":
		// --noreplace makes a re-run converge instead of rebuilding.
		return priv + "emerge --quiet --noreplace " + q, nil
	case "nix-env":
		// Top-level channel attrs — nix-env -iA needs the attr path,
		// plain -i resolves the name against the active channel.
		return "nix-env -i " + q, nil
	case "guix":
		return "guix install " + q, nil
	case "slackpkg":
		return priv + "slackpkg -batch=on -default_answer=y install " + q, nil
	case "urpmi":
		return priv + "urpmi --auto " + q, nil
	case "tdnf":
		return priv + "tdnf install -y " + q, nil
	case "swupd":
		// swupd installs BUNDLES not packages — same flag, different
		// granularity; a wrong name fails cleanly at rc!=0.
		return priv + "swupd bundle-add " + q, nil
	}
	return "", fmt.Errorf("unsupported package manager %s", pm)
}

// detectSvcMgr sniffs which init actually runs the guest — the probe
// order mirrors prevalence, and each hit is one SSH round-trip:
// systemd on modern distros, openrc on alpine/gentoo/devuan, runit on
// void/artix-runit, sysrc-style rc.d on freebsd/netbsd/hardenedbsd,
// rcctl on openbsd, procd on openwrt, then the sysv `service` fallback.
func detectSvcMgr(c *ssh.Client) string {
	for _, m := range []struct{ name, probe string }{
		{"systemd", "command -v systemctl >/dev/null && test -d /run/systemd/system"},
		{"openrc", "command -v rc-service"},
		{"runit", "test -d /etc/sv && command -v sv"},
		{"rc.d", "command -v sysrc"},
		{"rcctl", "command -v rcctl"},
		{"procd", "test -x /sbin/procd"},
		{"launchd", "command -v launchctl"}, // macOS — before bare sysv
		{"shepherd", "command -v herd"},     // guix system
		{"smf", "command -v svcadm"},        // illumos — before bare sysv
		{"sysv", "command -v service"},
	} {
		if _, rc, err := sshExec(c, m.probe); err == nil && rc == 0 {
			return m.name
		}
	}
	return ""
}

// svcEnableCmd builds the enable+start command for one service under
// the detected manager. Runit's enable IS the runsvdir symlink; rc.d
// variants translate the service name into its <name>_enable rcvar
// (BSD scripts use underscores — qemu-guest-agent → qemu_guest_agent).
func svcEnableCmd(mgr, svc, priv string) string {
	q := shellQ(svc)
	switch mgr {
	case "systemd":
		return priv + "systemctl enable --now " + q
	case "openrc":
		return priv + "rc-update add " + q + " default; " +
			priv + "rc-service " + q + " start"
	case "runit":
		return priv + "ln -sf /etc/sv/" + q + " /var/service/ 2>/dev/null || " +
			priv + "ln -sf /etc/sv/" + q + " /run/runit/service/; " +
			priv + "sv start " + q + " || true"
	case "rc.d":
		v := strings.ReplaceAll(svc, "-", "_") + "_enable"
		return priv + "sysrc " + shellQ(v+"=YES") + " && " +
			priv + "service " + q + " start"
	case "rcctl":
		return priv + "rcctl enable " + q + " && " +
			priv + "rcctl start " + q
	case "procd":
		return priv + "/etc/init.d/" + q + " enable && " +
			priv + "/etc/init.d/" + q + " start"
	case "launchd":
		// A launchd "service" is the plist label; the plist itself is
		// already on disk (profile files or the package installed it)
		// — load -w enables+starts, kickstart re-kicks a loaded one.
		return priv + "launchctl load -w /Library/LaunchDaemons/" + q +
			".plist 2>/dev/null || " + priv +
			"launchctl kickstart -k system/" + q
	case "shepherd":
		// herd enable marks the service for boot start (runtime
		// state); a config.scm reconfigure is what makes it survive
		// reconfigure — out of scope for a provision pass.
		return priv + "herd enable " + q + " 2>/dev/null; " +
			priv + "herd start " + q
	case "smf":
		// svcadm enable marks the SMF instance enabled and starts it —
		// an abbreviated instance name resolves while unambiguous.
		return priv + "svcadm enable " + q
	case "sysv":
		// Boot persistence first: Debian-family update-rc.d links the
		// rc*.d entries, RHEL-family chkconfig flips the runlevel
		// flags — then start now. Without the first half an "enabled"
		// service is gone again after the next reboot.
		return "{ command -v update-rc.d >/dev/null && " + priv + "update-rc.d " + q + " defaults; } || " +
			"{ command -v chkconfig >/dev/null && " + priv + "chkconfig " + q + " on; } || true; " +
			priv + "service " + q + " start || true"
	}
	return "true"
}

// svcRestartByMgr restarts a service that was just reconfigured — an
// already-running DM/getty ignores enable --now, so autologin would
// only take effect at the next boot. try-restart on systemd skips
// cleanly when the unit wasn't running (the earlier enable --now
// started it instead); other inits restart unconditionally, which is
// harmless for a service that just got enabled. (svcRestartCmd in
// profile.go is the repairs-side builder — different signature.)
func svcRestartByMgr(mgr, svc, priv string) string {
	q := shellQ(svc)
	switch mgr {
	case "systemd":
		return priv + "systemctl try-restart " + q
	case "openrc":
		return priv + "rc-service " + q + " restart"
	case "runit":
		return priv + "sv restart " + q
	case "rc.d":
		return priv + "service " + q + " restart"
	case "rcctl":
		return priv + "rcctl restart " + q
	case "procd":
		return priv + "/etc/init.d/" + q + " restart"
	case "shepherd":
		return priv + "herd restart " + q + " 2>/dev/null || true"
	case "smf":
		return priv + "svcadm restart " + q
	case "launchd":
		return priv + "launchctl kickstart -k system/" + q
	case "sysv":
		return priv + "service " + q + " restart || true"
	}
	return "true"
}

// userProvisionCmd emits the guest fragment that creates one account
// on whatever user tooling the guest actually ships: useradd on
// shadow-utils Linux, busybox adduser on Alpine, pw on FreeBSD/
// DragonFly, dscl on macOS. Idempotent — the `id` probe makes a
// resumed run converge instead of failing on EEXIST. Sudo falls back
// to doas.d where sudo isn't the privilege model; the authorized_key
// lands under the real home (macOS uses /Users, not /home).
func userProvisionCmd(u ProvUser) string {
	qn := shellQ(u.Name)
	groups := strings.Join(u.Groups, ",")
	shell := u.Shell

	var b strings.Builder
	b.WriteString("id " + qn + " >/dev/null 2>&1 || {")

	// Linux shadow-utils — the reference path.
	b.WriteString(" command -v useradd >/dev/null && useradd -m")
	if shell != "" {
		b.WriteString(" -s " + shellQ(shell))
	}
	if len(u.Groups) > 0 {
		b.WriteString(" -G " + shellQ(groups))
	}
	b.WriteString(" " + qn + ";")

	// busybox adduser (Alpine) — different flag shape: -D skips the
	// password prompt, groups join one at a time.
	b.WriteString(" } || { command -v adduser >/dev/null && { adduser -D")
	if shell != "" {
		b.WriteString(" -s " + shellQ(shell))
	}
	b.WriteString(" " + qn)
	for _, g := range u.Groups {
		b.WriteString(" && adduser " + qn + " " + shellQ(g))
	}
	b.WriteString("; };")

	// BSD pw (FreeBSD/HardenedBSD/DragonFly) — native useradd exists
	// on OpenBSD/NetBSD too, so pw only sees guests without it.
	b.WriteString(" } || { command -v pw >/dev/null && pw useradd -n " + qn + " -m")
	if shell != "" {
		b.WriteString(" -s " + shellQ(shell))
	}
	if len(u.Groups) > 0 {
		b.WriteString(" -G " + shellQ(groups))
	}
	b.WriteString(";")

	// macOS dscl — no useradd exists; allocate the next uid ≥501 and
	// register a real home under /Users.
	b.WriteString(" } || { command -v dscl >/dev/null && { ")
	b.WriteString("NEXT=$(dscl . -list /Users UniqueID 2>/dev/null | awk '{print $2}' | sort -n | tail -1); ")
	b.WriteString("NEXT=$(( ${NEXT:-500} + 1 )); [ $NEXT -lt 501 ] && NEXT=501; ")
	b.WriteString("dscl . -create /Users/" + qn + "; ")
	if shell == "" {
		shell = "/bin/zsh"
	}
	b.WriteString("dscl . -create /Users/" + qn + " UserShell " + shellQ(shell) + "; ")
	b.WriteString("dscl . -create /Users/" + qn + " UniqueID $NEXT; ")
	b.WriteString("dscl . -create /Users/" + qn + " PrimaryGroupID 20; ")
	b.WriteString("dscl . -create /Users/" + qn + " NFSHomeDirectory /Users/" + qn + "; ")
	b.WriteString("mkdir -p /Users/" + qn + " && chown " + qn + ":staff /Users/" + qn)
	for _, g := range u.Groups {
		b.WriteString(" && dseditgroup -o edit -a " + qn + " -t user " + shellQ(g))
	}
	b.WriteString("; }; }")

	// Last resort: a bare /etc/passwd line — OpenWrt/cirros-class
	// guests ship no account tool at all. uid allocates past the
	// existing max, floored at 1000; the shell defaults to /bin/sh
	// (the dscl branch's zsh fallback doesn't apply down here).
	pwsh := u.Shell
	if pwsh == "" {
		pwsh = "/bin/sh"
	}
	b.WriteString(" || { U=$(cut -d: -f3 /etc/passwd 2>/dev/null | sort -n | tail -1); " +
		"U=$(( ${U:-99} + 1 )); [ $U -lt 1000 ] && U=1000; " +
		"echo " + qn + ":x:$U:$U::" + shellQ("/home/"+u.Name) + ":" + shellQ(pwsh) + " >> /etc/passwd && " +
		"echo " + qn + ":x:$U: >> /etc/group && mkdir -p " + shellQ("/home/"+u.Name) + "; }")

	if u.Sudo {
		b.WriteString(" && { command -v sudo >/dev/null || [ -d /etc/sudoers.d ]; } && { mkdir -p /etc/sudoers.d; echo " +
			shellQ(u.Name+" ALL=(ALL) NOPASSWD:ALL") + " > /etc/sudoers.d/" + qn +
			" && chmod 440 /etc/sudoers.d/" + qn + "; } || { command -v doas >/dev/null && { mkdir -p /etc/doas.d; echo " +
			shellQ("permit nopass "+u.Name) + " > /etc/doas.d/" + qn + ".conf && chmod 600 /etc/doas.d/" + qn + ".conf; }; }")
	}
	if u.Key != "" {
		// ~NAME resolves to the real home on every unix (macOS →
		// /Users, BSD → /home or /usr/home) — never a hardcoded base.
		b.WriteString(" && H=$(eval echo ~" + qn + ") && install -d -m 700 -o " + qn + " $H/.ssh && echo " +
			shellQ(u.Key) + " > $H/.ssh/authorized_keys && chmod 600 $H/.ssh/authorized_keys && chown " +
			qn + " $H/.ssh/authorized_keys")
	}
	return b.String()
}

// pkgMgr/svcMgr cache the guest capability probes for the run — a
// provision pass asks for the manager several times (packages,
// guest-agent, services, desktop agent) and each detect is up to a
// dozen SSH round-trips; the answer can't change mid-run.
func (r *runCtx) pkgMgr(c *ssh.Client) string {
	r.probeCaps(c)
	return r.pkgMgrName
}

func (r *runCtx) svcMgr(c *ssh.Client) string {
	r.probeCaps(c)
	return r.svcMgrName
}

// installDesktopAgent lands spice-vdagent on guests that run a real
// graphical stack — clipboard sharing and display-resize for SPICE
// sessions. Detection covers X (Xorg//etc/X11/startx, /usr/share/xsessions)
// and pure-Wayland desktops (wayland-sessions dir or a common
// compositor) — a GNOME/KDE Wayland-only install has no /etc/X11.
// Headless servers and BSD/macOS (no virtio-gpu path) skip silently.
func (r *runCtx) installDesktopAgent(c *ssh.Client, priv string) {
	if _, rc, _ := sshExec(c,
		"command -v Xorg >/dev/null || test -d /etc/X11 || command -v startx >/dev/null"+
			" || test -d /usr/share/xsessions || test -d /usr/share/wayland-sessions"+
			" || test -d /usr/local/share/xsessions || test -d /usr/local/share/wayland-sessions"+
			" || test -d /usr/pkg/share/xsessions || test -d /usr/pkg/share/wayland-sessions"+
			" || for b in gnome-shell plasmashell sway labwc weston hyprland kwin_wayland mutter wayfire niri river; do command -v $b >/dev/null 2>&1 && break; done"); rc != 0 {
		return
	}
	pm := r.pkgMgr(c)
	if pm == "" {
		return
	}
	cmd, err := pkgInstallCmd(pm, "spice-vdagent", priv)
	if err != nil {
		return
	}
	if out, rc, err := sshExec(c, cmd+" 2>&1"); err != nil || rc != 0 {
		r.e.progress("provision",
			"spice-vdagent not installable — skipping: "+tailLines(out, 1))
		return
	}
	mgr := r.svcMgr(c)
	// systemd names the daemon unit spice-vdagentd; openrc/BSD package
	// the service as spice-vdagent. No detected init → report the
	// package landed without claiming an enable.
	svc := "spice-vdagent"
	if mgr == "systemd" {
		svc = "spice-vdagentd"
	}
	if mgr == "" {
		r.e.progress("provision", "spice-vdagent installed (no svc manager detected)")
		return
	}
	if _, rc, _ := sshExec(c, svcEnableCmd(mgr, svc, priv)+" >/dev/null 2>&1"); rc == 0 {
		r.e.progress("provision", "spice-vdagent installed + enabled ("+mgr+")")
		return
	}
	r.e.progress("provision", "spice-vdagent installed (no svc manager matched)")
}

// installGuestAgent lands qemu-guest-agent on every guest where a
// supported package manager exists — the QMP guest channel (clean
// shutdown, IP reporting) should be present on any provisioned VM,
// not opt-in per profile. Best-effort by contract: a guest without
// the package (or without a supported pm — Void/Gentoo/BSD get the
// agent from their install payload instead) reports a note, never a
// failure.
func (r *runCtx) installGuestAgent(c *ssh.Client, priv string) {
	pm := r.pkgMgr(c)
	// qemu-guest-agent is a system daemon — per-user managers
	// (brew/nix-env/guix) can't install it correctly even where a
	// package exists, and brew doesn't ship one at all.
	if pm == "" || !pkgMgrPrivileged(pm) {
		return
	}
	cmd, err := pkgInstallCmd(pm, "qemu-guest-agent", priv)
	if err != nil {
		return
	}
	out, rc, err := sshExec(c, cmd+" 2>&1")
	if err != nil || rc != 0 {
		r.e.progress("provision",
			"qemu-guest-agent not installable — skipping: "+tailLines(out, 1))
		return
	}
	// Enable+start under whatever init the guest runs — the BSD ports
	// name the rc script qemu_guest_agent (underscore), so the manager
	// picks the right service name.
	mgr := r.svcMgr(c)
	svc := "qemu-guest-agent"
	if mgr == "rc.d" || mgr == "rcctl" {
		svc = "qemu_guest_agent"
	}
	if mgr == "" {
		r.e.progress("provision", "qemu-guest-agent installed (no svc manager detected)")
		return
	}
	if _, rc, _ := sshExec(c, svcEnableCmd(mgr, svc, priv)+" >/dev/null 2>&1"); rc == 0 {
		r.e.progress("provision", "qemu-guest-agent installed + enabled ("+mgr+")")
		return
	}
	r.e.progress("provision", "qemu-guest-agent installed (no svc manager matched)")
}

// provisionDesktop makes a desktop-capable VM reachable at the glass:
// identity.autologin configures the detected display manager to sign
// the identity user straight into a session — gdm/sddm/lightdm/lxdm/
// nodm/greetd on Linux/BSD, autoLoginUser on macOS (Windows autologon
// is handled inside provisionWindows). A declared autologin on a guest
// with no session manager leaves evidence, not silence.
func (r *runCtx) provisionDesktop(c *ssh.Client, priv string) {
	if !r.p.Identity.Autologin {
		return
	}
	user := r.p.Identity.Username
	if user == "" {
		user = "quickemu"
	}
	if _, rc, _ := sshExec(c, `test "$(uname -s)" = Darwin`); rc == 0 {
		r.provisionDesktopMac(c, priv, user)
		return
	}
	// Autologin against an account that doesn't exist is a greeter
	// that can never log in — the identity user is created earlier in
	// the run, but attach runs against foreign VMs can declare a name
	// the guest doesn't have.
	if _, erc, _ := sshExec(c, "id -u "+shellQ(user)+" >/dev/null 2>&1"); erc != 0 {
		r.e.emit("provision.desktop", map[string]any{
			"autologin": true, "user": user, "dm": "none", "rc": 1})
		r.recordSkip(provisionSkip{Section: "identity", Item: "autologin",
			Reason: "user " + user + " does not exist on the guest"})
		r.e.progress("provision",
			"identity.autologin skipped — user "+user+" does not exist on the guest")
		return
	}
	out, rc, _ := sshExec(c, priv+"sh -c "+shellQ(autologinScript(user))+" 2>&1")
	dm, noSess, noAuto, lyNoPam := "none", false, "", false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if m, ok := strings.CutPrefix(line, "QP-ALOGIN:"); ok {
			dm = strings.TrimSpace(m)
		}
		if line == "QP-NOSESS:1" {
			noSess = true
		}
		if line == "QP-LYNOPAM:1" {
			lyNoPam = true
		}
		if m, ok := strings.CutPrefix(line, "QP-NOAUTO:"); ok {
			noAuto = strings.TrimSpace(m)
		}
	}
	switch dm {
	case "declarative":
		r.e.emit("provision.desktop", map[string]any{
			"autologin": true, "user": user, "dm": dm, "rc": rc})
		r.recordSkip(provisionSkip{Section: "identity", Item: "autologin",
			Reason: "declarative distro (NixOS/Guix) bakes DM config into the system " +
				"declaration — set the autologin option there and reconfigure"})
		r.e.progress("provision",
			"identity.autologin skipped — declarative distro: set the autologin "+
				"option in configuration.nix/config.scm and reconfigure")
		return
	case "none":
		reason := "no display manager detected (gdm/sddm/lightdm/lxdm/nodm/greetd/xenodm/slim/emptty/ly)"
		if noAuto != "" {
			reason = "display manager present but autologin-unsupported upstream:" + noAuto
		}
		r.e.emit("provision.desktop", map[string]any{
			"autologin": true, "user": user, "dm": dm, "rc": rc})
		r.e.progress("provision",
			"identity.autologin declared but no configurable display manager — "+
				"guest lands on a console login, not a desktop")
		r.recordSkip(provisionSkip{Section: "identity", Item: "autologin",
			Reason: reason})
		return
	}
	// Config written ≠ desktop reached: a DM that isn't enabled at
	// boot still lands the guest on a console login. Enable+start each
	// configured DM under the detected init (FreeBSD rc.conf, OpenBSD
	// rcctl, runit symlinks — packages there don't self-enable), and
	// on systemd pull the boot target up to graphical so a
	// multi-user.target server image honours the declared intent too.
	var enabled []string
	mgr := r.svcMgr(c)
	if mgr != "" {
		if mgr == "systemd" {
			// daemon-reload registers the drop-ins this script just
			// wrote (tty1 getty override) before any enable runs.
			_, _, _ = sshExec(c, priv+"systemctl daemon-reload >/dev/null 2>&1; "+
				priv+"systemctl set-default graphical.target >/dev/null 2>&1")
		}
		for _, dm := range strings.Fields(dm) {
			cands := dmServices(dm)
			if mgr == "openrc" {
				// Gentoo wraps all DMs behind the generic
				// display-manager service.
				cands = append(cands, "display-manager")
			}
			for _, svc := range cands {
				if _, erc, _ := sshExec(c, svcEnableCmd(mgr, svc, priv)+" >/dev/null 2>&1"); erc == 0 {
					enabled = append(enabled, svc)
					// A DM already running ignores enable --now —
					// restart it so the fresh autologin config takes
					// effect on this boot, not the next one.
					_, _, _ = sshExec(c, svcRestartByMgr(mgr, svc, priv)+" >/dev/null 2>&1")
					break
				}
			}
		}
	}
	r.e.emit("provision.desktop", map[string]any{
		"autologin": true, "user": user, "dm": dm, "rc": rc,
		"enabled": strings.Join(enabled, " ")})
	if noSess {
		r.e.progress("provision",
			"autologin configured for "+user+" ("+dm+") but no desktop sessions "+
				"installed — the greeter will have nothing to log into")
	}
	if lyNoPam {
		r.e.progress("provision",
			"ly autologin needs the ly-autologin PAM service — /etc/pam.d/ly-autologin "+
				"is missing (shipped by the ly package)")
	}
	if mgr == "shepherd" {
		r.e.progress("provision",
			"shepherd enable is runtime-only — boot persistence needs the service "+
				"declared in the system config")
	}
	if len(enabled) == 0 {
		r.e.progress("provision",
			"autologin configured for "+user+" ("+dm+") — display manager could "+
				"not be enabled/started; it may still come up at the greeter on next boot")
		return
	}
	r.e.progress("provision",
		"autologin configured for "+user+" ("+dm+", enabled "+strings.Join(enabled, " ")+")")
}

// dmServices maps a display-manager name reported by autologinScript
// to the service names inits know it by — Debian ships gdm's unit as
// both gdm and gdm3 depending on release, so candidates are tried in
// order and the first enable that lands wins.
func dmServices(dm string) []string {
	switch dm {
	case "gdm":
		return []string{"gdm", "gdm3"}
	case "tty1":
		return []string{"getty@tty1"}
	default:
		return []string{dm}
	}
}

// autologinScript returns the guest-side sh program that configures
// whichever display manager the guest carries. Each branch is guarded
// by the DM's own footprint so a headless guest touches nothing; the
// script echoes QP-ALOGIN:<dm list> as the outcome marker the runner
// turns into evidence. Config roots follow the OS's ports prefix —
// FreeBSD/DragonFly packages keep configs under /usr/local/etc and
// NetBSD under /usr/pkg/etc, so a literal /etc path would write
// config the DM never reads. Config style per DM:
//
//	gdm/gdm3 — merge [daemon] keys into the existing custom.conf
//	sddm     — conf.d drop-in (Session= from the first session file)
//	lightdm  — conf.d drop-in, [Seat:*] autologin-user
//	lxdm     — sed the [base] autologin key
//	nodm     — /etc/default/nodm NODM_USER/NODM_ENABLED (Debian-only)
//	greetd   — [initial_session] from the first wayland-session Exec=
//	xenodm   — DisplayManager.*.autoLogin resource (OpenBSD base DM)
//	slim     — default_user + auto_login in slim.conf
//	emptty   — AUTOLOGIN/DEFAULT_USER in conf + nopasswdlogin group
func autologinScript(user string) string {
	return `user=` + shellQ(user) + `
found=""
case "$(uname -s)" in
  FreeBSD|DragonFly) etcdir=/usr/local/etc; sharedir=/usr/local/share ;;
  NetBSD)          etcdir=/usr/pkg/etc;   sharedir=/usr/pkg/share ;;
  OpenBSD)         etcdir=/etc;           sharedir=/usr/local/share ;;
  *)               etcdir=/etc;           sharedir=/usr/share ;;
esac
# Declarative distros (NixOS, Guix) generate the DM's config into the
# store — files under /etc are never read, so writing autologin there
# would claim a desktop that can never appear. Evidence, not edits.
if [ -d /run/current-system ] || grep -qiE '^ID(_LIKE)?="?(nixos|guix)' /etc/os-release 2>/dev/null; then
  echo "QP-ALOGIN:declarative"; exit 0
fi
# GNU and BSD sed disagree on bare -i; -i.qp works on both and the
# backup is removed after each edit.
sedi() { eval "qp_f=\${$#}"; sed -i.qp "$@"; qp_rc=$?; rm -f "$qp_f.qp"; return $qp_rc; }
# A DM only counts as configured when its key verifiably landed —
# claiming a DM whose write failed (read-only /etc, symlinks into a
# store) is exactly the fake-success this evidence stream exists to
# prevent.
ok() { grep -q "$1" "$2" 2>/dev/null && found="$found $3"; }
for d in "$etcdir/gdm" "$etcdir/gdm3"; do
  if [ -d "$d" ] || command -v gdm >/dev/null 2>&1; then
    mkdir -p "$d" 2>/dev/null; conf="$d/custom.conf"; touch "$conf" 2>/dev/null
    if grep -q '^\[daemon\]' "$conf" 2>/dev/null; then
      sedi 's/^#\?[[:space:]]*AutomaticLoginEnable=.*/AutomaticLoginEnable=true/' "$conf"
      sedi "s/^#\?[[:space:]]*AutomaticLogin=.*/AutomaticLogin=$user/" "$conf"
      grep -q '^AutomaticLoginEnable=' "$conf" || sedi '/^\[daemon\]/a AutomaticLoginEnable=true' "$conf"
      grep -q '^AutomaticLogin=' "$conf" || sedi "/^\[daemon\]/a AutomaticLogin=$user" "$conf"
    else
      printf '\n[daemon]\nAutomaticLoginEnable=true\nAutomaticLogin=%s\n' "$user" >> "$conf" 2>/dev/null
    fi
    ok '^AutomaticLoginEnable=true' "$conf" gdm && break
  fi
done
if command -v sddm >/dev/null 2>&1 || [ -d "$etcdir/sddm.conf.d" ] || [ -f "$etcdir/sddm.conf" ]; then
  sess=$(basename "$(ls $sharedir/wayland-sessions/*.desktop $sharedir/xsessions/*.desktop \
    /usr/share/wayland-sessions/*.desktop /usr/share/xsessions/*.desktop 2>/dev/null | head -n 1)")
  mkdir -p "$etcdir/sddm.conf.d" 2>/dev/null
  dropin="$etcdir/sddm.conf.d/99-quickprovision-autologin.conf"
  { echo '[Autologin]'; echo "User=$user"; [ -n "$sess" ] && echo "Session=$sess"; } \
    > "$dropin" 2>/dev/null
  ok "^User=$user" "$dropin" sddm
fi
if command -v lightdm >/dev/null 2>&1 || [ -d "$etcdir/lightdm" ]; then
  mkdir -p "$etcdir/lightdm/lightdm.conf.d" 2>/dev/null
  dropin="$etcdir/lightdm/lightdm.conf.d/99-quickprovision-autologin.conf"
  printf '[Seat:*]\nautologin-user=%s\nautologin-user-timeout=0\n' "$user" \
    > "$dropin" 2>/dev/null
  ok "^autologin-user=$user" "$dropin" lightdm
fi
if [ -f "$etcdir/lxdm/lxdm.conf" ]; then
  conf="$etcdir/lxdm/lxdm.conf"
  if grep -q '^autologin=' "$conf"; then
    sedi "s/^autologin=.*/autologin=$user/" "$conf"
  else
    sedi "s/^\[base\]/[base]\nautologin=$user/" "$conf"
  fi
  grep -q '^autologin=' "$conf" || echo "autologin=$user" >> "$conf"
  ok "^autologin=$user" "$conf" lxdm
fi
if [ -f /etc/default/nodm ]; then
  sedi 's/^NODM_ENABLED=.*/NODM_ENABLED=true/' /etc/default/nodm
  sedi "s/^NODM_USER=.*/NODM_USER=$user/" /etc/default/nodm
  grep -q '^NODM_ENABLED=' /etc/default/nodm || echo 'NODM_ENABLED=true' >> /etc/default/nodm
  grep -q '^NODM_USER=' /etc/default/nodm || echo "NODM_USER=$user" >> /etc/default/nodm
  grep -q '^NODM_USER=' /etc/default/nodm && found="$found nodm"
fi
for gc in "$etcdir/greetd/config.toml" "$etcdir/greetd/greetd.toml"; do
  [ -f "$gc" ] && break
done
if [ -f "$gc" ] || command -v greetd >/dev/null 2>&1; then
  [ -f "$gc" ] || gc="$etcdir/greetd/config.toml"
  sessf=$(ls $sharedir/wayland-sessions/*.desktop /usr/share/wayland-sessions/*.desktop 2>/dev/null | head -n 1)
  sesscmd=$(sed -n 's/^Exec=//p' "$sessf" 2>/dev/null | head -n 1 | sed 's/ %[a-zA-Z]//g')
  if [ -n "$sesscmd" ]; then
    mkdir -p "$etcdir/greetd" 2>/dev/null
    if grep -q '^\[initial_session\]' "$gc" 2>/dev/null; then
      sedi "/^\[initial_session\]/,/^\[/ s/^command = .*/command = \"$sesscmd\"/" "$gc"
      sedi "/^\[initial_session\]/,/^\[/ s/^user = .*/user = \"$user\"/" "$gc"
    else
      printf '[initial_session]\ncommand = "%s"\nuser = "%s"\n' "$sesscmd" "$user" >> "$gc" 2>/dev/null
    fi
    ok "^user = \"$user\"" "$gc" greetd
  fi
fi
if [ -f /etc/X11/xenodm/xenodm-config ] || command -v xenodm >/dev/null 2>&1; then
  xc=/etc/X11/xenodm/xenodm-config
  mkdir -p /etc/X11/xenodm 2>/dev/null; touch "$xc" 2>/dev/null
  sedi '/autoLogin:/d' "$xc"
  printf 'DisplayManager.*.autoLogin: %s\n' "$user" >> "$xc" 2>/dev/null
  ok 'autoLogin: ' "$xc" xenodm
fi
if [ -f /etc/slim.conf ] || command -v slim >/dev/null 2>&1; then
  conf=/etc/slim.conf; touch "$conf" 2>/dev/null
  sedi "s/^#\?[[:space:]]*default_user.*/default_user $user/" "$conf"
  sedi 's/^#\?[[:space:]]*auto_login.*/auto_login yes/' "$conf"
  grep -q '^default_user' "$conf" || echo "default_user $user" >> "$conf"
  grep -q '^auto_login' "$conf" || echo 'auto_login yes' >> "$conf"
  ok '^auto_login yes' "$conf" slim
fi
if [ -f /etc/emptty/conf ] || command -v emptty >/dev/null 2>&1; then
  conf=/etc/emptty/conf; mkdir -p /etc/emptty 2>/dev/null; touch "$conf" 2>/dev/null
  for kv in "DEFAULT_USER=$user" "AUTOLOGIN=true"; do
    k=${kv%%=*}
    if grep -q "^$k=" "$conf"; then sedi "s|^$k=.*|$kv|" "$conf"; else echo "$kv" >> "$conf"; fi
  done
  { command -v groupadd >/dev/null && groupadd -f nopasswdlogin; } 2>/dev/null
  { command -v usermod >/dev/null && usermod -aG nopasswdlogin "$user"; } 2>/dev/null
  { command -v pw >/dev/null && { pw groupadd nopasswdlogin -q; pw groupmod nopasswdlogin -m "$user"; }; } 2>/dev/null
  ok '^AUTOLOGIN=true' "$conf" emptty
fi
# ly — INI keys under /etc/ly/config.ini; BOTH user and session must
# be set for the feature to engage.
if [ -f /etc/ly/config.ini ] || command -v ly >/dev/null 2>&1; then
  sess=$(basename "$(ls $sharedir/wayland-sessions/*.desktop $sharedir/xsessions/*.desktop \
    /usr/share/wayland-sessions/*.desktop /usr/share/xsessions/*.desktop 2>/dev/null | head -n 1)" .desktop)
  if [ -n "$sess" ]; then
    conf=/etc/ly/config.ini; mkdir -p /etc/ly 2>/dev/null; touch "$conf" 2>/dev/null
    for kv in "auto_login_user=$user" "auto_login_session=$sess" "auto_login_service=ly-autologin"; do
      k=${kv%%=*}
      if grep -q "^$k" "$conf"; then sedi "s|^$k.*|$kv|" "$conf"; else echo "$kv" >> "$conf"; fi
    done
    ok "^auto_login_user=$user" "$conf" ly
    [ -f /etc/pam.d/ly-autologin ] || echo "QP-LYNOPAM:1"
  fi
fi
# Gentoo's OpenRC wraps every DM behind the generic display-manager
# service — DISPLAYMANAGER picks which one it launches.
if [ -f /etc/conf.d/display-manager ] && [ -n "$found" ]; then
  pm_dm=${found# }
  pm_dm=${pm_dm%% *}
  sedi "s|^DISPLAYMANAGER=.*|DISPLAYMANAGER=\"$pm_dm\"|" /etc/conf.d/display-manager
fi
# No DM at all but a desktop session installed: the DM-less path to
# "opens on a desktop" is getty autologin on tty1 + a profile hook
# that execs the session — the same model Pi OS/minimal installs use.
# systemd-only (the drop-in contract is stable); needs the session's
# Exec= line, and the hook only fires on the console tty.
if [ -z "$found" ] && [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
  sessf=$(ls $sharedir/wayland-sessions/*.desktop /usr/share/wayland-sessions/*.desktop 2>/dev/null | head -n 1)
  sesskind=wayland
  [ -z "$sessf" ] && { sessf=$(ls $sharedir/xsessions/*.desktop /usr/share/xsessions/*.desktop 2>/dev/null | head -n 1); sesskind=x11; }
  sesscmd=$(sed -n 's/^Exec=//p' "$sessf" 2>/dev/null | head -n 1 | sed 's/ %[a-zA-Z]//g')
  eval "hdir=~$user"
  if [ -n "$sesscmd" ] && [ -d "$hdir" ]; then
    mkdir -p /etc/systemd/system/getty@tty1.service.d 2>/dev/null
    printf '[Service]\nExecStart=\nExecStart=-/sbin/agetty --autologin %s --noclear %%I $TERM\n' \
      "$user" > /etc/systemd/system/getty@tty1.service.d/autologin.conf 2>/dev/null
    if [ "$sesskind" = wayland ]; then
      hook="exec dbus-run-session -- $sesscmd 2>/dev/null || exec $sesscmd"
    else
      hook="exec startx $sesscmd"
    fi
    line="[ -z \"\$DISPLAY\" ] && [ -z \"\$WAYLAND_DISPLAY\" ] && [ \"\$(tty)\" = /dev/tty1 ] && $hook"
    touch "$hdir/.profile" 2>/dev/null
    grep -qF "$sesscmd" "$hdir/.profile" 2>/dev/null || echo "$line" >> "$hdir/.profile"
    if [ -f "$hdir/.bash_profile" ] && ! grep -qF "$sesscmd" "$hdir/.bash_profile" 2>/dev/null; then
      echo "$line" >> "$hdir/.bash_profile"
    fi
    grep -q "autologin $user" /etc/systemd/system/getty@tty1.service.d/autologin.conf 2>/dev/null \
      && found="$found tty1"
  fi
fi
# Session files: a DM with nothing to log into opens an empty
# greeter — report it so the run warns instead of claiming a desktop.
if [ -n "$found" ]; then
  ls $sharedir/xsessions/*.desktop $sharedir/wayland-sessions/*.desktop \
    /usr/share/xsessions/*.desktop /usr/share/wayland-sessions/*.desktop \
    /usr/pkg/share/xsessions/*.desktop 2>/dev/null | grep -q . || echo "QP-NOSESS:1"
fi
command -v restorecon >/dev/null 2>&1 && restorecon -R "$etcdir" 2>/dev/null
if [ -z "$found" ]; then
  for nd in xdm wdm; do command -v $nd >/dev/null 2>&1 && noauto="$noauto $nd"; done
  [ -n "$noauto" ] && echo "QP-NOAUTO:$noauto"
fi
echo "QP-ALOGIN:${found:-none}"`
}

// kcPassword encodes a macOS auto-login password the way loginwindow
// expects it in /etc/kcpassword — XOR against the fixed 11-byte mask,
// zero-padded to a multiple of 12 bytes (the pad XORs into the tail
// key bytes, which is exactly the format the system writer emits).
func kcPassword(pw string) []byte {
	key := []byte{0x7D, 0x89, 0x52, 0x23, 0xD2, 0xBC, 0xDD, 0xEA, 0xA3, 0xB9, 0x1E}
	n := (len(pw) + 11) / 12 * 12
	out := make([]byte, n)
	for i := range out {
		var b byte
		if i < len(pw) {
			b = pw[i]
		}
		out[i] = b ^ key[i%len(key)]
	}
	return out
}

// provisionDesktopMac writes the macOS autologin pieces: autoLoginUser
// in loginwindow prefs, plus /etc/kcpassword when the profile carries a
// password (key-only accounts still get autoLoginUser — macOS honours
// it for passwordless logins, which ours are by default).
func (r *runCtx) provisionDesktopMac(c *ssh.Client, priv, user string) {
	if _, erc, _ := sshExec(c, "id -u "+shellQ(user)+" >/dev/null 2>&1"); erc != 0 {
		r.e.emit("provision.desktop", map[string]any{
			"autologin": true, "user": user, "dm": "none", "rc": 1})
		r.recordSkip(provisionSkip{Section: "identity", Item: "autologin",
			Reason: "user " + user + " does not exist on the guest"})
		r.e.progress("provision",
			"identity.autologin skipped — user "+user+" does not exist on the guest")
		return
	}
	out, rc, _ := sshExec(c, priv+"defaults write /Library/Preferences/com.apple.loginwindow "+
		"autoLoginUser -string "+shellQ(user)+" 2>&1")
	if rc != 0 {
		r.e.progress("provision", "autoLoginUser not applied: "+tailLines(out, 1))
		return
	}
	if pw := r.p.Identity.Password; pw != "" {
		hex := fmt.Sprintf("%x", kcPassword(pw))
		if _, rc, _ := sshExec(c, priv+"sh -c "+shellQ(
			"echo "+hex+" | xxd -r -p > /etc/kcpassword && chmod 600 /etc/kcpassword")+" 2>&1"); rc != 0 {
			r.e.progress("provision", "kcpassword write failed — autologin may prompt")
		}
	}
	r.e.emit("provision.desktop", map[string]any{
		"autologin": true, "user": user, "dm": "macos-autoLoginUser", "rc": 0})
	r.e.progress("provision", "autologin configured for "+user+" (macOS autoLoginUser)")
	// FileVault gates the pre-boot unlock with a password loginwindow
	// can never see — an autologin that stops there is a surprise, so
	// the run says so instead of letting it look configured.
	if out, _, _ := sshExec(c, "fdesetup status 2>/dev/null"); strings.Contains(out, "FileVault is On") {
		r.e.progress("provision",
			"FileVault is On — autologin cannot bypass the pre-boot unlock")
	}
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}

func moveFile(src, dst string) {
	if b, err := os.ReadFile(src); err == nil {
		_ = os.WriteFile(dst, b, 0o600)
		_ = os.Remove(src)
	}
}
