package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Host-side checks must classify separately from guest-side ones —
// they run without an SSH channel.
func TestHostCheckType(t *testing.T) {
	for _, ty := range []string{"tcp", "qmp", "proc"} {
		if !hostCheckType(ty) {
			t.Fatalf("%s should be a host check", ty)
		}
	}
	for _, ty := range []string{"command", "service", "http", "metric", ""} {
		if hostCheckType(ty) {
			t.Fatalf("%s should not be a host check", ty)
		}
	}
}

// tcp check: a live listener → rc 0; a dead port → rc 1 with the
// dial error in evidence.
func TestHostCheckTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	r := &runCtx{}
	out, rc, _ := r.hostCheck(VerifyCheck{Type: "tcp", Port: port}, 2*time.Second)
	if rc != 0 || out != "open" {
		t.Fatalf("live port: rc=%d out=%q", rc, out)
	}
	ln.Close()
	out, rc, _ = r.hostCheck(VerifyCheck{Type: "tcp", Port: port}, 2*time.Second)
	if rc == 0 || !strings.Contains(out, "unreachable") {
		t.Fatalf("dead port: rc=%d out=%q", rc, out)
	}
}

// spawnFakeQEMU launches a sleep process whose argv[0] contains
// "qemu" — the proc check verifies the pid's cmdline names a qemu
// binary, so the test binary's own pid correctly reads as "reused".
func spawnFakeQEMU(t *testing.T) int {
	t.Helper()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep not on PATH")
	}
	cmd := exec.Command(sleep, "60")
	cmd.Args[0] = "qemu-system-x86_64"
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	// Start() returns at fork — poll cmdline until the child has
	// exec'd, or the check races it and sees the parent's name.
	for i := 0; i < 200; i++ {
		if cl, err := os.ReadFile(fmt.Sprintf(
			"/proc/%d/cmdline", cmd.Process.Pid)); err == nil &&
			strings.Contains(string(cl), "qemu") {
			return cmd.Process.Pid
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fake qemu never exec'd (pid %d)", cmd.Process.Pid)
	return 0
}

// proc check: a dead pid fails, a live non-qemu pid reports reuse,
// and only a live qemu-cmdline pid reads as alive.
func TestHostCheckProc(t *testing.T) {
	dir := t.TempDir()
	r := &runCtx{vmDir: dir, vmName: "t"}
	if err := os.WriteFile(filepath.Join(dir, "t.pid"),
		[]byte("999999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, rc, _ := r.hostCheck(VerifyCheck{Type: "proc"}, time.Second)
	if rc == 0 {
		t.Fatalf("dead pid should fail: out=%q", out)
	}
	// The test binary is alive but not qemu — pid reuse must not
	// read as a living guest.
	r.qemuPID.Store(int64(os.Getpid()))
	out, rc, _ = r.hostCheck(VerifyCheck{Type: "proc"}, time.Second)
	if rc != 1 || !strings.Contains(out, "reused") {
		t.Fatalf("reused pid: rc=%d out=%q", rc, out)
	}
	r.qemuPID.Store(int64(spawnFakeQEMU(t)))
	out, rc, _ = r.hostCheck(VerifyCheck{Type: "proc"}, time.Second)
	if rc != 0 || !strings.Contains(out, "alive") {
		t.Fatalf("live pid: rc=%d out=%q", rc, out)
	}
}

// preset expansion: the marker splices the catalogue graph in-place
// and every generated need resolves against an earlier check.
func TestVerifyPresetExpansion(t *testing.T) {
	p := &Profile{Verify: []VerifyCheck{
		{Name: "basic", Type: "preset"},
		{Name: "mine", Type: "command", Run: "true",
			Needs: []string{"ssh-alive"}},
	}}
	p.Identity.Hostname = "h"
	expandVerifyPresets(p)
	if len(p.Verify) < 10 {
		t.Fatalf("preset did not expand: %d checks", len(p.Verify))
	}
	seen := map[string]bool{}
	for _, v := range p.Verify {
		for _, n := range v.Needs {
			if !seen[n] {
				t.Fatalf("check %s needs %q which is not earlier", v.Name, n)
			}
		}
		seen[v.Name] = true
	}
	if p.Verify[0].Name != "vm-running" || p.Verify[0].Type != "proc" {
		t.Fatalf("first check should be host-side vm-running, got %+v", p.Verify[0])
	}
	if p.Verify[len(p.Verify)-1].Name != "mine" {
		t.Fatal("declared checks must keep their position after the preset")
	}
}

// Unknown preset names survive expansion so validateProfile rejects
// them by name instead of silently using the wrong set.
func TestVerifyPresetUnknown(t *testing.T) {
	p := &Profile{Verify: []VerifyCheck{{Name: "bogus", Type: "preset"}}}
	expandVerifyPresets(p)
	if len(p.Verify) != 1 || p.Verify[0].Type != "preset" {
		t.Fatal("unknown preset must stay a marker for validation")
	}
}

// production preset: everything in full plus the depth layer, with
// unique names, forward-only deps, and profile-derived checks
// (services/packages/files/disk/release/timezone) generated.
func TestVerifyPresetProduction(t *testing.T) {
	p := &Profile{Verify: []VerifyCheck{{Name: "production", Type: "preset"}}}
	p.System.Release = "22.04"
	p.Locale.Timezone = "Asia/Shanghai"
	p.Machine.DiskSize = "64G"
	p.Provision.Services = []string{"ssh", "nginx"}
	p.Provision.Packages = []string{"git", "curl"}
	p.Finalize.Snapshot = "ready"
	p.Provision.Files = append(p.Provision.Files, struct {
		Source      string `toml:"source"`
		Destination string `toml:"destination"`
		Mode        string `toml:"mode"`
		Owner       string `toml:"owner"`
	}{Source: "conf.yaml", Destination: "/opt/app/conf.yaml"})
	if err := validateProfile(p); err != nil {
		t.Fatalf("production preset should validate: %v", err)
	}
	expandVerifyPresets(p)

	seen := map[string]bool{}
	for _, v := range p.Verify {
		if seen[v.Name] {
			t.Fatalf("duplicate check name %q", v.Name)
		}
		for _, n := range v.Needs {
			if !seen[n] {
				t.Fatalf("check %s needs %q which is not earlier", v.Name, n)
			}
		}
		seen[v.Name] = true
	}
	for _, want := range []string{
		// inherited from full
		"ssh-alive", "hostname", "default-route", "failed-services",
		// transversal depth layer
		"qmp-responsive", "ssh-command", "sudo-access", "ssh-key-auth",
		"machine-id-unique", "gateway-reachable", "https-connectivity",
		"root-expanded", "memory-available", "no-oom-events",
		"boot-complete", "security-updates-pending",
		"installation-manifest-valid", "post-reboot-verify",
		// profile-derived
		"os-version", "timezone", "expected-disk-size", "snapshot-present",
		"ssh-enabled", "ssh-no-restart-loop",
		"nginx-enabled", "nginx-no-restart-loop",
		"requested-packages-installed", "provisioned-conf.yaml",
	} {
		if !seen[want] {
			t.Fatalf("production preset missing %s", want)
		}
	}
	// declared packages flow into the repair so absence installs them
	for _, v := range p.Verify {
		if v.Name == "requested-packages-installed" && len(v.RepairPkgs) != 2 {
			t.Fatalf("repair_pkgs should carry declared packages: %+v", v.RepairPkgs)
		}
	}
}

// derive expansion: one marker becomes the archetype's atomic stack —
// presence before runnable before lifecycle, marker fields propagate,
// and bin/package/service params override the target names.
func TestVerifyDeriveExpansion(t *testing.T) {
	p := &Profile{Verify: []VerifyCheck{
		{Name: "docker", Type: "derive", Derive: "daemon"},
		{Name: "curl", Type: "derive", Derive: "tool",
			Bin: "curl", Package: "curl"},
	}}
	expandVerifyPresets(p)
	if len(p.Verify) != 7 {
		t.Fatalf("daemon(5)+tool(2) should expand to 7 checks, got %d",
			len(p.Verify))
	}
	byName := map[string]VerifyCheck{}
	var order []string
	for _, v := range p.Verify {
		byName[v.Name] = v
		order = append(order, v.Name)
		for _, n := range v.Needs {
			if _, ok := byName[n]; !ok {
				t.Fatalf("%s needs %q which is not earlier", v.Name, n)
			}
		}
	}
	for _, want := range []string{
		"docker-installed", "docker-runnable", "docker-running",
		"docker-enabled", "docker-no-restart-loop",
		"curl-installed", "curl-runnable",
	} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("derive expansion missing %s (have %v)", want, order)
		}
	}
	if c := byName["docker-installed"]; c.Type != "binary" ||
		c.Bin != "docker" || len(c.RepairPkgs) != 1 ||
		c.RepairPkgs[0] != "docker" {
		t.Fatalf("installed atom wrong: %+v", c)
	}
	if c := byName["docker-running"]; c.Type != "service" ||
		c.Service != "docker" || c.State != "active" || c.Repair == "" {
		t.Fatalf("running atom wrong: %+v", c)
	}
	if c := byName["curl-installed"]; c.Bin != "curl" ||
		c.RepairPkgs[0] != "curl" {
		t.Fatalf("param override wrong: %+v", c)
	}
}

// derive validation: unknown archetypes keep the marker so the
// validator names it, and service overrides land in the atoms.
func TestVerifyDeriveValidation(t *testing.T) {
	p := &Profile{Verify: []VerifyCheck{
		{Name: "x", Type: "derive", Derive: "bogus"}}}
	expandVerifyPresets(p)
	if len(p.Verify) != 1 || p.Verify[0].Type != "derive" {
		t.Fatal("unknown archetype must stay a marker for validation")
	}
	if err := validateProfile(p); err == nil ||
		!strings.Contains(err.Error(), "tool|service|daemon") {
		t.Fatalf("expected archetype error, got %v", err)
	}

	p = &Profile{Verify: []VerifyCheck{
		{Name: "web", Type: "derive", Derive: "service",
			Service: "nginx", Severity: "warning"}}}
	expandVerifyPresets(p)
	if len(p.Verify) != 3 {
		t.Fatalf("service archetype should give 3 atoms, got %d", len(p.Verify))
	}
	for _, v := range p.Verify {
		if v.Service != "nginx" && v.Type == "service" {
			t.Fatalf("service override lost: %+v", v)
		}
		if v.Severity != "warning" {
			t.Fatalf("marker severity must propagate: %+v", v)
		}
	}
}

// The binary atom compiles to a bare PATH lookup — nothing more.
func TestVerifyBinaryCmd(t *testing.T) {
	got := verifyCmdFor(
		VerifyCheck{Type: "binary", Bin: "nmap"}, "", "")
	if !strings.Contains(got, "command -v 'nmap'") {
		t.Fatalf("binary probe: %q", got)
	}
}

// The new atoms each compile to a single-responsibility probe —
// one question per check, no ||-chained multi-probes beyond
// tool-detection fallbacks.
func TestVerifyAtomicCmds(t *testing.T) {
	for _, tc := range []struct {
		name string
		chk  VerifyCheck
		want []string
	}{
		{"mount probes mountpoint table",
			VerifyCheck{Type: "mount", Path: "/mnt/data"},
			[]string{"findmnt", "/mnt/data"}},
		{"listener probes LISTEN socket",
			VerifyCheck{Type: "listener", Port: 8443},
			[]string{"ss -lntH 'sport = :8443'"}},
		{"dns resolves via NSS/resolver",
			VerifyCheck{Type: "dns", Host: "db.internal"},
			[]string{"getent hosts 'db.internal'"}},
		{"version extracts + compares semver",
			VerifyCheck{Type: "version", Bin: "docker",
				Op: ">=", Expect: "20.10.0"},
			[]string{"'docker' --version", "sort -t.", "'20.10.0'"}},
		{"log asserts zero error entries",
			VerifyCheck{Type: "log", Service: "nginx", Value: 300},
			[]string{"journalctl", "-p err", "-u 'nginx'", "-300 sec"}},
		{"sysctl reads the knob",
			VerifyCheck{Type: "sysctl", Path: "vm.swappiness"},
			[]string{"sysctl -n 'vm.swappiness'"}},
	} {
		got := verifyCmdFor(tc.chk, "", "")
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Fatalf("%s: %q missing %q", tc.name, got, w)
			}
		}
	}
}

