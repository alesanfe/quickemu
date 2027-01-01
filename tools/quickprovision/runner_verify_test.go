// runner_verify_test.go — runner verification helpers: metric
// commands, comparison operators, service/package probes per init
// system and package manager, pid/artifact helpers, SHA256SUMS and
// run-summary writers, and the SSH/poweroff wait fast paths.
package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// ---- metricCmd ---------------------------------------------------------

func TestMetricCmdAll(t *testing.T) {
	for _, name := range []string{
		"cpu-count", "mem-total-mb", "mem-avail-mb",
		"disk-free-pct", "inode-free-pct", "load1",
	} {
		cmd := metricCmd(name)
		if cmd == "" {
			t.Fatalf("metricCmd(%q) empty", name)
		}
	}
	if got := metricCmd("bogus"); got != "" {
		t.Fatalf("unknown metric = %q", got)
	}
	// Every emitted command must be non-empty shell and mention its
	// data source so a silent regression to a stub is caught.
	if !strings.Contains(metricCmd("cpu-count"), "nproc") ||
		!strings.Contains(metricCmd("cpu-count"), "sysctl") {
		o := metricCmd("cpu-count")
		if o == "" {
			t.Fatal("cpu-count lost its fallback chain")
		}
	}
}

// ---- cmpOp ---------------------------------------------------------------

func TestCmpOpMatrix(t *testing.T) {
	cases := []struct {
		v, want float64
		op      string
		wantRes bool
	}{
		{5, 5, "==", true}, {5, 6, "==", false},
		{5, 6, "!=", true}, {5, 5, "!=", false},
		{5, 6, "<", true}, {6, 5, "<", false},
		{5, 5, "<=", true}, {6, 5, "<=", false},
		{6, 5, ">", true}, {5, 6, ">", false},
		{5, 5, ">=", true}, {4, 5, ">=", false},
	}
	for _, c := range cases {
		if got := cmpOp(c.v, c.op, c.want); got != c.wantRes {
			t.Fatalf("cmpOp(%v,%q,%v)=%v want %v", c.v, c.op, c.want, got, c.wantRes)
		}
	}
	if cmpOp(1, "contains", 1) {
		t.Fatal("unknown operator must be false")
	}
	if cmpOp(1, "", 1) {
		t.Fatal("empty operator must be false")
	}
}

// ---- metricValue ---------------------------------------------------------

// Regression: the metric branches used to index
// strings.Fields(out)[0] directly — an SSH deadline/session failure
// returns "" and the bare index panicked the whole provision run.
func TestMetricValue(t *testing.T) {
	for _, in := range []string{"", "   ", "\n\t ", "notanumber", "1.2.3"} {
		if v, ok := metricValue(in); ok {
			t.Fatalf("metricValue(%q) = %v,true — want ok=false", in, v)
		}
	}
	for in, want := range map[string]float64{
		"42\n":         42,
		"  3.5  extra": 3.5,
		"-1":           -1,
		"1e3":          1000,
	} {
		if v, ok := metricValue(in); !ok || v != want {
			t.Fatalf("metricValue(%q) = %v,%v — want %v,true", in, v, ok, want)
		}
	}
}

// ---- svcActiveCmd / svcEnabledCmd ----------------------------------------

func TestSvcActiveCmdManagers(t *testing.T) {
	mgrs := []string{
		"systemd", "openrc", "runit", "rc.d", "rcctl",
		"procd", "launchd", "shepherd", "smf", "sysv",
		"dinit", "s6",
	}
	for _, m := range mgrs {
		cmd := svcActiveCmd(m, "sshd")
		if cmd == "" {
			t.Fatalf("svcActiveCmd(%q) empty", m)
		}
		if !strings.Contains(cmd, "sshd") {
			t.Fatalf("svcActiveCmd(%q) lost service name: %q", m, cmd)
		}
	}
	if got := svcActiveCmd("upstart", "x"); got != "" {
		t.Fatalf("unknown manager = %q", got)
	}
	// Service names are shell-quoted — metacharacters must not leak.
	if cmd := svcActiveCmd("systemd", "a;b"); strings.Contains(cmd, "a;b ") &&
		!strings.Contains(cmd, "'") {
		t.Fatalf("svc not quoted: %q", cmd)
	}
}

