package main

import (
	"context"
	"fmt"
	"golang.org/x/crypto/ssh"
	"os"
	"strings"
	"time"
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
const guestCapsProbe = `export PATH=/usr/local/sbin:/usr/sbin:/sbin:$PATH; PM=""; for p in "apt-get:apt" "apk:apk" "dnf:dnf" "zypper:zypper" "pacman:pacman" "xbps-install:xbps" "pkg:pkg" "pkgin:pkgin" "pkg_add:pkg_add" "brew:brew" "opkg:opkg" "eopkg:eopkg" "emerge:emerge" "nix-env:nix-env" "guix:guix" "slackpkg:slackpkg" "urpmi:urpmi" "tdnf:tdnf" "swupd:swupd"; do b=${p%%:*}; command -v "$b" >/dev/null 2>&1 && { PM=${p##*:}; break; }; done; echo -n "pm:${PM:--} svc:"; if command -v systemctl >/dev/null 2>&1 && test -d /run/systemd/system; then echo -n systemd; elif command -v rc-service >/dev/null 2>&1; then echo -n openrc; elif test -d /etc/sv && command -v sv >/dev/null 2>&1; then echo -n runit; elif command -v dinitctl >/dev/null 2>&1; then echo -n dinit; elif command -v sysrc >/dev/null 2>&1; then echo -n rc.d; elif [ "$(uname -s)" = NetBSD ] && [ -d /etc/rc.d ] && [ -f /etc/rc.conf ]; then echo -n rc.d; elif command -v rcctl >/dev/null 2>&1; then echo -n rcctl; elif test -x /sbin/procd; then echo -n procd; elif command -v launchctl >/dev/null 2>&1; then echo -n launchd; elif command -v herd >/dev/null 2>&1; then echo -n shepherd; elif command -v svcadm >/dev/null 2>&1; then echo -n smf; elif command -v service >/dev/null 2>&1; then echo -n sysv; else echo -n "-"; fi; echo -n " esc:"; if command -v sudo >/dev/null 2>&1; then echo -n sudo; elif command -v doas >/dev/null 2>&1; then echo -n doas; else echo -n "-"; fi; echo`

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
		// escProbed stays false — pm/svc are known but the escalation
		// prefix is not; priv() probes it lazily via probeEscalation.
		// Marking it probed here left privPrefix="" and every
		// privileged command ran unprivileged.
	}
}