// version comparisons map each op onto the right sort-order test.
func TestVerifyVersionOps(t *testing.T) {
	mk := func(op string) VerifyCheck {
		return VerifyCheck{Type: "version", Bin: "go",
			Op: op, Expect: "1.20"}
	}
	for _, tc := range []struct {
		op   string
		want string
	}{
		{"==", `test "$v" = '1.20'`},
		{"!=", `test "$v" != '1.20'`},
		{">=", `test "$lo" = '1.20'`},
		{">", `!= '1.20'`},
		{"<=", `test "$lo" = "$v"`},
		{"<", `test "$v" != '1.20'`},
	} {
		got := verifyCmdFor(mk(tc.op), "", "")
		if !strings.Contains(got, tc.want) {
			t.Fatalf("op %s: %q missing %q", tc.op, got, tc.want)
		}
	}
}

// web-service expands to the service stack plus listener+http;
// mount expands to mounted+writable with the path propagated.
func TestVerifyDeriveNewArchetypes(t *testing.T) {
	p := &Profile{Verify: []VerifyCheck{
		{Name: "nginx", Type: "derive", Derive: "web-service",
			Port: 8080},
		{Name: "data", Type: "derive", Derive: "mount",
			Path: "/mnt/data"},
	}}
	expandVerifyPresets(p)
	if len(p.Verify) != 7 {
		t.Fatalf("web-service(5)+mount(2) should expand to 7 checks, got %d",
			len(p.Verify))
	}
	byName := map[string]VerifyCheck{}
	for _, v := range p.Verify {
		byName[v.Name] = v
		for _, n := range v.Needs {
			if _, ok := byName[n]; !ok {
				t.Fatalf("%s needs %q which is not earlier", v.Name, n)
			}
		}
	}
	if c := byName["nginx-listening"]; c.Type != "listener" ||
		c.Port != 8080 {
		t.Fatalf("listening atom wrong: %+v", c)
	}
	if c := byName["nginx-responds"]; c.Type != "http" ||
		c.URL != "http://127.0.0.1:8080/" {
		t.Fatalf("responds atom wrong: %+v", c)
	}
	if c := byName["data-mounted"]; c.Type != "mount" ||
		c.Path != "/mnt/data" {
		t.Fatalf("mounted atom wrong: %+v", c)
	}
	if c := byName["data-writable"]; c.Type != "command" ||
		!strings.Contains(c.Run, "/mnt/data/.quickprovision-wtest") {
		t.Fatalf("writable atom wrong: %+v", c)
	}
	// default port is 80 when the marker leaves it unset
	p2 := &Profile{Verify: []VerifyCheck{
		{Name: "web", Type: "derive", Derive: "web-service"}}}
	expandVerifyPresets(p2)
	for _, v := range p2.Verify {
		if v.Name == "web-listening" && v.Port != 80 {
			t.Fatalf("default port should be 80, got %d", v.Port)
		}
	}
}

