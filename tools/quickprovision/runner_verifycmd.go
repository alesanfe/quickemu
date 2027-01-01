package main

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"
)

// runner_verifycmd.go: per-check shell translation — POSIX,
// RouterOS and Windows command bodies plus service/package query
// helpers per manager.

// osFamilies maps catalogue OS codes that are NOT linux to their
// platform family. Everything unlisted falls through to "linux" —
// the catalogue is overwhelmingly Linux and every non-Linux code is
// enumerated here, so that's a positive identification rather than
// an optimistic default. Defensive substring catches below handle
// family codes added to the catalogue later.
var osFamilies = map[string]string{
	"mikrotik-chr": "routeros",
	// BSDs and BSD-derived appliances (pf/OPNsense, *nas, bsdrp are
	// all FreeBSD-based).
	"freebsd": "freebsd", "ghostbsd": "freebsd", "nomadbsd": "freebsd",
	"furybsd": "freebsd", "midnightbsd": "freebsd", "hardenedbsd": "freebsd",
	"bastillebsd": "freebsd", "bsdrp": "freebsd", "freenas": "freebsd",
	"truenas-core": "freebsd", "pfsense": "freebsd", "opnsense": "freebsd",
	"m0n0wall": "freebsd", "t1n1wall": "freebsd",
	"openbsd":      "openbsd",
	"netbsd":       "netbsd",
	"dragonflybsd": "dragonflybsd",
	// illumos + Solaris lineage.
	"omnios": "illumos", "smartos": "illumos", "openindiana": "illumos",
	"tribblix": "illumos", "solaris": "illumos", "illumos": "illumos",
	"haiku": "haiku",
	// Exotic non-POSIX guests — no shell dialect the verify atoms can
	// speak. "unknown" matches no platforms[] value, so every gated
	// check resolves honestly to notApplicable instead of failing on
	// a guest that can't run it anyway.
	"reactos": "unknown", "freedos": "unknown", "plan9": "unknown",
	"9front": "unknown", "9legacy": "unknown", "harvey": "unknown",
	"kolibrios": "unknown", "templeos": "unknown", "shrine": "unknown",
	"minix": "unknown", "beos": "unknown", "gnu-hurd": "unknown",
	"redoxos": "unknown", "helenos": "unknown", "moros": "unknown",
	"vinix": "unknown", "jnode": "unknown", "rou2exos": "unknown",
	"lateralus": "unknown", "asterinas": "unknown", "ponyos": "unknown",
	"os2warp": "unknown", "syllable": "unknown", "toaruos": "unknown",
	"sortix": "unknown", "memtest86plus": "unknown", "ipxe": "unknown",
	"netboot": "unknown", "ventoy": "unknown", "supergrub2": "unknown",
	"hirens": "windows", // WinPE — powershell dialect if SSH lands
}

// guestPlatform maps the profile's OS code to the platforms[]
// vocabulary — fine-grained families so a FreeBSD or RouterOS guest
// never receives Linux-machinery checks.
func guestPlatform(osCode string) string {
	low := strings.ToLower(osCode)
	if f, ok := osFamilies[low]; ok {
		return f
	}
	switch {
	case strings.Contains(low, "windows"):
		return "windows"
	case strings.Contains(low, "macos"):
		return "macos"
	case strings.Contains(low, "solaris"), strings.Contains(low, "illumos"):
		return "illumos"
	case strings.Contains(low, "routeros"), strings.Contains(low, "mikrotik"):
		return "routeros"
	case strings.Contains(low, "bsd"):
		// A BSD code not in the map — don't guess which family.
		return "unknown"
	default:
		return "linux"
	}
}

// metricCmd returns the guest command printing one number for a
// metric name, or "" for an unknown metric (validation rejects those).
func metricCmd(name string) string {
	switch name {
	case "cpu-count":
		// nproc is GNU coreutils; BSD/macOS answer via sysctl.
		return "nproc 2>/dev/null || sysctl -n hw.ncpu"
	case "mem-total-mb":
		// free -m is Linux-only; macOS answers hw.memsize, FreeBSD/
		// NetBSD hw.physmem — both in bytes. A pipeline's rc is the
		// awk's (always 0), so detection must gate on the binary, not
		// on the pipeline result.
		return `if command -v free >/dev/null; then free -m | awk '/^Mem:/ {print $2}'; else echo $(( $(sysctl -n hw.memsize 2>/dev/null || sysctl -n hw.physmem 2>/dev/null) / 1048576 )); fi`
	case "mem-avail-mb":
		// free -m on Linux; FreeBSD answers free pages × page size,
		// macOS vm_stat needs free+inactive pages × its page size
		// (16384 on arm64 — never assume 4K).
		return `if command -v free >/dev/null; then free -m | awk '/^Mem:/ {print $7}'; elif B=$(sysctl -n vm.stats.vm.v_free_count 2>/dev/null) && P=$(sysctl -n hw.pagesize 2>/dev/null); then echo $((B*P/1048576)); else vm_stat 2>/dev/null | awk '/page size of/ {ps=$4} /Pages free/ {f=$3} /Pages inactive/ {i=$3} END {gsub(/[^0-9]/,"",f); gsub(/[^0-9]/,"",i); if(ps>0) print int((f+i)*ps/1048576)}'; fi`
	case "disk-free-pct":
		return `df -P / | awk 'NR==2 {gsub("%","",$5); print 100-$5}'`
	case "inode-free-pct":
		return `df -Pi / | awk 'NR==2 {gsub("%","",$5); print 100-$5}'`
	case "load1":
		// /proc/loadavg is Linux; BSD/macOS print "{ 1.23 2.34 3.45 }"
		// via vm.loadavg (field 2 is the 1-minute average).
		return `cut -d' ' -f1 /proc/loadavg 2>/dev/null || sysctl -n vm.loadavg 2>/dev/null | awk '{print $2}'`
	case "load5":
		return `cut -d' ' -f2 /proc/loadavg 2>/dev/null || sysctl -n vm.loadavg 2>/dev/null | awk '{print $3}'`
	case "load15":
		return `cut -d' ' -f3 /proc/loadavg 2>/dev/null || sysctl -n vm.loadavg 2>/dev/null | awk '{print $4}'`
	case "disk-free-mb":
		// Absolute free MiB on / — the small-disk threshold the
		// percentage metrics can't express. df -Pm is POSIX;
		// busybox df lacks -m, so -k/1024 is the fallback.
		return `df -Pm / 2>/dev/null | awk 'NR==2 {print $4}' || df -kP / 2>/dev/null | awk 'NR==2 {print int($4/1024)}'`
	case "mem-psi":
		// Linux PSI memory pressure: avg10 of the "some" stall line
		// (0-100). Non-Linux guests have no /proc/pressure — the
		// empty output fails metricValue honestly rather than
		// reporting a fake zero.
		return `awk '/^some/ {for(i=1;i<=NF;i++) if($i ~ /^avg10=/) {sub("avg10=","",$i); print $i; exit}}' /proc/pressure/memory 2>/dev/null`
	}
	return ""
}

