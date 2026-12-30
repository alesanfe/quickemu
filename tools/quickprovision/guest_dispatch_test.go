package main

// guest_dispatch_test.go: pure-function tests for the guest-side
// dispatch builders — the emitted fragments must carry the right
// tool for each init/package/user family, stay idempotent and never
// leak shell metacharacters out of profile values.

import (
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestSvcEnableCmd: one service-enable fragment per init family —
// systemd, openrc, runit (symlink = enable), FreeBSD-style rc.d
// (sysrc rcvar), OpenBSD rcctl, openwrt procd, sysv service(8).
func TestSvcEnableCmd(t *testing.T) {
	cases := []struct {
		mgr   string
		parts []string
	}{
		{"systemd", []string{"systemctl enable --now 'nginx'"}},
		{"openrc", []string{"rc-update add 'nginx' default", "rc-service 'nginx' start"}},
		{"runit", []string{"ln -sf /etc/sv/'nginx' /var/service/", "/run/runit/service/", "sv start 'nginx'"}},
		{"rc.d", []string{"sysrc 'nginx_enable=YES'", "service 'nginx' start"}},
		{"rcctl", []string{"rcctl enable 'nginx'", "rcctl start 'nginx'"}},
		{"procd", []string{"/etc/init.d/'nginx' enable", "/etc/init.d/'nginx' start"}},
		{"dinit", []string{"dinitctl enable 'nginx'", "dinitctl start 'nginx'"}},
		{"launchd", []string{"launchctl load -w /Library/LaunchDaemons/'nginx'.plist", "launchctl kickstart -k system/'nginx'"}},
		{"shepherd", []string{"herd enable 'nginx'", "herd start 'nginx'"}},
		{"smf", []string{"svcadm enable 'nginx'"}},
		{"s6", []string{"ln -sf /etc/s6/sv/'nginx' /var/service/", "s6-svc -u /var/service/'nginx'"}},
		{"sysv", []string{"service 'nginx' start"}},
		{"", []string{"true"}},
	}
	for _, c := range cases {
		got := svcEnableCmd(c.mgr, "nginx", "sudo ")
		for _, part := range c.parts {
			if !strings.Contains(got, part) {
				t.Errorf("%s: missing %q in %s", c.mgr, part, got)
			}
		}
	}
	// BSD rcvar translation: dashes become underscores — the port
	// names the script qemu_guest_agent.
	if got := svcEnableCmd("rc.d", "qemu-guest-agent", ""); !strings.Contains(got, "qemu_guest_agent_enable") {
		t.Fatalf("rc.d must translate rcvar: %s", got)
	}
	// Injection: service names stay single-quoted under every manager.
	for _, mgr := range []string{"systemd", "openrc", "runit", "rc.d", "rcctl", "procd", "sysv", "dinit", "s6"} {
		if got := svcEnableCmd(mgr, "'; rm -rf /;#", ""); !strings.Contains(got, `'\''`) {
			t.Errorf("%s: quote escaping missing in %q", mgr, got)
		}
	}
}

// svcRestartByMgr mirrors svcEnableCmd's manager matrix — every
// detected init emits its native restart verb, unknown managers
// degrade to a no-op "true".
func TestSvcRestartByMgrManagers(t *testing.T) {
	cases := []struct {
		mgr   string
		parts []string
	}{
		{"systemd", []string{"systemctl try-restart 'nginx'", "systemctl is-failed"}},
		{"openrc", []string{"rc-service 'nginx' restart"}},
		{"runit", []string{"sv restart 'nginx'"}},
		{"dinit", []string{"dinitctl restart 'nginx'"}},
		{"s6", []string{"s6-svc -t /var/service/'nginx'", "/run/service/"}},
		{"rc.d", []string{"service 'nginx' restart"}},
		{"rcctl", []string{"rcctl restart 'nginx'"}},
		{"procd", []string{"/etc/init.d/'nginx' restart"}},
		{"launchd", []string{"launchctl kickstart -k system/'nginx'"}},
		{"shepherd", []string{"herd restart 'nginx'"}},
		{"smf", []string{"svcadm restart 'nginx'"}},
		{"sysv", []string{"service 'nginx' restart"}},
		{"upstart", []string{"true"}},
	}
	for _, c := range cases {
		got := svcRestartByMgr(c.mgr, "nginx", "sudo ")
		for _, part := range c.parts {
			if !strings.Contains(got, part) {
				t.Errorf("%s: missing %q in %s", c.mgr, part, got)
			}
		}
	}
}

// TestPkgInstallCmdManagers: every detected manager emits its native
// install syntax — non-interactive where the tool supports it,
// user-level (no priv) where the manager refuses root.
func TestPkgInstallCmdManagers(t *testing.T) {
	cases := []struct {
		pm    string
		priv  string
		parts []string
		not   []string
	}{
		{"apt", "sudo ", []string{"apt-get", "DPkg::Lock::Timeout", "install -y 'htop'"}, nil},
		{"apk", "sudo ", []string{"sudo apk add 'htop'"}, nil},
		{"dnf", "sudo ", []string{"sudo dnf install -y 'htop'"}, nil},
		{"zypper", "sudo ", []string{"zypper --non-interactive install 'htop'"}, nil},
		{"pacman", "sudo ", []string{"pacman -S --noconfirm 'htop'"}, nil},
		{"xbps", "sudo ", []string{"sudo xbps-install -yu xbps >/dev/null 2>&1; sudo xbps-install -Sy 'htop'"}, nil},
		{"pkg", "sudo ", []string{"ASSUME_ALWAYS_YES=yes", "pkg install -y 'htop'"}, nil},
		{"pkg_add", "sudo ", []string{"pkg_add $flag 'htop'", "pkg_info 'htop'"}, nil},
		{"pkgin", "sudo ", []string{"sudo pkgin -y install 'htop'"}, nil},
		{"brew", "sudo ", []string{"brew install 'htop'"}, []string{"sudo"}},
		{"opkg", "sudo ", []string{"opkg update", "opkg install 'htop'"}, nil},
		{"eopkg", "sudo ", []string{"sudo eopkg update-repo", "sudo eopkg install -y --ignore-safety 'htop'"}, nil},
		{"emerge", "sudo ", []string{"emerge --quiet --noreplace --autounmask-continue=y 'htop'"}, nil},
		{"nix-env", "sudo ", []string{"nix-env -i 'htop'"}, []string{"sudo"}},
		{"guix", "sudo ", []string{"guix install 'htop'"}, []string{"sudo"}},
		{"slackpkg", "sudo ", []string{"slackpkg -batch=on -default_answer=y install 'htop'"}, nil},
		{"urpmi", "sudo ", []string{"sudo urpmi --auto 'htop'"}, nil},
		{"tdnf", "sudo ", []string{"sudo tdnf install -y 'htop'"}, nil},
		{"swupd", "sudo ", []string{"sudo swupd bundle-add 'htop'"}, nil},
	}
	for _, c := range cases {
		got, err := pkgInstallCmd(c.pm, "htop", c.priv)
		if err != nil {
			t.Fatalf("%s: %v", c.pm, err)
		}
		for _, part := range c.parts {
			if !strings.Contains(got, part) {
				t.Errorf("%s: missing %q in %s", c.pm, part, got)
			}
		}
		for _, absent := range c.not {
			if strings.Contains(got, absent) {
				t.Errorf("%s: unexpected %q in %s", c.pm, absent, got)
			}
		}
	}
	if _, err := pkgInstallCmd("nonsense", "x", ""); err == nil {
		t.Fatal("unknown manager must error, not emit a guess")
	}
}

// TestUserProvisionCmd: the emitted fragment dispatches on whatever
// account tool the guest ships — useradd, busybox adduser, BSD pw,
// macOS dscl — stays idempotent via the `id` probe, and resolves the
// home through ~ expansion instead of a hardcoded /home.
func TestUserProvisionCmd(t *testing.T) {
	u := ProvUser{
		Name:   "deploy",
		Shell:  "/bin/sh",
		Groups: []string{"wheel", "docker"},
		Sudo:   true,
		Key:    "ssh-ed25519 AAAA key",
	}
	got := userProvisionCmd(u)
	for _, part := range []string{
		"id 'deploy'",             // idempotency probe
		"useradd -m -s '/bin/sh'", // linux shadow-utils
		"-G 'wheel,docker'",
		"adduser -D -s '/bin/sh' 'deploy'", // busybox
		"adduser 'deploy' 'wheel'",         // busybox per-group join
		"pw useradd -n 'deploy' -m",        // BSD
		"dscl . -create /Users/'deploy'",   // macOS account node
		"dseditgroup -o edit -a 'deploy'",  // macOS groups
		"/etc/sudoers.d/",                  // sudo path
		"NOPASSWD:ALL",
		"/etc/doas.d/", // doas fallback
		"permit nopass deploy",
		"eval echo ~'deploy'", // real home — /Users on macOS
		"authorized_keys",
		"ssh-ed25519 AAAA key",
	} {
		if !strings.Contains(got, part) {
			t.Errorf("missing fragment %q in\n%s", part, got)
		}
	}
	// A bare user: no sudo/doas/key segments at all.
	bare := userProvisionCmd(ProvUser{Name: "svc"})
	for _, absent := range []string{"sudoers.d", "doas.d", "authorized_keys", "NOPASSWD"} {
		if strings.Contains(bare, absent) {
			t.Errorf("bare user must not emit %q: %s", absent, bare)
		}
	}
	// Injection: names/keys can't escape their quoting.
	evil := userProvisionCmd(ProvUser{Name: "'; rm -rf /;#", Key: "x'$(id)'y"})
	if !strings.Contains(evil, `'\''`) {
		t.Errorf("quote escaping missing in %q", evil)
	}
}

// TestGuestEnvCoverage: every provisionable guest family in the
// catalogue maps to a (package-manager, init) pair the builders
// actually emit — the matrix that turns "we support ~91 OSes" into
// "every provisioned guest gets a working environment". A family
// with no PM (imperative-less CoreOS/Flatcar/RouterOS) still needs
// its init covered for services and the guest agent.
func TestGuestEnvCoverage(t *testing.T) {
	families := []struct {
		name string // provider / OS family
		pm   string // detected package manager, "" = none expected
		svc  string // detected init system
	}{
		{"anaconda-kickstart (rhel/fedora)", "dnf", "systemd"},
		{"arch-pacstrap", "pacman", "systemd"},
		{"artix-basestrap", "pacman", "openrc"},
		{"artix-basestrap runit", "pacman", "runit"},
		{"calculate-clinstall", "emerge", "openrc"},
		{"casper-clone (ubuntu flavors)", "apt", "systemd"},
		{"coreos-ignition", "", "systemd"}, // rpm-ostree, no PM
		{"debian-preseed", "apt", "systemd"},
		{"flatcar-ignition", "", "systemd"}, // container-only, no PM
		{"freebsd-shell", "pkg", "rc.d"},
		{"gentoo-stage3", "emerge", "openrc"},
		{"guix-serial", "guix", "shepherd"},
		{"hardenedbsd-shell", "pkg", "rc.d"},
		{"harvester/kairos-configurl", "zypper", "systemd"},
		{"macos-golden", "brew", "launchd"},
		{"macos-recovery", "brew", "launchd"},
		{"netbsd-sets", "pkgin", "rc.d"},
		{"netbsd base pkgsrc", "pkg_add", "rc.d"},
		{"nixos-serial", "nix-env", "systemd"},
		{"nocloud-image (microos)", "zypper", "systemd"},
		{"openbsd-autoinstall", "pkg_add", "rcctl"},
		{"openwrt-serial", "opkg", "procd"},
		{"parrot-live", "apt", "systemd"},
		{"proxmox-autoinstall", "apt", "systemd"},
		{"slackware-live", "slackpkg", "sysv"},
		{"turnkey-live", "apt", "systemd"},
		{"ubiquity-preseed", "apt", "systemd"},
		{"ubuntu-autoinstall", "apt", "systemd"},
		{"ubuntu-desktop-autoinstall", "apt", "systemd"},
		{"ultramarine-live", "dnf", "systemd"},
		{"void-xbps", "xbps", "runit"},
		{"vyos-live", "apt", "systemd"},
		{"alpine (apk)", "apk", "openrc"},
		{"photon (tdnf)", "tdnf", "systemd"},
		{"mageia (urpmi)", "urpmi", "systemd"},
		{"solus (eopkg)", "eopkg", "systemd"},
		{"clear-linux (swupd)", "swupd", "systemd"},
	}
	for _, f := range families {
		if f.pm != "" {
			cmd, err := pkgInstallCmd(f.pm, "qemu-guest-agent", "sudo ")
			if err != nil {
				t.Errorf("%s: pkgInstallCmd(%s): %v", f.name, f.pm, err)
			} else if cmd == "" {
				t.Errorf("%s: pkgInstallCmd(%s) emitted empty command", f.name, f.pm)
			}
		}
		if f.svc != "" {
			got := svcEnableCmd(f.svc, "qemu-guest-agent", "sudo ")
			if got == "" || got == "true" {
				t.Errorf("%s: svcEnableCmd(%s) emitted no-op %q", f.name, f.svc, got)
			}
		}
	}
}

// TestProbeGuestCaps: the one-shot probe resolves pm/svc/escalation
// in a SINGLE SSH exec — the sequential detectors must never run
// once caps are cached (that's the ~30→1 round-trip win).
func TestProbeGuestCaps(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		mu.Lock()
		ran = append(ran, cmd)
		mu.Unlock()
		if strings.Contains(cmd, "pm:") {
			// Emulate a void guest: xbps + runit + doas.
			return "pm:xbps svc:runit esc:doas\n", 0
		}
		return "", 1
	})
	r, _ := testRunCtx(t)
	r.sshPort = srv.port()
	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got := r.pkgMgr(c); got != "xbps" {
		t.Fatalf("pkgMgr = %q, want xbps", got)
	}
	if got := r.svcMgr(c); got != "runit" {
		t.Fatalf("svcMgr = %q, want runit", got)
	}
	if got := r.priv(c); got != "doas " {
		t.Fatalf("priv = %q, want 'doas '", got)
	}
	probes := 0
	for _, cmd := range ran {
		if strings.Contains(cmd, "pm:") {
			probes++
		}
	}
	if probes != 1 {
		t.Fatalf("caps probe ran %d times — must be exactly 1: %v", probes, ran)
	}
	for _, cmd := range ran {
		if strings.Contains(cmd, "command -v") && !strings.Contains(cmd, "pm:") {
			t.Fatalf("sequential detector ran after one-shot probe: %s", cmd)
		}
	}
}

