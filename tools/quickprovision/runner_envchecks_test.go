package main

// runner_envchecks_test.go — the per-family check plan must be
// self-consistent: probe markers round-trip, desktop gating follows
// the edition vocabulary, and every family in pkgCheckCmds produces
// exactly one pkg + one repos probe in the plan.

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"

	"github.com/alesanfe/quickemu/tools/qelib"
)

func TestNativeBtrfsPrivilegedProbe(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"stat":  "echo btrfs",
		"btrfs": "exit 1",
		"sudo":  "[ \"$*\" = '-n btrfs filesystem show /' ] || exit 1; echo 'uuid: test'",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range universalChecks {
		if c.id != "fs-native" {
			continue
		}
		cmd := exec.Command("sh", "-c", c.sh)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("privileged btrfs probe: %v: %s", err, out)
		}
		return
	}
	t.Fatal("missing fs-native probe")
}

func TestFstabUUIDSwapfile(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fstab-uuid is a linux-guest probe")
	}
	for _, tc := range []struct {
		name, entry string
		pass        bool
	}{
		{"swapfile", "/swapfile none swap sw 0 0", true},
		{"uuid", "UUID=abc / ext4 defaults 0 1", true},
		{"raw-root", "/dev/vda2 / ext4 defaults 0 1", false},
		{"raw-swap", "/dev/vda3 none swap sw 0 0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "fstab")
			if err := os.WriteFile(path, []byte(tc.entry+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, c := range universalChecks {
				if c.id != "fstab-uuid" {
					continue
				}
				err := exec.Command("sh", "-c", strings.ReplaceAll(c.sh, "/etc/fstab", path)).Run()
				if (err == nil) != tc.pass {
					t.Fatalf("pass=%v, error=%v", tc.pass, err)
				}
				return
			}
			t.Fatal("missing fstab-uuid probe")
		})
	}
}

func TestEnvironmentChannelIntegrity(t *testing.T) {
	for _, channel := range []string{"ssh", "qga"} {
		for _, complete := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/complete=%t", channel, complete), func(t *testing.T) {
				r := &runCtx{p: &Profile{}}
				r.p.System.OS = "debian"
				plan, _ := r.envPlanFor()
				var out strings.Builder
				for i, c := range plan {
					if complete || i == 0 {
						fmt.Fprintf(&out, "@@PROBE:%s:RC=0\n", c.id)
					}
				}
				ev := map[string]any{}
				if channel == "ssh" {
					// Chunk-aware stub: emit markers only for the
					// probe ids this session's script carries — a
					// real guest never answers chunks it didn't run.
					// The unix battery pipes the script over stdin
					// (dropbear-era exec-request ceilings), so the
					// script bytes arrive in the stdin payload, not
					// the exec command.
					srv := startSSHServerIO(t, func(cmd string, stdin []byte) (string, int) {
						script := cmd + "\n" + string(stdin)
						var b strings.Builder
						for _, ln := range strings.Split(out.String(), "\n") {
							body, ok := strings.CutPrefix(ln, "@@PROBE:")
							if !ok {
								continue
							}
							if id := strings.SplitN(body, ":", 2)[0]; strings.Contains(script, "probe "+id+" ") {
								b.WriteString(ln + "\n")
							}
						}
						return b.String(), 0
					}, "")
					k, err := genKeypair("")
					if err != nil {
						t.Fatal(err)
					}
					c, err := sshDial(srv.port(), "dev", k.signer)
					if err != nil {
						t.Fatal(err)
					}
					defer c.Close()
					r.envChecksEvidence(context.Background(), ev, nil, c)
				} else {
					a, b := net.Pipe()
					defer a.Close()
					defer b.Close()
					go func() {
						rd := bufio.NewReader(b)
						if _, err := rd.ReadString('\n'); err != nil {
							return
						}
						fmt.Fprintln(b, `{"return":{"pid":1}}`)
						if _, err := rd.ReadString('\n'); err != nil {
							return
						}
						fmt.Fprintf(b, "{\"return\":{\"exited\":true,\"exitcode\":0,\"out-data\":%q}}\n", base64.StdEncoding.EncodeToString([]byte(out.String())))
					}()
					ev["guestAgent"] = true
					r.envChecksEvidence(context.Background(), ev, &qga{conn: a, rd: bufio.NewReader(a)}, nil)
				}
				s := ev["envChecks"].(map[string]any)
				if s["complete"] != complete || (s["status"] == "passed") != complete {
					t.Fatalf("channel integrity lost: %+v", s)
				}
			})
		}
	}
}

func TestTemporalEvidenceUnavailable(t *testing.T) {
	r := &runCtx{p: &Profile{}}
	r.p.System.OS = "debian"
	r.p.Provision.SoakMinutes = 1
	ev := map[string]any{"envChecks": map[string]any{"status": "passed", "fail": 0}}
	r.soakEvidence(context.Background(), ev, nil)
	if ev["soak"].(map[string]any)["complete"] != false || ev["envChecks"].(map[string]any)["status"] != "incomplete" {
		t.Fatalf("unavailable soak became success: %+v", ev)
	}
	r.p.Provision.BootTrials = 2
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.bootTrialsEvidence(ctx, ev)
	if ev["bootTrials"].(map[string]any)["complete"] != false {
		t.Fatal("cancelled trials became success")
	}
}

func TestFrameRejectsTruncatedOrOversizedInput(t *testing.T) {
	for _, b := range [][]byte{
		[]byte("P6\n99999999 99999999\n255\nabc"),
		[]byte("P6\n64 48\n255\nabc"),
		[]byte("P6\n-1 2\n255\nabc"),
	} {
		if st := frameStats(b); st.w != 0 {
			t.Fatalf("invalid frame accepted: %+v", st)
		}
	}
}

func TestEnvironmentProbeShellSyntax(t *testing.T) {
	for _, name := range []string{"sh", "dash"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		seen := map[string]bool{}
		for osName := range osFamily {
			if guestPlatform(osName) != "linux" {
				continue
			}
			r := &runCtx{p: &Profile{}}
			r.p.System.OS = osName
			checks, _ := r.envPlanFor()
			for _, c := range checks {
				if seen[c.sh] {
					continue
				}
				seen[c.sh] = true
				if out, err := exec.Command(path, "-n", "-c", c.sh).CombinedOutput(); err != nil {
					t.Fatalf("%s/%s/%s: %v: %.200s", name, osName, c.id, err, out)
				}
			}
		}
	}
}

func TestEnvironmentScriptOutputBoundaries(t *testing.T) {
	plan := []envCheck{{"first", "printf no-newline"}, {"second", "exit 77"}, {"third", "false"}}
	b, err := exec.Command("sh", "-c", envScript(plan)).Output()
	if err != nil {
		t.Fatal(err)
	}
	rows := parseProbeOut(string(b))
	summary := map[string]any{}
	probeIntegrity(summary, plan, rows)
	if summary["complete"] != true || rows[0].RC != 0 || rows[1].RC != 77 || rows[2].RC != 1 {
		t.Fatalf("lost output boundaries: rows=%+v integrity=%+v", rows, summary)
	}
}

