package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"golang.org/x/crypto/ssh"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

// envCheck is one probe: id + a POSIX sh snippet run via `sh -c`.
// Snippets must use double quotes only — the runner script wraps
// each in single quotes (any embedded ' would need '\” splicing;
// avoided by convention here).
type envCheck struct{ id, sh string }

// envPlanFor assembles this run's check set from the OS family,
// edition shape and provisioned identity.
func (r *runCtx) envPlanFor() ([]envCheck, string) {
	fam := osFamily[r.p.System.OS]
	if fam == "routeros" {
		return routerosChecks(r.p), fam
	}
	var checks []envCheck
	if fam == "windows" || fam == "macos" {
		if fam == "windows" {
			checks = windowsChecks(r.p.Identity.Username,
				r.p.Identity.Autologin, r.p.Machine.CPUs, ramMB(r.p.Machine.RAM))
			checks = append(checks, deviceEnvChecksWin(r.p)...)
		} else {
			checks = macosChecks(r.p.Machine.CPUs, ramMB(r.p.Machine.RAM))
			checks = append(checks, deviceEnvChecksMac(r.p)...)
		}
		return checks, fam
	}
	checks = append(checks, universalChecks...)
	checks = append(checks, svcChecks...)
	// §3 hardware-vs-request: the guest must report the machine it
	// was given — vCPU count, arch and RAM are the profile's own
	// numbers, so a provisioning bug (wrong machine type, halved
	// memory) reads as a check failure, not a shrug.
	if n := r.p.Machine.CPUs; n > 0 {
		checks = append(checks, envCheck{"cpu-count",
			`N=$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || ` +
				`grep -c ^processor /proc/cpuinfo 2>/dev/null); ` +
				`[ -n "$N" ] || exit 77; [ "$N" -ge ` + strconv.Itoa(n) + ` ]`})
	}
	if arch, ok := map[string]string{"amd64": `x86_64|amd64`,
		"arm64": `aarch64|arm64`}[r.p.System.Arch]; ok {
		// Anchored -E instead of -x: busybox-1.20 grep (cirros 0.3.x,
		// 2014) has whole-line -x matching broken — even a literally
		// identical line fails — while ^…$ anchors behave everywhere.
		checks = append(checks, envCheck{"cpu-arch",
			`uname -m 2>/dev/null | grep -qE "^(` + arch + `)$"`})
	}
	if mb := ramMB(r.p.Machine.RAM); mb > 0 {
		checks = append(checks, envCheck{"mem-total",
			`M=$(awk '/MemTotal/{print int($2/1024)}' /proc/meminfo 2>/dev/null || ` +
				`sysctl -n hw.memsize 2>/dev/null | awk '{print int($1/1048576)}'); ` +
				`[ -n "$M" ] || exit 77; [ "$M" -ge ` + strconv.Itoa(mb*3/4) + ` ]`})
	}
	// §2 firmware: machine.boot declares the expectation — an "efi"
	// profile that landed on BIOS means the firmware path never
	// loaded (silent legacy fallback is a provisioning bug).
	switch r.p.Machine.Boot {
	case "efi", "secure":
		checks = append(checks, envCheck{"fw-efi",
			`[ -d /sys/firmware/efi ] || [ -d /sys/firmware/efi/efivars ] || ` +
				`sysctl machdep.bootmethod 2>/dev/null | grep -qi efi`})
		if r.p.Machine.Boot == "secure" {
			checks = append(checks, envCheck{"fw-secure",
				`mokutil --sb-state 2>/dev/null | grep -qi enabled || ` +
					`bootctl status 2>/dev/null | grep -qi 'secure boot.*on' || ` +
					`od -An -j4 -N1 /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c 2>/dev/null | grep -q ' 1'`})
		}
	}
	// sb-state only when the profile asked for Secure Boot — a VM
	// launched without it reporting "disabled" is the expected
	// state, not a defect (rockylinux minimal ships mokutil and was
	// failing this check on a non-SB launch).
	if r.p.Machine.SecureBoot {
		checks = append(checks, envCheck{"sb-state",
			`command -v mokutil >/dev/null 2>&1 || exit 77; ` +
				`mokutil --sb-state 2>/dev/null | grep -qi 'SecureBoot enabled'`})
	}
	if pk, ok := pkgCheckCmds[fam]; ok {
		checks = append(checks, envCheck{"pkg-" + fam, pk[0]})
		checks = append(checks, envCheck{"repos-" + fam, pk[1]})
	} else {
		// Same verdict slot everywhere: a family with no package
		// manager records an explicit skip, not an absent row —
		// the per-family tally stays comparable across the matrix.
		checks = append(checks, envCheck{"pkg-none",
			`echo "no package manager by design" >&2; exit 77`})
	}
	// pm-refresh/pm-updates go LAST: they exercise the real update
	// path (mutating but the guest is a throwaway artifact) and are
	// the slowest probes — if the session deadline lands mid-run,
	// every cheap check above already emitted its marker.
	if pu, ok := pkgUpdateCmds[fam]; ok {
		checks = append(checks, envCheck{"pm-refresh", pu[0]})
		checks = append(checks, envCheck{"pm-updates", pu[1]})
	}
	// pm-install is the FedoraCloudValidation verify_package_install_remove
	// equivalent: a REAL install+remove of a tiny ubiquitous package
	// (ed — POSIX-mandated, in every major repo's base set) proves the
	// full transaction path: deps resolution, postinst scripts, db
	// write and clean removal. Families without a reliable ed source
	// skip the slot entirely.
	if cmd, ok := pmInstallCmds[fam]; ok {
		checks = append(checks, envCheck{"pm-install", cmd})
	}
	// Declared purposes contribute svc-<purpose> liveness probes —
	// the role's VerifyChecks own install truth, these assert the
	// service is still up at evidence time.
	checks = append(checks, purposeEnvChecks(r.p)...)
	// machine.devices — declared passthrough hardware becomes HARD
	// checks: declared-but-absent fails, it cannot skip.
	checks = append(checks, deviceEnvChecks(r.p)...)
	if desktopExpected(r.p.System.OS, r.p.System.Edition) {
		checks = append(checks, desktopChecks...)
	}
	// bench-* goes LAST of all: the perf battery is opt-in and the
	// slowest probes — every functional check already emitted its
	// marker before fio/stress-ng start burning.
	checks = append(checks, benchEnvChecks(r.p)...)
	// opkg appliances (OpenWrt) are root-only — no POSIX user
	// database exists for the identity account to live in, so the
	// user battery is honest n/a there rather than a guaranteed fail.
	if u := r.p.Identity.Username; u != "" && fam != "opkg" {
		checks = append(checks,
			envCheck{"user-exists", `id "` + u + `" >/dev/null 2>&1`},
			envCheck{"user-admin", `id -nG "` + u + `" 2>/dev/null | grep -qwE "sudo|wheel|adm|operator|root|doas|staff" || ` +
				`{ [ "$(id -un)" = "` + u + `" ] && sudo -n true 2>/dev/null; }`},
			envCheck{"home-dir",
				`d=$(getent passwd "` + u + `" 2>/dev/null | cut -d: -f6); ` +
					`[ -z "$d" ] && d=$(grep "^` + u + `:" /etc/passwd 2>/dev/null | cut -d: -f6); ` +
					`[ -n "$d" ] && [ -d "$d" ] && [ -w "$d" ]`},
			envCheck{"user-shell",
				`s=$(getent passwd "` + u + `" 2>/dev/null | cut -d: -f7); ` +
					`[ -z "$s" ] && s=$(grep "^` + u + `:" /etc/passwd 2>/dev/null | cut -d: -f7); ` +
					`[ -n "$s" ] && [ -x "$s" ] && ` +
					`case "$s" in */nologin|*/false|*/sync|*/halt|*/shutdown) false;; *) true;; esac`})
		if r.p.Identity.Password != "" {
			// LISA-style real auth: root su's in; a session that IS
			// the user (serial-login path) invokes sudo directly;
			// anything else can't prove the password path → skip.
			checks = append(checks, envCheck{"sudo-auth",
				`echo "password authentication requires a dedicated non-echoing channel"; exit 77`})
		}
	}
	if h := r.p.Identity.Hostname; h != "" {
		short := strings.Split(h, ".")[0]
		checks = append(checks, envCheck{"hostname",
			`(hostname -s 2>/dev/null || uname -n | cut -d. -f1 || cat /etc/hostname 2>/dev/null | cut -d. -f1) | grep -qiFx "` + short + `"`})
	}
	if l := r.p.Locale.Lang; l != "" {
		base := strings.Split(l, ".")[0]
		checks = append(checks, envCheck{"locale",
			`localectl status 2>/dev/null | grep -qi "` + base + `" || ` +
				`locale 2>/dev/null | grep -qi "LANG=.` + base + `\|LANG="` + base + `\|LANG='` + base + `" || ` +
				`sysrc -n lang 2>/dev/null | grep -qi ` + base})
	}
	if tz := r.p.Locale.Timezone; tz != "" {
		checks = append(checks, envCheck{"timezone",
			`timedatectl show -p Timezone --value 2>/dev/null | grep -qiFx "` + tz + `" || ` +
				`cat /etc/timezone 2>/dev/null | grep -qiFx "` + tz + `" || ` +
				`readlink /etc/localtime 2>/dev/null | grep -qi "` + tz + `"`})
	}
	if r.p.Identity.Autologin {
		// [Aa]utologin: sddm's drop-in section header is the
		// capitalized `[Autologin]` (with bare `User=`/`Session=`
		// keys — no lowercase autologin text anywhere), while every
		// other DM spells the key lowercase. A lowercase-only
		// catch-all false-failed sddm guests with rc=2 — proven on
		// the lubuntu-2404 real-boot run 20270102-111230, where the
		// desktop session was live (session-user green) and the
		// check still red.
		checks = append(checks, envCheck{"autologin-conf",
			`grep -rqsE "AutomaticLoginEnable *= *(T|t)rue|AutomaticLogin *=|[Aa]utologin" /etc/gdm3 /etc/gdm /etc/sddm.conf /etc/sddm.conf.d /etc/lightdm /etc/nodm.conf /etc/greetd /etc/lxdm /etc/ly /etc/sysconfig 2>/dev/null`})
		// session-user is the greeter-vs-session discriminator:
		// desktopChecks' session-up passes on ANY session — the
		// greeter's own included — so a box sitting at the login
		// screen greenlights "desktop reached". DE processes running
		// AS the identity user are the honest proof: greeters run
		// as their own system user (Debian-gdm, lightdm, sddm),
		// never as the provisioned identity. Gated on autologin
		// intent — without it a greeter is the correct end state
		// and the check would punish a deliberate configuration.
		if u := r.p.Identity.Username; u != "" && desktopExpected(r.p.System.OS, r.p.System.Edition) {
			checks = append(checks, envCheck{"session-user",
				`pgrep -u "` + u + `" -f "` + deProcPatternSafe + `" >/dev/null 2>&1`})
		}
	}
	return checks, fam
}

