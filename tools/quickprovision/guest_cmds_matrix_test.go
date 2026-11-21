package main

// guest_cmds_matrix_test.go — exhaustive golden matrices for the
// guest-command builders. Every service-manager / package-manager /
// dialect branch is pinned to its exact emitted string: a flipped
// ||→&&, dropped fallback or renamed flag changes the bytes and
// fails here — the mutation score for these files depends on it.

import (
	"reflect"
	"strings"
	"testing"
)

const (
	gmPriv = "sudo "
	gmSvc  = "sshd"
	gmQ    = "'sshd'"
)

func TestSvcEnableCmdMatrix(t *testing.T) {
	cases := map[string]string{
		"systemd": "sudo systemctl enable --now 'sshd' || " +
			"sudo systemctl -f enable --now 'sshd'",
		"openrc": "sudo rc-update add 'sshd' default; " +
			"sudo rc-service 'sshd' start",
		"runit": "sudo ln -sf /etc/sv/'sshd' /var/service/ 2>/dev/null || " +
			"sudo ln -sf /etc/sv/'sshd' /run/runit/service/; " +
			"sudo sv start 'sshd' || true",
		"dinit": "sudo dinitctl enable 'sshd' 2>/dev/null || " +
			"sudo dinitctl start 'sshd'",
		"s6": "sudo ln -sf /etc/s6/sv/'sshd' /var/service/ 2>/dev/null || " +
			"sudo ln -sf /etc/sv/'sshd' /var/service/ 2>/dev/null || " +
			"sudo ln -sf /etc/s6/sv/'sshd' /run/service/; " +
			"sudo s6-svc -u /var/service/'sshd' 2>/dev/null || true",
		"rc.d": "export PATH=/usr/local/sbin:/usr/pkg/sbin:/usr/sbin:/sbin:$PATH; " +
			"for d in /usr/pkg/share/examples/rc.d /usr/local/share/examples/rc.d; do " +
			"[ -f /etc/rc.d/sshd ] || " +
			"{ [ -f $d/sshd ] && cp $d/sshd /etc/rc.d/sshd; }; done; " +
			"if command -v sysrc >/dev/null 2>&1; then " +
			"sudo sysrc 'sshd_enable=YES'; else " +
			"v=sshd; grep -q \"^$v=\" /etc/rc.conf 2>/dev/null && " +
			"sed -i.bak \"s|^$v=.*|$v=YES|\" /etc/rc.conf || " +
			"echo $v=YES >> /etc/rc.conf; fi; { " +
			"sudo service 'sshd' start || " +
			"sudo service 'sshd' status >/dev/null 2>&1; }",
		"rcctl": "sudo rcctl enable 'sshd' && sudo rcctl start 'sshd'",
		"procd": "sudo /etc/init.d/'sshd' enable && sudo /etc/init.d/'sshd' start",
		"launchd": "sudo launchctl load -w /Library/LaunchDaemons/'sshd'.plist 2>/dev/null || " +
			"sudo launchctl kickstart -k system/'sshd'",
		"shepherd": "sudo herd enable 'sshd' 2>/dev/null; sudo herd start 'sshd'",
		"smf":      "sudo svcadm enable 'sshd'",
		"sysv": "{ command -v update-rc.d >/dev/null && sudo update-rc.d 'sshd' defaults; } || " +
			"{ command -v chkconfig >/dev/null && sudo chkconfig 'sshd' on; } || true; " +
			"sudo service 'sshd' start || true",
		"bogus": "true",
		"":      "true",
	}
	for mgr, want := range cases {
		if got := svcEnableCmd(mgr, gmSvc, gmPriv); got != want {
			t.Errorf("svcEnableCmd(%q) =\n%q\nwant\n%q", mgr, got, want)
		}
	}
	// svc names with dashes map to underscore rcvars on rc.d.
	got := svcEnableCmd("rc.d", "qemu-guest-agent", "")
	if !strings.Contains(got, "qemu_guest_agent") ||
		!strings.Contains(got, "/etc/rc.d/qemu-guest-agent") {
		t.Fatalf("rc.d dash/underscore mapping: %s", got)
	}
}