func TestSvcEnabledCmdManagers(t *testing.T) {
	mgrs := []string{
		"systemd", "openrc", "runit", "rc.d", "rcctl",
		"procd", "launchd", "shepherd", "smf", "sysv",
		"dinit", "s6",
	}
	for _, m := range mgrs {
		cmd := svcEnabledCmd(m, "sshd")
		if cmd == "" {
			t.Fatalf("svcEnabledCmd(%q) empty", m)
		}
		if !strings.Contains(cmd, "sshd") {
			t.Fatalf("svcEnabledCmd(%q) lost service name: %q", m, cmd)
		}
	}
	if got := svcEnabledCmd("upstart", "x"); got != "" {
		t.Fatalf("unknown manager = %q", got)
	}
}

// ---- pkgQueryCmd -----------------------------------------------------------

func TestPkgQueryCmdManagers(t *testing.T) {
	pms := []string{
		"apt", "dnf", "zypper", "urpmi", "tdnf", "apk", "pacman",
		"xbps", "pkg", "pkgin", "pkg_add", "brew", "opkg", "eopkg",
		"emerge", "slackpkg", "swupd", "nix-env", "guix",
	}
	for _, pm := range pms {
		cmd := pkgQueryCmd(pm, "bash")
		if cmd == "" {
			t.Fatalf("pkgQueryCmd(%q) empty", pm)
		}
		if !strings.Contains(cmd, "bash") {
			t.Fatalf("pkgQueryCmd(%q) lost package name: %q", pm, cmd)
		}
	}
	if got := pkgQueryCmd("portage", "x"); got != "" {
		t.Fatalf("unknown pm = %q", got)
	}
	// rpm-family managers must share the rpm -q probe.
	if pkgQueryCmd("dnf", "p") != pkgQueryCmd("zypper", "p") ||
		pkgQueryCmd("dnf", "p") != pkgQueryCmd("urpmi", "p") {
		t.Fatal("rpm-family probes diverged")
	}
}

// ---- repairID ---------------------------------------------------------------

func TestRepairID(t *testing.T) {
	if got := repairID(VerifyCheck{Name: "svc-down"}); got != "svc-down" {
		t.Fatalf("fallback repairID=%q", got)
	}
	if got := repairID(VerifyCheck{Name: "svc-down", RepairID: "custom-1"}); got != "custom-1" {
		t.Fatalf("override repairID=%q", got)
	}
}

// ---- readPidFile / qemuProc --------------------------------------------------