// cmpOp applies a metric comparison — op is validated to one of the
// six operators by the profile loader.
// expectMatched applies the check's expectation semantics: exact
// equality against the trimmed output when match_exact is set,
// substring containment otherwise (the documented default — probe
// lines carry noise an exact compare could never survive).
func expectMatched(chk VerifyCheck, out string) bool {
	if chk.Expect == "" {
		return true
	}
	if chk.MatchExact {
		return strings.TrimSpace(out) == chk.Expect
	}
	return strings.Contains(out, chk.Expect)
}

func cmpOp(v float64, op string, want float64) bool {
	switch op {
	case "<":
		return v < want
	case "<=":
		return v <= want
	case ">":
		return v > want
	case ">=":
		return v >= want
	case "==":
		return v == want
	case "!=":
		return v != want
	}
	return false
}

// retryBackoff is the sleep before retry attempt+1: 1s doubling to a
// 30s cap, jittered ±25% so parallel checks don't retry in lockstep.
func retryBackoff(failedAttempt int) time.Duration {
	shift := failedAttempt - 1
	if shift > 5 {
		shift = 5
	}
	d := time.Second << shift // 1,2,4,8,16,32s
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	j := 75 + rand.IntN(51) // 75..125 percent
	return d * time.Duration(j) / 100
}

// metricValue extracts the leading numeric field a metric probe
// prints. Empty or non-numeric output yields ok=false — callers must
// never index Fields()[0] on it: an SSH deadline or session failure
// returns "" and the bare index panicked the whole run.
func metricValue(out string) (float64, bool) {
	f := strings.Fields(strings.TrimSpace(out))
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	return v, err == nil
}

// verifyCmd compiles a typed check into the guest command it maps to.
// Every probe degrades across init systems and package managers —
// first responder wins, none → rc 1 — so one check covers systemd
// Linux, busybox Alpine, runit Void, BSD rc.d/rcctl and macOS alike.
// Values are single-quoted so profiles can't inject shell
// metacharacters through parameters.
func verifyCmd(chk VerifyCheck) string {
	return verifyCmdFor(chk, "", "")
}

// verifyCmdFor compiles a typed check like verifyCmd, but service and
// package checks consult the DETECTED manager first — a guest whose
// caps probe resolved (say) runit gets exactly the sv probe, never a
// systemd-first ||-chain that an init.d compat script could answer
// divergently. An empty pm/svc falls back to the multi-tool chain.
func verifyCmdFor(chk VerifyCheck, pm, svcMgr string) string {
	switch chk.Type {
	case "service":
		return verifyCmdService(chk, pm, svcMgr)
	case "file":
		return verifyCmdFile(chk, pm, svcMgr)
	case "port":
		return verifyCmdPort(chk, pm, svcMgr)
	case "http":
		return verifyCmdHttp(chk, pm, svcMgr)
	case "package":
		return verifyCmdPackage(chk, pm, svcMgr)
	case "binary":
		return verifyCmdBinary(chk, pm, svcMgr)
	case "process":
		return verifyCmdProcess(chk, pm, svcMgr)
	case "metric":
		return verifyCmdMetric(chk, pm, svcMgr)
	case "mount":
		return verifyCmdMount(chk, pm, svcMgr)
	case "listener":
		return verifyCmdListener(chk, pm, svcMgr)
	case "dns":
		return verifyCmdDns(chk, pm, svcMgr)
	case "version":
		return verifyCmdVersion(chk, pm, svcMgr)
	case "log":
		return verifyCmdLog(chk, pm, svcMgr)
	case "sysctl":
		return verifyCmdSysctl(chk, pm, svcMgr)
	default:
		return verifyCmdOther(chk, pm, svcMgr)
	}
}