func TestSvcActiveCmdMatrix(t *testing.T) {
	cases := map[string]string{
		"systemd":  "systemctl is-active --quiet 'sshd'",
		"openrc":   "rc-service 'sshd' status 2>/dev/null | grep -qw started",
		"runit":    "sv status 'sshd' 2>/dev/null | grep -q '^run:'",
		"rc.d":     "service 'sshd' status >/dev/null 2>&1",
		"rcctl":    "rcctl check 'sshd'",
		"procd":    "/etc/init.d/'sshd' status >/dev/null 2>&1",
		"launchd":  "launchctl print system/'sshd' >/dev/null 2>&1",
		"shepherd": "herd status 'sshd' 2>/dev/null | grep -qi 'is running'",
		"smf":      "svcs -H -o state 'sshd' 2>/dev/null | grep -q '^online$'",
		"sysv":     "service 'sshd' status >/dev/null 2>&1",
		"dinit":    "dinitctl is-started 'sshd' 2>/dev/null",
		"s6":       "s6-svstat /var/service/'sshd' 2>/dev/null | grep -q '^up' || s6-svstat /run/service/'sshd' 2>/dev/null | grep -q '^up'",
		"bogus":    "",
		"":         "",
	}
	for mgr, want := range cases {
		if got := svcActiveCmd(mgr, gmSvc); got != want {
			t.Errorf("svcActiveCmd(%q) = %q want %q", mgr, got, want)
		}
	}
}

func TestSvcEnabledCmdMatrix(t *testing.T) {
	cases := map[string]string{
		"systemd": "systemctl is-enabled --quiet 'sshd'",
		"openrc":  "rc-update show default 2>/dev/null | grep -qw 'sshd'",
		"runit":   "test -L /var/service/'sshd' || test -L /run/runit/service/'sshd'",
		"rc.d":    "sysrc -n 'sshd_enable' 2>/dev/null | grep -qi yes",
		"rcctl":   "rcctl ls on 2>/dev/null | grep -qw 'sshd'",
		"procd":   "ls /etc/rc.d/ 2>/dev/null | grep -qE 'S[0-9]+'sshd'$'",
		"launchd": "launchctl print system/'sshd' >/dev/null 2>&1 && " +
			"! launchctl print-disabled system 2>/dev/null | grep -qw 'sshd'",
		"shepherd": "herd status 'sshd' 2>/dev/null | grep -qi 'is enabled'",
		"smf":      "svcprop -p general/enabled 'sshd' 2>/dev/null | grep -qi true",
		"sysv":     "ls /etc/rc*.d/S*'sshd' 2>/dev/null | grep -q .",
		"dinit":    "test -L /etc/dinit.d/boot.d/'sshd' || test -e /etc/dinit.d/boot.d/'sshd'",
		"s6":       "test -L /var/service/'sshd' || test -L /run/service/'sshd'",
		"bogus":    "",
		"":         "",
	}
	for mgr, want := range cases {
		if got := svcEnabledCmd(mgr, gmSvc); got != want {
			t.Errorf("svcEnabledCmd(%q) = %q want %q", mgr, got, want)
		}
	}
}

func TestSvcRestartByMgrMatrix(t *testing.T) {
	cases := map[string]string{
		"systemd": "{ sudo systemctl try-restart 'sshd' || true; }; " +
			"{ sudo systemctl is-failed --quiet 'sshd' && " +
			"sudo systemctl restart 'sshd' || true; }",
		"openrc": "sudo rc-service 'sshd' restart",
		"runit":  "sudo sv restart 'sshd'",
		"dinit":  "sudo dinitctl restart 'sshd'",
		"s6": "sudo s6-svc -t /var/service/'sshd' 2>/dev/null || " +
			"sudo s6-svc -t /run/service/'sshd'",
		"rc.d":     "sudo service 'sshd' restart",
		"rcctl":    "sudo rcctl restart 'sshd'",
		"procd":    "sudo /etc/init.d/'sshd' restart",
		"shepherd": "sudo herd restart 'sshd' 2>/dev/null || true",
		"smf":      "sudo svcadm restart 'sshd'",
		"launchd":  "sudo launchctl kickstart -k system/'sshd'",
		"sysv":     "sudo service 'sshd' restart || true",
		"bogus":    "true",
		"":         "true",
	}
	for mgr, want := range cases {
		if got := svcRestartByMgr(mgr, gmSvc, gmPriv); got != want {
			t.Errorf("svcRestartByMgr(%q) = %q want %q", mgr, got, want)
		}
	}
}