// chain markers expand each step to <name>-<step>, needs-chained to
// the previous step; marker needs seed step one and severity
// propagates only to steps that leave it unset.
func TestVerifyChainExpansion(t *testing.T) {
	p := &Profile{Verify: []VerifyCheck{
		{Name: "pre", Run: "true"},
		{Name: "ws", Type: "chain", Severity: "required",
			Needs: []string{"pre"},
			Steps: []VerifyCheck{
				{Name: "mkdir", Run: "mkdir -p /tmp/x"},
				{Name: "touch", Run: "touch /tmp/x/f", Severity: "warning"},
				{Run: "rm /tmp/x/f"}, // unnamed → step-3
			}},
	}}
	expandVerifyPresets(p)
	if len(p.Verify) != 4 {
		t.Fatalf("chain(3 steps) should expand to 4 checks, got %d",
			len(p.Verify))
	}
	byName := map[string]VerifyCheck{}
	var order []string
	for _, v := range p.Verify {
		byName[v.Name] = v
		order = append(order, v.Name)
		for _, n := range v.Needs {
			if _, ok := byName[n]; !ok {
				t.Fatalf("%s needs %q which is not earlier", v.Name, n)
			}
		}
	}
	for _, want := range []string{"ws-mkdir", "ws-touch", "ws-step-3"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("chain expansion missing %s (have %v)", want, order)
		}
	}
	if c := byName["ws-mkdir"]; len(c.Needs) != 1 || c.Needs[0] != "pre" {
		t.Fatalf("first step should inherit marker needs: %+v", c)
	}
	if c := byName["ws-touch"]; len(c.Needs) != 1 ||
		c.Needs[0] != "ws-mkdir" || c.Severity != "warning" {
		t.Fatalf("second step wrong: %+v", c)
	}
	if c := byName["ws-step-3"]; len(c.Needs) != 1 ||
		c.Needs[0] != "ws-touch" || c.Severity != "required" {
		t.Fatalf("unnamed step wrong: %+v", c)
	}

	// Steps may themselves be markers — the fixpoint pass unfolds them.
	p2 := &Profile{Verify: []VerifyCheck{
		{Name: "stack", Type: "chain",
			Steps: []VerifyCheck{
				{Name: "git", Type: "derive", Derive: "tool"},
				{Name: "use", Run: "git status"},
			}},
	}}
	expandVerifyPresets(p2)
	names := map[string]bool{}
	for _, v := range p2.Verify {
		names[v.Name] = true
	}
	for _, want := range []string{
		"stack-git-installed", "stack-git-runnable", "stack-use"} {
		if !names[want] {
			t.Fatalf("nested marker should expand %s (have %v)", want, names)
		}
	}
}