// verifyCmdService builds the POSIX probe body for type="service".
func verifyCmdService(chk VerifyCheck, pm, svcMgr string) string {
	st := chk.State
	if st == "" {
		st = "active"
	}
	s := shellQ(chk.Service)
	if st == "enabled" {
		if cmd := svcEnabledCmd(svcMgr, chk.Service); cmd != "" {
			return cmd
		}
		return "{ command -v systemctl >/dev/null && systemctl is-enabled --quiet " + s + "; }" +
			" || { command -v rc-update >/dev/null && rc-update show default 2>/dev/null | grep -qw " + s + "; }" +
			" || { test -d /etc/sv && { test -L /var/service/" + s + " || test -L /run/runit/service/" + s + "; }; }" +
			" || { command -v sysrc >/dev/null && sysrc -n " + shellQ(rcvar(chk.Service)) + " 2>/dev/null | grep -qi yes; }" +
			" || { command -v rcctl >/dev/null && rcctl ls on 2>/dev/null | grep -qw " + s + "; }" +
			" || { test -x /sbin/procd && ls /etc/rc.d/ 2>/dev/null | grep -qE 'S[0-9]+" + s + "$'; }" +
			" || { command -v launchctl >/dev/null && launchctl print system/" + s + " >/dev/null 2>&1 && ! launchctl print-disabled system 2>/dev/null | grep -qw " + s + "; }" +
			" || { command -v herd >/dev/null && herd status " + s + " 2>/dev/null | grep -qi 'is enabled'; }" +
			" || { ls /etc/rc*.d/S*" + s + " 2>/dev/null | grep -q .; }"
	}
	if st == "failed" {
		if cmd := svcFailedCmd(svcMgr, chk.Service); cmd != "" {
			return cmd
		}
		// Only init systems with an explicit failed/crashed
		// state can answer — a merely-stopped service is NOT
		// failed, so no probe treats "down" as failure.
		return "{ command -v systemctl >/dev/null && systemctl is-failed --quiet " + s + "; }" +
			" || { command -v rc-service >/dev/null && rc-service " + s + " status 2>&1 | grep -qiE 'fail|crash'; }" +
			" || { test -x /etc/init.d/" + s + " && /etc/init.d/" + s + " status 2>&1 | grep -qiE 'fail|crash'; }" +
			" || { command -v service >/dev/null && service " + s + " status 2>&1 | grep -qiE 'fail|crash'; }" +
			" || { command -v svcs >/dev/null && svcs -H -o state " + s + " 2>/dev/null | grep -q '^faulted$'; }"
	}
	if st == "inactive" {
		// "Not active under any manager" — the negation of the
		// whole active probe, so activating/failed/unknown all
		// read as not-running. Parens keep ||-chains grouped.
		if cmd := svcActiveCmd(svcMgr, chk.Service); cmd != "" {
			return "! ( " + cmd + " )"
		}
		return "! ( { command -v systemctl >/dev/null && systemctl is-active --quiet " + s + "; }" +
			" || { command -v rc-service >/dev/null && rc-service " + s + " status 2>/dev/null | grep -qw started; }" +
			" || { command -v sv >/dev/null && sv status " + s + " 2>/dev/null | grep -q '^run:'; }" +
			" || { command -v rcctl >/dev/null && rcctl check " + s + "; }" +
			" || { command -v launchctl >/dev/null && launchctl print system/" + s + " >/dev/null 2>&1; }" +
			" || { command -v herd >/dev/null && herd status " + s + " 2>/dev/null | grep -qi 'is running'; }" +
			" || { command -v service >/dev/null && service " + s + " status >/dev/null 2>&1; }" +
			" || { test -x /etc/init.d/" + s + " && /etc/init.d/" + s + " status >/dev/null 2>&1; } )"
	}
	if cmd := svcActiveCmd(svcMgr, chk.Service); cmd != "" {
		return cmd
	}
	return "{ command -v systemctl >/dev/null && systemctl is-active --quiet " + s + "; }" +
		" || { command -v rc-service >/dev/null && rc-service " + s + " status 2>/dev/null | grep -qw started; }" +
		" || { command -v sv >/dev/null && sv status " + s + " 2>/dev/null | grep -q '^run:'; }" +
		" || { command -v rcctl >/dev/null && rcctl check " + s + "; }" +
		" || { command -v launchctl >/dev/null && launchctl print system/" + s + " >/dev/null 2>&1; }" +
		" || { command -v herd >/dev/null && herd status " + s + " 2>/dev/null | grep -qi 'is running'; }" +
		" || { command -v service >/dev/null && service " + s + " status >/dev/null 2>&1; }" +
		" || { test -x /etc/init.d/" + s + " && /etc/init.d/" + s + " status >/dev/null 2>&1; }"
}

// verifyCmdFile builds the POSIX probe body for type="file".
func verifyCmdFile(chk VerifyCheck, pm, svcMgr string) string {
	if chk.Absent {
		// Pure absence probe — content/mode/owner probes are
		// meaningless on a path that must not exist.
		return "! test -e " + shellQ(chk.Path)
	}
	var cmd string
	switch chk.Kind {
	case "", "file":
		cmd = "test -f " + shellQ(chk.Path)
	case "dir":
		cmd = "test -d " + shellQ(chk.Path)
	case "symlink":
		cmd = "test -L " + shellQ(chk.Path)
	case "any":
		cmd = "test -e " + shellQ(chk.Path)
	default:
		// validation rejects unknown kinds; a hand-built check
		// degrades to the file probe rather than emitting junk.
		cmd = "test -f " + shellQ(chk.Path)
	}
	if chk.Contains != "" {
		cmd += " && grep -q " + shellQ(chk.Contains) + " " + shellQ(chk.Path)
	}
	if chk.Mode != "" {
		// GNU stat prints %a, BSD/macOS stat prints %Lp.
		cmd += " && test \"$(stat -c %a " + shellQ(chk.Path) + " 2>/dev/null || stat -f %Lp " + shellQ(chk.Path) + ")\" = " + shellQ(chk.Mode)
	}
	if chk.Owner != "" {
		// %U is the owner NAME on GNU; BSD/macOS stat prints it
		// via %Su. Names compare literally — a renamed account
		// with the same uid fails honestly.
		cmd += " && test \"$(stat -c %U " + shellQ(chk.Path) + " 2>/dev/null || stat -f %Su " + shellQ(chk.Path) + ")\" = " + shellQ(chk.Owner)
	}
	if chk.Group != "" {
		cmd += " && test \"$(stat -c %G " + shellQ(chk.Path) + " 2>/dev/null || stat -f %Sg " + shellQ(chk.Path) + ")\" = " + shellQ(chk.Group)
	}
	if chk.SHA256 != "" {
		// sha256sum (Linux/coreutils) → shasum (perl, macOS/BSD)
		// → openssl dgst (universal fallback). command -v gates
		// each link — a bare `tool | awk` pipeline would mask a
		// missing binary behind awk's rc=0.
		cmd += " && h=$( { command -v sha256sum >/dev/null && sha256sum " + shellQ(chk.Path) + " 2>/dev/null | awk '{print $1}'; }" +
			" || { command -v shasum >/dev/null && shasum -a 256 " + shellQ(chk.Path) + " 2>/dev/null | awk '{print $1}'; }" +
			" || { command -v openssl >/dev/null && openssl dgst -sha256 " + shellQ(chk.Path) + " 2>/dev/null | awk '{print $NF}'; } )" +
			"; test \"$h\" = " + shellQ(chk.SHA256)
	}
	return cmd
}

// verifyCmdPort builds the POSIX probe body for type="port".
func verifyCmdPort(chk VerifyCheck, pm, svcMgr string) string {
	host := chk.Host
	if host == "" {
		host = "127.0.0.1"
	}
	// nc first — busybox guests (alpine/openwrt) often have nc but
	// no bash; bash /dev/tcp stays as the fallback.
	// host rides in as a positional arg ($1/$2 inside the quoted
	// script) — interpolating it into the single-quoted bash -c
	// body would let a ' in host break out of the quoting.
	return fmt.Sprintf("{ command -v nc >/dev/null && nc -z -w 5 %s %d; }"+
		" || { command -v bash >/dev/null && bash -c 'exec 3<>/dev/tcp/$1/$2' _ %s %d; }"+
		" || exit 1", shellQ(host), chk.Port, shellQ(host), chk.Port)
}