func TestPkgQueryCmdMatrix(t *testing.T) {
	cases := map[string]string{
		"apt":      "dpkg-query -W -f='${Version}' 'nginx' 2>/dev/null",
		"dnf":      "rpm -q --qf '%{VERSION}\\n' 'nginx' 2>/dev/null",
		"zypper":   "rpm -q --qf '%{VERSION}\\n' 'nginx' 2>/dev/null",
		"urpmi":    "rpm -q --qf '%{VERSION}\\n' 'nginx' 2>/dev/null",
		"tdnf":     "rpm -q --qf '%{VERSION}\\n' 'nginx' 2>/dev/null",
		"apk":      "apk info -e 'nginx' 2>/dev/null",
		"pacman":   "pacman -Q 'nginx' 2>/dev/null",
		"xbps":     "xbps-query -p pkgver 'nginx' 2>/dev/null",
		"pkg":      "if [ \"$(uname -s)\" = SunOS ]; then pkg list 'nginx' 2>/dev/null | grep -m1 .; else pkg info -q 'nginx' 2>/dev/null; fi",
		"pkgin":    "export PATH=/usr/local/sbin:/usr/pkg/sbin:/usr/sbin:/sbin:$PATH; pkg_info -q 2>/dev/null | grep -m1 '^nginx-[0-9]'",
		"pkg_add":  "export PATH=/usr/local/sbin:/usr/pkg/sbin:/usr/sbin:/sbin:$PATH; pkg_info -q 2>/dev/null | grep -m1 '^nginx-[0-9]'",
		"brew":     "brew list --versions 'nginx' 2>/dev/null | grep -m1 .",
		"opkg":     "opkg status 'nginx' 2>/dev/null | grep -m1 '^Version:'",
		"eopkg":    "eopkg info -s 'nginx' 2>/dev/null | grep -m1 .",
		"emerge":   "ls -d /var/db/pkg/*/\"nginx\"-* 2>/dev/null",
		"slackpkg": "ls /var/log/packages/\"nginx\"-* 2>/dev/null",
		"swupd":    "swupd bundle-list 2>/dev/null | grep -qw 'nginx'",
		"nix-env":  "nix-env -q 'nginx' 2>/dev/null | grep -m1 .",
		"guix":     "guix package -I 'nginx' 2>/dev/null | grep -m1 .",
		"bogus":    "",
		"":         "",
	}
	for pm, want := range cases {
		if got := pkgQueryCmd(pm, "nginx"); got != want {
			t.Errorf("pkgQueryCmd(%q) = %q want %q", pm, got, want)
		}
	}
}