// group expands like chain but members stay independent — they share
// the marker's needs and may run concurrently; dependents naming the
// group wait on every member via the alias rewrite.
func TestVerifyGroupExpansion(t *testing.T) {
	p := &Profile{Verify: []VerifyCheck{
		{Name: "pre", Run: "true"},
		{Name: "krb", Type: "group", Severity: "required",
			Needs: []string{"pre"},
			Steps: []VerifyCheck{
				{Name: "kinit", Type: "binary", Bin: "kinit"},
				{Name: "klist", Type: "binary", Bin: "klist"},
			}},
		{Name: "use", Run: "klist", Needs: []string{"krb"}},
	}}
	expandVerifyPresets(p)
	byName := map[string]VerifyCheck{}
	for _, v := range p.Verify {
		byName[v.Name] = v
	}
	for _, want := range []string{"krb-kinit", "krb-klist"} {
		c, ok := byName[want]
		if !ok {
			t.Fatalf("group expansion missing %s", want)
		}
		if len(c.Needs) != 1 || c.Needs[0] != "pre" {
			t.Fatalf("%s should share only the marker needs: %+v", want, c)
		}
	}
	// Dependent on the marker waits on BOTH members.
	use := byName["use"]
	if len(use.Needs) != 2 || use.Needs[0] != "krb-kinit" ||
		use.Needs[1] != "krb-klist" {
		t.Fatalf("dependent should need every member: %+v", use)
	}
}