// verifyCmdHttp builds the POSIX probe body for type="http".
func verifyCmdHttp(chk VerifyCheck, pm, svcMgr string) string {
	url := chk.URL
	if url == "" {
		host := chk.Host
		if host == "" {
			host = "127.0.0.1"
		}
		url = fmt.Sprintf("http://%s:%d/", host, chk.Port)
	}
	// Depth expectations (status/body/header) need a real HTTP
	// client that reports the status line and can dump headers —
	// only curl does all three, so the probe is curl-only and a
	// curl-less guest fails honestly instead of passing blind.
	if chk.ExpectStatus > 0 || chk.ExpectBody != "" || chk.ExpectHeader != "" {
		args := "-sS --max-time 15 -o \"$d/b\" -w '%{http_code}'"
		if chk.ExpectHeader != "" {
			args += " -D \"$d/h\""
		}
		if chk.Insecure {
			args += " -k"
		}
		cmd := "d=$(mktemp -d) && c=$(curl " + args + " " + shellQ(url) + ")"
		if chk.ExpectStatus > 0 {
			cmd += " && test \"$c\" = " + strconv.Itoa(chk.ExpectStatus)
		} else {
			// No explicit status — still require a transport-
			// level success (curl rc 0 covers connect+HTTP).
			cmd += " && test -n \"$c\""
		}
		if chk.ExpectBody != "" {
			cmd += " && grep -q " + shellQ(chk.ExpectBody) + " \"$d/b\""
		}
		if chk.ExpectHeader != "" {
			cmd += " && grep -iq " + shellQ(chk.ExpectHeader) + " \"$d/h\""
		}
		cmd += "; rc=$?; rm -rf \"$d\" 2>/dev/null; exit $rc"
		return cmd
	}
	// curl → wget → fetch → ftp: curl-less guests (BSD base,
	// macOS pre-curl-minimal, busybox) still get a real probe.
	return "curl -fsS -o /dev/null --max-time 15 " + shellQ(url) + " 2>/dev/null" +
		" || wget -q -O /dev/null -T 15 " + shellQ(url) + " 2>/dev/null" +
		" || fetch -qo /dev/null -T 15 " + shellQ(url) + " 2>/dev/null" +
		" || ftp -V -o /dev/null " + shellQ(url) + " 2>/dev/null"
}

// verifyCmdPackage builds the POSIX probe body for type="package".
func verifyCmdPackage(chk VerifyCheck, pm, svcMgr string) string {
	// Detected manager → its single presence query; the fallback
	// chain probes every family in turn — each link prints
	// something version-bearing (expect can pin a version
	// substring) and its rc is what actually reflects
	// "installed": pipelines end in grep so grep's rc is the
	// verdict, braces keep the ||-chain left-associative-correct,
	// and ls globs double as existence probes (unmatched → rc!=0).
	if cmd := pkgQueryCmd(pm, chk.Package); cmd != "" {
		return cmd
	}
	p := shellQ(chk.Package)
	return "dpkg-query -W -f='${Version}' " + p + " 2>/dev/null" +
		" || rpm -q --qf '%{VERSION}\\n' " + p + " 2>/dev/null" +
		" || apk info -e " + p + " 2>/dev/null" +
		" || pacman -Q " + p + " 2>/dev/null" +
		" || xbps-query -p pkgver " + p + " 2>/dev/null" +
		" || { command -v pkg >/dev/null && pkg info -q " + p + " 2>/dev/null; }" +
		" || { command -v pkg_info >/dev/null && pkg_info -q 2>/dev/null | grep -m1 " + shellQ("^"+chk.Package+"-[0-9]") + "; }" +
		" || { command -v brew >/dev/null && brew list --versions " + p + " 2>/dev/null | grep -m1 .; }" +
		" || { command -v opkg >/dev/null && opkg status " + p + " 2>/dev/null | grep -m1 '^Version:'; }" +
		" || { command -v eopkg >/dev/null && eopkg info -s " + p + " 2>/dev/null | grep -m1 .; }" +
		" || ls -d /var/db/pkg/*/" + p + "-* 2>/dev/null" +
		" || { command -v nix-env >/dev/null && nix-env -q " + p + " 2>/dev/null | grep -m1 .; }" +
		" || { command -v guix >/dev/null && guix package -I " + p + " 2>/dev/null | grep -m1 .; }" +
		" || ls /var/log/packages/" + p + "-* 2>/dev/null" +
		" || exit 1"
}

// verifyCmdBinary builds the POSIX probe body for type="binary".
func verifyCmdBinary(chk VerifyCheck, pm, svcMgr string) string {
	// The presence atom — PATH lookup only; "does it run" is a
	// separate atom by design.
	return "command -v " + shellQ(chk.Bin) + " >/dev/null 2>&1" +
		" || type " + shellQ(chk.Bin) + " >/dev/null 2>&1"
}

// verifyCmdProcess builds the POSIX probe body for type="process".
func verifyCmdProcess(chk VerifyCheck, pm, svcMgr string) string {
	return "pgrep -f " + shellQ(chk.Process) + " >/dev/null 2>&1" +
		" || ps -Ao args 2>/dev/null | grep -q " + shellQ(chk.Process) +
		" || ps aux 2>/dev/null | grep -v grep | grep -q " + shellQ(chk.Process)
}

// verifyCmdMetric builds the POSIX probe body for type="metric".
func verifyCmdMetric(chk VerifyCheck, pm, svcMgr string) string {
	return metricCmd(chk.Metric)
}

// verifyCmdMount builds the POSIX probe body for type="mount".
func verifyCmdMount(chk VerifyCheck, pm, svcMgr string) string {
	// "Is a filesystem mounted AT path" — findmnt prints the
	// exact target list (grep -x so /mnt doesn't match /mnt/x),
	// /proc/mounts is the busybox-safe fallback.
	return "{ command -v findmnt >/dev/null && findmnt -n -o TARGET 2>/dev/null | grep -qxF " + shellQ(chk.Path) + "; }" +
		" || mount 2>/dev/null | grep -qF " + shellQ(" on "+chk.Path+" ") +
		" || grep -qF " + shellQ(" "+chk.Path+" ") + " /proc/mounts 2>/dev/null"
}