func TestVerifyCmdWinMatrix(t *testing.T) {
	cases := []struct {
		name string
		chk  VerifyCheck
		want string
	}{
		{"service-running", VerifyCheck{Type: "service", Service: "sshd"},
			"if ((Get-Service -Name 'sshd' -ErrorAction SilentlyContinue).Status -eq 'Running') { exit 0 } else { exit 1 }"},
		{"service-enabled", VerifyCheck{Type: "service", Service: "sshd", State: "enabled"},
			"if ((Get-Service -Name 'sshd' -ErrorAction SilentlyContinue).StartType -like 'Automatic*') { exit 0 } else { exit 1 }"},
		{"file-exists", VerifyCheck{Type: "file", Path: `C:\x`},
			"if (Test-Path -LiteralPath 'C:\\x') { exit 0 } else { exit 1 }"},
		{"file-contains", VerifyCheck{Type: "file", Path: "a", Contains: "b"},
			"if ((Test-Path -LiteralPath 'a') -and (Select-String -LiteralPath 'a' -SimpleMatch -Pattern 'b' -Quiet)) { exit 0 } else { exit 1 }"},
		{"file-mode-rejected", VerifyCheck{Type: "file", Path: "a", Mode: "600"},
			"Write-Error 'file.mode is POSIX octal — not applicable on Windows'; exit 1"},
		{"port", VerifyCheck{Type: "port", Port: 3389},
			"if (Test-NetConnection -ComputerName '127.0.0.1' -Port 3389 -InformationLevel Quiet -WarningAction SilentlyContinue) { exit 0 } else { exit 1 }"},
		{"binary", VerifyCheck{Type: "binary", Bin: "git"},
			"if (Get-Command -Name 'git' -ErrorAction SilentlyContinue) { exit 0 } else { exit 1 }"},
		{"listener", VerifyCheck{Type: "listener", Port: 5985},
			"if (Get-NetTCPConnection -State Listen -LocalPort 5985 -ErrorAction SilentlyContinue) { exit 0 } else { exit 1 }"},
		{"sysctl-rejected", VerifyCheck{Type: "sysctl"},
			"Write-Error 'sysctl is a POSIX concept — not applicable on Windows'; exit 1"},
		{"unknown-metric", VerifyCheck{Type: "metric", Metric: "bogus"},
			"Write-Error 'unknown metric bogus'; exit 1"},
		{"inode-metric", VerifyCheck{Type: "metric", Metric: "inode-free-pct"},
			"Write-Error 'inode metrics are POSIX — not applicable on Windows'; exit 1"},
		{"command-passthrough", VerifyCheck{Type: "command", Run: "Get-Date"},
			"Get-Date"},
	}
	for _, c := range cases {
		if got := verifyCmdWin(c.chk); got != c.want {
			t.Errorf("%s: verifyCmdWin =\n%q\nwant\n%q", c.name, got, c.want)
		}
	}
	// version op matrix — every cmp operator maps to its PS form.
	for op, ps := range map[string]string{
		"<": "-lt", "<=": "-le", ">": "-gt", ">=": "-ge", "==": "-eq", "!=": "-ne",
	} {
		got := verifyCmdWin(VerifyCheck{Type: "version", Bin: "pwsh", Op: op, Expect: "7.0"})
		if !strings.Contains(got, "$v "+ps+" [version]'7.0'") {
			t.Errorf("version op %q → %q", op, got)
		}
	}
}

func TestVerifyCmdRosMatrix(t *testing.T) {
	// Every RouterOS check type either emits a :if/:do probe or a
	// named :error — the unsupported list is the contract.
	unsupported := []string{"port", "binary", "process", "listener", "version", "sysctl"}
	for _, typ := range unsupported {
		got := verifyCmdRos(VerifyCheck{Type: typ})
		if !strings.HasPrefix(got, `:error `) {
			t.Errorf("type %q should be a named error, got %q", typ, got)
		}
	}
	// file.mode is POSIX — named error, not a silent skip.
	if got := verifyCmdRos(VerifyCheck{Type: "file", Path: "x", Mode: "600"}); !strings.HasPrefix(got, ":error ") {
		t.Fatalf("file.mode on ROS: %q", got)
	}
	// Supported types emit ROS script, not POSIX.
	for _, chk := range []VerifyCheck{
		{Type: "service", Service: "ssh"},
		{Type: "file", Path: "auto-before-reset.backup", Contains: "export"},
		{Type: "http", URL: "http://router.lan/"},
		{Type: "package", Package: "container"},
		{Type: "mount", Path: "disk1"},
		{Type: "dns", Host: "example.com"},
		{Type: "log"},
		{Type: "metric", Metric: "mem-total-mb"},
		{Type: "metric", Metric: "load1"},
		{Type: "metric", Metric: "cpu-count"},
		{Type: "metric", Metric: "mem-avail-mb"},
		{Type: "metric", Metric: "disk-free-pct"},
	} {
		got := verifyCmdRos(chk)
		if strings.HasPrefix(got, ":error ") {
			t.Errorf("type %q/%s unexpectedly unsupported: %q", chk.Type, chk.Metric, got)
		}
	}
	// metric pins — the ROS resource-get mapping is per-name.
	if got := verifyCmdRos(VerifyCheck{Type: "metric", Metric: "mem-total-mb"}); got !=
		`:put ([/system resource get total-memory] / 1048576)` {
		t.Fatalf("mem-total-mb: %q", got)
	}
	if got := verifyCmdRos(VerifyCheck{Type: "metric", Metric: "bogus"}); !strings.Contains(got, "unknown metric") {
		t.Fatalf("unknown metric: %q", got)
	}
	// command passthrough.
	if got := verifyCmdRos(VerifyCheck{Type: "command", Run: "/export"}); got != "/export" {
		t.Fatalf("command passthrough: %q", got)
	}
	// service probe quotes the name — injection stays inert.
	got := verifyCmdRos(VerifyCheck{Type: "service", Service: `ssh" ; /system shutdown ; "`})
	if strings.Contains(got, `/system shutdown ; " ]`) {
		t.Fatalf("unquoted injection leaked: %q", got)
	}
}