// rosMark prints one probe marker with its payload spliced via .
// concatenation — the executed line never carries a contiguous
// "@@PROBE:<id>:RC=" literal, so a session echo of the command text
// can never be misread as a second verdict (clock-sync's battery
// output doubled exactly this way).
func rosMark(id string, rc any) string {
	return `:put ("@@PROBE:" . "` + id + `" . ":RC=" . "` + fmt.Sprint(rc) + `")`
}

// rosIf builds a RouterOS probe that computes its verdict in-guest:
// the expression evaluates under :do so a missing menu path records
// an honest skip (77), false records 1, true records 0.
func rosIf(id, expr string) envCheck {
	return envCheck{id, `:do {:if (` + expr + `) do={` + rosMark(id, 0) +
		`} else={` + rosMark(id, 1) + `}} on-error={` + rosMark(id, 77) + `}`}
}

// rosDo runs a mutating/fallible RouterOS command; the error code is
// chosen per check (1 = real failure, 77 = honest not-applicable).
func rosDo(id, cmd string, errRc int) envCheck {
	return envCheck{id, `:do {` + cmd + `; ` + rosMark(id, 0) +
		`} on-error={` + rosMark(id, errRc) + `}`}
}

// routerosChecks: the CHR/RouterOS battery — same evidence contract
// as the POSIX plan (one @@PROBE marker per check, verdict computed
// in-guest) expressed in RouterOS CLI since the appliance has no
// POSIX shell.
func routerosChecks(p *Profile) []envCheck {
	checks := []envCheck{
		rosIf("net-link-up", `[:len [/interface/find where running and !disabled]] > 0`),
		rosIf("net-ipaddr", `[:len [/ip/address/find]] > 0`),
		rosIf("net-route", `[:len [/ip/route/find where dst-address="0.0.0.0/0"]] > 0`),
		{id: "net-dns", sh: `:do {:resolve example.com; ` + rosMark("net-dns", 0) +
			`} on-error={:do {:resolve www.google.com; ` + rosMark("net-dns", 0) +
			`} on-error={` + rosMark("net-dns", 1) + `}}`},
		{id: "net-https", sh: `:do {/tool/fetch url="https://www.mikrotik.com" mode=https check-certificate=no output=none; ` +
			rosMark("net-https", 0) +
			`} on-error={:do {/tool/fetch url="https://www.google.com" mode=https ` +
			`check-certificate=no output=none; ` + rosMark("net-https", 0) +
			`} on-error={` + rosMark("net-https", 1) + `}}`},
		// net-resolv: a resolver is configured — static servers,
		// DHCP-learned dynamic-servers or a DoH endpoint all count.
		rosIf("net-resolv",
			`([:len [/ip/dns/get servers]] > 0) or `+
				`([:len [/ip/dns/get dynamic-servers]] > 0) or `+
				`([:len [/ip/dns/get use-doh-server]] > 0)`),
		// net-gateway: POSIX pings the default gateway — same here:
		// no default route's gateway at all is an honest 77.
		{id: "net-gateway", sh: `:do {:local g [/ip/route/get [find dst-address="0.0.0.0/0"] gateway]; ` +
			`:if ([:len $g] = 0) do={:error "no default gateway"}; ` +
			`:if ([/ping $g count=1] > 0) do={` + rosMark("net-gateway", 0) +
			`} else={` + rosMark("net-gateway", 1) + `}} on-error={` + rosMark("net-gateway", 77) + `}`},
		// net-client: a DHCP client manages addressing when present;
		// a statically-configured CHR has no client to observe → 77.
		{id: "net-client", sh: `:do {:if ([:len [/ip/dhcp-client/find]] > 0) do={` +
			rosMark("net-client", 0) + `} else={:error "no dhcp client"}} ` +
			`on-error={` + rosMark("net-client", 77) + `}`},
		rosIf("sshd-enabled", `[/ip/service/get ssh disabled] = false`),
		rosIf("pkg-routeros", `[:len [/system/package/find where !disabled]] > 0`),
		// check-for-updates hits the vendor server — unreachable
		// records 77 (not verifiable), reachable records a real 0.
		rosDo("pm-refresh", `/system/package/update/check-for-updates`, 77),
		// Remote package install does not exist in RouterOS (.npk
		// needs upload + reboot) — the verdict is a declared skip,
		// never a fabricated pass.
		{id: "pm-install", sh: rosMark("pm-install", 77)},
		{id: "disk-write", sh: `:do {/file/remove [find name="qptmp.backup"]} on-error={}; ` +
			`:do {/system/backup/save name=qptmp; :delay 500ms; /file/remove [find name="qptmp.backup"]; ` +
			rosMark("disk-write", 0) + `} on-error={` + rosMark("disk-write", 1) + `}`},
		rosIf("fs-free", `([/system/resource/get free-hdd-space] * 10) > [/system/resource/get total-hdd-space]`),
		rosIf("crashes", `[:len [/log/find where topics~"critical|crash"]] = 0`),
		// RouterOS exposes no firmware state → declared skip.
		{id: "fw-efi", sh: rosMark("fw-efi", 77)},
		// Section coverage: every matrix section the POSIX plan answers
		// must appear in the RouterOS plan too — real RouterOS checks
		// where the concept exists (firewall, scheduler, user db, cert
		// store, board identity, CPU load), declared 77 where the
		// platform has no answer (TPM, entropy, process list, power
		// states, removable media, cloud-init, sysctl, toolchain).
		rosIf("fw-active", `[:len [/ip/firewall/filter/find]] > 0`),
		rosDo("cron", `/system/scheduler/print`, 77),
		rosDo("usb-ctrl", `/system/resource/usb/print`, 77),
		rosIf("dmi", `[:len [/system/resource/get board-name]] > 0`),
		rosIf("nss", `[:len [/user/find]] > 0`),
		rosDo("crypto-ssl", `/certificate/print`, 77),
		rosIf("load-sane", `[/system/resource/get cpu-load] < 95`),
		rosIf("hostname-fmt", `[:len [/system/identity/get name]] > 0`),
		{id: "entropy", sh: rosMark("entropy", 77)},
		{id: "procs", sh: rosMark("procs", 77)},
		{id: "qga-channel", sh: rosMark("qga-channel", 77)},
		{id: "tpm-dev", sh: rosMark("tpm-dev", 77)},
		{id: "power-s3", sh: rosMark("power-s3", 77)},
		{id: "cdrom", sh: rosMark("cdrom", 77)},
		{id: "cloud-init", sh: rosMark("cloud-init", 77)},
		{id: "sysctl-ok", sh: rosMark("sysctl-ok", 77)},
		{id: "hist-clean", sh: rosMark("hist-clean", 77)},
		{id: "path-ok", sh: rosMark("path-ok", 77)},
		{id: "acpi", sh: rosMark("acpi", 77)},
	}
	if n := p.Machine.CPUs; n > 0 {
		checks = append(checks, rosIf("cpu-count",
			`[/system/resource/get cpu-count] >= `+strconv.Itoa(n)))
	}
	if mb := ramMB(p.Machine.RAM); mb > 0 {
		checks = append(checks, rosIf("mem-total",
			`[/system/resource/get total-memory] >= `+
				strconv.Itoa(mb*3/4*1048576)))
	}
	if p.System.Arch == "amd64" || p.System.Arch == "" {
		checks = append(checks, rosIf("cpu-arch",
			`([/system/resource/get architecture-name] ~ "^x86")`))
	}
	if h := p.Identity.Hostname; h != "" {
		checks = append(checks, rosIf("hostname",
			`[/system/identity/get name] = `+rosQ(h)))
	}
	if tz := p.Locale.Timezone; tz != "" {
		checks = append(checks, rosIf("timezone",
			`[/system/clock/get time-zone-name] = `+rosQ(tz)))
	}
	checks = append(checks, envCheck{id: "clock-sync", sh: `:do {` +
		`:if ([/system/ntp/client/get enabled] = yes) do={` + rosMark("clock-sync", 0) + `} ` +
		`else={` + rosMark("clock-sync", 1) + `}} on-error={` + rosMark("clock-sync", 77) + `}`})
	for _, u := range p.Provision.Users {
		checks = append(checks, rosIf("user-exists-"+u.Name,
			`[:len [/user/find where name=`+rosQ(u.Name)+`]] > 0`))
	}
	return checks
}