// TestVerifyCmdForDetected: a resolved caps set emits the SINGLE
// manager's probe — no ||-chain, no cross-manager false positives.
func TestVerifyCmdForDetected(t *testing.T) {
	got := verifyCmdFor(
		VerifyCheck{Type: "service", Service: "nginx"}, "apk", "openrc")
	if got != "rc-service 'nginx' status 2>/dev/null | grep -qw started" {
		t.Fatalf("openrc service check: %q", got)
	}
	got = verifyCmdFor(
		VerifyCheck{Type: "service", Service: "nginx", State: "enabled"},
		"xbps", "runit")
	if !strings.Contains(got, "/var/service/'nginx'") {
		t.Fatalf("runit enabled check: %q", got)
	}
	got = verifyCmdFor(
		VerifyCheck{Type: "package", Package: "curl"}, "pkg", "rc.d")
	// illumos IPS answers `pkg list`, FreeBSD pkg(8) answers
	// `pkg info -q` — the check must disambiguate on uname -s.
	if !strings.Contains(got, `uname -s`) ||
		!strings.Contains(got, "pkg list 'curl'") ||
		!strings.Contains(got, "pkg info -q 'curl'") {
		t.Fatalf("freebsd/illumos package check: %q", got)
	}
	// Empty caps → full fallback chain.
	got = verifyCmdFor(
		VerifyCheck{Type: "service", Service: "nginx"}, "", "")
	if !strings.Contains(got, "systemctl") || !strings.Contains(got, "rcctl") {
		t.Fatalf("empty caps must emit the chain: %q", got)
	}
}