func TestDesktopDMSetsMatrix(t *testing.T) {
	cases := map[string][][]string{
		"apk":     {{"lightdm", "lightdm-gtk-greeter"}, {"lightdm"}},
		"apt":     {{"lightdm", "lightdm-gtk-greeter"}, {"lightdm"}},
		"zypper":  {{"lightdm", "lightdm-gtk-greeter"}, {"lightdm"}},
		"pkg":     {{"lightdm", "lightdm-gtk-greeter"}, {"lightdm"}},
		"dnf":     {{"lightdm", "lightdm-gtk"}, {"lightdm"}},
		"pacman":  {{"lightdm", "lightdm-gtk-greeter"}, {"lightdm", "lightdm-gtk3-greeter"}, {"lightdm"}},
		"xbps":    {{"lightdm", "lightdm-gtk-greeter"}, {"lightdm", "lightdm-gtk3-greeter"}, {"lightdm"}},
		"urpmi":   {{"lightdm"}, {"sddm"}},
		"tdnf":    {{"lightdm"}, {"sddm"}},
		"eopkg":   {{"lightdm", "lightdm-gtk-greeter"}, {"lightdm"}},
		"emerge":  {{"x11-misc/lightdm", "x11-misc/lightdm-gtk-greeter"}, {"x11-misc/lightdm"}},
		"pkg_add": {{"slim"}, {"sddm"}},
		"pkgin":   {{"slim"}, {"sddm"}},
		"bogus":   nil,
	}
	for pm, want := range cases {
		if got := desktopDMSets(pm, "systemd"); !reflect.DeepEqual(got, want) {
			t.Errorf("desktopDMSets(%q) = %v want %v", pm, got, want)
		}
	}
	// Artix non-systemd inits prepend the init-aware lightdm set.
	for _, mgr := range []string{"openrc", "runit", "dinit", "s6"} {
		got := desktopDMSets("pacman", mgr)
		want := [][]string{{"lightdm", "lightdm-gtk-greeter", "lightdm-" + mgr},
			{"lightdm", "lightdm-gtk-greeter"}, {"lightdm", "lightdm-gtk3-greeter"}, {"lightdm"}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("pacman/%s sets = %v", mgr, got)
		}
	}
	// systemd pacman keeps the plain sets (no -systemd package needed).
	if got := desktopDMSets("pacman", "systemd"); len(got) != 3 {
		t.Fatalf("pacman/systemd sets = %v", got)
	}
}

func TestDesktopSessionCandidatesMatrix(t *testing.T) {
	for _, pm := range []string{"apk", "apt", "dnf", "zypper", "pacman", "xbps",
		"pkg", "pkg_add", "pkgin", "urpmi", "tdnf", "eopkg"} {
		if got := desktopSessionCandidates(pm); !reflect.DeepEqual(got, []string{"icewm"}) {
			t.Errorf("desktopSessionCandidates(%q) = %v", pm, got)
		}
	}
	if got := desktopSessionCandidates("emerge"); !reflect.DeepEqual(got, []string{"x11-wm/icewm"}) {
		t.Fatalf("emerge session = %v", got)
	}
	if got := desktopSessionCandidates("bogus"); got != nil {
		t.Fatalf("bogus pm = %v", got)
	}
}