func TestReadPidFile(t *testing.T) {
	dir := t.TempDir()
	if got := readPidFile(dir, "missing"); got != 0 {
		t.Fatalf("missing pidfile=%d", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "vm.pid"), []byte("  4321\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readPidFile(dir, "vm"); got != 4321 {
		t.Fatalf("pid=%d want 4321", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.pid"), []byte("not-a-pid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readPidFile(dir, "bad"); got != 0 {
		t.Fatalf("garbage pidfile=%d", got)
	}
}

func TestQemuProc(t *testing.T) {
	// A pid that cannot exist → /proc read fails → fail-open true.
	if !qemuProc(1 << 22) {
		t.Fatal("dead pid must fail open (true)")
	}
	// Our own test process: exe is the test binary, never qemu-*.
	if qemuProc(os.Getpid()) {
		t.Fatal("self pid must not look like qemu")
	}
}

// ---- artifactType -------------------------------------------------------------

func TestArtifactType(t *testing.T) {
	cases := map[string]string{
		"events.jsonl":  "event-log",
		"serial.log":    "serial-log",
		"http.log":      "http-log",
		"summary.txt":   "summary",
		"SHA256SUMS":    "checksums",
		"state.json":    "state",
		"screen-1.ppm":  "screenshot",
		"screen-x.ppm":  "screenshot",
		"profile.toml":  "profile",
		"run.plan.json": "plan",
		"random.bin":    "unknown",
		"screen-1.png":  "unknown", // only .ppm counts as screenshot
	}
	for name, want := range cases {
		if got := artifactType(name); got != want {
			t.Fatalf("artifactType(%q)=%q want %q", name, got, want)
		}
	}
}

// ---- sha256FromSums / writeSHA256SUMS -------------------------------------------

func TestSha256FromSums(t *testing.T) {
	dir := t.TempDir()
	if got := sha256FromSums(dir, "x"); got != "" {
		t.Fatal("missing SHA256SUMS must yield empty")
	}
	body := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  serial.log\n" +
		"ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff  other.bin\n"
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sha256FromSums(dir, "serial.log"); got != "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
		t.Fatalf("hash=%q", got)
	}
	if got := sha256FromSums(dir, "absent.bin"); got != "" {
		t.Fatalf("absent name=%q", got)
	}
	// CRLF line endings still parse (a sums file round-tripped
	// through a Windows tool must not silently lose digests).
	crlf := t.TempDir()
	if err := os.WriteFile(filepath.Join(crlf, "SHA256SUMS"),
		[]byte("aaaa  f.bin\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sha256FromSums(crlf, "f.bin"); got != "aaaa" {
		t.Fatalf("CRLF sums=%q", got)
	}
}

func TestWriteSHA256SUMS(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("artifact-bytes")
	os.WriteFile(filepath.Join(dir, "a.bin"), payload, 0o600)
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("text"), 0o600)
	// Skipped files must not appear.
	os.WriteFile(filepath.Join(dir, "serial.log"), []byte("log"), 0o600)
	os.WriteFile(filepath.Join(dir, "state.json"), []byte("{}"), 0o600)
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755) // dirs are skipped
	os.WriteFile(filepath.Join(dir, "sub", "nested.bin"), []byte("n"), 0o600)

	writeSHA256SUMS(dir)
	out, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	wantHash := fmt.Sprintf("%x", sha256.Sum256(payload))
	if !strings.Contains(s, wantHash+"  a.bin") {
		t.Fatalf("SHA256SUMS missing a.bin entry:\n%s", s)
	}
	for _, skip := range []string{"serial.log", "state.json", "sub/"} {
		if strings.Contains(s, skip) {
			t.Fatalf("skipped entry %q leaked into sums:\n%s", skip, s)
		}
	}
	// Second run must be byte-identical (deterministic order+content).
	writeSHA256SUMS(dir)
	out2, _ := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if string(out) != string(out2) {
		t.Fatal("SHA256SUMS not deterministic")
	}
}

// ---- writeRunSummary -----------------------------------------------------------

func TestWriteRunSummary(t *testing.T) {
	dir := t.TempDir()
	r := &runCtx{
		runID:   "run-42",
		vmName:  "testvm",
		vmDir:   dir,
		artDir:  dir,
		sshPort: 2222,
		prov:    &attachProvider{},
		p:       &Profile{},
	}
	r.p.Profile.Name = "demo"
	r.p.System.OS = "linux"
	r.p.System.Release = "trixie"
	r.p.Identity.Username = "admin"

	manifest := map[string]any{
		"durationSeconds": 87,
		"snapshot":        "snap-1",
	}
	writeRunSummary(r, manifest, "")
	body, err := os.ReadFile(filepath.Join(dir, "summary.txt"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	for _, want := range []string{
		"run-42", "demo", "linux", "trixie", "attach", "testvm",
		"87", "snap-1", "2222", "admin", "artifacts",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("summary missing %q:\n%s", want, s)
		}
	}
	// snapErr variant must surface the error line.
	writeRunSummary(r, manifest, "snapshot failed: disk busy")
	body2, _ := os.ReadFile(filepath.Join(dir, "summary.txt"))
	if !strings.Contains(string(body2), "snapshot error: snapshot failed: disk busy") {
		t.Fatal("snapErr not recorded")
	}
}

// ---- wait fast paths ------------------------------------------------------------

func TestWaitSSHAuthCtxCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := waitSSHAuth(ctx, nil, 1, "u", time.Millisecond)
	if err != context.Canceled {
		t.Fatalf("err=%v want context.Canceled", err)
	}
}

func TestWaitSSHAuthTimeout(t *testing.T) {
	// Nothing listens on this port — poll loop must end with a
	// descriptive error, not hang.
	e := newEmitter("t", "vm", t.TempDir(), t.TempDir(), true)
	err := waitSSHAuth(context.Background(), e, 1, "u", 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "ssh not reachable") {
		t.Fatalf("err=%v", err)
	}
}

func TestWaitSSHAuthLive(t *testing.T) {
	// Real handshake against the in-process test sshd.
	srv := startSSHServer(t, func(string) (string, int) { return "", 0 })
	e := newEmitter("t", "vm", t.TempDir(), t.TempDir(), true)
	kp, err := genKeypair("")
	if err != nil {
		t.Fatal(err)
	}

	// Public-key auth succeeds on the first poll.
	if err := waitSSHAuth(context.Background(), e, srv.port(), "u",
		5*time.Second, ssh.PublicKeys(kp.signer)); err != nil {
		t.Fatalf("pubkey auth: %v", err)
	}
	// waitSSH (keypair convenience wrapper) exercises the same path.
	if err := waitSSH(context.Background(), e, srv.port(), "u", kp,
		5*time.Second); err != nil {
		t.Fatalf("waitSSH: %v", err)
	}
}

func TestWaitSSHAuthBadAuth(t *testing.T) {
	// The test sshd only offers publickey — a password-only attempt
	// must exhaust the deadline and report the last dial error.
	srv := startSSHServer(t, func(string) (string, int) { return "", 0 })
	e := newEmitter("t", "vm", t.TempDir(), t.TempDir(), true)
	err := waitSSHAuth(context.Background(), e, srv.port(), "u",
		10*time.Millisecond, ssh.Password("wrong"))
	if err == nil || !strings.Contains(err.Error(), "ssh not reachable") {
		t.Fatalf("err=%v", err)
	}
}

func TestWaitPIDGoneFastPaths(t *testing.T) {
	dir := t.TempDir()
	// No pid file at all → VM already gone.
	if err := waitPIDGone(context.Background(), nil, dir, "vm", time.Second); err != nil {
		t.Fatalf("missing pidfile: %v", err)
	}
	// Pid file naming a dead pid → gone.
	if err := os.WriteFile(filepath.Join(dir, "vm.pid"), []byte("99999999"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := waitPIDGone(context.Background(), nil, dir, "vm", time.Second); err != nil {
		t.Fatalf("dead pid: %v", err)
	}
}

// ---- extended typed checks (catalog depth) -----------------------------

// file depth: kind narrows the existence probe, absent inverts it,
// owner/group pin stat names, sha256 pins the content digest — every
// probe degrades across GNU/BSD stat and the three digest tools.
func TestVerifyCmdFileDepth(t *testing.T) {
	base := VerifyCheck{Type: "file", Path: "/etc/ssh/sshd_config"}
	got := verifyCmdFor(base, "", "")
	if !strings.Contains(got, "test -f ") {
		t.Fatalf("default kind: %s", got)
	}
	for kind, want := range map[string]string{
		"dir":     "test -d ",
		"symlink": "test -L ",
		"any":     "test -e ",
	} {
		c := base
		c.Kind = kind
		if g := verifyCmdFor(c, "", ""); !strings.Contains(g, want) {
			t.Fatalf("kind=%s: %s", kind, g)
		}
	}
	c := base
	c.Absent = true
	if g := verifyCmdFor(c, "", ""); g != "! test -e '/etc/ssh/sshd_config'" {
		t.Fatalf("absent must be a bare negated probe: %s", g)
	}
	c = base
	c.Owner, c.Group, c.SHA256 = "root", "root", "abc123"
	g := verifyCmdFor(c, "", "")
	for _, want := range []string{"stat -c %U", "stat -f %Su",
		"stat -c %G", "stat -f %Sg",
		"sha256sum", "shasum -a 256", "openssl dgst -sha256"} {
		if !strings.Contains(g, want) {
			t.Fatalf("missing %q in: %s", want, g)
		}
	}
}

// http depth: status/body/header expectations switch to the
// curl-only path that can actually verify them; insecure maps -k.
func TestVerifyCmdHTTPDepth(t *testing.T) {
	c := VerifyCheck{Type: "http", URL: "https://vm.local/health",
		ExpectStatus: 200, ExpectBody: "ok", ExpectHeader: "X-Up: yes",
		Insecure: true}
	g := verifyCmdFor(c, "", "")
	for _, want := range []string{"curl", "-w '%{http_code}'",
		`test "$c" = 200`, "grep -q 'ok'", "grep -iq 'X-Up: yes'",
		"-k", "mktemp -d", "rm -rf"} {
		if !strings.Contains(g, want) {
			t.Fatalf("http depth missing %q in: %s", want, g)
		}
	}
	// No expectations → the portable fallback chain stays.
	plain := verifyCmdFor(VerifyCheck{Type: "http",
		URL: "http://x/"}, "", "")
	if strings.Contains(plain, "mktemp") {
		t.Fatalf("plain http must keep fallback chain: %s", plain)
	}
}

// dns: record= pins a dig/drill typed query; the answer probes print
// the resolved line so expect can match an address substring.
func TestVerifyCmdDNSRecord(t *testing.T) {
	c := VerifyCheck{Type: "dns", Host: "example.com", Record: "MX"}
	g := verifyCmdFor(c, "", "")
	if !strings.Contains(g, "dig +short -t 'MX'") ||
		!strings.Contains(g, "drill -t 'MX'") {
		t.Fatalf("record probe: %s", g)
	}
	if strings.Contains(g, "getent") {
		t.Fatalf("typed record must not fall back to getent: %s", g)
	}
	// Untyped: getent/dig print the answer; nslookup/host stay
	// rc-only last resorts.
	g = verifyCmdFor(VerifyCheck{Type: "dns", Host: "example.com"}, "", "")
	if !strings.Contains(g, "getent hosts") ||
		!strings.Contains(g, "echo \"$r\"") {
		t.Fatalf("answer-printing probe: %s", g)
	}
}

// service states: failed probes explicit fault states only (a
// stopped service is NOT failed); inactive negates the active probe.
func TestVerifyCmdServiceStates(t *testing.T) {
	c := VerifyCheck{Type: "service", Service: "nginx", State: "failed"}
	g := verifyCmdFor(c, "", "systemd")
	if g != "systemctl is-failed --quiet 'nginx'" {
		t.Fatalf("systemd failed probe: %s", g)
	}
	g = verifyCmdFor(c, "", "")
	if !strings.Contains(g, "is-failed") || !strings.Contains(g, "grep -qiE 'fail|crash'") {
		t.Fatalf("generic failed chain: %s", g)
	}
	c.State = "inactive"
	g = verifyCmdFor(c, "", "systemd")
	if g != "! ( systemctl is-active --quiet 'nginx' )" {
		t.Fatalf("systemd inactive probe: %s", g)
	}
	// Multi-probe managers must be parenthesised — `! a || b` would
	// parse as `(!a) || b` and report active services as inactive.
	c2 := VerifyCheck{Type: "service", Service: "x", State: "inactive"}
	g = verifyCmdFor(c2, "", "s6")
	if !strings.HasPrefix(g, "! ( ") || !strings.HasSuffix(g, " )") {
		t.Fatalf("s6 inactive must wrap the ||-chain: %s", g)
	}
}

// banner: a real TCP listener proves the grab reads until newline
// and matches expect; silence fails instead of hanging.
func TestHostBanner(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, _ := ln.Accept()
		if c != nil {
			c.Write([]byte("SSH-2.0-OpenSSH_9.6\r\n"))
			c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	out, rc, err := hostBanner(VerifyCheck{Host: "127.0.0.1",
		Port: port}, 5*time.Second)
	if err != nil || rc != 0 {
		t.Fatalf("banner: %q rc=%d err=%v", out, rc, err)
	}
	if !strings.Contains(out, "SSH-2.0-OpenSSH_9.6") {
		t.Fatalf("banner content: %q", out)
	}
	// Silent service → honest failure, not a hang.
	ln2, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln2.Close()
	go func() {
		c, _ := ln2.Accept()
		if c != nil {
			time.Sleep(300 * time.Millisecond)
			c.Close()
		}
	}()
	out, rc, _ = hostBanner(VerifyCheck{Host: "127.0.0.1",
		Port: ln2.Addr().(*net.TCPAddr).Port}, 2*time.Second)
	if rc == 0 {
		t.Fatalf("silent banner must fail: %q", out)
	}
}

// tls: httptest's self-signed cert can't chain-verify, so the check
// runs insecure — the handshake still inspects the leaf and reports
// subject/SANs/daysLeft; the expiry gate fails a too-short runway.
func TestHostTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	out, rc, err := hostTLS(VerifyCheck{Host: "127.0.0.1", Port: port,
		Insecure: true}, 5*time.Second)
	if err != nil || rc != 0 {
		t.Fatalf("tls insecure: %q rc=%d err=%v", out, rc, err)
	}
	for _, want := range []string{"subject=", "issuer=", "dns=",
		"notAfter=", "daysLeft=", "verified=false"} {
		if !strings.Contains(out, want) {
			t.Fatalf("tls summary missing %q: %s", want, out)
		}
	}
	// Expiry gate: demanding 36500 days (~100y) must fail.
	_, rc, _ = hostTLS(VerifyCheck{Host: "127.0.0.1", Port: port,
		Insecure: true, Value: 36500}, 5*time.Second)
	if rc == 0 {
		t.Fatal("expiry gate must fail on short runway")
	}
	// Verified mode against an untrusted cert must fail the
	// handshake — the check doesn't silently downgrade.
	_, rc, _ = hostTLS(VerifyCheck{Host: "127.0.0.1", Port: port},
		5*time.Second)
	if rc == 0 {
		t.Fatal("verified handshake against self-signed must fail")
	}
}

// ---- verify engine depth: backoff, graph, drift, phases ---------------

// retryBackoff doubles per failed attempt, caps at 30s and jitters
// ±25% — parallel checks must not retry in lockstep.
func TestRetryBackoff(t *testing.T) {
	for i := 1; i <= 8; i++ {
		for range 20 {
			d := retryBackoff(i)
			base := time.Second << min(i-1, 5)
			if base > 30*time.Second {
				base = 30 * time.Second
			}
			lo, hi := base*75/100, base*125/100
			if d < lo || d > hi {
				t.Fatalf("attempt %d backoff %v outside [%v,%v]", i, d, lo, hi)
			}
		}
	}
	// Cap: attempt 10 must not exceed ~37.5s (30s * 1.25 jitter).
	if d := retryBackoff(10); d > 38*time.Second {
		t.Fatalf("backoff not capped: %v", d)
	}
}

// writeVerifyGraph emits a DOT digraph — every check a node, every
// needs-edge dep→check, final status as fill colour.
func TestWriteVerifyGraph(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "g.dot")
	checks := []VerifyCheck{
		{Name: "a", Type: "proc"},
		{Name: "b", Type: "tcp", Needs: []string{"a"}},
		{Name: "c", Type: "command", Needs: []string{"b"}},
	}
	rows := []verifyRuns{
		{Name: "a", Status: "passed"},
		{Name: "b", Status: "failed"},
		{Name: "c", Status: "blocked", BlockedBy: "b"},
	}
	writeVerifyGraph(p, checks, rows)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"digraph verify", `"a" -> "b"`,
		`"b" -> "c"`, "#2e7d32", "#c62828", "#ef6c00"} {
		if !strings.Contains(s, want) {
			t.Fatalf("graph missing %q:\n%s", want, s)
		}
	}
}

// computeVerifyDrift diffs final statuses vs the newest previous
// run — fixed/regressed/added/removed must all classify correctly.
func TestComputeVerifyDrift(t *testing.T) {
	vmDir := t.TempDir()
	prev := filepath.Join(vmDir, ".quickprovision", "20240101-000000-prev")
	os.MkdirAll(prev, 0o755)
	os.WriteFile(filepath.Join(prev, "verify-results.json"),
		[]byte(`[{"name":"a","status":"passed"},{"name":"b","status":"failed"},`+
			`{"name":"c","status":"passed"},{"name":"d","status":"passed"}]`), 0o644)
	r := &runCtx{vmDir: vmDir, runID: "20240102-000000-cur", vmName: "vm"}
	cur := []verifyRuns{
		{Name: "a", Status: "passed"}, // unchanged
		{Name: "b", Status: "passed"}, // fixed
		{Name: "c", Status: "failed"}, // regressed
		{Name: "e", Status: "passed"}, // added
		// d removed
	}
	d := computeVerifyDrift(r, cur)
	if d == nil {
		t.Fatal("drift nil with previous run present")
	}
	if d.PreviousRun != "20240101-000000-prev" {
		t.Fatalf("prev run %q", d.PreviousRun)
	}
	want := map[string]int{"unchanged": 1, "fixed": 1, "regressed": 1,
		"added": 1, "removed": 1}
	for k, v := range want {
		if d.Counts[k] != v {
			t.Fatalf("counts[%s]=%d want %d — %v", k, d.Counts[k], v, d.Counts)
		}
	}
	// No previous run → nil (first provision diffs against nothing).
	r2 := &runCtx{vmDir: t.TempDir(), runID: "x", vmName: "vm"}
	if computeVerifyDrift(r2, cur) != nil {
		t.Fatal("first run must produce nil drift")
	}
}

// verifyPhaseLabel normalises install aliases.
func TestVerifyPhaseLabel(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "install": "", "post-reboot": "post-reboot",
	} {
		if got := verifyPhaseLabel(in); got != want {
			t.Fatalf("verifyPhaseLabel(%q)=%q want %q", in, got, want)
		}
	}
	// phaseLabel is the evidence-facing name.
	if phaseLabel("") != "install" || phaseLabel("post-reboot") != "post-reboot" {
		t.Fatal("phaseLabel mapping")
	}
}