// verifyCmdListener builds the POSIX probe body for type="listener".
func verifyCmdListener(chk VerifyCheck, pm, svcMgr string) string {
	// A socket LISTENING on port locally — distinct from `port`
	// which connects: ss first, netstat for older/busybox guests.
	return fmt.Sprintf("{ command -v ss >/dev/null && ss -lntH 'sport = :%d' 2>/dev/null | grep -q .; }"+
		" || { command -v ss >/dev/null && ss -lnt 2>/dev/null | grep -q ':%d '; }"+
		" || { command -v netstat >/dev/null && netstat -lnt 2>/dev/null | grep -q ':%d '; }",
		chk.Port, chk.Port, chk.Port)
}

// verifyCmdDns builds the POSIX probe body for type="dns".
func verifyCmdDns(chk VerifyCheck, pm, svcMgr string) string {
	// Resolution through whatever resolver the guest has. The
	// primary probes PRINT the first resolved answer so expect
	// can pin an address substring; the rc-only fallbacks cover
	// guests whose tools can't yield a clean answer line (a
	// non-empty "resolved" still satisfies an empty expect, but
	// can't fake-match a pinned IP).
	h := shellQ(chk.Host)
	answer := func(tool string) string {
		return "{ r=$(" + tool + " " + h + " 2>/dev/null | head -1); test -n \"$r\" && echo \"$r\"; }"
	}
	if chk.Record != "" {
		// Explicit record type — dig/drill only; getent/nslookup
		// don't speak PTR/TXT/SRV.
		return answer("dig +short -t "+shellQ(chk.Record)) +
			" || " + answer("drill -t "+shellQ(chk.Record)) +
			" || exit 1"
	}
	return answer("getent hosts") +
		" || " + answer("dig +short") +
		" || { command -v nslookup >/dev/null && nslookup " + h + " >/dev/null 2>&1 && echo resolved; }" +
		" || { command -v host >/dev/null && host " + h + " >/dev/null 2>&1 && echo resolved; }" +
		" || { command -v drill >/dev/null && drill " + h + " 2>/dev/null | grep -q . && echo resolved; }" +
		" || exit 1"
}

// verifyCmdVersion builds the POSIX probe body for type="version".
func verifyCmdVersion(chk VerifyCheck, pm, svcMgr string) string {
	// First dotted-version token from `<bin> --version` vs
	// expect, compared component-wise — sort -t. -k N,n is the
	// portable semantic sort (BSD/macOS sort lacks GNU -V).
	cmp := "lo=$(printf '%s\\n%s\\n' \"$v\" " + shellQ(chk.Expect) +
		" | sort -t. -k1,1n -k2,2n -k3,3n -k4,4n | head -n1); "
	switch chk.Op {
	case "==":
		cmp += "test \"$v\" = " + shellQ(chk.Expect)
	case "!=":
		cmp += "test \"$v\" != " + shellQ(chk.Expect)
	case ">=":
		cmp += "test \"$lo\" = " + shellQ(chk.Expect)
	case ">":
		cmp += "test \"$lo\" = " + shellQ(chk.Expect) + " && test \"$v\" != " + shellQ(chk.Expect)
	case "<=":
		cmp += "test \"$lo\" = \"$v\""
	case "<":
		cmp += "test \"$lo\" = \"$v\" && test \"$v\" != " + shellQ(chk.Expect)
	}
	return "v=$( " + shellQ(chk.Bin) + " --version 2>&1 | " +
		"grep -oE '[0-9]+(\\.[0-9]+)+' | head -n1 ); " +
		"test -n \"$v\" && " + cmp + "; rc=$?; echo \"actual: $v\"; exit $rc"
}

// verifyCmdLog builds the POSIX probe body for type="log".
func verifyCmdLog(chk VerifyCheck, pm, svcMgr string) string {
	// "No entries at-or-above severity in the last window" —
	// journald only; a guest without journalctl can't have
	// journal errors, so the atom vacuously passes.
	sev := chk.State
	if sev == "" {
		sev = "err"
	}
	window := int64(chk.Value)
	if window == 0 {
		window = 600
	}
	unit := ""
	if chk.Service != "" {
		unit = " -u " + shellQ(chk.Service)
	}
	return "{ command -v journalctl >/dev/null || exit 0; } && " +
		fmt.Sprintf("if journalctl -q --no-pager -p %s --since \"-%d sec\"%s 2>/dev/null | grep -m5 .; then exit 1; fi",
			shellQ(sev), window, unit)
}

// verifyCmdSysctl builds the POSIX probe body for type="sysctl".
func verifyCmdSysctl(chk VerifyCheck, pm, svcMgr string) string {
	// The knob exists and reports a value — expect pins the
	// value substring (e.g. expect=0 on vm.swappiness).
	return "sysctl -n " + shellQ(chk.Path) + " 2>/dev/null"
}

// verifyCmdOther covers types without a dedicated probe.
func verifyCmdOther(chk VerifyCheck, pm, svcMgr string) string {
	return chk.Run
}