// pgrep -f probes must measure the guest, not themselves: the
// battery's own carrier processes embed the probe text in their
// /proc cmdline, so a naive transport self-matches and every
// process probe is vacuously green (void-xfce run 20270102-104922:
// session-user rc=0 while the framebuffer showed the greeter).
// Executed the way production ssh rides it — the script on stdin,
// no argv carrier — a probe for a process that does not exist
// MUST come back rc=1.
func TestEnvironmentScriptPgrepHonesty(t *testing.T) {
	if _, err := exec.LookPath("pgrep"); err != nil {
		t.Skip("pgrep unavailable")
	}
	plan := []envCheck{
		{"no-such-proc", `pgrep -f "qzz-nonexistent-proc-9f3a" >/dev/null 2>&1`},
		{"real-proc", `pgrep -f "` + pgrepSelfSafe("sh|bash") + `" >/dev/null 2>&1`},
	}
	cmd := exec.Command("sh")
	cmd.Stdin = strings.NewReader(envScript(plan))
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	rows := parseProbeOut(string(b))
	if len(rows) != 2 {
		t.Fatalf("missing rows: %q", b)
	}
	if rows[0].RC != 1 {
		t.Fatalf("nonexistent process must probe rc=1 (vacuous-green regression), got rc=%d out=%q",
			rows[0].RC, rows[0].Out)
	}
	if rows[1].RC != 0 {
		t.Fatalf("the battery shell itself must match the real-proc control, got rc=%d", rows[1].RC)
	}
}

func TestEnvironmentCommandDialect(t *testing.T) {
	checks := []envCheck{{"skip", "exit /b 77"}}
	win := environmentCommand(checks, "windows")
	parts := strings.Split(win, "-EncodedCommand ")
	if len(parts) != 2 {
		t.Fatalf("Windows command is not encoded PowerShell")
	}
	b, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil || len(b)%2 != 0 {
		t.Fatalf("encoded command: %v", err)
	}
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(b[i*2:])
	}
	script := string(utf16.Decode(units))
	if !strings.Contains(script, "$rc = $LASTEXITCODE") || !strings.Contains(script, "exit /b 77") {
		t.Fatalf("Windows script discards exit status: %s", script)
	}
	if got := environmentCommand(checks, "apt"); got != envScript(checks) {
		t.Fatal("POSIX dialect changed")
	}
}

func TestEnvironmentPlanDoesNotEmbedPassword(t *testing.T) {
	p := &Profile{}
	p.System.OS = "debian"
	p.Identity.Username = "qe"
	p.Identity.Password = "test-only-sentinel-should-not-appear"
	r := &runCtx{p: p}
	plan, _ := r.envPlanFor()
	for _, c := range plan {
		if strings.Contains(c.sh, p.Identity.Password) {
			t.Fatalf("probe %s embeds a password in an echoable command", c.id)
		}
	}
}

func TestProbeTerminalFraming(t *testing.T) {
	raw := "\x1b[?2004l\r\x1b]3008;start=command\x1b\\@@PROBE:net:RC=0\r\n" +
		"\x1b[32m@@OUT:net:ok\x1b[0m\r\n" +
		"\x1b]0;title\a@@PROBE:disk:RC=77\r\n" +
		"echo '@@PROBE:echo:RC=0'\n"
	got := parseProbeOut(raw)
	if len(got) != 2 || got[0].ID != "net" || got[0].Out != "ok" || got[1].RC != 77 {
		t.Fatalf("terminal framing lost or forged results: %+v", got)
	}
}