// TestWinUserCmd: the PowerShell fragment converges the account —
// create-if-absent, admin group on sudo, key in the right file for
// the account type (administrators_authorized_keys vs ~\.ssh).
func TestWinUserCmd(t *testing.T) {
	adm := winUserCmd(ProvUser{Name: "deploy", Sudo: true, Key: "ssh-ed25519 AAAA"})
	for _, part := range []string{
		"Get-LocalUser -Name 'deploy'",
		"New-LocalUser -Name 'deploy' -NoPassword",
		"Add-LocalGroupMember -Group 'Administrators'",
		"administrators_authorized_keys",
		"icacls $k /inheritance:r",
	} {
		if !strings.Contains(adm, part) {
			t.Errorf("admin fragment missing %q:\n%s", part, adm)
		}
	}
	std := winUserCmd(ProvUser{Name: "svc", Key: "k"})
	if strings.Contains(std, "administrators_authorized_keys") {
		t.Fatalf("standard user key must NOT land in the admin file:\n%s", std)
	}
	if !strings.Contains(std, "'.ssh\\authorized_keys'") {
		t.Fatalf("standard user key path wrong:\n%s", std)
	}
}

// TestProvisionIdentityDispatch: hostname/timezone reach the guest
// via the right tool — the fake answers hostnamectl+timedatectl so
// the generic branches must NOT fire.
func TestProvisionIdentityDispatch(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		mu.Lock()
		ran = append(ran, cmd)
		mu.Unlock()
		switch {
		case strings.Contains(cmd, "hostnamectl"):
			return "", 0
		case strings.Contains(cmd, "timedatectl"):
			return "", 0
		}
		return "", 1
	})
	r, _ := testRunCtx(t)
	r.sshPort = srv.port()
	r.p.Identity.Hostname = "vm01"
	r.p.Locale.Timezone = "Europe/Madrid"
	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, t.TempDir(), false)
	defer r.e.close()
	r.provisionIdentity(c, "sudo ")
	joined := strings.Join(ran, "|")
	if !strings.Contains(joined, "hostnamectl set-hostname") ||
		!strings.Contains(joined, "vm01") {
		t.Fatalf("hostname never applied: %s", joined)
	}
	// The non-hostnamectl fallback must persist Linux hostnames through
	// /etc/hostname as well as legacy rc.conf keys — void-runit otherwise
	// reboots back to the live image's void-live default.
	if !strings.Contains(joined, "$(uname -s)") || !strings.Contains(joined, "> /etc/hostname") {
		t.Fatalf("hostname fallback lacks /etc/hostname persistence: %s", joined)
	}
	if !strings.Contains(joined, "timedatectl set-timezone") ||
		!strings.Contains(joined, "Europe/Madrid") {
		t.Fatalf("timezone never applied: %s", joined)
	}
}