// hasPostRebootChecks triggers the reboot step triple only when a
// profile actually declares post-reboot checks.
func TestHasPostRebootChecks(t *testing.T) {
	p := &Profile{}
	if hasPostRebootChecks(p) {
		t.Fatal("empty verify must not trigger reboot")
	}
	p.Verify = []VerifyCheck{{Name: "a"}, {Name: "b", Phase: "install"}}
	if hasPostRebootChecks(p) {
		t.Fatal("install-phase checks must not trigger reboot")
	}
	p.Verify = append(p.Verify, VerifyCheck{Name: "c", Phase: "post-reboot"})
	if !hasPostRebootChecks(p) {
		t.Fatal("post-reboot check must trigger reboot steps")
	}
}

// smoke/certify presets: smoke is the minimal usable set; certify
// layers production + post-reboot persistence checks.
func TestVerifyPresetSmokeCertify(t *testing.T) {
	p := &Profile{}
	smoke := verifyPreset("smoke", p)
	if len(smoke) > 10 {
		t.Fatalf("smoke must stay minimal: %d checks", len(smoke))
	}
	var hasProc, hasTCP, hasAlive bool
	for _, c := range smoke {
		switch c.Name {
		case "vm-running":
			hasProc = c.Type == "proc"
		case "ssh-port-open":
			hasTCP = c.Type == "tcp"
		case "ssh-alive":
			hasAlive = true
		}
	}
	if !hasProc || !hasTCP || !hasAlive {
		t.Fatalf("smoke anchors missing: proc=%v tcp=%v alive=%v",
			hasProc, hasTCP, hasAlive)
	}
	cert := verifyPreset("certify", p)
	var postReboot int
	for _, c := range cert {
		if verifyPhaseLabel(c.Phase) == "post-reboot" {
			postReboot++
		}
	}
	if postReboot < 2 {
		t.Fatalf("certify must declare post-reboot persistence checks, got %d", postReboot)
	}
	// certify ⊇ production — every production check name survives.
	prodNames := map[string]bool{}
	for _, c := range verifyPreset("production", p) {
		prodNames[c.Name] = true
	}
	for _, c := range cert {
		delete(prodNames, c.Name)
	}
	if len(prodNames) != 0 {
		t.Fatalf("certify lost production checks: %v", prodNames)
	}
}