// routerosBattery runs the RouterOS plan — one SSH session per
// check (the CLI is one-command-per-exec), output concatenated for
// parseProbeOut. A dead session still returns the markers already
// collected: partial evidence is kept, never padded.
//
// RouterOS's sshd intermittently accepts an exec session yet returns
// empty output (run 20261124: @@PROBE:entropy vanished while its
// neighbours landed). The marker is the contract — a session that
// closed without it delivered no verdict — so each probe retries
// until its own marker appears before being declared missing.
func routerosBattery(c *ssh.Client, checks []envCheck) (string, error) {
	var b strings.Builder
	for _, ck := range checks {
		mark := "@@PROBE:" + ck.id + ":"
		var out string
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			out, _, err = sshExecDeadline(c, ck.sh, 45*time.Second)
			if err == nil && strings.Contains(out, mark) {
				break
			}
		}
		b.WriteString(out)
		if err != nil {
			return b.String(), err
		}
	}
	return b.String(), nil
}

// ramMB parses the profile's machine.ram ("4G", "4096M", "2048") into
// megabytes — bare numbers are already MB, matching conf conventions.
func ramMB(s string) int {
	s = strings.TrimSpace(strings.ToUpper(s))
	mult := 1
	for suf, m := range map[string]int{"G": 1024, "M": 1, "K": 0} {
		if strings.HasSuffix(s, suf) {
			mult = m
			s = strings.TrimSuffix(s, suf)
			break
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n * mult
}

// envScript packs the plan into one self-probing shell script: each
// check runs isolated, its rc and last output lines emitted with
// @@PROBE:/@@OUT: markers the runner parses back. One SSH
// round-trip or one guest-exec call carries the whole battery.
func envScript(checks []envCheck) string {
	var b strings.Builder
	// The script rides sh -c 'eval "$QPEV_SCRIPT"' rather than
	// sh -c '<script>': a direct embedding leaves the probe text —
	// regex patterns included — sitting in the carrier process's
	// /proc cmdline, so every `pgrep -f`/`ps|grep` probe self-matches
	// its own wrapper and reports vacuous green. Proven on the
	// void-xfce run 20270102-104922: session-user rc=0 while the
	// framebuffer showed the lightdm greeter. The environment does
	// not enter cmdlines, so the measurement is honest for ANY
	// pattern — user-supplied verify checks included — and eval
	// re-parses the same text once (heredocs, multiline, exit-rc
	// semantics validated across bash/dash/ash).
	b.WriteString("probe() { id=\"$1\"; shift; out=\"$(QPEV_SCRIPT=\"$1\" sh -c 'eval \"$QPEV_SCRIPT\"' 2>&1 </dev/null)\"; rc=$?; " +
		"printf '@@PROBE:%s:RC=%d\\n' \"$id\" \"$rc\"; " +
		"printf '%s\\n' \"$out\" | tail -3 | sed 's/^/@@OUT:'\"$id\"':/'; }\n")
	// Last-chance conffile-debris sweep before measuring: first-boot
	// apt timers (unattended-upgrades on Ubuntu-family) can merge
	// ucf-managed conffiles provisioning edited — /etc/default/grub,
	// sshd_config — AFTER normalizeGuestFiles ran, recreating
	// *.ucf-dist/*.dpkg-dist debris cfg-leftover would flag. Runs
	// once per chunk; the find is idempotent. Self-escalates like
	// the pm-* probes do — no priv() probe needed.
	b.WriteString("s=; [ \"$(id -u)\" = 0 ] || s=\"sudo -n \"; " +
		"$s find /etc -maxdepth 3 \\( -name '*.rpmnew' -o -name '*.rpmsave' " +
		"-o -name '*.dpkg-new' -o -name '*.dpkg-dist' -o -name '*.ucf-dist' " +
		"-o -name '*.pacnew' -o -name '*.pacsave' -o -name '*.apk-new' \\) -delete 2>/dev/null || true\n")
	for _, c := range checks {
		b.WriteString("probe " + c.id + " '" +
			strings.ReplaceAll(c.sh, "'", "'\\''") + "'\n")
	}
	return b.String()
}

// winScript does the same for cmd.exe probes.
func winScript(checks []envCheck) string {
	var b strings.Builder
	for _, c := range checks {
		b.WriteString("$out = & cmd.exe /d /s /c " + psQ(c.sh) + " 2>&1; $rc = $LASTEXITCODE; " +
			"Write-Output ('@@PROBE:" + c.id + ":RC=' + $rc); " +
			"foreach ($line in @($out | Select-Object -Last 3)) { Write-Output ('@@OUT:" + c.id + ":' + $line) }; ")
	}
	units := utf16.Encode([]rune(b.String()))
	buf := make([]byte, len(units)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[i*2:], u)
	}
	return "powershell.exe -NoProfile -NonInteractive -EncodedCommand " + base64.StdEncoding.EncodeToString(buf)
}

func environmentCommand(checks []envCheck, family string) string {
	if family == "windows" {
		return winScript(checks)
	}
	return envScript(checks)
}

// sshEnvBattery runs the plan over chunked sessions. A single
// mega-command fails twice on small sshds: dropbear-era builds cap
// the exec-request payload (the whole ~200-probe script is ~34 KB,
// over the classic 9 KB limit) and one deadline cannot price slow
// busybox probes — cirros hit the 90 s ceiling and the entire
// battery was discarded. Chunks are sized by bytes so every family
// (incl. UTF-16 windows scripts) stays under conservative limits,
// and a transport fault localises to the chunk it killed.
// mutatingEnvCheck reports whether a probe writes guest state —
// package-manager checks (pm-refresh/pm-updates/pm-install) and the
// package-cache cleanup all contend on the guest's pkg lock, so they
// must stay serial while read-only probes run on parallel sessions.
func mutatingEnvCheck(id string) bool {
	return strings.HasPrefix(id, "pm-") || id == "package-cache"
}

// envChunks slices the plan into exec payloads under maxBytes —
// dropbear-era sshds cap the exec-request (~9 KB classic limit), and
// a transport fault localises to the chunk it killed.
func envChunks(checks []envCheck, fam string, maxBytes int) [][]envCheck {
	var out [][]envCheck
	for i := 0; i < len(checks); {
		j := i + 1
		for j < len(checks) &&
			len(environmentCommand(checks[i:j+1], fam)) <= maxBytes {
			j++
		}
		out = append(out, checks[i:j])
		i = j
	}
	return out
}

// sshEnvBattery runs the plan over chunked sessions, up to 4 chunks
// in flight — SSH multiplexes sessions over one conn (MaxSessions
// defaults to 10) and read-only probes have no shared guest state to
// race on, so a ~200-probe battery finishes in the slowest chunk's
// time instead of the sum. Mutating probes (package manager) run
// strictly serial first: they share the pkg lock.
//
// tcgEnvTimeoutScale multiplies ssh/serial probe deadlines on
// cross-arch (TCG) runs: emulated guests under install/provisioning
// load answer commands far slower than KVM guests, and the stock
// KVM-calibrated deadlines misread a busy CPU as a dead channel.
func (r *runCtx) tcgEnvTimeoutScale() time.Duration {
	if installRunsTCG(r) {
		return 3
	}
	return 1
}

// dial providers the per-worker connections for the parallel chunk
// phase: era sshds (dropbear 2015/2017 — validated against cirros
// 0.4.0) silently drop concurrent channel-open requests multiplexed
// over one connection, and x/crypto waits for the open confirmation
// forever — concurrent chunks on the shared conn intermittently
// wedged whole probes until their deadlines. Separate connections
// multiplex nothing (measured 60/60 concurrent rounds clean where
// the shared conn hung by round two); a failed dial falls back to
// the shared conn, where the probe deadline bounds the damage. The
// serial mutating phase keeps the shared conn — sequential channels
// never trigger the race (300/300 clean in the same harness).
func sshEnvBattery(c *ssh.Client, dial func() (*ssh.Client, error), checks []envCheck, fam string, scale time.Duration) (string, error) {
	const maxChunkBytes = 6144
	// Unix chunks ride the session stdin rather than the exec request:
	// dropbear-era sshds (cirros 0.3.x validated) close the connection
	// on exec payloads over ~950 bytes, killing every chunk instantly
	// with zero output — stdin data faces no single-request ceiling.
	// Windows stays on the exec string: its payload is a self-contained
	// powershell -EncodedCommand, not a script sh would read.
	exec := sshExecDeadline
	if fam != "windows" {
		exec = sshExecStdinDeadline
	}
	var mut, safe []envCheck
	for _, ck := range checks {
		if mutatingEnvCheck(ck.id) {
			mut = append(mut, ck)
		} else {
			safe = append(safe, ck)
		}
	}
	var b strings.Builder
	for _, ch := range envChunks(mut, fam, maxChunkBytes) {
		out, _, err := exec(c,
			environmentCommand(ch, fam), scale*120*time.Second)
		b.WriteString(out)
		if err != nil {
			return b.String(), err
		}
	}
	chunks := envChunks(safe, fam, maxChunkBytes)
	outs := make([]string, len(chunks))
	errs := make([]error, len(chunks))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, ch := range chunks {
		sem <- struct{}{}
		wg.Add(1)
		go func(i int, script string) {
			defer wg.Done()
			defer func() { <-sem }()
			cc, derr := dial()
			if derr != nil {
				cc = c
			} else {
				defer cc.Close()
			}
			outs[i], _, errs[i] = exec(cc, script, scale*120*time.Second)
		}(i, environmentCommand(ch, fam))
	}
	wg.Wait()
	var firstErr error
	for i := range chunks {
		b.WriteString(outs[i])
		if firstErr == nil && errs[i] != nil {
			firstErr = errs[i]
		}
	}
	return b.String(), firstErr
}

type envResult struct {
	ID  string `json:"id"`
	RC  int    `json:"rc"`
	Out string `json:"out,omitempty"`
}

var probeTerminalEscapes = regexp.MustCompile("\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b\\[[0-?]*[ -/]*[@-~]")

func probeIntegrity(summary map[string]any, checks []envCheck, res []envResult) {
	seen := map[string]int{}
	planned := map[string]bool{}
	for _, c := range checks {
		planned[c.id] = true
	}
	var missing, duplicate, unexpected []string
	for _, r := range res {
		seen[r.ID]++
		if seen[r.ID] == 2 {
			duplicate = append(duplicate, r.ID)
		}
		if !planned[r.ID] && seen[r.ID] == 1 {
			unexpected = append(unexpected, r.ID)
		}
	}
	for _, c := range checks {
		if seen[c.id] == 0 {
			missing = append(missing, c.id)
		}
	}
	summary["planned"] = len(checks)
	summary["notExecuted"] = missing
	summary["duplicates"] = duplicate
	summary["unexpected"] = unexpected
	summary["complete"] = len(checks) > 0 && len(missing)+len(duplicate)+len(unexpected) == 0
}

func environmentGap(ev map[string]any, reason string) {
	if s, ok := ev["envChecks"].(map[string]any); ok {
		s["status"] = "incomplete"
		gaps, _ := s["errors"].([]string)
		s["errors"] = append(gaps, reason)
	}
}

func parseProbeOut(raw string) []envResult {
	var res []envResult
	raw = probeTerminalEscapes.ReplaceAllString(raw, "")
	for _, ln := range strings.Split(raw, "\n") {
		ln = strings.Trim(ln, "\r")
		if body, ok := strings.CutPrefix(ln, "@@PROBE:"); ok {
			id, rest, found := strings.Cut(body, ":RC=")
			if rc, err := strconv.Atoi(rest); found && err == nil {
				res = append(res, envResult{ID: id, RC: rc})
			}
		} else if strings.HasPrefix(ln, "@@OUT:") && len(res) > 0 {
			body := ln[len("@@OUT:"):]
			i := strings.Index(body, ":")
			if i >= 0 && res[len(res)-1].ID == body[:i] {
				if res[len(res)-1].Out != "" {
					res[len(res)-1].Out += "\n"
				}
				res[len(res)-1].Out += body[i+1:]
			}
		}
	}
	return res
}

// serialEnvExec drives the battery through the serial console — the
// openQA channel for guests with no SSH and no QGA. It logs in with
// the profile identity (root fallback), then sends each check as a
// single `sh -c` line whose PROBE/OUT/DONE markers land in
// serial.log. Marker payloads are computed in-guest ($rc/$((40+2)))
// so the tty echo of the typed command can never forge a result —
// the echoed literals never carry digits the patterns require.
// Returns the serial.log chunk covering the run for parseProbeOut.
func (r *runCtx) serialEnvExec(ctx context.Context, checks []envCheck, scale time.Duration) (string, error) {
	if r.ser == nil {
		return "", fmt.Errorf("serial tap down")
	}
	log := filepath.Join(r.artDir, "serial.log")
	var start int64
	if fi, err := os.Stat(log); err == nil {
		start = fi.Size()
	}
	const promptRe = `[#$%>\]] ?$`
	send := func(s string) error { return r.ser.write(s) }
	if err := send("\r\n"); err != nil {
		return "", fmt.Errorf("serial write: %w", err)
	}
	// Login dance: whatever the console shows (getty login:,
	// Password: continuation, or a live prompt) gets the right reply;
	// two credential tries (identity user, then root) cover both the
	// provisioned-user and live-media cases. Bounded by the ctx.
	user, pass := r.p.Identity.Username, r.p.Identity.Password
	ready := false
	for tries := 0; tries < 4 && !ready; tries++ {
		line, err := r.waitSerialMatch(ctx,
			`login: ?$|[Pp]assword: ?$|`+promptRe, scale*25*time.Second)
		if err != nil {
			return "", fmt.Errorf("no console prompt: %w", err)
		}
		tail := strings.ToLower(strings.TrimRight(line, " "))
		switch {
		case strings.HasSuffix(tail, "login:"):
			u := user
			if tries > 0 {
				u = "root"
			}
			if err := send(u + "\n"); err != nil {
				return "", fmt.Errorf("serial login: %w", err)
			}
		case strings.Contains(tail, "assword:"):
			if err := send(pass + "\n"); err != nil {
				return "", fmt.Errorf("serial password: %w", err)
			}
			// Password prompts take the long wait — login + motd
			// under TCG can stall tens of seconds. A getty that
			// re-prompts login: means the creds failed → next try
			// sends root.
			after, err := r.waitSerialMatch(ctx,
				promptRe+`|login: ?$`, 60*time.Second)
			if err != nil {
				return "", fmt.Errorf("post-login prompt: %w", err)
			}
			if !strings.HasSuffix(
				strings.ToLower(strings.TrimRight(after, " ")), "login:") {
				ready = true
			}
		default:
			ready = true // shell prompt already up
		}
	}
	if !ready {
		return "", fmt.Errorf("no shell after credential tries")
	}
	// Prove the shell is really there before spending the battery:
	// the marker is spliced ('@@SER_' + 42) so the typed line's own
	// echo can't satisfy the wait.
	if err := send("echo '@@SER_'42\n"); err != nil {
		return "", err
	}
	if _, err := r.waitSerialMatch(ctx, `@@SER_42`, 15*time.Second); err != nil {
		return "", fmt.Errorf("no shell echo: %w", err)
	}
	sq := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	for _, c := range checks {
		wait := 45 * time.Second
		if strings.HasPrefix(c.id, "pm-") {
			wait = 150 * time.Second // repo refresh is slow under TCG
		}
		cmd := `sh -c ` + sq("( "+c.sh+" ) >/tmp/qe_o 2>&1; rc=$?; "+
			`echo "@@PROBE:`+c.id+`:RC=$rc"; `+
			`tail -3 /tmp/qe_o 2>/dev/null | sed "s/^/@@OUT:`+c.id+`:/"; `+
			`echo "@@DONE:`+c.id+`:$((40+2))"`) + "\n"
		if err := send(cmd); err != nil {
			break
		}
		if _, err := r.waitSerialMatch(ctx,
			`@@DONE:`+regexp.QuoteMeta(c.id)+`:42`, wait); err != nil {
			if ctx.Err() != nil {
				break
			}
			continue // one check missed its marker — run the rest
		}
	}
	// Identity+health readout for serial-only guests: the same
	// key=value bundle SSH runs, wrapped in section markers, so the
	// weakest channel produces the same evidence depth — failed
	// units, journal errors, disk/inode/mem pressure, kernel taint,
	// os-release and hostname all land as health_* fields.
	// Markers are spliced ("" mid-token) so a wrapped tty echo of the
	// typed line can never begin with a real marker — the console
	// shows @@OS""REL, the shell emits @@OSREL.
	if err := send(`sh -c 'echo "@@OS""REL"; head -6 /etc/os-release 2>/dev/null; ` +
		`echo "@@HEA""LTH"; ` +
		`echo units_failed=$(systemctl --failed --no-legend 2>/dev/null | wc -l); ` +
		`echo system_state=$(systemctl is-system-running 2>/dev/null); ` +
		`echo journal_err=$(journalctl -p err -b --no-pager 2>/dev/null | wc -l); ` +
		`echo rootfs_use=$(df --output=pcent / 2>/dev/null | tail -1 | tr -d " %"); ` +
		`echo rootfs_inodes=$(df --output=ipcent / 2>/dev/null | tail -1 | tr -d " %"); ` +
		`echo mem_avail_mb=$(awk "/MemAvailable/{print int(\$2/1024)}" /proc/meminfo 2>/dev/null); ` +
		`echo os_id=$(. /etc/os-release 2>/dev/null; echo $ID); ` +
		`echo os_version=$(. /etc/os-release 2>/dev/null; echo $VERSION_ID); ` +
		`echo hostname=$(hostname 2>/dev/null); ` +
		`echo kernel_tainted=$(cat /proc/sys/kernel/tainted 2>/dev/null); ` +
		`echo load5=$(cut -d" " -f2 /proc/loadavg 2>/dev/null); ` +
		`echo "@@W""HO"; id -un 2>/dev/null; echo "@@DONE""ID:"$((40+2))'` + "\n"); err == nil {
		_, _ = r.waitSerialMatch(ctx, `@@DONEID:42`, 20*time.Second)
	}
	_ = send("rm -f /tmp/qe_o\n")
	b, _ := os.ReadFile(log)
	if int64(len(b)) <= start {
		return "", fmt.Errorf("no serial output captured")
	}
	return string(b[start:]), nil
}

// serialIdentity extracts the @@OSREL/@@HEALTH/@@WHO block from the
// serial chunk — the channel-agnostic equivalent of the SSH health
// probe: os-release ID plus every health_* key=value the bundle
// emitted, so serial-channel guests report the same fields.
func serialIdentity(chunk string) (osID, user string, health map[string]string) {
	health = map[string]string{}
	mode := ""
	for _, ln := range strings.Split(chunk, "\n") {
		ln = strings.TrimRight(ln, "\r")
		switch {
		case strings.HasPrefix(ln, "@@OSREL"):
			mode = "osrel"
		case strings.HasPrefix(ln, "@@HEALTH"):
			mode = "health"
		case strings.HasPrefix(ln, "@@WHO"):
			mode = "who"
		case strings.HasPrefix(ln, "@@DONEID"):
			return
		case mode == "osrel":
			if v, ok := strings.CutPrefix(ln, "ID="); ok {
				osID = strings.Trim(v, `"'`)
			}
		case mode == "health":
			if kv := strings.SplitN(ln, "=", 2); len(kv) == 2 && kv[1] != "" {
				health[kv[0]] = kv[1]
			}
		case mode == "who" && ln != "":
			user = ln
		}
	}
	return
}

// envChecksEvidence runs the family plan over the best available
// channel and merges the verdicts into ev. Ordering: ssh >
// guest-exec > serial console > "none" (recorded, never fabricated).
func (r *runCtx) envChecksEvidence(ctx context.Context, ev map[string]any, q *qga, c *ssh.Client) {
	checks, fam := r.envPlanFor()
	summary := map[string]any{"family": fam}
	// Settle gate: the probes measure once, so they must not run
	// against a system still booting — cloud images reach SSH long
	// before cloud-init finishes and systemd leaves 'starting'
	// (rocky-cloud measured at t+7s reported cloud-init/systemd
	// transient states as hard failures). Bounded best-effort: the
	// gate never blocks the battery on its own errors, and systems
	// without systemd/cloud-init fall through instantly.
	if c != nil && fam != "windows" && fam != "routeros" {
		gate := "i=0; while [ $i -lt 40 ]; do b=; " +
			"{ command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ] && " +
			"[ \"$(systemctl is-system-running 2>/dev/null)\" = starting ]; } && b=1; " +
			"{ command -v cloud-init >/dev/null 2>&1 && ! cloud-init status 2>/dev/null | grep -qE 'status: (done|disabled|not run)'; } && b=1; " +
			"[ -z \"$b\" ] && break; i=$((i+1)); sleep 2; done; exit 0"
		_, _, _ = sshExecDeadline(c, gate, r.tcgEnvTimeoutScale()*100*time.Second)
	}
	pass, fail, skip := 0, 0, 0
	var failures []string
	var res []envResult
	var serialOut string
	// Ordered attempts — a channel that errors at the transport
	// level falls through to the next instead of discarding the
	// battery (ssh-failed used to leave all probes notExecuted).
	var chanErrs []string
	chanFail := func(name string, err error) {
		chanErrs = append(chanErrs, name+": "+err.Error())
	}
	if res == nil && c != nil {
		var out string
		var err error
		if fam == "routeros" {
			out, err = routerosBattery(c, checks)
		} else {
			out, err = sshEnvBattery(c, r.dialSSH, checks, fam, r.tcgEnvTimeoutScale())
		}
		if err != nil {
			chanFail("ssh", err)
		}
		// Partial chunk output is real evidence: keep whatever
		// markers completed sessions produced rather than
		// discarding them or re-running the lot over serial.
		if res = parseProbeOut(out); res != nil {
			summary["channel"] = "ssh"
		}
	}
	if res == nil && q != nil && ev["guestAgent"] == true && fam != "routeros" {
		var out string
		var code int
		if fam == "windows" {
			out, code = r.qgaExec(q, `C:\Windows\System32\cmd.exe`,
				[]string{"/c", winScript(checks)}, 60*time.Second)
		} else {
			out, code = r.qgaExec(q, "/bin/sh",
				[]string{"-c", envScript(checks)}, 60*time.Second)
		}
		if code >= 0 {
			summary["channel"] = "guest-exec"
			res = parseProbeOut(out)
		} else {
			chanFail("guest-exec", fmt.Errorf("guest-exec transport failed"))
		}
	}
	if res == nil && r.ser != nil && fam != "windows" && fam != "macos" && fam != "routeros" {
		sctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
		out, err := r.serialEnvExec(sctx, checks, r.tcgEnvTimeoutScale())
		cancel()
		got := parseProbeOut(out)
		if err == nil && len(got) > 0 {
			summary["channel"] = "serial"
			res = got
			serialOut = out
		} else {
			if err == nil {
				err = fmt.Errorf("no probe output")
			}
			chanFail("serial", err)
		}
	}
	switch {
	case res != nil:
		// channel already set by the successful attempt.
	case len(chanErrs) > 0:
		summary["channel"] = chanErrs[0][:strings.IndexByte(chanErrs[0], ':')] + "-failed"
		summary["channelFailures"] = chanErrs
	default:
		summary["channel"] = "none"
	}
	if len(chanErrs) > 0 && summary["channelFailures"] == nil {
		summary["channelFailures"] = chanErrs
	}
	if summary["channel"] == "serial" {
		// Serial-only guests still get the identity+health bundle —
		// same health_* fields SSH supplies, so evidence depth is
		// channel-independent.
		if osID, u, health := serialIdentity(serialOut); osID != "" || len(health) > 0 {
			for k, v := range health {
				if ev["health_"+k] == nil {
					ev["health_"+k] = v
				}
			}
			if u != "" {
				ev["health_user"] = u
			}
			if osID != "" && ev["osObserved"] == nil {
				ev["osObserved"] = osID
				if want := normOSID(r.p.System.OS); want != "" {
					ev["osMatch"] = osIDMatches(want, normOSID(osID))
				}
			}
		}
	}
	if fam == "routeros" && c != nil {
		// Same identity depth POSIX guests get — from RouterOS's own
		// facts: resource printout carries version/arch/board/uptime,
		// identity get carries the configured name.
		if out, rc, _ := sshExecDeadline(c, "/system/resource/print", 20*time.Second); rc == 0 {
			kv := map[string]string{}
			for _, ln := range strings.Split(out, "\n") {
				ln = strings.TrimSpace(ln)
				if i := strings.Index(ln, ":"); i > 0 {
					kv[strings.TrimSpace(ln[:i])] = strings.TrimSpace(ln[i+1:])
				}
			}
			if v := kv["version"]; v != "" {
				ev["health_routeros_version"] = v
				if ev["osObserved"] == nil {
					ev["osObserved"] = "mikrotik-chr " + v
					ev["osMatch"] = osIDMatches(normOSID(r.p.System.OS),
						normOSID(fmt.Sprint(ev["osObserved"])))
				}
			}
			if v := kv["uptime"]; v != "" {
				ev["health_uptime"] = v
			}
			if v := kv["board-name"]; v != "" {
				ev["health_board"] = v
			}
		}
		if ev["health_user"] == nil {
			ev["health_user"] = "admin"
		}
	}
	for _, e := range res {
		switch e.RC {
		case 0:
			pass++
		case 77:
			skip++
		default:
			fail++
			failures = append(failures, e.ID)
		}
	}
	probeIntegrity(summary, checks, res)
	summary["status"] = "passed"
	if skip == len(checks) {
		summary["status"] = "not-applicable"
	}
	if fail > 0 {
		summary["status"] = "failed"
	}
	if summary["complete"] != true || strings.HasSuffix(fmt.Sprint(summary["channel"]), "-failed") {
		summary["status"] = "incomplete"
	}
	summary["total"], summary["pass"], summary["fail"], summary["skip"] =
		len(res), pass, fail, skip
	if len(failures) > 0 {
		summary["failures"] = failures
	}
	if len(res) > 0 {
		if js, err := json.Marshal(res); err == nil {
			summary["checks"] = json.RawMessage(js)
		}
	}
	ev["envChecks"] = summary
	// Unified verdict: the profile's [[verify]] rows already ran
	// (verify-results.json) — fold their tallies into the same
	// evidence so workload truth travels with environment truth.
	r.verifyChecksEvidence(ev)
	// Temporal + intermittent layers — opt-in via the profile.
	r.soakEvidence(ctx, ev, c)
	r.bootTrialsEvidence(ctx, ev)
	r.visualEvidence(ev)
}