// TestRcvar: BSD service rcvars use underscores where package names
// use dashes — qemu-guest-agent → qemu_guest_agent_enable.
func TestRcvar(t *testing.T) {
	for in, want := range map[string]string{
		"sshd":             "sshd_enable",
		"qemu-guest-agent": "qemu_guest_agent_enable",
		"cron":             "cron_enable",
	} {
		if got := rcvar(in); got != want {
			t.Errorf("rcvar(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestBannerClassification: the SSH server version is the only
// reliable Windows-vs-RouterOS signal — uname fails on both. A
// vanilla OpenSSH banner must classify as neither.
func TestBannerClassification(t *testing.T) {
	cases := []struct {
		banner  string
		windows bool
		ros     bool
	}{
		{"SSH-2.0-OpenSSH_for_Windows_9.5", true, false},
		{"SSH-2.0-OpenSSH_for_Windows_8.1", true, false},
		{"SSH-2.0-ROSSSH", false, true},
		{"SSH-2.0-OpenSSH_8.9p1 Ubuntu-3ubuntu0.6", false, false},
		{"SSH-2.0-dropbear_2020.81", false, false},
		{"SSH-2.0-mod_sftp/0.9.9", false, false},
	}
	for _, c := range cases {
		if got := windowsBanner(c.banner); got != c.windows {
			t.Errorf("windowsBanner(%q) = %v, want %v", c.banner, got, c.windows)
		}
		if got := routerOSBanner(c.banner); got != c.ros {
			t.Errorf("routerOSBanner(%q) = %v, want %v", c.banner, got, c.ros)
		}
	}
}

// TestVerifyCmdRos: every typed check compiles to RouterOS CLI —
// /ip service, /file, /tool fetch, /system package/resource. Values
// ride inside double-quoted rosQ strings; concepts ROS lacks emit a
// literal :error naming the limitation, never a POSIX fragment.
func TestVerifyCmdRos(t *testing.T) {
	got := verifyCmdRos(VerifyCheck{Type: "service", Service: "ssh"})
	for _, w := range []string{"/ip service print", `name="ssh"`, ":error"} {
		if !strings.Contains(got, w) {
			t.Fatalf("ros service check missing %q in %s", w, got)
		}
	}
	if strings.Contains(got, "systemctl") || strings.Contains(got, "sudo") {
		t.Fatalf("ros check leaked POSIX: %s", got)
	}

	got = verifyCmdRos(VerifyCheck{Type: "file", Path: "cfg.rsc", Contains: "export"})
	for _, w := range []string{"/file print", `name="cfg.rsc"`, "/file get", `"export"`} {
		if !strings.Contains(got, w) {
			t.Fatalf("ros file check missing %q in %s", w, got)
		}
	}
	got = verifyCmdRos(VerifyCheck{Type: "file", Path: "x", Mode: "600"})
	if !strings.Contains(got, "POSIX octal") {
		t.Fatalf("ros file.mode must name the POSIX mismatch: %s", got)
	}

	got = verifyCmdRos(VerifyCheck{Type: "http", URL: "http://router.lan/"})
	for _, w := range []string{"/tool fetch", `"http://router.lan/"`, "check-certificate=no"} {
		if !strings.Contains(got, w) {
			t.Fatalf("ros http check missing %q in %s", w, got)
		}
	}

	got = verifyCmdRos(VerifyCheck{Type: "package", Package: "container"})
	if !strings.Contains(got, "/system package print") || !strings.Contains(got, `"container"`) {
		t.Fatalf("ros package check: %s", got)
	}
	got = verifyCmdRos(VerifyCheck{Type: "metric", Metric: "mem-total-mb"})
	if !strings.Contains(got, "/system resource get total-memory") {
		t.Fatalf("ros metric: %s", got)
	}
	for _, typ := range []string{"port", "process"} {
		got = verifyCmdRos(VerifyCheck{Type: typ, Port: 22, Process: "x"})
		if !strings.Contains(got, ":error") {
			t.Fatalf("ros %s check must emit a named :error: %s", typ, got)
		}
	}
	// Injection: a quoted value can't break out of the rosQ string.
	got = verifyCmdRos(VerifyCheck{Type: "service", Service: `ssh" ; /system shutdown ; "`})
	if !strings.Contains(got, `\"`) {
		t.Fatalf("ros injection not escaped: %s", got)
	}
	// Raw commands pass through untouched.
	if got := verifyCmdRos(VerifyCheck{Type: "command", Run: "/export"}); got != "/export" {
		t.Fatalf("ros command passthrough: %s", got)
	}
}

// TestVerifyCmdWin: every typed check compiles to PowerShell —
// Get-Service, Test-NetConnection, Invoke-WebRequest, CIM metrics.
// POSIX-only concepts emit a named Write-Error, never a bash probe.
func TestVerifyCmdWin(t *testing.T) {
	got := verifyCmdWin(VerifyCheck{Type: "service", Service: "sshd"})
	for _, w := range []string{"Get-Service", "'sshd'", "exit 0", "exit 1"} {
		if !strings.Contains(got, w) {
			t.Fatalf("win service check missing %q in %s", w, got)
		}
	}
	got = verifyCmdWin(VerifyCheck{Type: "service", Service: "sshd", State: "enabled"})
	if !strings.Contains(got, "StartType") {
		t.Fatalf("win enabled check: %s", got)
	}
	got = verifyCmdWin(VerifyCheck{Type: "file", Path: `C:\x.txt`, Contains: "tok"})
	for _, w := range []string{"Test-Path", "Select-String", `'C:\x.txt'`} {
		if !strings.Contains(got, w) {
			t.Fatalf("win file check missing %q in %s", w, got)
		}
	}
	got = verifyCmdWin(VerifyCheck{Type: "file", Path: "x", Mode: "600"})
	if !strings.Contains(got, "POSIX octal") {
		t.Fatalf("win file.mode must name the mismatch: %s", got)
	}
	got = verifyCmdWin(VerifyCheck{Type: "port", Host: "10.0.0.1", Port: 3389})
	if !strings.Contains(got, "Test-NetConnection") || !strings.Contains(got, "3389") {
		t.Fatalf("win port check: %s", got)
	}
	got = verifyCmdWin(VerifyCheck{Type: "http", URL: "http://h:8080/health"})
	if !strings.Contains(got, "Invoke-WebRequest") {
		t.Fatalf("win http check: %s", got)
	}
	got = verifyCmdWin(VerifyCheck{Type: "package", Package: "git"})
	for _, w := range []string{"winget list", "Get-Package"} {
		if !strings.Contains(got, w) {
			t.Fatalf("win package check missing %q in %s", w, got)
		}
	}
	got = verifyCmdWin(VerifyCheck{Type: "metric", Metric: "mem-avail-mb"})
	if !strings.Contains(got, "FreePhysicalMemory") {
		t.Fatalf("win metric: %s", got)
	}
	if strings.Contains(got, "uname") || strings.Contains(got, "stat -c") {
		t.Fatalf("win check leaked POSIX: %s", got)
	}
}

// TestUserProvisionCmdPasswdFallback: the chain's last link writes
// /etc/passwd+group directly — OpenWrt/cirros ship no account tool.
func TestUserProvisionCmdPasswdFallback(t *testing.T) {
	got := userProvisionCmd(ProvUser{Name: "deploy", Shell: "/bin/ash"})
	for _, w := range []string{"/etc/passwd", "/etc/group", "mkdir -p '/home/deploy'",
		"':x:$U:$U::'/home/deploy':'/bin/ash'"} {
		if !strings.Contains(got, w) {
			t.Fatalf("passwd fallback missing %q in %s", w, got)
		}
	}
	// Empty shell must default to /bin/sh down here — the dscl
	// branch's zsh fallback only applies on macOS.
	got = userProvisionCmd(ProvUser{Name: "svc"})
	if !strings.Contains(got, "':x:$U:$U::'/home/svc':'/bin/sh'") {
		t.Fatalf("passwd fallback shell default: %s", got)
	}
}

// TestExpandPurposes: a role splices its packages, commands, checks
// and resource floors into the profile — deduped against declared
// entries and prefixed so names never shadow the user's own.
func TestExpandPurposes(t *testing.T) {
	var p Profile
	p.Machine.CPUs = 2
	p.Machine.RAM = "4G"
	p.Provision.Purposes = []string{"flutter", "python", "python"} // dup is a no-op
	p.Provision.Packages = []string{"git"}                         // flutter also wants git
	expandPurposes(&p)

	for _, want := range []string{"git", "python3", "libgtk-3-dev", "ninja-build"} {
		found := false
		for _, got := range p.Provision.Packages {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("purpose package %q never spliced: %v", want, p.Provision.Packages)
		}
	}
	if strings.Count(strings.Join(p.Provision.Packages, ","), "git") != 1 {
		t.Fatalf("git spliced twice: %v", p.Provision.Packages)
	}
	// Command prefixed + prepended (toolchain deps land first).
	if len(p.Provision.Commands) == 0 ||
		!strings.HasPrefix(p.Provision.Commands[0].Name, "purpose-flutter-") {
		t.Fatalf("purpose commands not prepended: %+v", p.Provision.Commands)
	}
	// Checks carry the role prefix and keep their severity.
	var doctor *VerifyCheck
	for i := range p.Verify {
		if p.Verify[i].Name == "flutter-flutter-doctor" {
			doctor = &p.Verify[i]
		}
	}
	if doctor == nil || doctor.Severity != "warning" {
		t.Fatalf("flutter-doctor check missing/mis-severitied: %+v", p.Verify)
	}
	// Floors raise, never lower.
	if p.Machine.CPUs != 4 || p.Machine.RAM != "8G" {
		t.Fatalf("floors not applied: cpus=%d ram=%s", p.Machine.CPUs, p.Machine.RAM)
	}
}

// TestExpandPurposesFloorsDontLower: a beefier declared machine
// keeps its resources — floors only raise undersized ones.
func TestExpandPurposesFloorsDontLower(t *testing.T) {
	var p Profile
	p.Machine.CPUs = 16
	p.Machine.RAM = "32G"
	p.Provision.Purposes = []string{"flutter"}
	expandPurposes(&p)
	if p.Machine.CPUs != 16 || p.Machine.RAM != "32G" {
		t.Fatalf("floors lowered resources: cpus=%d ram=%s", p.Machine.CPUs, p.Machine.RAM)
	}
}

// TestPurposesValidate: a typo'd role is a BAD_PROFILE at load,
// not a silently-empty provision pass.
func TestPurposesValidate(t *testing.T) {
	var p Profile
	p.Provision.Purposes = []string{"fluter"}
	err := validateProfile(&p)
	if err == nil || !strings.Contains(err.Error(), "fluter") ||
		!strings.Contains(err.Error(), "flutter") {
		t.Fatalf("unknown purpose not rejected with catalogue: %v", err)
	}
}

// TestPkgTranslate: canonical names resolve per manager — expanding
// (build-essential), renaming (g++→gcc-c++) and dropping
// (python3-venv where venv is stdlib).
func TestPkgTranslate(t *testing.T) {
	cases := []struct {
		pm, name string
		want     []string
	}{
		{"dnf", "g++", []string{"gcc-c++"}},
		{"dnf", "build-essential", []string{"gcc", "gcc-c++", "make"}},
		{"dnf", "python3-venv", nil},
		{"pacman", "build-essential", []string{"base-devel"}},
		{"pacman", "golang", []string{"go"}},
		{"apk", "python3-pip", []string{"py3-pip"}},
		{"apk", "build-essential", []string{"build-base"}},
		{"zypper", "golang", []string{"go"}},
		{"apt", "g++", []string{"g++"}},   // apt IS the canonical namespace
		{"dnf", "htop", []string{"htop"}}, // unlisted → passthrough
		{"brew", "python3", []string{"python3"}},
	}
	for _, c := range cases {
		got := pkgTranslate(c.pm, c.name)
		if len(got) != len(c.want) {
			t.Fatalf("pkgTranslate(%s,%s) = %v want %v", c.pm, c.name, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("pkgTranslate(%s,%s) = %v want %v", c.pm, c.name, got, c.want)
			}
		}
	}
}

// TestExpandPurposesNeedsEnv: roles that consume secrets splice the
// var names into provision.env — deduped — so the runner exports
// them into provision commands. Values never land in the profile.
func TestExpandPurposesNeedsEnv(t *testing.T) {
	var p Profile
	p.Provision.Purposes = []string{"backup-server", "ai-cli", "cloud-ops"}
	p.Provision.Env = []string{"RESTIC_PASSWORD"} // user-declared already
	expandPurposes(&p)
	for _, want := range []string{
		"RESTIC_PASSWORD", "BORG_PASSPHRASE",
		"GEMINI_API_KEY", "ANTHROPIC_API_KEY", "DEVIN_API_KEY",
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_DEFAULT_REGION",
	} {
		if !slices.Contains(p.Provision.Env, want) {
			t.Fatalf("needsEnv %q not spliced: %v", want, p.Provision.Env)
		}
	}
	var n int
	for _, e := range p.Provision.Env {
		if e == "RESTIC_PASSWORD" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("RESTIC_PASSWORD duplicated: %v", p.Provision.Env)
	}
}

// TestSvcTranslate: unit-name splits (Debian smbd/cron vs Fedora
// smb/cronie) resolve per package-manager family — passthrough for
// unknown managers and unknown names.
func TestSvcTranslate(t *testing.T) {
	cases := []struct{ pm, in, want string }{
		{"dnf", "smbd", "smb"},
		{"dnf", "cron", "crond"},
		{"pacman", "smbd", "smb"},
		{"apk", "smbd", "samba"},
		{"apt", "smbd", "smbd"}, // apt IS the canonical namespace
		{"dnf", "nginx", "nginx"},
		{"", "smbd", "smbd"},
	}
	for _, c := range cases {
		if got := svcTranslate(c.pm, c.in); got != c.want {
			t.Fatalf("svcTranslate(%s,%s) = %q want %q", c.pm, c.in, got, c.want)
		}
	}
}

// TestPurposeCatalogue: every role in the map is loadable — non-empty
// commands/checks, valid severities, and its expansion validates.
func TestPurposeCatalogue(t *testing.T) {
	for name, pu := range purposes {
		if pu.desc == "" {
			t.Errorf("purpose %q: empty desc", name)
		}
		for _, c := range pu.commands {
			if c.Name == "" || c.Run == "" {
				t.Errorf("purpose %q: command %+v missing name/run", name, c)
			}
		}
		for _, chk := range pu.checks {
			if chk.Name == "" || chk.Type == "" {
				t.Errorf("purpose %q: check %+v missing name/type", name, chk)
			}
			switch chk.Severity {
			case "", "required", "warning", "info":
			default:
				t.Errorf("purpose %q check %q: bad severity %q", name, chk.Name, chk.Severity)
			}
			if chk.Type == "command" && chk.Run == "" {
				t.Errorf("purpose %q check %q: command check without run", name, chk.Name)
			}
		}
		// The expanded profile must survive full validation — same
		// pipeline order as loadProfile: purposes → markers → validate.
		var p Profile
		p.Provision.Purposes = []string{name}
		expandPurposes(&p)
		expandVerifyPresets(&p)
		if err := validateProfile(&p); err != nil {
			t.Errorf("purpose %q fails validation: %v", name, err)
		}
	}
}
