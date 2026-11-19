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
const guestCapsProbe = `PM=""; for p in "apt-get:apt" "apk:apk" "dnf:dnf" "zypper:zypper" "pacman:pacman" "xbps-install:xbps" "pkg:pkg" "pkgin:pkgin" "pkg_add:pkg_add" "brew:brew" "opkg:opkg" "eopkg:eopkg" "emerge:emerge" "nix-env:nix-env" "guix:guix" "slackpkg:slackpkg" "urpmi:urpmi" "tdnf:tdnf" "swupd:swupd"; do b=${p%%:*}; command -v "$b" >/dev/null 2>&1 && { PM=${p##*:}; break; }; done; echo -n "pm:${PM:--} svc:"; if command -v systemctl >/dev/null 2>&1 && test -d /run/systemd/system; then echo -n systemd; elif command -v rc-service >/dev/null 2>&1; then echo -n openrc; elif test -d /etc/sv && command -v sv >/dev/null 2>&1; then echo -n runit; elif command -v sysrc >/dev/null 2>&1; then echo -n rc.d; elif command -v rcctl >/dev/null 2>&1; then echo -n rcctl; elif test -x /sbin/procd; then echo -n procd; elif command -v launchctl >/dev/null 2>&1; then echo -n launchd; elif command -v herd >/dev/null 2>&1; then echo -n shepherd; elif command -v service >/dev/null 2>&1; then echo -n sysv; else echo -n "-"; fi; echo -n " esc:"; if command -v sudo >/dev/null 2>&1; then echo -n sudo; elif command -v doas >/dev/null 2>&1; then echo -n doas; else echo -n "-"; fi; echo`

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
	case "sysv":
		return priv + "service " + q + " start || true"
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
			" || for b in gnome-shell plasmashell sway labwc weston hyprland; do command -v $b >/dev/null 2>&1 && break; done"); rc != 0 {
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
	out, rc, _ := sshExec(c, priv+"sh -c "+shellQ(autologinScript(user))+" 2>&1")
	dm := "none"
	for _, line := range strings.Split(out, "\n") {
		if m, ok := strings.CutPrefix(strings.TrimSpace(line), "QP-ALOGIN:"); ok {
			dm = m
		}
	}
	r.e.emit("provision.desktop", map[string]any{
		"autologin": true, "user": user, "dm": dm, "rc": rc})
	if dm == "none" {
		r.e.progress("provision",
			"identity.autologin declared but no display manager found — "+
				"guest lands on a console login, not a desktop")
		r.recordSkip(provisionSkip{Section: "identity", Item: "autologin",
			Reason: "no display manager detected (gdm/sddm/lightdm/lxdm/nodm/greetd)"})
		return
	}
	r.e.progress("provision", "autologin configured for "+user+" ("+strings.TrimSpace(dm)+")")
}

// autologinScript returns the guest-side sh program that configures
// whichever display manager the guest carries. Each branch is guarded
// by the DM's own footprint so a headless guest touches nothing; the
// script echoes QP-ALOGIN:<dm list> as the outcome marker the runner
// turns into evidence. Config style per DM:
//
//	gdm/gdm3 — merge [daemon] keys into the existing custom.conf
//	sddm     — conf.d drop-in (Session= from the first session file)
//	lightdm  — conf.d drop-in, [Seat:*] autologin-user
//	lxdm     — sed the [base] autologin key
//	nodm     — /etc/default/nodm NODM_USER/NODM_ENABLED
//	greetd   — [initial_session] from the first wayland-session Exec=
func autologinScript(user string) string {
	return `user=` + shellQ(user) + `
found=""
for d in /etc/gdm /etc/gdm3; do
  if [ -d "$d" ] || command -v gdm >/dev/null 2>&1; then
    mkdir -p "$d"; conf="$d/custom.conf"; touch "$conf"
    if grep -q '^\[daemon\]' "$conf"; then
      sed -i 's/^#\?[[:space:]]*AutomaticLoginEnable=.*/AutomaticLoginEnable=true/' "$conf"
      sed -i "s/^#\?[[:space:]]*AutomaticLogin=.*/AutomaticLogin=$user/" "$conf"
      grep -q '^AutomaticLoginEnable=' "$conf" || sed -i '/^\[daemon\]/a AutomaticLoginEnable=true' "$conf"
      grep -q '^AutomaticLogin=' "$conf" || sed -i "/^\[daemon\]/a AutomaticLogin=$user" "$conf"
    else
      printf '\n[daemon]\nAutomaticLoginEnable=true\nAutomaticLogin=%s\n' "$user" >> "$conf"
    fi
    found="$found gdm"
  fi
done
if command -v sddm >/dev/null 2>&1 || [ -d /etc/sddm.conf.d ] || [ -f /etc/sddm.conf ]; then
  sess=$(basename "$(ls /usr/share/wayland-sessions/*.desktop /usr/share/xsessions/*.desktop 2>/dev/null | head -n 1)")
  mkdir -p /etc/sddm.conf.d
  { echo '[Autologin]'; echo "User=$user"; [ -n "$sess" ] && echo "Session=$sess"; } \
    > /etc/sddm.conf.d/99-quickprovision-autologin.conf
  found="$found sddm"
fi
if command -v lightdm >/dev/null 2>&1 || [ -d /etc/lightdm ]; then
  mkdir -p /etc/lightdm/lightdm.conf.d
  printf '[Seat:*]\nautologin-user=%s\n' "$user" \
    > /etc/lightdm/lightdm.conf.d/99-quickprovision-autologin.conf
  found="$found lightdm"
fi
if [ -f /etc/lxdm/lxdm.conf ]; then
  if grep -q '^autologin=' /etc/lxdm/lxdm.conf; then
    sed -i "s/^autologin=.*/autologin=$user/" /etc/lxdm/lxdm.conf
  else
    sed -i "s/^\[base\]/[base]\nautologin=$user/" /etc/lxdm/lxdm.conf
  fi
  grep -q '^autologin=' /etc/lxdm/lxdm.conf || echo "autologin=$user" >> /etc/lxdm/lxdm.conf
  found="$found lxdm"
fi
if [ -f /etc/default/nodm ]; then
  sed -i 's/^NODM_ENABLED=.*/NODM_ENABLED=true/' /etc/default/nodm
  sed -i "s/^NODM_USER=.*/NODM_USER=$user/" /etc/default/nodm
  grep -q '^NODM_ENABLED=' /etc/default/nodm || echo 'NODM_ENABLED=true' >> /etc/default/nodm
  grep -q '^NODM_USER=' /etc/default/nodm || echo "NODM_USER=$user" >> /etc/default/nodm
  found="$found nodm"
fi
if [ -f /etc/greetd/config.toml ]; then
  sessf=$(ls /usr/share/wayland-sessions/*.desktop 2>/dev/null | head -n 1)
  sesscmd=$(sed -n 's/^Exec=//p' "$sessf" 2>/dev/null | head -n 1 | sed 's/ %[a-zA-Z]//g')
  if [ -n "$sesscmd" ]; then
    if grep -q '^\[initial_session\]' /etc/greetd/config.toml; then
      sed -i '/^\[initial_session\]/,/^\[/ s/^command = .*/command = "'"'"'$sesscmd'"'"'"/' /etc/greetd/config.toml
      sed -i '/^\[initial_session\]/,/^\[/ s/^user = .*/user = "'"'"'$user'"'"'"/' /etc/greetd/config.toml
    else
      printf '[initial_session]\ncommand = "%s"\nuser = "%s"\n' "$sesscmd" "$user" >> /etc/greetd/config.toml
    fi
    found="$found greetd"
  fi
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