func TestDesktopDepEnableCmd(t *testing.T) {
	// openrc with a runlevel uses rc-update; everything else defers
	// to svcEnableCmd.
	got := desktopDepEnableCmd("openrc", depSvc{name: "elogind", runlevel: "default"}, "sudo ")
	if got != "sudo rc-update add 'elogind' default; sudo rc-service 'elogind' start" {
		t.Fatalf("openrc dep enable = %q", got)
	}
	// openrc WITHOUT runlevel falls back to svcEnableCmd's openrc form.
	got = desktopDepEnableCmd("openrc", depSvc{name: "elogind"}, "sudo ")
	if got != svcEnableCmd("openrc", "elogind", "sudo ") {
		t.Fatalf("openrc no-runlevel = %q", got)
	}
	// systemd dep → svcEnableCmd systemd.
	got = desktopDepEnableCmd("systemd", depSvc{name: "polkit"}, "")
	if got != svcEnableCmd("systemd", "polkit", "") {
		t.Fatalf("systemd dep = %q", got)
	}
}

func TestPickDIBootnamesRanking(t *testing.T) {
	// Exact names beat prefixed ones; earlier exact wins ties.
	k, i := pickDIBootnames([]string{"initrd.img-x", "vmlinuz-6.1", "initrd.img"})
	if k != "vmlinuz-6.1" || i != "initrd.img" {
		t.Fatalf("rank = %q %q", k, i)
	}
	// Regression: the old len(names)+1 sentinel rejected every
	// prefixed match on short listings — the common case.
	k, i = pickDIBootnames([]string{"vmlinuz-6.1", "initrd.img-6.1"})
	if k != "vmlinuz-6.1" || i != "initrd.img-6.1" {
		t.Fatalf("short list = %q %q", k, i)
	}
	k, i = pickDIBootnames([]string{"vmlinuz-6.1"})
	if k != "vmlinuz-6.1" || i != "" {
		t.Fatalf("single kernel = %q %q", k, i)
	}
	// No match → empty pair.
	k, i = pickDIBootnames([]string{"foo", "bar"})
	if k != "" || i != "" {
		t.Fatalf("nomatch = %q %q", k, i)
	}
	// initramfs variants recognised (matching is case-sensitive —
	// "bzImage" capital-I is NOT a kernel name here by design).
	k, i = pickDIBootnames([]string{"bzimage", "initramfs-5.15"})
	if k != "bzimage" || i != "initramfs-5.15" {
		t.Fatalf("variants = %q %q", k, i)
	}
	// Empty input.
	k, i = pickDIBootnames(nil)
	if k != "" || i != "" {
		t.Fatalf("empty = %q %q", k, i)
	}
}

func TestDetectSvcMgrOrder(t *testing.T) {
	// Probe order decides when several managers answer — systemd
	// beats openrc even when both probes succeed.
	srv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "systemctl") || strings.Contains(cmd, "rc-service") {
			return "", 0
		}
		return "", 1
	})
	k, _ := genKeypair("")
	c, err := sshDial(srv.port(), "u", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got := detectSvcMgr(c); got != "systemd" {
		t.Fatalf("detectSvcMgr = %q want systemd (first match wins)", got)
	}
	// Only openrc answers → openrc.
	srv2 := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "rc-service") {
			return "", 0
		}
		return "", 1
	})
	c2, err := sshDial(srv2.port(), "u", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if got := detectSvcMgr(c2); got != "openrc" {
		t.Fatalf("detectSvcMgr = %q want openrc", got)
	}
	// Nothing answers → "".
	srv3 := startSSHServer(t, func(string) (string, int) { return "", 1 })
	c3, err := sshDial(srv3.port(), "u", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close()
	if got := detectSvcMgr(c3); got != "" {
		t.Fatalf("detectSvcMgr empty = %q", got)
	}
}