// verifyCmdRos compiles a check into RouterOS CLI — every field is
// double-quoted via rosQ so a profile can't break out of the value.
// :error aborts the SSH exec with a non-zero rc plus the message in
// the output (visible as the check's evidence). Concepts RouterOS
// genuinely lacks (TCP connects, process inspection, inodes) emit a
// literal :error naming the limitation rather than a command that
// can't parse — the check then fails as the authored severity, with
// the reason in evidence.
func verifyCmdRos(chk VerifyCheck) string {
	err := func(msg string) string { return `:error ` + rosQ(msg) }
	switch chk.Type {
	case "service":
		// /ip service is the only RouterOS "service" namespace —
		// enabled means disabled=no; there is no separate active.
		return `:if ( [/ip service print count-only where name=` + rosQ(chk.Service) + ` disabled=no] > 0 ) ` +
			`do={ :put enabled } else={ ` + err("service "+chk.Service+" disabled or missing") + ` }`
	case "file":
		cmd := `:if ( [/file print count-only where name=` + rosQ(chk.Path) + `] = 0 ) do={ ` +
			err("file missing") + ` }`
		if chk.Contains != "" {
			// :find returns nothing on miss — :typeof gates it.
			cmd += `:local c [/file get ` + rosQ(chk.Path) + ` contents]; ` +
				`:if ([:typeof [:find $c ` + rosQ(chk.Contains) + `]] = "nothing") do={ ` +
				err("content missing") + ` } else={ :put found }`
		}
		if chk.Mode != "" {
			return err("file.mode is POSIX octal — not applicable on RouterOS")
		}
		return cmd
	case "port":
		return err("guest-side port checks unsupported on RouterOS — use type=tcp (host-side)")
	case "http":
		u := chk.URL
		if u == "" {
			host := chk.Host
			if host == "" {
				host = "127.0.0.1"
			}
			u = fmt.Sprintf("http://%s:%d/", host, chk.Port)
		}
		// fetch rc is the verdict; check-certificate=no because ROS
		// ships no CA bundle — the check answers "reachable", TLS
		// validation isn't RouterOS-scriptable.
		return `/tool fetch url=` + rosQ(u) + ` mode=http output=none as-value check-certificate=no; :put ok`
	case "package":
		// RouterOS "packages" are feature bundles (container, tr069).
		return `:if ( [/system package print count-only where name=` + rosQ(chk.Package) + ` disabled=no] > 0 ) ` +
			`do={ :put installed } else={ ` + err("package "+chk.Package+" missing or disabled") + ` }`
	case "binary":
		return err("binary probing unsupported on RouterOS")
	case "process":
		return err("process inspection unsupported on RouterOS")
	case "mount":
		// RouterOS disks appear under /disk when mounted.
		return `:if ( [/disk print count-only where name=` + rosQ(chk.Path) + `] > 0 ) ` +
			`do={ :put mounted } else={ ` + err("nothing mounted at "+chk.Path) + ` }`
	case "listener":
		return err("local listener probe — use type=tcp against this host")
	case "dns":
		// :resolve throws on NX — on-error carries the verdict.
		return `:do { :local a [:resolve ` + rosQ(chk.Host) + `]; :put resolved } ` +
			`on-error={ ` + err("resolve failed: "+chk.Host) + ` }`
	case "version":
		return err("version comparison is POSIX-shell — not applicable on RouterOS")
	case "log":
		// severity<=3 covers critical+error+warning on ROS logs.
		return `:if ( [/log print count-only where severity<=3] > 0 ) ` +
			`do={ ` + err("log has error-level entries") + ` } else={ :put clean }`
	case "sysctl":
		return err("sysctl is a POSIX concept — not applicable on RouterOS")
	case "metric":
		// /system resource get answers RouterOS's own knobs.
		m := map[string]string{
			"cpu-count":      `:put [/system resource get cpu-count]`,
			"mem-total-mb":   `:put ([/system resource get total-memory] / 1048576)`,
			"mem-avail-mb":   `:put ([/system resource get free-memory] / 1048576)`,
			"disk-free-pct":  `:put (100 - (100 * [/system resource get free-hdd-space] / [/system resource get total-hdd-space]))`,
			"load1":          `:put [/system resource get cpu-load]`,
			"inode-free-pct": err("inode metrics unsupported on RouterOS"),
		}
		if c, ok := m[chk.Metric]; ok {
			return c
		}
		return err("unknown metric " + chk.Metric)
	default:
		return chk.Run
	}
}

// verifyCmdWin compiles a check into Windows PowerShell — the SSH
// session IS powershell (Windows OpenSSH default), so raw PS with a
// trailing exit carries the verdict. Every profile field is escaped
// by psQ; unsupported POSIX-only concepts emit a named error so the
// failure evidence says why instead of a bare rc=1.
func verifyCmdWin(chk VerifyCheck) string {
	switch chk.Type {
	case "service":
		return verifyCmdWinService(chk)
	case "file":
		return verifyCmdWinFile(chk)
	case "port":
		return verifyCmdWinPort(chk)
	case "http":
		return verifyCmdWinHttp(chk)
	case "package":
		return verifyCmdWinPackage(chk)
	case "binary":
		return verifyCmdWinBinary(chk)
	case "process":
		return verifyCmdWinProcess(chk)
	case "mount":
		return verifyCmdWinMount(chk)
	case "listener":
		return verifyCmdWinListener(chk)
	case "dns":
		return verifyCmdWinDns(chk)
	case "version":
		return verifyCmdWinVersion(chk)
	case "log":
		return verifyCmdWinLog(chk)
	case "sysctl":
		return verifyCmdWinSysctl(chk)
	case "metric":
		return verifyCmdWinMetric(chk)
	default:
		return verifyCmdWinOther(chk)
	}
}

// psQuote wraps a string in PowerShell single quotes (psq does
// the interior escaping).
func psQuote(s string) string { return "'" + psq(s) + "'" }

// winFail emits a Write-Error + exit 1 probe — the honest failure
// for concepts Windows has no native answer to.
func winFail(msg string) string {
	return "Write-Error " + psQuote(msg) + "; exit 1"
}

// verifyCmdWinService builds the PowerShell probe for type="service".
func verifyCmdWinService(chk VerifyCheck) string {
	s := psQuote(chk.Service)
	if chk.State == "enabled" {
		return "if ((Get-Service -Name " + s + " -ErrorAction SilentlyContinue).StartType -like 'Automatic*') { exit 0 } else { exit 1 }"
	}
	return "if ((Get-Service -Name " + s + " -ErrorAction SilentlyContinue).Status -eq 'Running') { exit 0 } else { exit 1 }"
}

// verifyCmdWinFile builds the PowerShell probe for type="file".
func verifyCmdWinFile(chk VerifyCheck) string {
	fp := psQuote(chk.Path)
	if chk.Mode != "" {
		return winFail("file.mode is POSIX octal — not applicable on Windows")
	}
	if chk.Contains != "" {
		return "if ((Test-Path -LiteralPath " + fp + ") -and " +
			"(Select-String -LiteralPath " + fp + " -SimpleMatch -Pattern " + psQuote(chk.Contains) + " -Quiet)) { exit 0 } else { exit 1 }"
	}
	return "if (Test-Path -LiteralPath " + fp + ") { exit 0 } else { exit 1 }"
}