func TestProbeIntegrity(t *testing.T) {
	plan := []envCheck{{"a", "true"}, {"b", "true"}}
	for _, tc := range []struct {
		name     string
		rows     []envResult
		complete bool
	}{
		{"complete", []envResult{{ID: "a"}, {ID: "b", RC: 77}}, true},
		{"empty", nil, false},
		{"missing", []envResult{{ID: "a"}}, false},
		{"duplicate", []envResult{{ID: "a"}, {ID: "a"}, {ID: "b"}}, false},
		{"unexpected", []envResult{{ID: "a"}, {ID: "b"}, {ID: "c"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := map[string]any{}
			probeIntegrity(s, plan, tc.rows)
			if s["complete"] != tc.complete {
				t.Fatalf("integrity: %+v", s)
			}
		})
	}
}

func TestParseProbeOut(t *testing.T) {
	raw := "@@PROBE:net-route:RC=0\n" +
		"@@OUT:net-route:default via 10.0.2.2\n" +
		"@@PROBE:pkg-apt:RC=1\n" +
		"@@OUT:pkg-apt:E: broken packages\n" +
		"@@OUT:pkg-apt:second line\n" +
		"@@PROBE:svc-openrc:RC=77\n" +
		"noise line that must be ignored\n"
	res := parseProbeOut(raw)
	if len(res) != 3 {
		t.Fatalf("expected 3 results, got %d", len(res))
	}
	if res[0].ID != "net-route" || res[0].RC != 0 {
		t.Fatalf("first probe = %+v", res[0])
	}
	if res[1].RC != 1 || !strings.Contains(res[1].Out, "broken") ||
		!strings.Contains(res[1].Out, "second line") {
		t.Fatalf("pkg-apt result = %+v", res[1])
	}
	if res[2].RC != 77 {
		t.Fatalf("svc-openrc should parse skip rc, got %+v", res[2])
	}
}

func TestEnvScriptMarkers(t *testing.T) {
	checks := []envCheck{{"a", `echo hi`}, {"b", `ls "it's"`}}
	s := envScript(checks)
	if !strings.Contains(s, "probe a 'echo hi'") {
		t.Fatalf("script missing probe row: %s", s)
	}
	// The probe body must ride the eval transport — a bare
	// `sh -c '<script>'` embedding would put the pattern text in
	// the carrier's /proc cmdline and self-match every pgrep -f.
	if strings.Contains(s, "probe a sh -c") {
		t.Fatalf("probe regressed to the self-matching carrier: %s", s)
	}
	if !strings.Contains(s, `eval "$QPEV_SCRIPT"`) {
		t.Fatalf("probe lost the eval transport: %s", s)
	}
	// The embedded single quote must be splice-escaped ('\''), not
	// left bare to break the wrapping quote.
	if !strings.Contains(s, `it'\''s`) {
		t.Fatalf("quote escaping broken: %s", s)
	}
}

func TestDesktopExpected(t *testing.T) {
	cases := []struct {
		os, edition string
		want        bool
	}{
		{"fedora", "workstation", true},
		{"fedora", "server", false},
		{"debian", "kde", true},
		{"debian", "netinst", false},
		{"linuxmint", "", true},
		{"linuxmint", "cinnamon", true},
		{"ubuntu-server", "", false},
		{"windows", "", true},
		{"alpine", "", false},
		{"manjaro", "minimal", false},
		{"manjaro", "kde", true},
		{"postmarketos", "phosh", true},
		{"debian", "server-console", false},
	}
	for _, c := range cases {
		if got := desktopExpected(c.os, c.edition); got != c.want {
			t.Errorf("desktopExpected(%q,%q) = %v, want %v",
				c.os, c.edition, got, c.want)
		}
	}
}

func TestPmTryScriptFamilyOrder(t *testing.T) {
	s := pmTryScript("debian", "sshd")
	if !strings.Contains(s, `for try in "sed -i -e '/cdrom:/d'`) ||
		!strings.Contains(s, "apt-get") || !strings.Contains(s, "update") {
		t.Fatalf("debian should try apt first:\n%s", s)
	}
	s = pmTryScript("void", "sshd")
	if !strings.Contains(s, `for try in "xbps-install`) {
		t.Fatalf("void should try xbps first:\n%s", s)
	}
	s = pmTryScript("mageia", "sshd")
	if !strings.Contains(s, `for try in "urpmi`) {
		t.Fatalf("mageia should try urpmi first:\n%s", s)
	}
	// Unknown OS keeps canonical order (apt first) and still emits
	// the full fallback list.
	s = pmTryScript("nonexistent-os", "qga")
	if !strings.Contains(s, `for try in "sed -i -e '/cdrom:/d'`) ||
		!strings.Contains(s, "tdnf install") {
		t.Fatalf("fallback order broken:\n%s", s)
	}
	if got := pmTryScript("debian", "nonsense-purpose"); got != "" {
		t.Fatalf("unknown purpose should be empty, got %s", got)
	}
}

func TestPkgUpdateCoverage(t *testing.T) {
	// The headline families must exercise the real update path.
	for _, fam := range []string{"apt", "dnf", "zypper", "pacman",
		"apk", "xbps", "eopkg", "bsdpkg", "openbsd", "urpmi", "slack",
		"opkg", "ips", "ostree", "snap"} {
		if _, ok := pkgUpdateCmds[fam]; !ok {
			t.Fatalf("family %q missing pm-refresh/pm-updates", fam)
		}
	}
	// And every family with update cmds also has coherence cmds.
	for fam := range pkgUpdateCmds {
		if _, ok := pkgCheckCmds[fam]; !ok {
			t.Fatalf("family %q has updates but no pkg check", fam)
		}
	}
}

// The internet battery (openQA `network` equivalent) must reach
// EVERY family — not just the headline distros. A missing net-*
// probe in a family's plan would silently leave that OS's "la red
// funciona" unverified.
func TestEnvNetBatteryAllFamilies(t *testing.T) {
	posixNet := []string{"net-link-up", "net-ipaddr", "net-route",
		"net-dns", "net-resolv", "net-gateway", "net-client", "net-https"}
	for osName, fam := range osFamily {
		r := &runCtx{p: &Profile{}}
		r.p.System.OS = osName
		checks, _ := r.envPlanFor()
		ids := map[string]bool{}
		for _, c := range checks {
			ids[c.id] = true
		}
		switch fam {
		case "windows":
			for _, id := range []string{"win-net", "win-gateway",
				"win-dns", "win-resolv", "win-dhcp", "win-https"} {
				if !ids[id] {
					t.Fatalf("%s (windows family) missing %s", osName, id)
				}
			}
		case "macos":
			for _, id := range []string{"mac-net", "mac-gateway",
				"mac-dns", "mac-https"} {
				if !ids[id] {
					t.Fatalf("%s (macos family) missing %s", osName, id)
				}
			}
		default:
			for _, id := range posixNet {
				if !ids[id] {
					t.Fatalf("%s (family %q) missing %s", osName, fam, id)
				}
			}
		}
	}
}

// Opt-in layers: declared purposes contribute svc-<purpose>
// liveness probes and provision.benchmark gates the perf battery —
// both must stay out of the default plan so parity holds.
func TestEnvPurposeBench(t *testing.T) {
	plan := func(p *Profile) map[string]bool {
		r := &runCtx{p: p}
		r.p.System.OS = "debian"
		checks, _ := r.envPlanFor()
		ids := map[string]bool{}
		for _, c := range checks {
			ids[c.id] = true
		}
		return ids
	}
	if plain := plan(&Profile{}); plain["bench-cpu"] {
		t.Fatal("benchmark probes leaked into the default plan")
	}
	var svcPurpose string
	for name, pu := range purposes {
		if len(pu.services) > 0 {
			svcPurpose = name
			break
		}
	}
	if svcPurpose == "" {
		t.Skip("catalogue has no service-bearing purpose")
	}
	p := &Profile{}
	p.Provision.Purposes = []string{svcPurpose}
	p.Provision.Benchmark = true
	got := plan(p)
	if !got["svc-"+svcPurpose] {
		t.Fatalf("purpose %q produced no svc- probe", svcPurpose)
	}
	// Functional probes: a purpose with a probe table entry must
	// land its port/protocol checks too, not just the svc stub.
	p2 := &Profile{}
	p2.Provision.Purposes = []string{"web-server"}
	got2 := plan(p2)
	for _, id := range []string{"web-server-port", "web-server-http",
		"svc-web-server"} {
		if !got2[id] {
			t.Fatalf("web-server purpose missing %s", id)
		}
	}
	for _, id := range []string{"bench-cpu", "bench-mem", "bench-disk", "bench-net"} {
		if !got[id] {
			t.Fatalf("benchmark plan missing %s", id)
		}
	}
}

// Parity contract: two OSes in the same (family, desktop-shape)
// group must plan the IDENTICAL check-id set — a probe that exists
// for debian but not for another apt OS would validate the first
// deeper than the second, which is exactly the asymmetry the user
// requirement forbids. "Same level" is literal here.
func TestEnvPlanParity(t *testing.T) {
	checkIDs := func(osName, edition string) map[string]bool {
		r := &runCtx{p: &Profile{}}
		r.p.System.OS = osName
		r.p.System.Edition = edition
		r.p.Identity.Username = "qe"
		checks, _ := r.envPlanFor()
		ids := map[string]bool{}
		for _, c := range checks {
			if ids[c.id] {
				t.Fatalf("%s/%s: duplicate check id %q", osName, edition, c.id)
			}
			ids[c.id] = true
		}
		return ids
	}
	same := func(a, b map[string]bool) bool {
		if len(a) != len(b) {
			return false
		}
		for k := range a {
			if !b[k] {
				return false
			}
		}
		return true
	}
	// Group the matrix OSes by (family, desktopness at edition "")
	// and require identical id sets inside each group.
	groups := map[string][]string{}
	for osName, fam := range osFamily {
		key := fam + "|" + fmt.Sprint(desktopExpected(osName, ""))
		groups[key] = append(groups[key], osName)
	}
	for g, oses := range groups {
		want := checkIDs(oses[0], "")
		for _, osName := range oses[1:] {
			if got := checkIDs(osName, ""); !same(want, got) {
				t.Fatalf("parity break in group %s: %s plan ≠ %s plan", g, osName, oses[0])
			}
		}
	}
	// A desktop edition must add the SAME desktop block to every
	// POSIX family — depth equalized across families too.
	var famSeen = map[string]string{}
	for osName, fam := range osFamily {
		// Non-POSIX dialects can't carry the POSIX desktop block —
		// routeros is an appliance CLI like windows/macos are their
		// own dialects; a dm-running probe could never execute there.
		if fam == "windows" || fam == "macos" || fam == "routeros" {
			continue
		}
		if _, ok := famSeen[fam]; ok {
			continue
		}
		famSeen[fam] = osName
	}
	// Inverse parity: the routeros dialect must NOT carry POSIX
	// desktop probes — they'd be permanent rc=1 on an appliance CLI.
	for osName, fam := range osFamily {
		if fam != "routeros" {
			continue
		}
		for _, id := range []string{"dm-running", "session-up", "de-proc",
			"dri-device", "graphical-target", "audio", "vdagent"} {
			if checkIDs(osName, "kde")[id] {
				t.Fatalf("%s carries POSIX desktop check %s the appliance dialect can't run", osName, id)
			}
		}
	}
	var deskRef map[string]bool
	for fam, osName := range famSeen {
		ids := checkIDs(osName, "kde")
		for _, id := range []string{"dm-running", "session-up", "de-proc",
			"dri-device", "graphical-target", "audio", "vdagent"} {
			if !ids[id] {
				t.Fatalf("%s (%s) missing desktop check %s", osName, fam, id)
			}
		}
		if deskRef == nil {
			deskRef = ids
		}
	}
	// Mandatory POSIX core: universal + svc + a pkg verdict slot in
	// EVERY non-win/mac family — the shared validation level.
	var posixCore []string
	for _, c := range universalChecks {
		posixCore = append(posixCore, c.id)
	}
	for _, c := range svcChecks {
		posixCore = append(posixCore, c.id)
	}
	posixCore = append(posixCore, "user-exists", "user-admin")
	for fam, osName := range famSeen {
		ids := checkIDs(osName, "")
		core := posixCore
		if fam == "opkg" {
			// Root-only appliance (OpenWrt): no POSIX user database
			// exists for the identity account — the user battery is
			// honestly absent, not a guaranteed fail.
			core = posixCore[:len(posixCore)-2]
			for _, id := range []string{"user-exists", "user-admin",
				"home-dir", "user-shell"} {
				if ids[id] {
					t.Fatalf("%s (opkg) carries user check %s a root-only guest can't satisfy", osName, id)
				}
			}
		}
		for _, id := range core {
			if !ids[id] {
				t.Fatalf("%s (%s) missing core check %s", osName, fam, id)
			}
		}
		hasPkg := false
		for id := range ids {
			if id == "pkg-"+fam || id == "pkg-none" {
				hasPkg = true
			}
		}
		if !hasPkg {
			t.Fatalf("%s (%s) has no pkg verdict slot", osName, fam)
		}
	}
}

// Serial channel end-to-end (offline): a net.Pipe plays the guest —
// getty login → password → shell, then per-check PROBE/OUT/DONE
// markers written to serial.log exactly like a real console. The
// runner must log in, run every check and return a chunk that
// parses to the emitted verdicts.
func TestSerialEnvExec(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "")
	r.p.Identity.Username = "qe"
	r.p.Identity.Password = "pw"
	checks := []envCheck{
		{"net-dns", "true"}, {"pm-refresh", "true"}, {"swap", "true"},
	}
	rawAppend := func(s string) {
		f, err := os.OpenFile(filepath.Join(r.artDir, "serial.log"),
			os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatalf("serial append: %v", err)
		}
		f.WriteString(s)
		f.Close()
	}
	errCh := make(chan error, 1)
	var chunk string
	go func() {
		var err error
		chunk, err = r.serialEnvExec(ctx, checks, 1)
		errCh <- err
	}()
	// getty: the nudge arrives, the console shows login: (no newline
	// — a live getty prompt sits at end-of-buffer).
	_ = readSerial(t, c2) // "\r\n"
	rawAppend("debian login: ")
	if got := readSerial(t, c2); got != "qe\n" {
		t.Fatalf("login reply %q want qe\\n", got)
	}
	rawAppend("Password: ")
	if got := readSerial(t, c2); got != "pw\n" {
		t.Fatalf("password reply %q want pw\\n", got)
	}
	rawAppend("\nroot@debian:~# ")
	// Shell sentinel — the spliced marker must come back as 42.
	if got := readSerial(t, c2); got != "echo '@@SER_'42\n" {
		t.Fatalf("sentinel %q", got)
	}
	rawAppend("@@SER_42\n")
	idRe := regexp.MustCompile(`@@PROBE:([a-z0-9-]+):RC=`)
	for range checks {
		line := readSerial(t, c2)
		m := idRe.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("check line lacks probe marker: %q", line)
		}
		id := m[1]
		// The echoed command must NOT satisfy the DONE wait — the
		// guest emits the computed digit form only.
		rawAppend("@@PROBE:" + id + ":RC=0\n@@OUT:" + id + ":|ok\n" +
			"@@DONE:" + id + ":42\n")
	}
	// Identity readout, then the trailing rm.
	if line := readSerial(t, c2); !strings.Contains(line, `@@OS""REL`) {
		t.Fatalf("identity cmd %q lacks spliced @@OSREL", line)
	}
	rawAppend("@@OSREL\nID=debian\n@@HEALTH\nunits_failed=0\n" +
		"system_state=running\nmem_avail_mb=512\n@@WHO\nqe\n@@DONEID:42\n")
	_ = readSerial(t, c2) // rm -f
	if err := <-errCh; err != nil {
		t.Fatalf("serialEnvExec: %v", err)
	}
	res := parseProbeOut(chunk)
	if len(res) != len(checks) {
		t.Fatalf("parsed %d probes want %d", len(res), len(checks))
	}
	for _, e := range res {
		if e.RC != 0 {
			t.Fatalf("%s rc=%d want 0", e.ID, e.RC)
		}
	}
	if osID, u, health := serialIdentity(chunk); osID != "debian" || u != "qe" {
		t.Fatalf("serialIdentity %q/%q want debian/qe", osID, u)
	} else if len(health) == 0 {
		t.Fatal("serialIdentity: empty health map")
	}
}