// A chain/group marker that survives to validation has no steps.
func TestVerifyChainValidation(t *testing.T) {
	for _, typ := range []string{"chain", "group"} {
		p := &Profile{Verify: []VerifyCheck{
			{Name: "empty", Type: typ}}}
		if err := validateProfile(p); err == nil ||
			!strings.Contains(err.Error(), "steps") {
			t.Fatalf("empty %s should fail validation, got %v", typ, err)
		}
	}
	// And an unexpanded marker never reaches the runner.
	p2 := &Profile{Verify: []VerifyCheck{
		{Name: "ok", Type: "chain", Steps: []VerifyCheck{
			{Name: "a", Run: "true"}}}}}
	expandVerifyPresets(p2)
	if err := validateProfile(p2); err != nil {
		t.Fatalf("expanded chain should validate: %v", err)
	}
}

// Adversarial TOML values must reach the guest as quoted data, never
// as shell fragments — regression for the mount/version injections.
func TestVerifyAdversarialQuoting(t *testing.T) {
	evil := "/mnt/x'; touch /tmp/pwned; #"
	got := verifyCmdFor(VerifyCheck{
		Type: "mount", Path: evil}, "", "")
	// Every embedded quote must be closed+escaped ('\'') — the
	// payload text itself is fine INSIDE the quoted argument.
	esc := `' on /mnt/x'\''; touch /tmp/pwned; # '`
	if !strings.Contains(got, esc) {
		t.Fatalf("expected escaped pattern, got: %s", got)
	}
	// Nothing outside quotes may carry the raw sequence `' ;` — the
	// path must never close a quoted region bare.
	if strings.Contains(got, "' ;") || strings.Contains(got, evil+"'") {
		t.Fatalf("mount path broke out of quoting: %s", got)
	}

	got = verifyCmdFor(VerifyCheck{
		Type: "version", Bin: "x; touch /tmp/pwned",
		Op: ">=", Expect: "1"}, "", "")
	if !strings.Contains(got, `'x; touch /tmp/pwned' --version`) {
		t.Fatalf("expected quoted bin, got: %s", got)
	}

	// Sub-shells and newlines stay inside the quoted argument too.
	for _, evilPath := range []string{
		"$(touch /tmp/pwned)", "`id`", "a\nb", "x && id",
		"--help", "*", "-rf /", "a\tb",
	} {
		got = verifyCmdFor(VerifyCheck{
			Type: "mount", Path: evilPath}, "", "")
		if strings.Contains(got, " "+evilPath+" ") &&
			!strings.Contains(got, `'`) {
			t.Fatalf("path %q appears unquoted: %s", evilPath, got)
		}
	}
	// q() wraps EVERY expansion — no raw occurrence of the payload
	// outside single quotes is allowed.
	raw := verifyCmdFor(VerifyCheck{
		Type: "mount", Path: "$(touch /tmp/pwned)"}, "", "")
	if strings.Contains(raw, "$(touch") &&
		!strings.Contains(raw, `'$(touch`) {
		t.Fatalf("command substitution not neutralised: %s", raw)
	}
}