// probeEscalation fills privPrefix once — sudo, then doas, then a
// deliberate "sudo " so a guest with neither fails honestly as
// `sudo: not found` instead of silently running unprivileged.
func (r *runCtx) probeEscalation(c *ssh.Client) {
	if _, rc, _ := sshExec(c, "command -v sudo >/dev/null"); rc == 0 {
		r.privPrefix = "sudo "
	} else if _, rc, _ := sshExec(c, "command -v doas >/dev/null"); rc == 0 {
		r.privPrefix = "doas "
	} else {
		r.privPrefix = "sudo "
	}
	r.escProbed = true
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
		// probeGuestCaps may short-circuit on capsProbed (pm/svc
		// already known via the sequential fallback) without
		// touching privPrefix — check escProbed afterwards either
		// way and probe the ladder when it is still unset.
		r.probeGuestCaps(c)
		if !r.escProbed {
			r.probeEscalation(c)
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
		// -S syncs repodata first — on a guest whose pkgdb was never
		// fetched (live envs, fresh installs) plain -y reports
		// "not found" for packages that do exist upstream. xbps also
		// refuses all installs until the manager itself is current
		// ("The 'xbps' package must be updated"), so self-update
		// runs ahead of every install; up-to-date is a cheap no-op.
		return priv + "xbps-install -yu xbps >/dev/null 2>&1; " +
			priv + "xbps-install -Sy " + q, nil
	case "pkg":
		// `pkg` is ambiguous: FreeBSD pkg(8) and illumos IPS share the
		// binary name but not the CLI — IPS `pkg install` has no -y
		// (it's already non-interactive) and rc=2s on it. Discriminate
		// on uname; ASSUME_ALWAYS_YES keeps FreeBSD non-interactive
		// without -y on every subcommand.
		return priv + "sh -c 'if [ \"$(uname -s)\" = SunOS ]; then " +
			"pkg install " + q + "; else " +
			"env ASSUME_ALWAYS_YES=yes pkg install -y " + q + "; fi'", nil
	case "pkg_add":
		// pkg_add reports "Can't find <pkg>" yet still exits 0 —
		// seen on a real OpenBSD 8.0 guest where qemu-guest-agent
		// isn't in the repo. pkg_info is the honest post-check.
		// The PATH prefix covers NetBSD's sbin-less ssh-exec default
		// (pkg_add/pkg_info live in /usr/sbin — "not found" otherwise).
		return "export PATH=/usr/local/sbin:/usr/pkg/sbin:/usr/sbin:/sbin:$PATH; " +
			// -I differs by flavour: OpenBSD needs it for noninteractive
			// (it prompts otherwise) while on NetBSD it means "don't run
			// +INSTALL scripts" — the dbus package then never creates its
			// user or /var/lib/dbus and the service can't start (seen
			// live: dbus=YES in rc.conf, daemon dead at provision).
			"flag=-I; [ \"$(uname -s)\" = NetBSD ] && flag=; " +
			priv + "pkg_add $flag " + q + " >/dev/null 2>&1 && " +
			priv + "pkg_info " + q + " >/dev/null 2>&1", nil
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
		// Solus images ship a pinned repo index whose package
		// versions drift off the CDN (observed: openssh-server
		// 9.3_p1-48 → 404, repo already at 10.6_p2-70). Refresh
		// the index first — same cold-db pattern as pkgin.
		// --ignore-safety: after a repo repoint eopkg's safety
		// switch forces a full reverse-dep UPGRADE cascade before
		// honouring the requested install (observed: qemu-guest-agent
		// stalled 24min+ resolving the whole tree under TCG); the
		// flag keeps the install to just the requested package.
		return priv + "eopkg update-repo >/dev/null 2>&1; " +
			priv + "eopkg install -y --ignore-safety " + q, nil
	case "emerge":
		// --noreplace converges on re-run. --autounmask-continue
		// applies keyword/USE changes in the same invocation —
		// --autounmask-write alone writes the config then still
		// fails asking for a re-run (live gento lightdm: needed
		// freetype-harfbuzz + systemd-policykit USE flips).
		return priv + "emerge --quiet --noreplace --autounmask-continue=y " + q, nil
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
		{"dinit", "command -v dinitctl"},
		{"rc.d", "command -v sysrc"},
		{"rcctl", "command -v rcctl"},
		{"procd", "test -x /sbin/procd"},
		{"launchd", "command -v launchctl"}, // macOS — before bare sysv
		{"shepherd", "command -v herd"},     // guix system
		{"smf", "command -v svcadm"},        // illumos — before bare sysv
		{"s6", "command -v s6-svscan || command -v s6-rc"},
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
// waitForSSH is the shared wait-ssh step body — reconfigure runs
// carry profile credentials, not the ephemeral run key (AUT-MID-002).
func (r *runCtx) waitForSSH(ctx context.Context) error {
	if len(r.auth) > 0 {
		return waitSSHAuth(ctx, r.e, r.sshPort, r.prov.sshUser(r.p),
			time.Duration(r.p.Automation.SSHTimeoutMin)*time.Minute,
			r.auth...)
	}
	return waitSSH(ctx, r.e, r.sshPort, r.prov.sshUser(r.p), r.kp,
		time.Duration(r.p.Automation.SSHTimeoutMin)*time.Minute)
}

// guestReboot issues the platform reboot command over SSH. POSIX
// guests get a detached `sleep 2; reboot` so the exec returns before
// sshd dies; Windows/macOS commands self-schedule or drop the
// session — either way the result is ignored because await-reboot's
// banner-drop watch is the real proof the machine restarted.
func (r *runCtx) guestReboot(ctx context.Context) error {
	c, err := r.dialSSH()
	if err != nil {
		return err
	}
	defer c.Close()
	cmd := rebootGuestCmd(guestPlatform(r.p.System.OS))
	r.e.progress("guest-reboot", "issuing "+cmd)
	_, _, _ = sshExecDeadline(c, cmd, 20*time.Second)
	return nil
}

// rebootGuestCmd picks the reboot incantation per guest family —
// every branch prefers a privileged path and degrades to the plain
// command, so a passwordless-sudo profile and a root-login profile
// both work.
func rebootGuestCmd(plat string) string {
	switch plat {
	case "windows":
		return `shutdown /r /t 3 /f`
	case "macos":
		return `sudo -n shutdown -r now 2>/dev/null || shutdown -r now`
	default:
		// POSIX/BSD: systemd → sysv-style shutdown → bare reboot,
		// detached so sshd can die mid-exec without hanging the step.
		return `nohup sh -c 'sleep 2; { sudo -n systemctl reboot 2>/dev/null || sudo -n shutdown -r now 2>/dev/null || sudo -n reboot 2>/dev/null || reboot; }' >/dev/null 2>&1 &`
	}
}

// awaitReboot proves the guest actually restarted: first the SSH
// banner must DISAPPEAR (slirp hostfwd keeps the host port answering,
// so only the missing banner counts as down), then the same auth
// path as wait-ssh brings it back.
func (r *runCtx) awaitReboot(ctx context.Context) error {
	if err := waitSSHDown(ctx, r.e, r.sshPort, 3*time.Minute); err != nil {
		return err
	}
	r.e.progress("await-reboot", "ssh down — waiting for return")
	return r.waitForSSH(ctx)
}

// (BSD scripts use underscores — qemu-guest-agent → qemu_guest_agent).
func svcEnableCmd(mgr, svc, priv string) string {
	q := shellQ(svc)
	switch mgr {
	case "systemd":
		// -f on the retry: openSUSE pre-links the DM alias
		// display-manager.service → display-manager-legacy.service,
		// and a plain enable refuses to replace it ("already
		// exists"). Enabling a chosen DM means exactly replacing
		// that link.
		return priv + "systemctl enable --now " + q + " || " +
			priv + "systemctl -f enable --now " + q
	case "openrc":
		return priv + "rc-update add " + q + " default; " +
			priv + "rc-service " + q + " start"
	case "runit":
		return priv + "ln -sf /etc/sv/" + q + " /var/service/ 2>/dev/null || " +
			priv + "ln -sf /etc/sv/" + q + " /run/runit/service/; " +
			priv + "sv start " + q + " || true"
	case "dinit":
		// dinitctl enable lands the boot.d entry and starts the
		// service in one shot (chimera/artix-dinit documented path).
		return priv + "dinitctl enable " + q + " 2>/dev/null || " +
			priv + "dinitctl start " + q
	case "s6":
		// s6 "enable" is the supervise symlink inside the dir
		// svscan scans — sources vary by distro (/etc/s6/sv,
		// /etc/sv); svscan picks the link up on its next rescan.
		return priv + "ln -sf /etc/s6/sv/" + q + " /var/service/ 2>/dev/null || " +
			priv + "ln -sf /etc/sv/" + q + " /var/service/ 2>/dev/null || " +
			priv + "ln -sf /etc/s6/sv/" + q + " /run/service/; " +
			priv + "s6-svc -u /var/service/" + q + " 2>/dev/null || true"
	case "rc.d":
		base := strings.ReplaceAll(svc, "-", "_")
		// service start exits 1 when the daemon already runs — an
		// earlier boot or run started it, not a failure. Accept
		// "status says running" as success (seen on the real fbsd
		// run: qemu_guest_agent enabled+running reported unmatched).
		// PATH prefix: NetBSD ssh-exec lacks /usr/sbin (service).
		// pkgsrc rc scripts ship under share/examples/rc.d and nothing
		// copies them — PKG_RCD_SCRIPTS is a build-time mk.conf knob,
		// not pkg_install.conf (verified against the 11.0 man page) —
		// copy it into /etc/rc.d first or the service can't run.
		// Enable knob differs by flavour: FreeBSD sysrc writes
		// svc_enable=YES while NetBSD rc.conf keys are bare svc=YES
		// (sshd=YES, dhcpcd=YES — no _enable suffix, no sysrc binary).
		return "export PATH=/usr/local/sbin:/usr/pkg/sbin:/usr/sbin:/sbin:$PATH; " +
			"for d in /usr/pkg/share/examples/rc.d /usr/local/share/examples/rc.d; do " +
			"[ -f /etc/rc.d/" + svc + " ] || " +
			"{ [ -f $d/" + svc + " ] && cp $d/" + svc + " /etc/rc.d/" + svc + "; }; done; " +
			"if command -v sysrc >/dev/null 2>&1; then " +
			priv + "sysrc " + shellQ(base+"_enable=YES") + "; else " +
			"v=" + base + "; grep -q \"^$v=\" /etc/rc.conf 2>/dev/null && " +
			"sed -i.bak \"s|^$v=.*|$v=YES|\" /etc/rc.conf || " +
			"echo $v=YES >> /etc/rc.conf; fi; { " +
			priv + "service " + q + " start || " +
			priv + "service " + q + " status >/dev/null 2>&1; }"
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
// started it instead) — but it also skips a FAILED unit, leaving an
// enabled-but-dead DM dead forever (seen on debdesk: lightdm enable
// --now failed pre-accountsservice, try-restart no-oped). Restart
// those explicitly. Other inits restart unconditionally, which is
// harmless for a service that just got enabled. (svcRestartCmd in
// profile.go is the repairs-side builder — different signature.)
func svcRestartByMgr(mgr, svc, priv string) string {
	q := shellQ(svc)
	switch mgr {
	case "systemd":
		return "{ " + priv + "systemctl try-restart " + q + " || true; }; " +
			"{ " + priv + "systemctl is-failed --quiet " + q + " && " +
			priv + "systemctl restart " + q + " || true; }"
	case "openrc":
		return priv + "rc-service " + q + " restart"
	case "runit":
		return priv + "sv restart " + q
	case "dinit":
		return priv + "dinitctl restart " + q
	case "s6":
		// s6-svc -t asks supervise to terminate; an up-marked
		// service comes straight back — the effective restart.
		return priv + "s6-svc -t /var/service/" + q + " 2>/dev/null || " +
			priv + "s6-svc -t /run/service/" + q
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
	// NetBSD's ssh-exec default PATH lacks /usr/sbin — useradd/pw/
	// sysrc all "not found" without the prefix (seen on real run).
	b.WriteString("export PATH=/usr/local/sbin:/usr/pkg/sbin:/usr/sbin:/sbin:$PATH\n")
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

	// BSD pw (FreeBSD/HardenedBSD/DragonFly) — runs before adduser:
	// FreeBSD base ships an INTERACTIVE adduser script that hangs on
	// stdin forever, so pw must win where both exist.
	b.WriteString(" } || { command -v pw >/dev/null && pw useradd -n " + qn + " -m")
	if shell != "" {
		b.WriteString(" -s " + shellQ(shell))
	}
	if len(u.Groups) > 0 {
		b.WriteString(" -G " + shellQ(groups))
	}
	b.WriteString(";")

	// busybox adduser (Alpine) — different flag shape: -D skips the
	// password prompt, groups join one at a time. </dev/null guards
	// against non-busybox adduser variants (Debian perl, FreeBSD
	// script) that prompt and would otherwise hang on EOF.
	b.WriteString(" } || { command -v adduser >/dev/null && { adduser -D")
	if shell != "" {
		b.WriteString(" -s " + shellQ(shell))
	}
	b.WriteString(" " + qn + " </dev/null")
	for _, g := range u.Groups {
		b.WriteString(" && adduser " + qn + " " + shellQ(g) + " </dev/null")
	}
	b.WriteString("; };")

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
		// The privilege alternative must not poison the &&-chain: on a
		// guest with neither sudo/sudoers.d NOR doas both branches
		// evaluate false and everything after (authorized_keys!) would
		// be skipped — seen on a real Alpine live guest. || true keeps
		// the chain honest without hiding creation failures, which
		// still surface via the outer || alternatives.
		b.WriteString(" && { { command -v sudo >/dev/null || [ -d /etc/sudoers.d ]; } && { mkdir -p /etc/sudoers.d; echo " +
			shellQ(u.Name+" ALL=(ALL) NOPASSWD:ALL") + " > /etc/sudoers.d/" + qn +
			" && chmod 440 /etc/sudoers.d/" + qn + "; } || { command -v doas >/dev/null && { mkdir -p /etc/doas.d; echo " +
			shellQ("permit nopass "+u.Name) + " > /etc/doas.d/" + qn + ".conf && chmod 600 /etc/doas.d/" + qn + ".conf; }; } || true; }")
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
		r.recordSkip(provisionSkip{Section: "tools", Item: "spice-vdagent",
			Reason: "graphical stack detected but no supported package manager"})
		return
	}
	cmd, err := pkgInstallCmd(pm, "spice-vdagent", priv)
	if err != nil {
		r.recordSkip(provisionSkip{Section: "tools", Item: "spice-vdagent",
			Reason: "no install command for package manager " + pm})
		return
	}
	if out, rc, err := sshExec(c, cmd+" 2>&1"); err != nil || rc != 0 {
		r.e.progress("provision",
			"spice-vdagent not installable — skipping: "+tailLines(out, 1))
		r.recordSkip(provisionSkip{Section: "tools", Item: "spice-vdagent",
			Reason: "package not installable: " + tailLines(out, 1)})
		return
	}
	mgr := r.svcMgr(c)
	// The daemon unit is spice-vdagentd on systemd AND on Alpine's
	// openrc package (proven on the real guest — service named
	// spice-vdagentd, not spice-vdagent); some openrc/BSD ports use
	// spice-vdagent. Try both — the first enable that lands wins.
	// No detected init → report the package landed without claiming
	// an enable.
	if mgr == "" {
		r.e.progress("provision", "spice-vdagent installed (no svc manager detected)")
		r.recordSkip(provisionSkip{Section: "tools", Item: "spice-vdagent",
			Reason: "installed but no service manager detected to enable it"})
		return
	}
	// Artix ships the openrc init script as a separate package —
	// without it rc-update has no /etc/init.d entry to enable.
	r.ensureSplitInitScript(c, priv, pm, mgr, "spice-vdagent")
	for _, svc := range []string{"spice-vdagentd", "spice-vdagent", "spice_vdagentd"} {
		if _, rc, _ := sshExec(c, svcEnableCmd(mgr, svc, priv)+" >/dev/null 2>&1"); rc == 0 {
			r.e.progress("provision", "spice-vdagent installed + enabled ("+mgr+")")
			return
		}
	}
	r.e.progress("provision", "spice-vdagent installed (no svc manager matched)")
	r.recordSkip(provisionSkip{Section: "tools", Item: "spice-vdagent",
		Reason: mgr + " matched but no spice-vdagent unit name enabled"})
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
	if pm == "" {
		r.recordSkip(provisionSkip{Section: "tools", Item: "qemu-guest-agent",
			Reason: "no supported package manager — agent expected from install payload"})
		return
	}
	if !pkgMgrPrivileged(pm) {
		r.recordSkip(provisionSkip{Section: "tools", Item: "qemu-guest-agent",
			Reason: pm + " is a per-user manager — cannot install a system daemon"})
		return
	}
	// Package naming: most distros ship qemu-guest-agent; OpenWrt's
	// opkg feed ships it as qemu-ga instead.
	pkg := "qemu-guest-agent"
	if pm == "opkg" {
		pkg = "qemu-ga"
	}
	cmd, err := pkgInstallCmd(pm, pkg, priv)
	if err != nil {
		r.recordSkip(provisionSkip{Section: "tools", Item: "qemu-guest-agent",
			Reason: "no install command for package manager " + pm})
		return
	}
	out, rc, err := sshExec(c, cmd+" 2>&1")
	if err != nil || rc != 0 {
		r.e.progress("provision",
			"qemu-guest-agent not installable — skipping: "+tailLines(out, 1))
		r.recordSkip(provisionSkip{Section: "tools", Item: "qemu-guest-agent",
			Reason: "package not installable: " + tailLines(out, 1)})
		return
	}
	// Enable+start under whatever init the guest runs. The FreeBSD
	// port ships the rc script as qemu-guest-agent (dashes — the
	// rc.conf var still underscores) and OpenWrt's procd unit is
	// qemu-ga, so every shipping spelling is tried.
	mgr := r.svcMgr(c)
	if mgr == "" {
		r.e.progress("provision", "qemu-guest-agent installed (no svc manager detected)")
		r.recordSkip(provisionSkip{Section: "tools", Item: "qemu-guest-agent",
			Reason: "installed but no service manager detected to enable it"})
		return
	}
	r.ensureSplitInitScript(c, priv, pm, mgr, "qemu-guest-agent")
	for _, svc := range []string{"qemu-guest-agent", "qemu_guest_agent", "qemu-ga", "qemu_ga"} {
		if _, rc, _ := sshExec(c, svcEnableCmd(mgr, svc, priv)+" >/dev/null 2>&1"); rc == 0 {
			r.e.progress("provision", "qemu-guest-agent installed + enabled ("+mgr+")")
			return
		}
	}
	// The manager matched but every enable command failed — say so
	// instead of blaming detection: on a VM without the virtio agent
	// channel the unit enables-but-won't-start, which is what the
	// "matched" wording used to hide.
	r.e.progress("provision", "qemu-guest-agent installed ("+mgr+" enable failed — "+
		"missing virtio agent channel or unit?)")
	r.recordSkip(provisionSkip{Section: "tools", Item: "qemu-guest-agent",
		Reason: mgr + " matched but no qemu-guest-agent unit enabled"})
}

// ensureSplitInitScript lands the service-manager init script for a
// daemon on distros that split it out of the app package — artix
// ships <pkg>-<init> (lightdm-openrc, spice-vdagent-openrc) in its
// world repo; without it rc-update has no /etc/init.d entry to add.
// Best-effort: a missing variant just leaves the app installed.
func (r *runCtx) ensureSplitInitScript(c *ssh.Client, priv, pm, mgr, svc string) {
	if pm != "pacman" || (mgr != "openrc" && mgr != "runit" &&
		mgr != "dinit" && mgr != "s6") {
		return
	}
	if cmd, err := pkgInstallCmd(pm, svc+"-"+mgr, priv); err == nil {
		sshExec(c, cmd+" >/dev/null 2>&1")
	}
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
	// Autologin is declared *together with* the identity — if the
	// account doesn't exist (attach against a foreign VM, an installer
	// that named it differently) provision creates it with everything
	// a desktop session needs, then converges password/groups either
	// way. A user that still can't be materialised is the only skip.
	if !r.provisionDesktopUser(c, priv, user) {
		r.e.emit("provision.desktop", map[string]any{
			"autologin": true, "user": user, "dm": "none", "rc": 1})
		r.recordSkip(provisionSkip{Section: "identity", Item: "autologin",
			Reason: "user " + user + " does not exist on the guest and could not be created"})
		r.e.progress("provision",
			"identity.autologin skipped — user "+user+" does not exist and could not be created")
		return
	}
	probe := r.probeDesktop(c, priv, user, false)
	dm, noSess, noAuto, lyNoPam := probe.dm, probe.noSess, probe.noAuto, probe.lyNoPam
	sawMarker, rc := probe.sawMarker, probe.rc
	dmProvided, sessProvided := "", ""
	// A guest with no greeter at all can't meet "opens on a
	// desktop" by config alone — but "the machine must end ready"
	// is still reachable: install a default DM (and later a minimal
	// session) from the guest's own package manager, then re-probe.
	// Only when the probe actually ran (sawMarker) is "none" a fact
	// about the guest and not about our access to it. xdm/wdm are
	// autologin-unsupported — treat them as absent: a real DM
	// alongside them delivers the declared intent where they can't.
	// The re-probe runs whether or not a DM landed: the tty1 getty
	// fallback is the last resort for "no DM could be installed".
	if dm == "none" && sawMarker {
		if name := r.ensureDesktopDM(c, priv); name != "" {
			dmProvided = name
		}
		probe = r.probeDesktop(c, priv, user, true)
		dm, noSess, noAuto, lyNoPam = probe.dm, probe.noSess, probe.noAuto, probe.lyNoPam
		sawMarker, rc = probe.sawMarker, probe.rc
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
		if sawMarker {
			reason += " — default lightdm install attempted but failed"
		}
		if noAuto != "" {
			reason = "display manager present but autologin-unsupported upstream:" + noAuto +
				" — default lightdm install attempted but failed"
		}
		if !sawMarker {
			// The probe emitted nothing at all — the script couldn't
			// run (rc reflects it: 127 sudo-missing, 126 denied…).
			// "No DM" would be a lie: the guest's DM layout was never
			// inspected.
			reason = fmt.Sprintf("autologin probe did not run (rc=%d): %s",
				rc, tailLines(probe.out, 1))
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
	// A DM with zero session files opens an empty greeter — install
	// a minimal real session (icewm ships an xsession entry on every
	// pm family) and re-probe so the DM config also picks up the
	// fresh autologin-session. tty1 needs no DM but does need the
	// session file it already found, so it's excluded on purpose.
	if noSess && dm != "tty1" {
		if name := r.ensureDesktopSession(c, priv); name != "" {
			sessProvided = name
			probe = r.probeDesktop(c, priv, user, true)
			// noAuto/sawMarker describe the FIRST probe's "no DM"
			// verdict — nothing downstream re-reads them, so the
			// re-probe only refreshes what is actually consumed.
			dm, noSess, lyNoPam = probe.dm, probe.noSess, probe.lyNoPam
			rc = probe.rc
			if dm == "none" || dm == "declarative" {
				r.e.emit("provision.desktop", map[string]any{
					"autologin": true, "user": user, "dm": dm, "rc": rc})
				r.recordSkip(provisionSkip{Section: "identity", Item: "autologin",
					Reason: "installed session " + sessProvided + " but the display manager probe now reports " + dm})
				return
			}
		}
	}
	// Config written ≠ desktop reached: a DM that isn't enabled at
	// boot still lands the guest on a console login, and a DM missing
	// its session stack (no X server, no seat manager, no udev
	// tagging, no bus) sits at a greeter-or-nothing forever. Converge
	// the stack first — the restarted DM only honours autologin once
	// the seat exists — then enable+start each configured DM under
	// the detected init (FreeBSD rc.conf, OpenBSD rcctl, runit
	// symlinks — packages there don't self-enable), and on systemd
	// pull the boot target up to graphical so a multi-user.target
	// server image honours the declared intent too.
	mgr := r.svcMgr(c)
	var landed, depsMissing []string
	if !noSess {
		landed, depsMissing = r.convergeDesktopDeps(c, priv, mgr)
	}
	var enabled []string
	if mgr != "" {
		if mgr == "systemd" {
			// daemon-reload registers the drop-ins this script just
			// wrote (tty1 getty override) before any enable runs.
			_, _, _ = sshExec(c, priv+"systemctl daemon-reload >/dev/null 2>&1; "+
				priv+"systemctl set-default graphical.target >/dev/null 2>&1")
		}
		for _, dm := range strings.Fields(dm) {
			// Split-init distros (artix) ship the service script in
			// <pkg>-<init> — a detected DM can still have no
			// /etc/init.d entry for rc-update to add.
			r.ensureSplitInitScript(c, priv, r.pkgMgr(c), mgr, dm)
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
	var rebootNeeds []string
	for _, need := range landed {
		// Installing a display-capable kernel does not change the
		// running one — the new drivers only appear after a boot
		// into it, so consumers get structured evidence instead of
		// hunting the progress log.
		if need == "dispdrv" {
			rebootNeeds = append(rebootNeeds, need)
		}
	}
	r.e.emit("provision.desktop", map[string]any{
		"autologin": true, "user": user, "dm": dm, "rc": rc,
		"enabled":       strings.Join(enabled, " "),
		"dm_provided":   dmProvided,
		"sess_provided": sessProvided,
		"deps":          strings.Join(landed, " "),
		"deps_missing":  strings.Join(depsMissing, " "),
		"reboot":        strings.Join(rebootNeeds, " ")})
	if len(depsMissing) > 0 {
		r.e.progress("provision",
			"desktop stack incomplete — could not provide: "+strings.Join(depsMissing, ", ")+
				" (install manually and re-run, or the greeter/session may never start)")
	}
	for _, need := range landed {
		if need == "dispdrv" {
			r.e.progress("provision",
				"display-capable kernel installed — the running kernel has no DRM/fb "+
					"drivers; the graphical session appears after a reboot into it")
		}
	}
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

// provisionDesktopUser makes the autologin account real and
// desktop-ready: it creates the user when absent (dispatching on the
// guest's own tooling like provision.users does — useradd, busybox
// adduser, BSD pw, dscl, bare /etc/passwd — with the house sudoers
// entry and the profile's authorized keys), sets the identity
// password when the profile carries one, and joins every
// session-hardware group the guest actually has — video/input/audio/
// render/seat matter on non-logind inits (openrc, BSD) where no
// pam_elogind grants the seat, and nopasswdlogin is created+joined so
// PAM greeters that gate passwordless entry on it accept the account.
// Returns false when the account still doesn't exist after trying.
func (r *runCtx) provisionDesktopUser(c *ssh.Client, priv, user string) bool {
	if _, erc, _ := sshExec(c, "id -u "+shellQ(user)+" >/dev/null 2>&1"); erc == 0 {
		r.desktopUserConverge(c, priv, user)
		return true
	}
	u := ProvUser{
		Name:  user,
		Shell: "/bin/sh",
		Sudo:  true,
		Key:   strings.Join(r.p.Identity.SSHAuthorizedKeys, "\n"),
	}
	out, _, _ := sshExec(c, priv+"sh -c "+shellQ(userProvisionCmd(u))+" 2>&1")
	if _, erc2, _ := sshExec(c, "id -u "+shellQ(user)+" >/dev/null 2>&1"); erc2 != 0 {
		r.e.progress("provision",
			"identity user "+user+" creation failed: "+tailLines(out, 1))
		return false
	}
	r.e.progress("provision", "identity user "+user+" created (autologin)")
	r.desktopUserConverge(c, priv, user)
	return true
}

// desktopUserConverge applies the state a graphical session expects
// the account to be in — password from the profile and membership of
// the desktop groups present on the guest. Idempotent; converges on
// every run so reconfigure converges too.
func (r *runCtx) desktopUserConverge(c *ssh.Client, priv, user string) {
	if _, erc, _ := sshExec(c, priv+"sh -c "+
		shellQ(desktopConvergeScript(user, r.p.Identity.Password,
			r.p.Identity.SSHAuthorizedKeys))+" >/dev/null 2>&1"); erc != 0 {
		r.e.progress("provision", "desktop account convergence for "+user+" hit errors (best-effort)")
	}
}

// desktopConvergeScript builds the POSIX fragment desktopUserConverge
// runs: set the password when the profile supplies one (every
// platform's own mechanism — chpasswd, BSD pw -h 0, dscl, OpenBSD
// encrypt, NetBSD pwhash, util-linux passwd --stdin) then join each
// session-hardware group present. grep /etc/group is the membership
// probe — getent is absent on busybox/BSD/macOS. nopasswdlogin is
// created when nothing provides it: gdm-password/lightdm PAM stacks
// on Debian-family guests consult it for passwordless entry.
func desktopConvergeScript(user, password string, keys []string) string {
	qu := shellQ(user)
	var b strings.Builder
	b.WriteString("user=" + qu + "; ")
	if password != "" {
		qp := shellQ(password)
		b.WriteString("{ command -v chpasswd >/dev/null && printf '%s:%s\\n' " +
			qu + " " + qp + " | chpasswd; } || " +
			"{ command -v pw >/dev/null && printf '%s\\n' " + qp + " | pw mod user " + qu + " -h 0; } || " +
			"{ command -v dscl >/dev/null && dscl . -passwd /Users/" + qu + " " + qp + " >/dev/null; } || " +
			"{ command -v encrypt >/dev/null && usermod -p \"$(encrypt " + qp + ")\" " + qu + "; } || " +
			"{ command -v pwhash >/dev/null && usermod -p \"$(pwhash " + qp + ")\" " + qu + "; } || " +
			"{ echo " + qp + " | passwd " + qu + " --stdin >/dev/null 2>&1; }; ")
	}
	// nopasswdlogin is Debian's no-password-PAM group; Arch ships the
	// same mechanism as `autologin` (its lightdm-autologin PAM stack
	// gates on `user ingroup autologin`). Neither exists by default —
	// create whichever the distro's PAM stack references.
	b.WriteString("for g in video input audio render seat netdev plugdev nopasswdlogin autologin admin; do ")
	b.WriteString("grep -q \"^$g:\" /etc/group 2>/dev/null || { [ \"$g\" = nopasswdlogin ] || [ \"$g\" = autologin ]; } && ")
	b.WriteString("{ { command -v groupadd >/dev/null && groupadd -f \"$g\"; } || ")
	b.WriteString("{ command -v addgroup >/dev/null && addgroup \"$g\"; } || ")
	b.WriteString("{ command -v pw >/dev/null && pw groupadd \"$g\" -q; }; } 2>/dev/null || continue; ")
	b.WriteString("{ command -v usermod >/dev/null && usermod -aG \"$g\" \"$user\"; } || ")
	b.WriteString("{ command -v pw >/dev/null && pw groupmod \"$g\" -m \"$user\"; } || ")
	b.WriteString("{ command -v adduser >/dev/null && adduser \"$user\" \"$g\" </dev/null; } || ")
	b.WriteString("{ command -v dseditgroup >/dev/null && dseditgroup -o edit -a \"$user\" -t user \"$g\"; } ")
	b.WriteString(">/dev/null 2>&1; done")
	// Installers that pre-create the identity user don't always land
	// the profile's keys (OpenBSD's autoinstall consumes only the
	// first repeated answer) — append-miss each into authorized_keys
	// so the converged account authenticates with what the profile
	// declared. Append, never truncate: the run's own ephemeral key
	// may already sit there and must survive.
	if len(keys) > 0 {
		b.WriteString("; H=$(eval echo ~" + qu + ") && install -d -m 700 -o " + qu +
			" $H/.ssh && touch $H/.ssh/authorized_keys && chmod 600 $H/.ssh/authorized_keys")
		for _, k := range keys {
			b.WriteString(" && { grep -qF " + shellQ(k) +
				" $H/.ssh/authorized_keys || echo " + shellQ(k) + " >> $H/.ssh/authorized_keys; }")
		}
		b.WriteString(" && chown " + qu + " $H/.ssh/authorized_keys")
	}
	return b.String()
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

// desktopProbe is the parsed outcome of one autologinScript run —
// extracted so the provision flow can re-probe after installing the
// pieces a bare guest was missing.
type desktopProbe struct {
	out       string
	rc        int
	dm        string
	noSess    bool
	noAuto    string
	lyNoPam   bool
	sawMarker bool
}

func (r *runCtx) probeDesktop(c *ssh.Client, priv, user string, tty1 bool) desktopProbe {
	p := desktopProbe{dm: "none"}
	p.out, p.rc, _ = sshExec(c, priv+"sh -c "+shellQ(autologinScript(user, tty1))+" 2>&1")
	for _, line := range strings.Split(p.out, "\n") {
		line = strings.TrimSpace(line)
		if m, ok := strings.CutPrefix(line, "QP-ALOGIN:"); ok {
			p.dm = strings.TrimSpace(m)
			p.sawMarker = true
		}
		if line == "QP-NOSESS:1" {
			p.noSess = true
		}
		if line == "QP-LYNOPAM:1" {
			p.lyNoPam = true
		}
		if m, ok := strings.CutPrefix(line, "QP-NOAUTO:"); ok {
			p.noAuto = strings.TrimSpace(m)
		}
	}
	return p
}

// desktopDMSets are the display-manager package sets tried in order
// when a guest declares autologin but ships no DM at all. LightDM is
// the default: it runs on X11, needs no compositor choices, and its
// autologin skips the greeter entirely — so a bare "lightdm" install
// is already desktop-capable; the greeter packages are best-effort
// extras for the manual-login fallback and live in the same set
// because a missing name fails the whole pm invocation anyway. An
// empty list means the pm has no sane default — honest skip.
func desktopDMSets(pm, svcMgr string) [][]string {
	switch pm {
	case "apk", "apt", "zypper", "pkg":
		return [][]string{{"lightdm", "lightdm-gtk-greeter"}, {"lightdm"}}
	case "dnf":
		return [][]string{{"lightdm", "lightdm-gtk"}, {"lightdm"}}
	case "pacman", "xbps":
		sets := [][]string{{"lightdm", "lightdm-gtk-greeter"},
			{"lightdm", "lightdm-gtk3-greeter"}, {"lightdm"}}
		if pm == "pacman" && (svcMgr == "openrc" || svcMgr == "runit" ||
			svcMgr == "dinit" || svcMgr == "s6") {
			// Artix splits daemon init scripts into <pkg>-<init>
			// packages (world repo) — without lightdm-openrc there is
			// no /etc/init.d/lightdm for rc-update to enable. The
			// init-aware set goes first; Arch (systemd, and artix if
			// the variant is absent) falls through to the plain sets.
			sets = append([][]string{
				{"lightdm", "lightdm-gtk-greeter", "lightdm-" + svcMgr}}, sets...)
		}
		return sets
	case "urpmi", "tdnf":
		return [][]string{{"lightdm"}, {"sddm"}}
	case "eopkg":
		// Solus ships lightdm + gtk greeter in the main repo.
		return [][]string{{"lightdm", "lightdm-gtk-greeter"}, {"lightdm"}}
	case "emerge":
		// x11-misc/lightdm + the gtk greeter — both in ::gentoo.
		return [][]string{{"x11-misc/lightdm", "x11-misc/lightdm-gtk-greeter"},
			{"x11-misc/lightdm"}}
	case "pkg_add", "pkgin":
		// pkgsrc carries no lightdm — slim (light, X11, conf-file
		// autologin) then sddm (heavier Qt stack). OpenBSD never
		// reaches this: its base xenodm wins the probe first.
		return [][]string{{"slim"}, {"sddm"}}
	}
	return nil
}

// ensureDesktopDM installs the first DM set the guest's package
// manager accepts and returns its name ("" when none landed). The
// caller re-probes — the set landing says nothing about detection.
func (r *runCtx) ensureDesktopDM(c *ssh.Client, priv string) string {
	pm, mgr := r.pkgMgr(c), r.svcMgr(c)
	if name := r.installPkgSet(c, priv, pm, desktopDMSets(pm, mgr)); name != "" {
		return name
	}
	// RHEL-family: lightdm only ships in EPEL, never in the base
	// repos — a Rocky/Alma cloud guest fails every set until the
	// repo exists. Bootstrap it once, then retry the same sets.
	// Fedora carries lightdm natively so it never reaches this.
	if pm == "dnf" && r.ensureEPEL(c, priv) {
		return r.installPkgSet(c, priv, pm, desktopDMSets(pm, mgr))
	}
	return ""
}

// installPkgSet tries each package set in order, installing every
// member of a set before accepting it (a missing name fails the
// whole pm invocation anyway), and returns the set's first name.
func (r *runCtx) installPkgSet(c *ssh.Client, priv, pm string, sets [][]string) string {
	for _, set := range sets {
		ok := true
		for _, pkg := range set {
			cmd, err := pkgInstallCmd(pm, pkg, priv)
			if err != nil {
				ok = false
				break
			}
			if _, irc, _ := sshExec(c, cmd+" >/dev/null 2>&1"); irc != 0 {
				ok = false
				break
			}
		}
		if ok {
			return set[0]
		}
	}
	return ""
}

// ensureEPEL lands epel-release on a dnf guest — the documented way
// to reach the desktop packages RHEL-likes exclude from base. It is
// a no-op when the repo already exists; a clean false when it can't
// be installed (then the run skips honestly instead of pretending).
func (r *runCtx) ensureEPEL(c *ssh.Client, priv string) bool {
	if _, rc, _ := sshExec(c, "rpm -q epel-release >/dev/null 2>&1"); rc == 0 {
		return true
	}
	cmd, err := pkgInstallCmd("dnf", "epel-release", priv)
	if err != nil {
		return false
	}
	if _, rc, _ := sshExec(c, cmd+" >/dev/null 2>&1"); rc != 0 {
		return false
	}
	// The new repo's metadata must be fetched before its packages
	// resolve — dnf does it lazily, but an explicit makecache keeps
	// the retry set deterministic.
	_, _, _ = sshExec(c, priv+"dnf -y makecache >/dev/null 2>&1")
	return true
}

// desktopSessionCandidates are the minimal real sessions installed
// when a DM exists but no session files do — a DM that opens a
// greeter with nothing to log into is not "ready for the desktop".
// icewm is the pick: one package, an xsession entry everywhere, no
// compositor/GPU requirements, and a usable panel+WM out of the box.
func desktopSessionCandidates(pm string) []string {
	switch pm {
	case "apk", "apt", "dnf", "zypper", "pacman", "xbps", "pkg", "pkg_add", "pkgin",
		"urpmi", "tdnf", "eopkg":
		return []string{"icewm"}
	case "emerge":
		// Gentoo atoms need the category — bare "icewm" doesn't resolve.
		return []string{"x11-wm/icewm"}
	}
	return nil
}

func (r *runCtx) ensureDesktopSession(c *ssh.Client, priv string) string {
	pm := r.pkgMgr(c)
	for round := 0; round < 2; round++ {
		for _, pkg := range desktopSessionCandidates(pm) {
			cmd, err := pkgInstallCmd(pm, pkg, priv)
			if err != nil {
				break
			}
			if _, irc, _ := sshExec(c, cmd+" >/dev/null 2>&1"); irc == 0 {
				return pkg
			}
		}
		// icewm is EPEL-only on RHEL-likes — same bootstrap as the DM.
		if pm != "dnf" || !r.ensureEPEL(c, priv) {
			break
		}
	}
	return ""
}

// desktopDepsScript probes the session stack a display manager needs
// to actually open a desktop — the config landing is necessary, not
// sufficient. A real Alpine run proved the failure shape: lightdm
// running, autologin file read, seat0 present… and no session ever
// started, because xorg-server was absent, udevd had never tagged the
// GPU (seat CanGraphical=no), elogind was stopped and polkit wasn't
// installed. Each gap echoes a token the runner maps to packages:
//
//	xserver — X session files exist but no Xorg/X binary runs them
//	seatmgr — no loginctl AND no seatd (Linux non-systemd → elogind;
//	          BSDs → seatd/consolekit)
//	devmgr  — no udevd (Linux non-systemd → eudev; busybox mdev
//	          creates /dev nodes but never tags seat devices, so
//	          logind reports CanGraphical=no and the DM waits forever)
//	dbus    — no dbus-daemon (every freedesktop DM needs the bus)
//	polkit  — no polkit policy dir/binary (seat & session auth)
//
// systemd guests skip seatmgr/devmgr — logind+udev are inherent.
func desktopDepsScript() string {
	return `need=""
sharedir=/usr/share
case "$(uname -s)" in
  FreeBSD|DragonFly) sharedir=/usr/local/share ;;
  NetBSD)          sharedir=/usr/pkg/share ;;
esac
# Unmatched globs stay literal under POSIX sh — ls exits non-zero on
# any missing operand, so the file-existence test must grep ls's
# output, not trust its rc. (Caught on the real Alpine guest: X was
# absent but the need never emitted because a BSD dir glob missed.)
# lightdm-xsession.desktop is Exec=default — a wrapper the lightdm
# package itself ships, not a real session. With no DE installed it
# counts as "sessions present" while opening nothing (seen on the
# real debdesk run). It never qualifies anywhere sessions are probed.
qpreal() { grep -v '/lightdm-xsession\.desktop$'; }
# DM binaries live in sbin — a plain user's PATH hides them, and a
# leftover config dir proves nothing after a package remove. Probe
# the binary in every prefix family.
qbin() { command -v "$1" >/dev/null 2>&1 || [ -x "/usr/sbin/$1" ] || \
  [ -x "/usr/local/sbin/$1" ] || [ -x "/usr/pkg/sbin/$1" ] || \
  [ -x "/sbin/$1" ] || [ -x "/usr/bin/$1" ] || [ -x "/usr/local/bin/$1" ] || \
  [ -x "/usr/pkg/bin/$1" ] || [ -x "/usr/X11R7/bin/$1" ] || \
  [ -x "/usr/X11R6/bin/$1" ]; }
if ls $sharedir/xsessions/*.desktop /usr/share/xsessions/*.desktop \
    /usr/local/share/xsessions/*.desktop /usr/pkg/share/xsessions/*.desktop \
    2>/dev/null | qpreal | grep -q . \
  && ! qbin Xorg && ! qbin X; then
  need="$need xserver"
fi
# The DM-less tty1 path launches X via "exec startx <sess>" — sessions
# present but no DM binary and no startx still can't open a desktop.
if ! qbin startx; then
  dmseen=""
  for d in gdm gdm3 sddm lightdm lxdm nodm greetd xenodm slim emptty ly; do
    qbin "$d" && dmseen=1 && break
  done
  if [ -z "$dmseen" ] && ls $sharedir/xsessions/*.desktop \
      /usr/share/xsessions/*.desktop /usr/local/share/xsessions/*.desktop \
      2>/dev/null | qpreal | grep -q .; then
    need="$need xinit"
  fi
fi
case "$(uname -s)" in
  Linux)
    if [ ! -d /run/systemd/system ]; then
      { command -v loginctl >/dev/null 2>&1 || command -v seatd >/dev/null 2>&1; } \
        || need="$need seatmgr"
      { qbin udevd || qbin systemd-udevd \
        || ls /lib/systemd/systemd-udevd /usr/lib/systemd/systemd-udevd \
          /lib/udev/udevd /usr/lib/udev/udevd 2>/dev/null | grep -q . \
        || pgrep -x udevd >/dev/null 2>&1; } || need="$need devmgr"
    fi ;;
  FreeBSD|DragonFly|NetBSD)
    # Binary presence is not enough on package-managed inits: ports
    # install the rc script but nothing starts it, so probe the
    # RUNNING daemon (pgrep) or its session helper, not the file.
    { pgrep -x seatd >/dev/null 2>&1 || command -v ck-launch-session >/dev/null 2>&1 \
      || pgrep -x console-kit-daemon >/dev/null 2>&1; } || need="$need seatmgr" ;;
esac
# DMs die on "Failed to get system bus" without a RUNNING bus — the
# dbus-daemon binary installed-but-stopped is the rc.d failure shape
# (seen on the real fbsd run: lightdm enabled, dead on a missing bus).
{ { command -v dbus-daemon >/dev/null 2>&1 \
    || command -v dbus-broker-launch >/dev/null 2>&1; } \
  && { pgrep -x dbus-daemon >/dev/null 2>&1 \
    || pgrep -x dbus-broker-launch >/dev/null 2>&1 \
    || ls /run/dbus/system_bus_socket /var/run/dbus/system_bus_socket \
      2>/dev/null | grep -q .; }; } || need="$need dbus"
# polkit's *rules* dirs (/usr/share/polkit-1) ship with packages that
# merely declare policies — accountsservice pulls one — so a dir
# proves nothing. Only the daemon binary or pkcheck counts.
{ command -v polkitd >/dev/null 2>&1 || command -v pkcheck >/dev/null 2>&1 \
  || ls /usr/lib/polkit-1/polkitd /usr/lib64/polkit-1/polkitd \
      /usr/libexec/polkitd /usr/libexec/polkit-1/polkitd \
      /usr/local/libexec/polkitd 2>/dev/null | grep -q .; } \
  || need="$need polkit"
# A kernel without display drivers can never open a desktop — Debian
# cloud kernels (linux-image-cloud-amd64) ship no drivers/gpu/drm at
# all, so X dies with "no screens found" no matter what userspace is
# installed (seen on the real debdesk run). Capability-probe, not
# flavour-name-probe: a device node or the module tree both count as
# "the kernel can drive a console".
case "$(uname -s)" in
  Linux)
    if ! ls /dev/dri/card* /dev/fb* 2>/dev/null | grep -q . \
      && ! ls /sys/bus/virtio/drivers/virtio_gpu 2>/dev/null | grep -q . \
      && ! ls /lib/modules/$(uname -r)/kernel/drivers/gpu/drm 2>/dev/null | grep -q .; then
      need="$need dispdrv"
    fi ;;
  FreeBSD|DragonFly)
    # No drm-kmod drives virtio/std VGA on FreeBSD — X needs the scfb
    # driver pinned to the VGA's PCI address or it dies with "Cannot
    # run in framebuffer mode. Please specify busIDs" (seen on the
    # real fbsd run). A skippable Device fragment fixes it, so emit
    # the need only when X exists, no DRM does, and no scfb config
    # already binds a bus.
    if qbin Xorg \
      && ! ls /dev/dri/card* 2>/dev/null | grep -q . \
      && ! grep -rls 'Driver.*"scfb"' \
        /usr/local/etc/X11/xorg.conf.d /etc/X11/xorg.conf.d \
        /usr/local/share/X11/xorg.conf.d /etc/X11 2>/dev/null | grep -q .; then
      need="$need fbbind"
    fi ;;
esac
# Debian's lightdm exits 1 when org.freedesktop.Accounts is not on the
# system bus — observed on the real debdesk run: lightdm enabled and
# configured, dead with "The name org.freedesktop.Accounts was not
# provided". Other builds log and continue, so probe the daemon
# binary, not the distro.
if command -v lightdm >/dev/null 2>&1 \
  && ! command -v accounts-daemon >/dev/null 2>&1 \
  && ! ls /usr/lib/accountsservice/accounts-daemon \
      /usr/libexec/accounts-daemon /usr/local/libexec/accounts-daemon \
      /usr/lib/accounts-daemon 2>/dev/null | grep -q .; then
  need="$need acctsvc"
fi
echo "QP-DEPS-NEED:${need:-none}"`
}

// desktopPkgCandidates maps a session-stack need to the package names
// each package manager knows it by, most-specific first. An empty
// list means the pm has no sensible package — the need is reported
// missing, never silently dropped.
func desktopPkgCandidates(pm, need string) []string {
	shared := map[string][]string{
		"dbus":    {"dbus"},
		"polkit":  {"polkit"},
		"acctsvc": {"accountsservice"},
	}
	switch pm {
	case "apk":
		shared["xserver"] = []string{"xorg-server"}
		shared["seatmgr"] = []string{"elogind"}
		shared["devmgr"] = []string{"eudev"}
		shared["xinit"] = []string{"xinit"}
	case "xbps":
		shared["xserver"] = []string{"xorg-server", "xorg"}
		shared["seatmgr"] = []string{"elogind"}
		shared["devmgr"] = []string{"eudev"}
		shared["xinit"] = []string{"xinit"}
	case "apt":
		shared["xserver"] = []string{"xserver-xorg"}
		shared["seatmgr"] = []string{"elogind"}
		shared["devmgr"] = []string{"eudev"}
		shared["polkit"] = []string{"policykit-1", "polkitd"}
		shared["xinit"] = []string{"xinit"}
		// The fix for a display-driverless kernel is the full kernel —
		// Debian metapackage first, Ubuntu's flavour name after it.
		shared["dispdrv"] = []string{"linux-image-amd64", "linux-image-generic"}
	case "pacman":
		shared["xserver"] = []string{"xorg-server"}
		shared["xinit"] = []string{"xorg-xinit"}
		shared["dispdrv"] = []string{"linux"}
	case "dnf":
		shared["xserver"] = []string{"xorg-x11-server-Xorg"}
		shared["xinit"] = []string{"xorg-x11-xinit"}
		shared["dispdrv"] = []string{"kernel"}
	case "zypper":
		shared["xserver"] = []string{"xorg-x11-server"}
		shared["xinit"] = []string{"xinit"}
		shared["dispdrv"] = []string{"kernel-default"}
	case "emerge":
		shared["xserver"] = []string{"xorg-server"}
		shared["seatmgr"] = []string{"elogind", "seatd"}
		shared["devmgr"] = []string{"eudev", "udev"}
		shared["xinit"] = []string{"x11-apps/xinit"}
	case "pkg":
		shared["xserver"] = []string{"xorg"}
		shared["seatmgr"] = []string{"seatd"}
		shared["xinit"] = []string{"xinit"}
	case "pkgin":
		shared["xserver"] = []string{"modular-xorg-server"}
		shared["seatmgr"] = []string{"seatd", "consolekit"}
		shared["xinit"] = []string{"xinit"}
	case "pkg_add":
		// OpenBSD's own xenodm needs nothing; ports DMs want dbus.
		shared["xserver"] = nil // base xenocara — absent means no X ports at all
		// NetBSD (the other pkg_add guest): pkgsrc binary packages —
		// seatd/consolekit exist there; unreachable on OpenBSD whose
		// seatmgr probe never fires (not in the BSD case arm).
		shared["seatmgr"] = []string{"seatd", "consolekit"}
		shared["xinit"] = []string{"xinit"}
	case "slackpkg":
		shared["xserver"] = []string{"xorg-server"}
		shared["seatmgr"] = []string{"elogind"}
		shared["devmgr"] = []string{"eudev"}
		shared["xinit"] = []string{"xinit"}
	case "urpmi", "tdnf":
		shared["xserver"] = []string{"xorg-x11-server-Xorg"}
		shared["xinit"] = []string{"xorg-x11-xinit"}
	case "eopkg":
		shared["xserver"] = []string{"xorg-server"}
		shared["xinit"] = []string{"xinit"}
	}
	return shared[need]
}

// depSvc is one service a converged need wants running under the
// guest's init — runlevel matters for OpenRC: Alpine's setup-devd
// stages udev/udev-trigger/udev-settle into sysinit (device tagging
// must finish before anything in default runs) and udev-postmount
// into default. Other managers ignore the field.
type depSvc struct{ name, runlevel string }

// desktopDepServices returns the service groups a need requires
// under the detected init — each group is a list of alternative
// names where ONE successful enable is enough, and EVERY group must
// produce one for the need to count as converged. Needs not listed
// carry no service: polkit is dbus-activated everywhere and the X
// server runs as a child of the DM, not as a daemon.
func desktopDepServices(mgr, need string) [][]depSvc {
	switch need {
	case "seatmgr":
		switch mgr {
		case "openrc", "runit", "sysv":
			return [][]depSvc{{{name: "elogind"}}}
		case "rc.d":
			return [][]depSvc{{{name: "seatd"}, {name: "consolekit"}}}
		case "rcctl":
			return nil // OpenBSD: xenodm self-manages, no seat service
		}
	case "devmgr":
		switch mgr {
		case "openrc":
			return [][]depSvc{
				{{name: "udev", runlevel: "sysinit"}},
				{{name: "udev-trigger", runlevel: "sysinit"}},
			}
		case "runit":
			return [][]depSvc{{{name: "udevd"}}}
		case "sysv":
			return [][]depSvc{{{name: "eudev"}, {name: "udev"}}}
		}
	case "dbus":
		switch mgr {
		case "rcctl":
			return [][]depSvc{{{name: "messagebus"}}} // OpenBSD names it messagebus
		default:
			return [][]depSvc{{{name: "dbus"}}}
		}
	}
	return nil
}

// desktopDepOptional lists services that improve persistence but are
// not load-bearing for the desktop reaching the glass on this boot —
// enabled fire-and-forget after the required groups.
func desktopDepOptional(mgr, need string) []depSvc {
	if need == "devmgr" && mgr == "openrc" {
		return []depSvc{{name: "udev-settle", runlevel: "sysinit"}, {name: "udev-postmount", runlevel: "default"}}
	}
	return nil
}

// desktopDepEnableCmd enables one dep service — sysinit-runlevel
// entries go through rc-update's explicit runlevel (svcEnableCmd
// always stages into default), everything else uses the generic
// per-init builder.
func desktopDepEnableCmd(mgr string, s depSvc, priv string) string {
	if mgr == "openrc" && s.runlevel != "" {
		return priv + "rc-update add " + shellQ(s.name) + " " + s.runlevel + "; " +
			priv + "rc-service " + shellQ(s.name) + " start"
	}
	return svcEnableCmd(mgr, s.name, priv)
}

// convergeDesktopDeps installs and starts the session-stack pieces
// the guest is missing so a configured DM can really open a desktop.
// Runs between autologin config and DM restart — a DM restarted
// before elogind/udev exist never sees the seat it was configured
// for. Returns the need tokens that are still missing afterwards so
// the event evidence is precise about what couldn't be provided.
func (r *runCtx) convergeDesktopDeps(c *ssh.Client, priv, mgr string) (landed, missing []string) {
	out, rc, _ := sshExec(c, priv+"sh -c "+shellQ(desktopDepsScript())+" 2>&1")
	var needs string
	for _, line := range strings.Split(out, "\n") {
		if m, ok := strings.CutPrefix(strings.TrimSpace(line), "QP-DEPS-NEED:"); ok {
			needs = strings.TrimSpace(m)
		}
	}
	if needs == "" {
		if rc != 0 {
			r.e.progress("provision", "desktop stack probe failed (rc="+
				fmt.Sprint(rc)+") — dependency gaps may be unreported")
		}
		return nil, nil
	}
	if needs == "none" {
		return nil, nil
	}
	pm := r.pkgMgr(c)
	// Activation order on a live guest: the bus first, then device
	// tagging, then the seat manager — logind only grants the seat
	// once udev has tagged the GPU/input. polkit's slot between them
	// is not load-bearing; xserver has no service at all.
	for _, need := range []string{"dbus", "acctsvc", "devmgr", "seatmgr", "polkit", "xserver", "xinit", "fbbind", "dispdrv"} {
		if !strings.Contains(" "+needs+" ", " "+need+" ") {
			continue
		}
		if need == "fbbind" {
			// Not a package — the FreeBSD scfb X driver only binds a
			// framebuffer when a Device section names the VGA's PCI
			// slot ("Cannot run in framebuffer mode. Please specify
			// busIDs" otherwise; seen on the real fbsd run). pciconf
			// reports the slot the X server must be pointed at.
			if _, frc, _ := sshExec(c, priv+"sh -c "+shellQ(
				`sel=$(pciconf -lv 2>/dev/null | sed -n 's/^vgapci[0-9]*@\(pci[0-9:]*\):.*/\1/p' | head -n 1)
[ -n "$sel" ] && mkdir -p /usr/local/etc/X11/xorg.conf.d && \
printf 'Section "Device"\n\tIdentifier "fb0"\n\tDriver "scfb"\n\tBusID "%s"\nEndSection\n' "$sel" \
  > /usr/local/etc/X11/xorg.conf.d/10-quickprovision-scfb.conf`)+" >/dev/null 2>&1"); frc == 0 {
				landed = append(landed, need)
			} else {
				missing = append(missing, need)
			}
			continue
		}
		cands := desktopPkgCandidates(pm, need)
		installed := false
		for _, pkg := range cands {
			cmd, err := pkgInstallCmd(pm, pkg, priv)
			if err != nil {
				break
			}
			if _, irc, _ := sshExec(c, cmd+" >/dev/null 2>&1"); irc == 0 {
				installed = true
				break
			}
		}
		if !installed && len(cands) > 0 {
			r.e.progress("provision",
				"desktop dep "+need+": package install failed ("+pm+") — trying services anyway")
		}
		// A service already on the guest converges even when no
		// package could be installed — try every alternative in every
		// group; the need lands only when every group yields one.
		groups := desktopDepServices(mgr, need)
		svcOk := true
		for _, grp := range groups {
			ok := false
			for _, s := range grp {
				if _, erc, _ := sshExec(c, desktopDepEnableCmd(mgr, s, priv)+" >/dev/null 2>&1"); erc == 0 {
					ok = true
					break
				}
			}
			if !ok {
				svcOk = false
			}
		}
		for _, s := range desktopDepOptional(mgr, need) {
			_, _, _ = sshExec(c, desktopDepEnableCmd(mgr, s, priv)+" >/dev/null 2>&1")
		}
		if need == "dispdrv" && installed && pm == "apt" {
			// The full kernel only helps once booted — and Debian/Ubuntu
			// cloud images pin GRUB's default entry to the driverless
			// cloud flavour, so a plain reboot lands on the same wrong
			// kernel again (seen on debdesk). Removing the cloud flavour
			// regenerates grub.cfg against the only kernel left: the
			// display-capable one.
			_, _, _ = sshExec(c, "dpkg -l 'linux-image-*' 2>/dev/null | "+
				"awk '$1==\"ii\" && $2 ~ /-(cloud|kvm|aws|azure|gcp|oracle|ibm)/ {print $2}' | "+
				"xargs -r "+priv+"DEBIAN_FRONTEND=noninteractive "+
				"apt-get -o DPkg::Lock::Timeout=600 -y remove >/dev/null 2>&1")
		}
		if need == "devmgr" {
			// Proven on the real Alpine guest: services start under
			// supervise-daemon, so enable returns before udevd owns
			// its socket — udev-trigger racing right behind tags
			// nothing and seat0 stays CanGraphical=no forever. A
			// second explicit coldplug + settle AFTER everything is
			// up fixes the race deterministically. udevadm exists
			// only where a udev landed, so guard it.
			_, _, _ = sshExec(c, "{ command -v udevadm >/dev/null 2>&1 && "+priv+
				"udevadm trigger --action=add --type=devices && "+priv+
				"udevadm settle --timeout=15; } >/dev/null 2>&1")
		}
		if len(groups) > 0 {
			// Service-backed needs: a running service is the proof —
			// a package that installed but never started does not
			// put a desktop on the glass.
			if svcOk {
				landed = append(landed, need)
			} else {
				missing = append(missing, need)
			}
		} else if installed {
			landed = append(landed, need)
		} else {
			missing = append(missing, need)
		}
	}
	return landed, missing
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
//
// tty1 permits the getty/startx fallback inside the probe. The first
// probe runs with it disabled: on a guest where a real DM could be
// installed the getty override would otherwise win and the DM install
// would never be attempted. It is enabled on the re-probe after the
// DM install was tried (success or failure) — last resort, not first.
func autologinScript(user string, tty1 bool) string {
	t1 := "0"
	if tty1 {
		t1 = "1"
	}
	return `user=` + shellQ(user) + `
tty1ok=` + t1 + `
export PATH=/usr/local/sbin:/usr/pkg/sbin:/usr/sbin:/sbin:$PATH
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
# lightdm-xsession.desktop is Exec=default — a wrapper lightdm itself
# ships, not a real session. With no DE installed it counts as a
# session that opens nothing (seen on the real debdesk run: lightdm
# installed, no DE, probe reported sessions present). It never
# qualifies as "a session exists" nor as the pinned autologin target.
qpreal() { grep -v '/lightdm-xsession\.desktop$'; }
# A leftover config dir is not a DM: apt-get remove lightdm leaves
# /etc/lightdm behind while the binary is gone (seen on the real
# debdesk run — the probe claimed lightdm while ensureDesktopDM was
# never asked to reinstall it). Detection requires a runnable binary;
# PATH is checked first, then the sbin/bin roots of every prefix
# family, so a plain user's PATH (no sbin) can't hide it either.
qbin() { command -v "$1" >/dev/null 2>&1 || [ -x "/usr/sbin/$1" ] || \
  [ -x "/usr/local/sbin/$1" ] || [ -x "/usr/pkg/sbin/$1" ] || \
  [ -x "/sbin/$1" ] || [ -x "/usr/bin/$1" ] || [ -x "/usr/local/bin/$1" ] || \
  [ -x "/usr/pkg/bin/$1" ] || [ -x "/usr/X11R7/bin/$1" ] || \
  [ -x "/usr/X11R6/bin/$1" ]; }
gdmdir=""
qbin gdm && gdmdir="$etcdir/gdm"
qbin gdm3 && gdmdir="$etcdir/gdm3"
for d in $gdmdir; do
  if [ -n "$d" ]; then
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
if qbin sddm; then
  sess=$(basename "$(ls $sharedir/wayland-sessions/*.desktop $sharedir/xsessions/*.desktop \
    /usr/share/wayland-sessions/*.desktop /usr/share/xsessions/*.desktop 2>/dev/null | qpreal | head -n 1)")
  mkdir -p "$etcdir/sddm.conf.d" 2>/dev/null
  dropin="$etcdir/sddm.conf.d/99-quickprovision-autologin.conf"
  { echo '[Autologin]'; echo "User=$user"; [ -n "$sess" ] && echo "Session=$sess"; } \
    > "$dropin" 2>/dev/null
  ok "^User=$user" "$dropin" sddm
fi
if qbin lightdm; then
  # autologin-session is not optional: lightdm resolves the session
  # name 'default' when nothing pins it, and guests whose DE installs
  # only e.g. xfce.desktop answer "Can't find session 'default'" and
  # fall back to the greeter — proven on a real Alpine run. The first
  # session file on disk is the honest pin.
  sess=$(basename "$(ls $sharedir/xsessions/*.desktop /usr/share/xsessions/*.desktop \
    $sharedir/wayland-sessions/*.desktop /usr/share/wayland-sessions/*.desktop \
    2>/dev/null | qpreal | head -n 1)" .desktop)
  mkdir -p "$etcdir/lightdm/lightdm.conf.d" 2>/dev/null
  dropin="$etcdir/lightdm/lightdm.conf.d/99-quickprovision-autologin.conf"
  printf '[Seat:*]\nautologin-user=%s\nautologin-user-timeout=0\n' "$user" \
    > "$dropin" 2>/dev/null
  [ -n "$sess" ] && printf 'autologin-session=%s\n' "$sess" >> "$dropin" 2>/dev/null
  ok "^autologin-user=$user" "$dropin" lightdm
fi
if qbin lxdm; then
  conf="$etcdir/lxdm/lxdm.conf"
  mkdir -p "$etcdir/lxdm" 2>/dev/null; touch "$conf" 2>/dev/null
  if grep -q '^autologin=' "$conf"; then
    sedi "s/^autologin=.*/autologin=$user/" "$conf"
  else
    sedi "s/^\[base\]/[base]\nautologin=$user/" "$conf"
  fi
  grep -q '^autologin=' "$conf" || echo "autologin=$user" >> "$conf"
  ok "^autologin=$user" "$conf" lxdm
fi
if qbin nodm; then
  touch /etc/default/nodm 2>/dev/null
  sedi 's/^NODM_ENABLED=.*/NODM_ENABLED=true/' /etc/default/nodm
  sedi "s/^NODM_USER=.*/NODM_USER=$user/" /etc/default/nodm
  grep -q '^NODM_ENABLED=' /etc/default/nodm || echo 'NODM_ENABLED=true' >> /etc/default/nodm
  grep -q '^NODM_USER=' /etc/default/nodm || echo "NODM_USER=$user" >> /etc/default/nodm
  grep -q '^NODM_USER=' /etc/default/nodm && found="$found nodm"
fi
for gc in "$etcdir/greetd/config.toml" "$etcdir/greetd/greetd.toml"; do
  [ -f "$gc" ] && break
done
if qbin greetd; then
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
if qbin xenodm; then
  xc=/etc/X11/xenodm/xenodm-config
  mkdir -p /etc/X11/xenodm 2>/dev/null; touch "$xc" 2>/dev/null
  sedi '/autoLogin:/d' "$xc"
  printf 'DisplayManager.*.autoLogin: %s\n' "$user" >> "$xc" 2>/dev/null
  ok 'autoLogin: ' "$xc" xenodm
  # xenodm ignores freedesktop session files entirely — its Xsession
  # execs ~/.xsession, and OpenBSD ports like icewm ship no .desktop.
  # Without the hook the autologin lands on the stock Xsession
  # fallback, not the session the run installed.
  if ! ls $sharedir/xsessions/*.desktop $sharedir/wayland-sessions/*.desktop \
      /usr/share/xsessions/*.desktop /usr/local/share/xsessions/*.desktop \
      2>/dev/null | qpreal | grep -q .; then
    xwmcmd=
    for xwm in icewm-session icewm startxfce4 mate-session cwm fvwm; do
      command -v "$xwm" >/dev/null 2>&1 && { xwmcmd=$xwm; break; }
    done
    eval "xhome=~$user"
    if [ -n "$xwmcmd" ] && [ -d "$xhome" ]; then
      printf 'exec %s\n' "$xwmcmd" > "$xhome/.xsession"
      chmod 755 "$xhome/.xsession"
      chown "$user" "$xhome/.xsession" 2>/dev/null || true
    fi
  fi
fi
if qbin slim; then
  conf=$etcdir/slim.conf; mkdir -p "$etcdir" 2>/dev/null
  # pkgsrc materialises slim.conf through +INSTALL/CONF_FILES — a
  # package added with install scripts skipped (pkg_add -I) leaves it
  # empty, which loses the xserver path/login_cmd the DM needs. Seed
  # it from the shipped example before touching autologin fields.
  if [ ! -s "$conf" ]; then
    for sx in "$etcdir/../share/examples/slim/slim.conf" /usr/pkg/share/examples/slim/slim.conf /usr/local/share/examples/slim/slim.conf; do
      [ -f "$sx" ] && cp "$sx" "$conf" 2>/dev/null && break
    done
  fi
  touch "$conf" 2>/dev/null
  sedi "s/^#\?[[:space:]]*default_user.*/default_user $user/" "$conf"
  sedi 's/^#\?[[:space:]]*auto_login.*/auto_login yes/' "$conf"
  grep -q '^default_user' "$conf" || echo "default_user $user" >> "$conf"
  grep -q '^auto_login' "$conf" || echo 'auto_login yes' >> "$conf"
  ok '^auto_login yes' "$conf" slim
  # On *BSD slim's login_cmd runs the xdm Xsession contract — it
  # execs ~/.xsession and ignores freedesktop .desktop entries, so an
  # installed WM never launches without the same hook xenodm gets.
  case $(uname -s) in
    NetBSD|OpenBSD|FreeBSD|DragonFly)
      eval "xhome=~$user"
      if [ -d "$xhome" ] && ! grep -q '^[[:space:]]*exec ' "$xhome/.xsession" 2>/dev/null; then
        xwmcmd=
        for xwm in icewm-session icewm startxfce4 mate-session cwm fvwm; do
          command -v "$xwm" >/dev/null 2>&1 && { xwmcmd=$xwm; break; }
        done
        if [ -n "$xwmcmd" ]; then
          printf 'exec %s\n' "$xwmcmd" >> "$xhome/.xsession"
          chmod 755 "$xhome/.xsession"; chown "$user" "$xhome/.xsession" 2>/dev/null || true
        fi
      fi ;;
  esac
fi
if qbin emptty; then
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
if qbin ly; then
  sess=$(basename "$(ls $sharedir/wayland-sessions/*.desktop $sharedir/xsessions/*.desktop \
    /usr/share/wayland-sessions/*.desktop /usr/share/xsessions/*.desktop 2>/dev/null | qpreal | head -n 1)" .desktop)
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
if [ "$tty1ok" = 1 ] && [ -z "$found" ] && [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
  sessf=$(ls $sharedir/wayland-sessions/*.desktop /usr/share/wayland-sessions/*.desktop 2>/dev/null | head -n 1)
  sesskind=wayland
  [ -z "$sessf" ] && { sessf=$(ls $sharedir/xsessions/*.desktop /usr/share/xsessions/*.desktop 2>/dev/null | qpreal | head -n 1); sesskind=x11; }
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
# A real DM supersedes a getty override from an earlier run: our own
# drop-in (identifiable by this user's autologin line) is removed and
# the getty restarted, or tty1 would keep racing the DM for the seat.
if [ -n "$found" ] && [ "$found" != " tty1" ]; then
  qp_tty1=/etc/systemd/system/getty@tty1.service.d/autologin.conf
  if grep -q "autologin $user" "$qp_tty1" 2>/dev/null; then
    rm -f "$qp_tty1"
    command -v systemctl >/dev/null 2>&1 && \
      { systemctl daemon-reload >/dev/null 2>&1; systemctl try-restart getty@tty1 >/dev/null 2>&1; }
  fi
fi
# Session files: a DM with nothing to log into opens an empty
# greeter — report it so the run warns instead of claiming a desktop.
# xenodm is the exception: it never reads .desktop files, its
# session contract is the user's ~/.xsession written above.
if [ -n "$found" ]; then
  qp_sess=
  ls $sharedir/xsessions/*.desktop $sharedir/wayland-sessions/*.desktop \
    /usr/share/xsessions/*.desktop /usr/share/wayland-sessions/*.desktop \
    /usr/pkg/share/xsessions/*.desktop 2>/dev/null | qpreal | grep -q . && qp_sess=1
  if [ -z "$qp_sess" ]; then
    case "$found" in
      *xenodm*) eval "qp_home=~$user"; [ -f "$qp_home/.xsession" ] && qp_sess=1 ;;
    esac
  fi
  [ -n "$qp_sess" ] || echo "QP-NOSESS:1"
fi
command -v restorecon >/dev/null 2>&1 && restorecon -R "$etcdir" 2>/dev/null
if [ -z "$found" ]; then
  for nd in xdm wdm; do qbin $nd && noauto="$noauto $nd"; done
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
	if !r.provisionDesktopUser(c, priv, user) {
		r.e.emit("provision.desktop", map[string]any{
			"autologin": true, "user": user, "dm": "none", "rc": 1})
		r.recordSkip(provisionSkip{Section: "identity", Item: "autologin",
			Reason: "user " + user + " does not exist on the guest and could not be created"})
		r.e.progress("provision",
			"identity.autologin skipped — user "+user+" does not exist and could not be created")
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