// The prompt-ready path: a live shell (autologin/live media) skips
// the credential exchange entirely.
func TestSerialEnvExecReadyShell(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "boot messages")
	rawAppend := func(s string) {
		f, err := os.OpenFile(filepath.Join(r.artDir, "serial.log"),
			os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatalf("serial append: %v", err)
		}
		f.WriteString(s)
		f.Close()
	}
	checks := []envCheck{{"net-dns", "true"}}
	errCh := make(chan error, 1)
	go func() {
		_, err := r.serialEnvExec(ctx, checks, 1)
		errCh <- err
	}()
	_ = readSerial(t, c2)
	// A live prompt sits at end-of-buffer with no trailing newline —
	// raw-append mirrors the real console (appendSerial's "\n" would
	// make the anchored prompt regex unmatchable by design).
	rawAppend("root@live:~# ")
	_ = readSerial(t, c2) // sentinel
	appendSerial(t, r, "@@SER_42")
	_ = readSerial(t, c2) // check cmd
	appendSerial(t, r, "@@PROBE:net-dns:RC=0\n@@DONE:net-dns:42")
	_ = readSerial(t, c2) // identity cmd
	appendSerial(t, r, "@@DONEID:42")
	_ = readSerial(t, c2) // rm
	if err := <-errCh; err != nil {
		t.Fatalf("serialEnvExec ready-shell: %v", err)
	}
}