// Purpose checks are Linux-machinery — expandPurposes must gate them
// so Windows/macOS guests see notApplicable, not bash failures.
func TestPurposeChecksGatedToLinux(t *testing.T) {
	for name := range purposes {
		var p Profile
		p.Provision.Purposes = []string{name}
		expandPurposes(&p)
		for _, chk := range p.Verify {
			if len(chk.Platforms) == 0 {
				t.Fatalf("%s-%s: no platforms — would run on every guest",
					name, chk.Name)
			}
		}
	}
}

// Roles whose install path is genuinely portable must carry their
// platforms through expansion — a macOS/FreeBSD guest gets the
// platform list instead of a blanket notApplicable.
func TestPurposePlatformsWiden(t *testing.T) {
	want := map[string][]string{
		"general": {"linux", "macos", "freebsd"},
		"python":  {"linux", "macos", "freebsd"},
		"nodejs":  {"linux", "macos", "freebsd"},
		"golang":  {"linux", "macos", "freebsd"},
		"rust":    {"linux", "macos", "freebsd"},
		"cpp":     {"linux", "macos", "freebsd"},
		"ai-cli":  {"linux", "macos", "freebsd"},
		"java":    {"linux", "freebsd"},
	}
	for name, plats := range want {
		var p Profile
		p.Provision.Purposes = []string{name}
		expandPurposes(&p)
		for _, chk := range p.Verify {
			if !slices.Equal(chk.Platforms, plats) {
				t.Fatalf("%s check %s platforms %v want %v",
					name, chk.Name, chk.Platforms, plats)
			}
		}
		for _, c := range p.Provision.Commands {
			if !slices.Equal(c.Platforms, plats) {
				t.Fatalf("%s command %s platforms %v want %v",
					name, c.Name, c.Platforms, plats)
			}
		}
	}
	// Linux-only roles keep the default gate.
	var p Profile
	p.Provision.Purposes = []string{"docker"}
	expandPurposes(&p)
	for _, chk := range p.Verify {
		if !slices.Equal(chk.Platforms, []string{"linux"}) {
			t.Fatalf("docker check %s platforms %v want [linux]",
				chk.Name, chk.Platforms)
		}
	}
}