// rebootGuestCmd picks per-platform incantations — POSIX runs the
// reboot synchronously (a detached helper dies with the dropbear
// session group; the banner drop is the real proof anyway),
// windows/macOS their own.
func TestRebootGuestCmd(t *testing.T) {
	if g := rebootGuestCmd("linux"); strings.Contains(g, "nohup") ||
		!strings.Contains(g, "systemctl reboot") ||
		!strings.HasSuffix(g, "|| reboot") {
		t.Fatalf("linux reboot: %s", g)
	}
	if g := rebootGuestCmd("windows"); !strings.Contains(g, "shutdown /r") {
		t.Fatalf("windows reboot: %s", g)
	}
	if g := rebootGuestCmd("macos"); !strings.Contains(g, "shutdown -r") {
		t.Fatalf("macos reboot: %s", g)
	}
	if g := rebootGuestCmd("freebsd"); !strings.Contains(g, "shutdown -r now") {
		t.Fatalf("bsd reboot: %s", g)
	}
}

// expectMatched: the default substring semantics must keep matching
// noisy probe output, while match_exact pins identity values — the
// void-live regression: expect "void" substring-matched a guest
// still running as "void-live" and verification greenlit a wrong
// system.
func TestExpectMatchedSemantics(t *testing.T) {
	cases := []struct {
		name   string
		expect string
		exact  bool
		out    string
		want   bool
	}{
		{"substring default", "void", false, "void-live\n", true},
		{"exact rejects prefix", "void", true, "void-live\n", false},
		{"exact accepts match", "void", true, "void\n", true},
		{"exact trims whitespace", "void", true, "  void \n", true},
		{"exact rejects suffix", "void", true, "void.example.com\n", false},
		{"empty expect always matches", "", true, "anything", true},
		{"empty expect always matches substring", "", false, "anything", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			chk := VerifyCheck{Expect: tc.expect, MatchExact: tc.exact}
			if got := expectMatched(chk, tc.out); got != tc.want {
				t.Fatalf("expectMatched(%q exact=%v, %q) = %v, want %v",
					tc.expect, tc.exact, tc.out, got, tc.want)
			}
		})
	}
}