// Matrix-coverage contract (§1–§19): every certification-matrix
// section that is generic across OSes maps to concrete check ids,
// and EVERY family/VM must carry the checks for its platform class.
// Dropping a category's last check from the plan breaks the build —
// "validated to the same level" is enforced per matrix section.
func TestEnvMatrixCoverage(t *testing.T) {
	checkIDs := func(osName string, cpus int, ram string, boot string) map[string]bool {
		r := &runCtx{p: &Profile{}}
		r.p.System.OS = osName
		r.p.Identity.Username = "qe"
		r.p.Machine.CPUs = cpus
		r.p.Machine.RAM = ram
		r.p.Machine.Boot = boot
		checks, _ := r.envPlanFor()
		ids := map[string]bool{}
		for _, c := range checks {
			ids[c.id] = true
		}
		return ids
	}
	// section → check ids, at least one of which must be in the plan.
	posixSections := map[string][]string{
		"cpu":    {"cpu-count", "cpu-arch", "cpu-hotplug", "cpu-cache", "cpu-freq", "cpu-topo", "cpu-cstate", "cpu-es"},
		"memory": {"mem-total", "swap", "mem-balloon", "zram", "thp", "mem-avail"},
		"disk": {"disk-detect", "disk-write", "fs-errors", "disk-discard", "disk-nvme",
			"fstab-uuid", "root-rw", "pseudo-fs", "dev-nodes", "shm", "lvm", "raid", "disk-hdparm",
			"disk-smart", "fstrim", "fs-free", "fs-inodes", "boot-space", "tmp-w", "zfs-pools",
			"fstab-verify", "crypttab"},
		"usb": {"usb-ctrl"},
		"rng": {"hwrng", "entropy"},
		"network": {"net-link-up", "net-ipaddr", "net-route", "net-dns",
			"net-resolv", "net-gateway", "net-client", "net-https",
			"net-dns6", "net-arp", "net-inetdiag", "net-congestion",
			"net-stats", "net-speed", "net-v6ll", "net-selfname",
			"net-vio", "hosts-local", "conntrack", "tun", "ip-dup"},
		"time": {"clock-sync", "time-source", "time-ptp", "rtc"},
		"pkg":  {}, // family-slot — checked separately (pkg-<fam>|pkg-none)
		"services": {"svc-systemd", "svc-openrc", "svc-runit", "svc-s6",
			"svc-dinit", "svc-sysvinit", "svc-bsdrc", "svc-openbsd",
			"svc-smf", "svc-launchd", "dbus", "cgroups", "udev", "systemd-running", "procs"},
		"agents": {"virtio-bound", "ga-running", "mon-agent", "qga-channel"},
		"admin":  {"sshd-enabled", "svc-listening", "ssh-hostkeys", "sudoers-cfg", "getty"},
		"security": {"fw-active", "mac-active", "selinux-mode", "edr-agent",
			"mitigations", "seccomp", "ptrace-scope", "auditd",
			"lockdown", "ima", "apparmor", "aslr", "auth-perms", "legacy-svc",
			"pkg-audit", "fw-cfg-ok"},
		"logs": {"fs-errors", "oom-kills", "crashes", "logs-journal", "kdump",
			"kernel-taint", "lockups", "clocksource", "zombies", "core-pattern",
			"pm-history", "wtmp", "rsyslog-cfg"},
		"identity": {"user-exists", "user-admin", "home-dir", "user-shell", "machine-id",
			"env-basic", "users-extra", "locale-gen", "locale-warn", "hostname-fmt",
			"dbus-id", "home-owner"},
		"tpm":   {"tpm-dev", "tpm2-cap"},
		"power": {"power-freeze", "power-s3"},
		"bootcfg": {"boot-entries", "sb-state", "efi-vars", "acpi", "initrd", "cmdline-root",
			"grubby", "relabel", "initrd-match"},
		"media": {"cdrom", "floppy"},
		"cron":  {"cron", "timers"},
		"devices": {"kmods", "watchdog", "share-fs", "console-serial", "vdso", "drm-driver",
			"msr", "nested-virt", "container-rt", "net-cfg", "fw-cfg", "virtio-input",
			"vsock", "ivshmem", "dmi", "lshw"},
		"provision": {"cloud-init"},
		"crypto":    {"crypto-ssl", "fips-flag", "ca-certs", "gpg-keys", "nss-db"},
		"auth":      {"pam", "nss", "polkit", "nss-resolve", "sssd"},
		"kernel": {"sysctl-ok", "ulimits", "namespaces", "ipc", "iommu", "moddep",
			"kconfig", "irqbalance"},
		"hygiene": {"hist-clean"},
		"toolchain": {"ld-missing", "ldconfig", "iconv", "terminfo", "path-ok",
			"logrotate", "dkms", "pm-db", "snapd", "flatpak",
			"needs-restart", "pm-lock", "cfg-leftover", "python3", "tzdata",
			"snapper", "subscription"},
		"blocklayer": {"io-sched", "pci-enum", "thermal", "fs-native", "input-dev",
			"disk-vio", "irq", "load-sane", "inotify", "geom",
			"loop-dev", "fuse", "initrd-tool", "virt-what", "sensors", "tuned"},
	}
	winSections := map[string][]string{
		"cpu": {"win-cpu"}, "memory": {"win-mem", "win-swap"},
		"disk": {"win-diskfree", "win-fs-dirty"},
		"network": {"win-net", "win-route", "win-gateway", "win-dns",
			"win-resolv", "win-dhcp", "win-https", "win-v6"},
		"time": {"win-time", "win-tz"},
		"services": {"win-services", "win-qga", "win-wmi", "win-sched", "win-winrm",
			"win-smb"},
		"agents": {"win-virtio", "win-no-problem"},
		"security": {"win-defender", "win-defsig", "win-fw", "win-uac", "win-certs",
			"win-lsa", "win-crypt", "win-guest", "win-smbv1"},
		"updates":   {"win-wu", "win-bits"},
		"logs":      {"win-events", "win-wer"},
		"identity":  {"win-user", "win-admin"},
		"session":   {"win-session", "win-apps"},
		"tpm":       {"win-tpm"},
		"admin":     {"win-rdp", "win-sshd"},
		"lifecycle": {"win-pending-reboot", "win-vss", "win-restore"},
		"profile":   {"win-profile"},
		"bootcfg":   {"win-secureboot"},
		"media":     {"win-optical"},
		"arp":       {"win-arp"},
		"whea":      {"win-whea"},
		"power":     {"win-hibernate"},
		"audio":     {"win-audio"},
	}
	macSections := map[string][]string{
		"cpu": {"mac-cpu"}, "memory": {"mac-mem"}, "disk": {"mac-disk", "mac-diskinfo",
			"mac-boot"},
		"network":  {"mac-net", "mac-gateway", "mac-dns", "mac-https"},
		"time":     {"mac-ntp"},
		"services": {"mac-launchd", "mac-failed", "mac-dirsvc", "mac-ssh"},
		"updates":  {"mac-updates"},
		"security": {"mac-sip", "mac-gatekeeper", "mac-fw"},
		"identity": {"mac-keychain", "mac-hostname"},
		"audio":    {"mac-audio"},
	}
	for osName, fam := range osFamily {
		var sect map[string][]string
		switch fam {
		case "windows":
			sect = winSections
		case "macos":
			sect = macSections
		default:
			sect = posixSections
		}
		ids := checkIDs(osName, 2, "4G", "efi")
		for section, want := range sect {
			if section == "pkg" {
				continue
			}
			hit := false
			for _, id := range want {
				if ids[id] {
					hit = true
					break
				}
			}
			if !hit {
				t.Fatalf("%s (%s): matrix section %q uncovered (want any of %v)",
					osName, fam, section, want)
			}
		}
		// The pkg verdict slot exists in every POSIX family.
		if fam != "windows" && fam != "macos" &&
			!ids["pkg-"+fam] && !ids["pkg-none"] {
			t.Fatalf("%s (%s): no pkg verdict slot", osName, fam)
		}
		// boot=efi was requested — fw-efi must be in the POSIX plan.
		if fam != "windows" && fam != "macos" && !ids["fw-efi"] {
			t.Fatalf("%s (%s): boot=efi but no fw-efi check", osName, fam)
		}
	}
	// boot=secure adds fw-secure on top of fw-efi.
	if ids := checkIDs("debian", 2, "4G", "secure"); !ids["fw-secure"] {
		t.Fatal("boot=secure plan lacks fw-secure")
	}
	// boot="" keeps firmware informational-free — fw-efi is
	// expectation-driven, not universal.
	if ids := checkIDs("debian", 2, "4G", ""); ids["fw-efi"] || ids["fw-secure"] {
		t.Fatal("boot='' plan should not hard-require firmware checks")
	}
	// Profile-driven identity: hostname/locale/timezone land only
	// when the profile declares them.
	ids := checkIDs("debian", 2, "4G", "efi")
	if ids["hostname"] || ids["locale"] || ids["timezone"] {
		t.Fatal("identity checks must not appear without profile values")
	}
}