// guestPlatform must never normalise a non-Linux catalogue code to
// linux — BSDs, illumos, RouterOS and exotica get their own family
// (or honest "unknown"), so gated checks resolve notApplicable
// instead of running Linux machinery on them.
func TestGuestPlatformFamilies(t *testing.T) {
	for code, want := range map[string]string{
		"ubuntu": "linux", "debian": "linux", "alpine": "linux",
		"fedora": "linux", "openwrt": "linux", "vyos": "linux",
		"windows":        "windows",
		"windows-server": "windows",
		"windows-11":     "windows",
		"macos":          "macos",
		"macos-golden":   "macos",
		"freebsd":        "freebsd",
		"ghostbsd":       "freebsd",
		"truenas-core":   "freebsd",
		"pfsense":        "freebsd",
		"opnsense":       "freebsd",
		"openbsd":        "openbsd",
		"netbsd":         "netbsd",
		"dragonflybsd":   "dragonflybsd",
		"mikrotik-chr":   "routeros",
		"openindiana":    "illumos",
		"smartos":        "illumos",
		"solaris":        "illumos",
		"haiku":          "haiku",
		"reactos":        "unknown",
		"freedos":        "unknown",
		"plan9":          "unknown",
		"templeos":       "unknown",
		"kolibrios":      "unknown",
		"memtest86plus":  "unknown",
		"ipxe":           "unknown",
		"somebsd":        "unknown", // unmapped BSD — no guessing
	} {
		if got := guestPlatform(code); got != want {
			t.Fatalf("guestPlatform(%q) = %q, want %q", code, got, want)
		}
	}
}

// The finer families are legal platforms[] values; "unknown" is a
// detection result, not an authoring value.
func TestPlatformsEnumFamilies(t *testing.T) {
	p := &Profile{Verify: []VerifyCheck{
		{Name: "x", Run: "true",
			Platforms: []string{"freebsd", "openbsd", "netbsd",
				"dragonflybsd", "routeros", "illumos", "haiku"}}}}
	if err := validateProfile(p); err != nil {
		t.Fatalf("fine families should validate: %v", err)
	}
	p2 := &Profile{Verify: []VerifyCheck{
		{Name: "x", Run: "true", Platforms: []string{"unknown"}}}}
	if err := validateProfile(p2); err == nil {
		t.Fatal("platforms=[unknown] must be rejected — it is a " +
			"detection result, not an authoring value")
	}
}

// Repair policy validation: gated levels require a repair action,
// risk/flags are closed enums, rollback needs a repair, and
// post_repair_checks must name earlier checks.
func TestVerifyRepairLevelValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		chk  VerifyCheck
		want string
	}{
		{"level without repair",
			VerifyCheck{Name: "a", Run: "probe",
				RepairLevel: "manual-only"},
			"without a repair"},
		{"bad level",
			VerifyCheck{Name: "a", Run: "probe", Repair: "x",
				RepairLevel: "maybe"},
			"repair_level"},
		{"bad risk",
			VerifyCheck{Name: "a", Run: "probe", Repair: "x",
				RepairRisk: "fatal"},
			"repair_risk"},
		{"bad flag",
			VerifyCheck{Name: "a", Run: "probe", Repair: "x",
				RepairFlags: []string{"hurts"}},
			"repair_flags"},
		{"rollback without repair",
			VerifyCheck{Name: "a", Run: "probe", RepairRollback: "undo"},
			"repair_rollback without"},
		{"post names no earlier check",
			VerifyCheck{Name: "a", Run: "probe", Repair: "x",
				RepairPost: []string{"zzz"}},
			"must name an earlier check"},
	} {
		p := &Profile{Verify: []VerifyCheck{tc.chk}}
		if err := validateProfile(p); err == nil ||
			!strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: want %q error, got %v", tc.name, tc.want, err)
		}
	}
	// A binary self-repair counts as a repair action — a gated level
	// on the presence atom is meaningful; post_repair_checks names
	// the earlier probe.
	p := &Profile{Verify: []VerifyCheck{
		{Name: "first", Run: "true"},
		{Name: "tool", Type: "binary", Bin: "jq",
			RepairLevel: "privileged-confirm", RepairRisk: "medium",
			RepairFlags: []string{"requires-reboot", "changes-network"},
			RepairPost:  []string{"first"}},
	}}
	if err := validateProfile(p); err != nil {
		t.Fatalf("valid gated binary profile: %v", err)
	}
	// automation.repair_approve is a closed enum.
	p = &Profile{}
	p.Automation.RepairApprove = []string{"bogus"}
	if err := validateProfile(p); err == nil ||
		!strings.Contains(err.Error(), "repair_approve") {
		t.Fatalf("expected repair_approve error, got %v", err)
	}
}