// verifyCmdWinPort builds the PowerShell probe for type="port".
func verifyCmdWinPort(chk VerifyCheck) string {
	host := chk.Host
	if host == "" {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("if (Test-NetConnection -ComputerName %s -Port %d -InformationLevel Quiet -WarningAction SilentlyContinue) { exit 0 } else { exit 1 }",
		psQuote(host), chk.Port)
}

// verifyCmdWinHttp builds the PowerShell probe for type="http".
func verifyCmdWinHttp(chk VerifyCheck) string {
	u := chk.URL
	if u == "" {
		host := chk.Host
		if host == "" {
			host = "127.0.0.1"
		}
		u = fmt.Sprintf("http://%s:%d/", host, chk.Port)
	}
	return "try { $r = Invoke-WebRequest -Uri " + psQuote(u) + " -UseBasicParsing -TimeoutSec 15; " +
		"if ($r.StatusCode -lt 400) { exit 0 } else { exit 1 } } catch { exit 1 }"
}

// verifyCmdWinPackage builds the PowerShell probe for type="package".
func verifyCmdWinPackage(chk VerifyCheck) string {
	// winget when present, PackageManagement as the universal
	// fallback (covers msi/programs/choco providers).
	return "$p=" + psQuote(chk.Package) + "; $ok=$false; " +
		"if (Get-Command winget -ErrorAction SilentlyContinue) { " +
		"winget list -e --id $p --disable-interactivity --accept-source-agreements 2>$null | " +
		"Select-String -SimpleMatch $p | ForEach-Object { $ok = $true } }; " +
		"if (-not $ok) { $ok = [bool](Get-Package -Name $p -ErrorAction SilentlyContinue | Select-Object -First 1) }; " +
		"exit (1 - [int]$ok)"
}

// verifyCmdWinBinary builds the PowerShell probe for type="binary".
func verifyCmdWinBinary(chk VerifyCheck) string {
	return "if (Get-Command -Name " + psQuote(chk.Bin) +
		" -ErrorAction SilentlyContinue) { exit 0 } else { exit 1 }"
}

// verifyCmdWinProcess builds the PowerShell probe for type="process".
func verifyCmdWinProcess(chk VerifyCheck) string {
	// CIM CommandLine LIKE — closest PS equivalent to pgrep -f.
	// WQL can't carry a quote: strip them from the pattern.
	n := strings.NewReplacer(`'`, "", `"`, "").Replace(chk.Process)
	return "if (Get-CimInstance Win32_Process -Filter \"CommandLine LIKE '%" + n + "%'\" -ErrorAction SilentlyContinue) { exit 0 } else { exit 1 }"
}

// verifyCmdWinMount builds the PowerShell probe for type="mount".
func verifyCmdWinMount(chk VerifyCheck) string {
	// Windows "mount" = drive root or reparse-point mountpoint.
	fp := psQuote(chk.Path)
	return "if ((Get-PSDrive -PSProvider FileSystem -ErrorAction SilentlyContinue).Root -contains " + fp +
		" -or (Get-Item -LiteralPath " + fp + " -ErrorAction SilentlyContinue).LinkType -ne $null)" +
		" { exit 0 } else { exit 1 }"
}

// verifyCmdWinListener builds the PowerShell probe for type="listener".
func verifyCmdWinListener(chk VerifyCheck) string {
	return fmt.Sprintf("if (Get-NetTCPConnection -State Listen -LocalPort %d -ErrorAction SilentlyContinue)"+
		" { exit 0 } else { exit 1 }", chk.Port)
}

// verifyCmdWinDns builds the PowerShell probe for type="dns".
func verifyCmdWinDns(chk VerifyCheck) string {
	return "try { Resolve-DnsName -Name " + psQuote(chk.Host) +
		" -ErrorAction Stop | Out-Null; exit 0 } catch { exit 1 }"
}

// verifyCmdWinVersion builds the PowerShell probe for type="version".
func verifyCmdWinVersion(chk VerifyCheck) string {
	vop := map[string]string{
		"<": "-lt", "<=": "-le", ">": "-gt",
		">=": "-ge", "==": "-eq", "!=": "-ne"}[chk.Op]
	return "$out = & " + psQuote(chk.Bin) + " --version 2>&1 | Out-String; " +
		"if ($out -match '([0-9]+\\.[0-9.]+)') { " +
		"$v = [version]$Matches[1]; " +
		"if ($v " + vop + " [version]" + psQuote(chk.Expect) + ") { exit 0 } else { exit 1 } " +
		"} else { exit 1 }"
}

// verifyCmdWinLog builds the PowerShell probe for type="log".
func verifyCmdWinLog(chk VerifyCheck) string {
	// System-log Error/Critical entries in the window.
	window := int64(chk.Value)
	if window == 0 {
		window = 600
	}
	return fmt.Sprintf("try { $n = (Get-WinEvent -FilterHashtable "+
		"@{LogName='System'; Level=@(1,2); StartTime=(Get-Date).AddSeconds(-%d)} "+
		"-ErrorAction Stop | Measure-Object).Count; "+
		"if ($n -eq 0) { exit 0 } else { exit 1 } } catch { exit 0 }", window)
}

// verifyCmdWinSysctl builds the PowerShell probe for type="sysctl".
func verifyCmdWinSysctl(chk VerifyCheck) string {
	return winFail("sysctl is a POSIX concept — not applicable on Windows")
}

// verifyCmdWinMetric builds the PowerShell probe for type="metric".
func verifyCmdWinMetric(chk VerifyCheck) string {
	m := map[string]string{
		"cpu-count":    `$env:NUMBER_OF_PROCESSORS`,
		"mem-total-mb": `[int]((Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory / 1MB)`,
		"mem-avail-mb": `[int]((Get-CimInstance Win32_OperatingSystem).FreePhysicalMemory / 1KB)`,
		"disk-free-pct": `$d = Get-CimInstance Win32_LogicalDisk -Filter "DeviceID='C:'"; ` +
			`[int](100 - ($d.FreeSpace * 100 / $d.Size))`,
		"load1":          `(Get-CimInstance Win32_Processor).LoadPercentage`,
		"inode-free-pct": winFail("inode metrics are POSIX — not applicable on Windows"),
	}
	if c, ok := m[chk.Metric]; ok {
		return c
	}
	return winFail("unknown metric " + chk.Metric)
}

// verifyCmdWinOther builds the PowerShell probe for type=default.
func verifyCmdWinOther(chk VerifyCheck) string {
	return chk.Run
}

// rcvar maps a service name to its BSD rc.conf variable — service
// scripts use underscores where the package uses dashes
// (qemu-guest-agent → qemu_guest_agent_enable).
func rcvar(svc string) string {
	return strings.ReplaceAll(svc, "-", "_") + "_enable"
}

// svcActiveCmd/svcEnabledCmd emit the single-manager probe for the
// init the caps detection found — "" on an unknown/empty manager so
// the caller emits the multi-tool fallback chain instead.
func svcActiveCmd(mgr, svc string) string {
	q := shellQ(svc)
	switch mgr {
	case "systemd":
		return "systemctl is-active --quiet " + q
	case "openrc":
		return "rc-service " + q + " status 2>/dev/null | grep -qw started"
	case "runit":
		return "sv status " + q + " 2>/dev/null | grep -q '^run:'"
	case "rc.d":
		return "service " + q + " status >/dev/null 2>&1"
	case "rcctl":
		return "rcctl check " + q
	case "procd":
		return "/etc/init.d/" + q + " status >/dev/null 2>&1"
	case "launchd":
		return "launchctl print system/" + q + " >/dev/null 2>&1"
	case "shepherd":
		return "herd status " + q + " 2>/dev/null | grep -qi 'is running'"
	case "smf":
		return "svcs -H -o state " + q + " 2>/dev/null | grep -q '^online$'"
	case "sysv":
		return "service " + q + " status >/dev/null 2>&1"
	case "dinit":
		// is-started is the deterministic rc probe — no output parse.
		return "dinitctl is-started " + q + " 2>/dev/null"
	case "s6":
		// svstat's first token is the state word; scanned dirs are
		// /var/service (s6-svscan) or /run/service (s6-rc layout).
		return "s6-svstat /var/service/" + q + " 2>/dev/null | grep -q '^up' || " +
			"s6-svstat /run/service/" + q + " 2>/dev/null | grep -q '^up'"
	}
	return ""
}

// svcFailedCmd emits the failed-state probe for the detected init —
// "" for managers with no explicit failed state (runit/s6/launchd
// can't distinguish crashed from stopped), so the caller emits the
// generic grep-based chain instead. Only systemd and SMF expose a
// real faulted/failed query; the rc-script managers get a best-
// effort status-output grep.
func svcFailedCmd(mgr, svc string) string {
	q := shellQ(svc)
	switch mgr {
	case "systemd":
		return "systemctl is-failed --quiet " + q
	case "smf":
		return "svcs -H -o state " + q + " 2>/dev/null | grep -q '^faulted$'"
	case "openrc":
		return "rc-service " + q + " status 2>&1 | grep -qiE 'fail|crash'"
	case "rc.d":
		return "service " + q + " status 2>&1 | grep -qiE 'fail|crash'"
	case "procd":
		return "/etc/init.d/" + q + " status 2>&1 | grep -qiE 'fail|crash'"
	case "sysv":
		return "service " + q + " status 2>&1 | grep -qiE 'fail|crash'"
	}
	return ""
}

func svcEnabledCmd(mgr, svc string) string {
	q := shellQ(svc)
	switch mgr {
	case "systemd":
		return "systemctl is-enabled --quiet " + q
	case "openrc":
		return "rc-update show default 2>/dev/null | grep -qw " + q
	case "runit":
		return "test -L /var/service/" + q + " || test -L /run/runit/service/" + q
	case "rc.d":
		return "sysrc -n " + shellQ(rcvar(svc)) + " 2>/dev/null | grep -qi yes"
	case "rcctl":
		return "rcctl ls on 2>/dev/null | grep -qw " + q
	case "procd":
		return "ls /etc/rc.d/ 2>/dev/null | grep -qE 'S[0-9]+" + q + "$'"
	case "launchd":
		return "launchctl print system/" + q + " >/dev/null 2>&1 && " +
			"! launchctl print-disabled system 2>/dev/null | grep -qw " + q
	case "shepherd":
		return "herd status " + q + " 2>/dev/null | grep -qi 'is enabled'"
	case "smf":
		return "svcprop -p general/enabled " + q + " 2>/dev/null | grep -qi true"
	case "sysv":
		return "ls /etc/rc*.d/S*" + q + " 2>/dev/null | grep -q ."
	case "dinit":
		// dinitctl enable materialises a boot.d entry — its presence
		// IS the enabled state (chimera-linux service docs).
		return "test -L /etc/dinit.d/boot.d/" + q + " || " +
			"test -e /etc/dinit.d/boot.d/" + q
	case "s6":
		return "test -L /var/service/" + q + " || test -L /run/service/" + q
	}
	return ""
}

// pkgQueryCmd emits the presence probe for the detected package
// manager — each prints a version-bearing line whose rc honestly
// reflects "installed" (grep's rc inside a pipeline, ls's glob
// rc for the filesystem-native databases).
func pkgQueryCmd(pm, pkg string) string {
	q := shellQ(pkg)
	switch pm {
	case "apt":
		return "dpkg-query -W -f='${Version}' " + q + " 2>/dev/null"
	case "dnf", "zypper", "urpmi", "tdnf":
		return "rpm -q --qf '%{VERSION}\\n' " + q + " 2>/dev/null"
	case "apk":
		return "apk info -e " + q + " 2>/dev/null"
	case "pacman":
		return "pacman -Q " + q + " 2>/dev/null"
	case "xbps":
		return "xbps-query -p pkgver " + q + " 2>/dev/null"
	case "pkg":
		// Same ambiguity as the install path: `pkg info -q` is FreeBSD
		// pkg(8); illumos IPS answers `pkg list` instead.
		return "if [ \"$(uname -s)\" = SunOS ]; then " +
			"pkg list " + q + " 2>/dev/null | grep -m1 .; " +
			"else pkg info -q " + q + " 2>/dev/null; fi"
	case "pkgin", "pkg_add":
		// PATH prefix: NetBSD's ssh-exec default lacks /usr/sbin
		// where pkg_info lives.
		return "export PATH=/usr/local/sbin:/usr/pkg/sbin:/usr/sbin:/sbin:$PATH; " +
			"pkg_info -q 2>/dev/null | grep -m1 " + shellQ("^"+pkg+"-[0-9]")
	case "brew":
		return "brew list --versions " + q + " 2>/dev/null | grep -m1 ."
	case "opkg":
		return "opkg status " + q + " 2>/dev/null | grep -m1 '^Version:'"
	case "eopkg":
		return "eopkg info -s " + q + " 2>/dev/null | grep -m1 ."
	case "emerge":
		return "ls -d /var/db/pkg/*/\"" + pkg + "\"-* 2>/dev/null"
	case "slackpkg":
		return "ls /var/log/packages/\"" + pkg + "\"-* 2>/dev/null"
	case "swupd":
		return "swupd bundle-list 2>/dev/null | grep -qw " + q
	case "nix-env":
		return "nix-env -q " + q + " 2>/dev/null | grep -m1 ."
	case "guix":
		return "guix package -I " + q + " 2>/dev/null | grep -m1 ."
	}
	return ""
}