// pmInstallCmds coverage: every family with an entry must get the
// pm-install check planned (and only POSIX families carry the map).
func TestPmInstallCoverage(t *testing.T) {
	for fam := range pmInstallCmds {
		found := false
		for _, f := range osFamily {
			if f == fam {
				found = true
				break
			}
		}
		if !found && fam != "none" {
			t.Fatalf("pmInstallCmds has %q but no osFamily uses it", fam)
		}
	}
	// Every pmInstallCmds family also needs refresh+update — an
	// install check without a refreshed index is meaningless.
	for fam := range pmInstallCmds {
		if _, ok := pkgUpdateCmds[fam]; !ok {
			t.Fatalf("%s has pm-install but no pm-refresh/updates", fam)
		}
	}
}

// suspendResumeEvidence drives a real QMP stop/cont over a fake
// monitor socket: greeting → capabilities ack → cmd ack →
// query-status "running". Proves the lifecycle probe wires the
// right commands and reads the right fields.
func TestSuspendResumeEvidence(t *testing.T) {
	dir := t.TempDir()
	sock := qelib.SockPath(dir, "vm", qelib.SockQMP)
	os.MkdirAll(filepath.Dir(sock), 0o755)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	var cmds []string
	var mu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rd := bufio.NewReader(c)
				fmt.Fprintln(c, `{"QMP":{"version":{}}}`)
				for {
					line, err := rd.ReadString('\n')
					if err != nil {
						return
					}
					mu.Lock()
					cmds = append(cmds, line)
					mu.Unlock()
					if strings.Contains(line, "query-status") {
						fmt.Fprintln(c, `{"return":{"status":"running"}}`)
					} else {
						fmt.Fprintln(c, `{"return":{}}`)
					}
				}
			}(c)
		}
	}()
	var p Profile
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p}
	got := r.suspendResumeEvidence(nil)
	if got != "ok" {
		t.Fatalf("suspendResumeEvidence = %q want ok", got)
	}
	mu.Lock()
	joined := strings.Join(cmds, "")
	mu.Unlock()
	for _, want := range []string{`"stop"`, `"cont"`, `query-status`} {
		if !strings.Contains(joined, want) {
			t.Fatalf("qmp wire missing %s (got %q)", want, joined)
		}
	}
}

func TestRamMB(t *testing.T) {
	for in, want := range map[string]int{
		"4G": 4096, "4096M": 4096, "2048": 2048, "8g": 8192, "": 0, "x": 0,
	} {
		if got := ramMB(in); got != want {
			t.Fatalf("ramMB(%q) = %d want %d", in, got, want)
		}
	}
}

func TestEditionTokens(t *testing.T) {
	toks := editionTokens("KDE-Plasma/X86_64")
	want := []string{"kde", "plasma", "x86", "64"}
	if len(toks) != len(want) {
		t.Fatalf("tokens = %v", toks)
	}
	for i := range want {
		if toks[i] != want[i] {
			t.Fatalf("tokens = %v", toks)
		}
	}
}

// Declared passthrough hardware must turn into hard checks —
// declared-but-absent is a defect, never a capability skip.
func TestEnvDeviceChecks(t *testing.T) {
	r := &runCtx{p: &Profile{}}
	r.p.System.OS = "debian"
	r.p.Machine.Devices = []string{"usb", "gpu", "tpm", "sriov", "weird-thing"}
	checks, _ := r.envPlanFor()
	ids := map[string]bool{}
	for _, c := range checks {
		ids[c.id] = true
	}
	for _, id := range []string{"usb-pass", "gpu-pass", "tpm-pass", "sriov-pass"} {
		if !ids[id] {
			t.Fatalf("declared device produced no %s check", id)
		}
	}
	// Unknown kinds are ignored silently — a typo must not break
	// the plan, just produce no check.
	plain := &runCtx{p: &Profile{}}
	plain.p.System.OS = "debian"
	pchecks, _ := plain.envPlanFor()
	for _, c := range pchecks {
		if strings.HasSuffix(c.id, "-pass") {
			t.Fatalf("device check %s leaked into undeclared plan", c.id)
		}
	}
}

// soakMemKB reads the MemAvailable value out of the mem probe's
// OUT line — anything else is a miss (-1).
func TestSoakMemKB(t *testing.T) {
	out := "@@RC:load:0\n@@OUT:mem:1048576\n@@RC:mem:0\n@@OUT:x:y\n"
	if got := soakMemKB(out); got != 1048576 {
		t.Fatalf("soakMemKB = %v", got)
	}
	if got := soakMemKB("@@OUT:other:99\n"); got != -1 {
		t.Fatalf("miss should be -1, got %v", got)
	}
}

// Host-side framebuffer verdicts: a flat single-colour frame must
// fail screen-render, a pure-black textless frame fails
// screen-dark, and a frame with glyph rows + palette passes all.
func TestScreenStatsVerdicts(t *testing.T) {
	mkPPM := func(w, h int, px func(x, y int) (byte, byte, byte)) []byte {
		head := fmt.Sprintf("P6 %d %d 255\n", w, h)
		buf := append([]byte(head), make([]byte, w*h*3)...)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				r, g, b := px(x, y)
				i := len(head) + (y*w+x)*3
				buf[i], buf[i+1], buf[i+2] = r, g, b
			}
		}
		return buf
	}
	verd := func(b []byte) map[string]int {
		out := map[string]int{}
		frameStats(b).verdicts(out)
		return out
	}

	// Flat mid-grey — drawn colour but nothing on it.
	flat := mkPPM(64, 48, func(x, y int) (byte, byte, byte) { return 80, 80, 80 })
	if v := verd(flat); v["screen-render"] != 1 {
		t.Fatalf("flat frame should fail screen-render: %v", v)
	}
	// Pure black, no text — dead display after the wake jiggle.
	dark := mkPPM(64, 48, func(x, y int) (byte, byte, byte) { return 0, 0, 0 })
	if v := verd(dark); v["screen-dark"] != 1 {
		t.Fatalf("black frame should fail screen-dark: %v", v)
	}
	// Noisy palette — checkerboard of many colours = a real desktop.
	busy := mkPPM(64, 48, func(x, y int) (byte, byte, byte) {
		return byte(x * 37), byte(y * 53), byte((x + y) * 29)
	})
	v := verd(busy)
	for id, rc := range v {
		if rc != 0 {
			t.Fatalf("busy frame should pass all, %s=%d", id, rc)
		}
	}
	// Malformed input → screen-signal fails, nothing panics.
	if v := verd([]byte("not a ppm")); v["screen-signal"] != 1 {
		t.Fatalf("bad ppm should fail screen-signal: %v", v)
	}
}

// verifyChecksEvidence folds verify-results tallies into the same
// evidence map — workload verdict travels with environment truth.
func TestVerifyChecksEvidence(t *testing.T) {
	r := &runCtx{p: &Profile{}}
	ev := map[string]any{}
	r.verifyChecksEvidence(ev)
	if _, ok := ev["verifyChecks"]; ok {
		t.Fatal("empty verifyAll should not emit verifyChecks")
	}
	r.verifyAll = []verifyRuns{
		{Name: "a", Status: "passed"},
		{Name: "b", Status: "failed"},
		{Name: "c", Status: "timedOut"},
		{Name: "d", Status: "blocked"},
	}
	r.verifyChecksEvidence(ev)
	v, ok := ev["verifyChecks"].(map[string]any)
	if !ok {
		t.Fatalf("verifyChecks missing: %v", ev)
	}
	if v["pass"] != 1 || v["fail"] != 2 || v["total"] != 4 {
		t.Fatalf("verifyChecks tallies: %v", v)
	}
	failed, _ := v["failed"].([]string)
	if len(failed) != 2 || failed[0] != "b" || failed[1] != "c" {
		t.Fatalf("failed list: %v", failed)
	}
}

// envBumpFails/envFailNote merge host-side failures into the
// envChecks tally — counter plus named id — on whatever summary
// shape exists.
func TestEnvFailNote(t *testing.T) {
	r := &runCtx{p: &Profile{}}
	ev := map[string]any{"envChecks": map[string]any{"fail": 2}}
	r.envFailNote(ev, "screen-render")
	s := ev["envChecks"].(map[string]any)
	if s["fail"] != 3 {
		t.Fatalf("fail = %v", s["fail"])
	}
	got, _ := s["failures"].([]string)
	if len(got) != 1 || got[0] != "screen-render" {
		t.Fatalf("failures = %v", got)
	}
	envBumpFails(ev, 4)
	if s["fail"] != 7 {
		t.Fatalf("fail after bump = %v", s["fail"])
	}
	// Missing summary → no panic, no-op.
	r.envFailNote(map[string]any{}, "x")
}

// fakeHmpLive serves the ppm with one pixel byte mutated per
// screendump — the honest simulation of a live compositor, whose
// framebuffer NEVER sits byte-identical across seconds (cursor
// blink, clock, compositor noise). The input-probe verdict
// (screen-static) keys on exactly that byte difference; a fixture
// that returns the same bytes forever would false-positive it.
func fakeHmpLive(t *testing.T, ln net.Listener, ppm []byte) {
	t.Helper()
	go func() {
		dumps := 0
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				if _, err := c.Write([]byte("(qemu) ")); err != nil {
					return
				}
				sc := bufio.NewScanner(c)
				sc.Buffer(make([]byte, 64<<10), 1<<20)
				for sc.Scan() {
					f := strings.Fields(sc.Text())
					if len(f) >= 2 && f[0] == "screendump" {
						frame := append([]byte(nil), ppm...)
						// Mutate inside the pixel payload (past the
						// ASCII header) at a rotating offset — one
						// channel of one pixel per dump.
						hdr := 0
						for i, nl := 0, 0; i < len(frame) && nl < 3; i++ {
							if frame[i] == '\n' {
								nl++
								hdr = i + 1
							}
						}
						if hdr+20 < len(frame) {
							frame[hdr+20+dumps%50] ^= 0xff
						}
						dumps++
						_ = os.WriteFile(f[1], frame, 0o644)
					}
					if _, err := c.Write([]byte("(qemu) ")); err != nil {
						return
					}
				}
			}(c)
		}
	}()
}

// visualEvidence against a real (fake) HMP monitor on a unix
// socket: a noisy frame passes every verdict and lands the
// artifact; a flat frame fails screen-render into the envChecks
// tally; no monitor is "unavailable", never an invented defect.
func TestVisualEvidence(t *testing.T) {
	mkCtx := func(t *testing.T, ppm []byte) (*runCtx, string) {
		t.Helper()
		dir := t.TempDir()
		var p Profile
		p.Provision.VisualCheck = true
		if ppm != nil {
			if err := os.MkdirAll(filepath.Join(dir, qelib.SockSubdir), 0o755); err != nil {
				t.Fatal(err)
			}
			ln, err := net.Listen("unix",
				qelib.SockPath(dir, "vm", qelib.SockMonitor))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ln.Close() })
			fakeHmpLive(t, ln, ppm)
		}
		r := &runCtx{
			artDir: dir, vmDir: dir, vmName: "vm",
			e: newEmitter("r", "vm", dir, dir, true), p: &p,
		}
		return r, dir
	}
	evWith := func() map[string]any {
		return map[string]any{"envChecks": map[string]any{"fail": 0}}
	}
	visOf := func(ev map[string]any) map[string]any {
		v, ok := ev["visual"].(map[string]any)
		if !ok {
			t.Fatalf("visual block missing: %v", ev)
		}
		return v
	}

	// No monitor → unavailable recorded, NOT a failure.
	r, _ := mkCtx(t, nil)
	ev := evWith()
	r.visualEvidence(ev)
	v := visOf(ev)
	if v["unavailable"] == nil || v["captured"] == true {
		t.Fatalf("expected unavailable, got %v", v)
	}
	if ev["envChecks"].(map[string]any)["fail"] != 0 {
		t.Fatal("missing monitor must not fail")
	}
	if ev["envChecks"].(map[string]any)["status"] != "incomplete" {
		t.Fatal("requested visual validation without a monitor must not pass")
	}

	// Noisy frame → captured, all verdicts pass, artifact on disk.
	r, dir := mkCtx(t, noisePPM())
	ev = evWith()
	r.visualEvidence(ev)
	v = visOf(ev)
	if v["captured"] != true || v["artifact"] != "screen-final.ppm" {
		t.Fatalf("noisy frame: %v", v)
	}
	for id, rc := range v["checks"].(map[string]int) {
		if rc != 0 {
			t.Fatalf("noisy frame %s=%d", id, rc)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "screen-final.ppm")); err != nil {
		t.Fatal("screen-final.ppm not in artifacts")
	}
	if v["sensitive"] == nil {
		t.Fatal("sensitivity note missing")
	}

	// Flat frame → screen-render fails into the envChecks tally.
	r, _ = mkCtx(t, pickerPPM())
	ev = evWith()
	r.visualEvidence(ev)
	v = visOf(ev)
	if v["checks"].(map[string]int)["screen-render"] != 1 {
		t.Fatalf("flat frame should fail render: %v", v["checks"])
	}
	if ev["envChecks"].(map[string]any)["fail"] == 0 {
		t.Fatal("flat frame must bump envChecks.fail")
	}

	// Opt-out: no flag → no visual block at all.
	r = &runCtx{p: &Profile{}, artDir: t.TempDir()}
	ev = evWith()
	r.visualEvidence(ev)
	if _, ok := ev["visual"]; ok {
		t.Fatal("visual block emitted without opt-in")
	}
}

// Windows + macOS device probes land in their family plans — the
// passthrough contract is not POSIX-only.
func TestEnvDeviceChecksFamilies(t *testing.T) {
	ids := func(p *Profile) map[string]bool {
		r := &runCtx{p: p}
		out := map[string]bool{}
		for _, c := range deviceEnvChecksWin(r.p) {
			out["win:"+c.id] = true
		}
		for _, c := range deviceEnvChecksMac(r.p) {
			out["mac:"+c.id] = true
		}
		return out
	}
	p := &Profile{}
	p.Machine.Devices = []string{"usb", "gpu", "tpm", "sriov"}
	got := ids(p)
	for _, k := range []string{"win:usb-pass", "win:gpu-pass",
		"win:tpm-pass", "win:sriov-pass", "mac:usb-pass", "mac:gpu-pass"} {
		if !got[k] {
			t.Fatalf("missing %s", k)
		}
	}
	// TPM/SR-IOV have no macOS passthrough story — no probe at all.
	if got["mac:tpm-pass"] || got["mac:sriov-pass"] {
		t.Fatal("macOS must not emit tpm/sriov probes")
	}
}

// RouterOS checks must never leak POSIX or Windows syntax — the
// CHR guest speaks RouterOS CLI only, so a stray `grep`/`systemctl`
// or PowerShell probe would record a bogus failure in-guest. The
// matrix also pins the full id set so a dropped row is caught here,
// not in the coverage sweep.
func TestRouterOSCheckDialect(t *testing.T) {
	p := &Profile{}
	p.System.OS = "mikrotik-chr"
	p.Identity.Username = "qe"
	p.Machine.CPUs = 2
	p.Machine.RAM = "4G"
	r := &runCtx{p: p}
	checks, fam := r.envPlanFor()
	if fam != "routeros" {
		t.Fatalf("family = %q, want routeros", fam)
	}
	posixTells := []string{
		"grep", "awk", "sed ", "systemctl", "/etc/", "/proc/", "/sys/",
		"powershell", "Get-", "reg add", "sh -c", "bash", "nproc",
		"resolv.conf", "df -", "uname",
	}
	ids := map[string]bool{}
	for _, c := range checks {
		ids[c.id] = true
		for _, tell := range posixTells {
			if strings.Contains(c.sh, tell) {
				t.Fatalf("check %s leaks %q into RouterOS body: %s",
					c.id, tell, c.sh)
			}
		}
		// Every body must be RouterOS script syntax.
		if !strings.HasPrefix(c.sh, ":") {
			t.Fatalf("check %s body is not RouterOS script: %q", c.id, c.sh)
		}
	}
	// The full id set: net battery, matrix-section rows and the
	// declared skips. Removing a row must trip this test.
	want := []string{
		"net-link-up", "net-ipaddr", "net-route", "net-dns", "net-resolv",
		"net-gateway", "net-client", "net-https",
		"sshd-enabled", "pkg-routeros", "pm-refresh", "pm-install",
		"disk-write", "fs-free", "crashes", "fw-efi", "fw-active",
		"cron", "usb-ctrl", "dmi", "nss", "crypto-ssl", "load-sane",
		"hostname-fmt", "cpu-count", "cpu-arch", "mem-total", "clock-sync",
		"entropy", "procs", "qga-channel", "tpm-dev", "power-s3",
		"cdrom", "cloud-init", "sysctl-ok", "hist-clean", "path-ok", "acpi",
	}
	for _, id := range want {
		if !ids[id] {
			t.Fatalf("routeros plan missing %s", id)
		}
	}
}

// session-user is the greeter-vs-session discriminator: it must
// appear only when autologin intent meets a desktop expectation AND
// carry the identity user — a greeter-only box must never greenlight
// "desktop reached". Off for servers, off without autologin (a
// greeter is then the correct end state), off without a username.
func TestSessionUserCheckGating(t *testing.T) {
	has := func(p *Profile) bool {
		r := &runCtx{p: p}
		checks, _ := r.envPlanFor()
		for _, c := range checks {
			if c.id == "session-user" {
				if !strings.Contains(c.sh, `pgrep -u "dev"`) {
					t.Fatalf("session-user must probe the identity user: %s", c.sh)
				}
				return true
			}
		}
		return false
	}
	mk := func(os, edition string, autologin bool, user string) *Profile {
		p := &Profile{}
		p.System.OS = os
		p.System.Edition = edition
		p.Identity.Autologin = autologin
		p.Identity.Username = user
		return p
	}
	if !has(mk("ubuntu", "desktop", true, "dev")) {
		t.Fatal("autologin desktop with user must carry session-user")
	}
	if has(mk("ubuntu", "desktop", false, "dev")) {
		t.Fatal("no autologin — a greeter is the correct end state")
	}
	if has(mk("ubuntu", "server", true, "dev")) {
		t.Fatal("server edition carries no session proof")
	}
	if has(mk("ubuntu", "desktop", true, "")) {
		t.Fatal("no identity user — nothing to discriminate")
	}
	// de-proc must keep the shared pattern — the extraction into
	// deProcPattern must not have broken the battery row. The
	// carrier-proof spelling brackets the first letter, so the
	// literal text is [g]nome-shell.
	r := &runCtx{p: mk("ubuntu", "desktop", false, "dev")}
	found := false
	chks, _ := r.envPlanFor()
	for _, c := range chks {
		if c.id == "de-proc" {
			found = true
			if !strings.Contains(c.sh, "[g]nome-shell") {
				t.Fatalf("de-proc lost its carrier-proof pattern: %s", c.sh)
			}
		}
	}
	if !found {
		t.Fatal("desktop battery lost de-proc")
	}
}

// pgrepSelfSafe must rewrite alternations into the carrier-proof
// form without changing the accepted language: [x] matches exactly
// the literal x, so real target names still match while the probe's
// own `sh -c` cmdline — which embeds the script text verbatim —
// no longer does. Proven necessary on the void-xfce real-boot run
// 20270102-104922: session-user greenlit rc=0 while the framebuffer
// showed the lightdm greeter.
func TestPgrepSelfSafe(t *testing.T) {
	got := pgrepSelfSafe("xfce4-session|Xorg|dde-")
	want := "[x]fce4-session|[X]org|[d]de-"
	if got != want {
		t.Fatalf("rewrite mismatch:\n got %q\nwant %q", got, want)
	}
	// Language preservation: the rewritten regex must still match
	// the bare process names it targets.
	for _, target := range []string{"xfce4-session", "Xorg", "dde-lock"} {
		re := regexp.MustCompile(pgrepSelfSafe("xfce4-session|Xorg|dde-"))
		if !re.MatchString(target) {
			t.Fatalf("safe pattern no longer matches target %q", target)
		}
	}
	// Carrier rejection: the literal text of a probe wrapper —
	// `sh -c 'pgrep -u "dev" -f "<pattern>" ...'` — must NOT match,
	// or pgrep -f self-matches and the probe is vacuously green.
	re := regexp.MustCompile(pgrepSelfSafe(deProcPattern))
	carrier := `sh -c 'pgrep -u "dev" -f "` + deProcPatternSafe + `" >/dev/null 2>&1'`
	if re.MatchString(carrier) {
		t.Fatal("carrier text still self-matches the safe pattern")
	}
	// And the unsafeguarded form WOULD have matched it — the bug
	// this guards against, asserted so a future simplification
	// cannot silently reintroduce it.
	unsafe := regexp.MustCompile(deProcPattern)
	if !unsafe.MatchString(`sh -c 'pgrep -f "xfce4-session"'`) {
		t.Fatal("test premise broken: bare pattern must self-match carrier text")
	}
	// Empty and non-alphanumeric alternatives survive untouched.
	if got := pgrepSelfSafe("|weston"); got != "|[w]eston" {
		t.Fatalf("empty alternative mangled: %q", got)
	}
}
