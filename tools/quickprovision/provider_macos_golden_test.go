package main

// provider_macos_golden_test.go: metadata, provider selection, conf
// preparation and the guest bootstrap script for the pre-imaged
// cocoon-macos golden path.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The golden guest is already installed: a single launch, no second
// boot, no interactive installer, poweroff completion — the same shape
// as nocloud-image/coreos-ignition.
func TestMacosGoldenMeta(t *testing.T) {
	m := &macosGolden{}
	if m.id() != "macos-golden" {
		t.Fatalf("id=%q", m.id())
	}
	if m.needsSecondBoot() || m.interactive() {
		t.Fatal("golden must be a single non-interactive launch")
	}
	if m.completion().kind != completePoweroff {
		t.Fatal("golden completes via guest poweroff")
	}
	var _ sshBootstrapper = m // must implement the credential bridge
	// Installer-media keys must be dropped so a stray conf can't boot
	// recovery/seed media over the installed disk.
	for _, k := range []string{"seed", "iso", "fixed_iso", "keep_media",
		"kernel", "initrd", "boot_args"} {
		found := false
		for _, g := range m.dropConfKeys() {
			if g == k {
				found = true
			}
		}
		if !found {
			t.Fatalf("dropConfKeys missing %q: %v", k, m.dropConfKeys())
		}
	}
}

// macos golden-<release> variants must resolve to the golden provider,
// not the recovery one and never "visual".
func TestMacosGoldenProviderSelected(t *testing.T) {
	var p Profile
	p.System.OS = "macos"
	p.System.Release = "golden-sequoia"
	if got := inferProvider(&p); got != "macos-golden" {
		t.Fatalf("inferProvider=%q want macos-golden", got)
	}
	// inferProvider's answer lands in automation.provider; pickProvider
	// then resolves the registered ctor.
	p.Automation.Provider = inferProvider(&p)
	prov, err := pickProvider(&p)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := prov.(*macosGolden); !ok {
		t.Fatalf("provider %T, want *macosGolden", prov)
	}
}

// sshUser is the profile account — the bootstrap creates it (or reuses
// the image's built-in cocoon when the profile asks for it).
func TestMacosGoldenSSHUser(t *testing.T) {
	m := &macosGolden{}
	var p Profile
	p.Identity.Username = "cocoon"
	if got := m.sshUser(&p); got != "cocoon" {
		t.Fatalf("sshUser=%q", got)
	}
}

// prepare() must pin the Skylake-Client CPU recipe, actively drop the
// installer/seed keys and drop the rendered setup script into artDir.
func TestMacosGoldenPrepare(t *testing.T) {
	dir := t.TempDir()
	art := filepath.Join(dir, "art")
	if err := os.MkdirAll(art, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "vm.conf")
	// A conf carrying the keys prepare must neutralise.
	seed := filepath.Join(dir, "vm", "seed.iso")
	if err := os.WriteFile(conf, []byte(
		"guest_os=\"macos\"\n"+
			"seed=\""+seed+"\"\n"+
			"iso=\"vm/installer.iso\"\n"+
			"keep_media=\"1\"\n"+
			"macos_release=\"sequoia\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	kp, err := genKeypair(art)
	if err != nil {
		t.Fatal(err)
	}
	var p Profile
	p.Identity.Username = "cocoon"
	p.Identity.Hostname = "macos-golden"
	p.Machine.RAM = "4G"
	p.Machine.CPUs = 2
	r := &runCtx{
		artDir: art, vmDir: dir, vmName: "vm", confPath: conf,
		e: newEmitter("r", "vm", dir, art, true), p: &p, kp: kp, sshPort: 22,
	}
	if err := (&macosGolden{}).prepare(r); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	got := readConf(t, conf)
	if got["macos_cpu"] != macosGoldenCPU {
		t.Fatalf("macos_cpu=%q want the Skylake recipe", got["macos_cpu"])
	}
	for _, k := range []string{"seed", "iso", "keep_media"} {
		if _, present := got[k]; present {
			t.Fatalf("%s must be dropped, conf still has %q", k, got[k])
		}
	}
	// The guest script must exist and carry the run key + identity.
	script, err := os.ReadFile(filepath.Join(art, "macgolden-setup.sh"))
	if err != nil {
		t.Fatalf("setup script not written: %v", err)
	}
	if !strings.Contains(string(script), "ssh-ed25519") &&
		!strings.Contains(string(script), "USER=\"cocoon\"") {
		t.Fatal("setup script missing run key or user")
	}
}

// renderMacGoldenSetup substitutes every placeholder — no {{…}} may
// survive into the guest script.
func TestRenderMacGoldenSetup(t *testing.T) {
	var p Profile
	p.Identity.Username = "cocoon"
	p.Identity.Hostname = "golden-box"
	p.Identity.Password = "s3cret"
	p.Identity.AllowPwAuth = false
	p.Identity.SSHAuthorizedKeys = []string{"ssh-rsa AAAAextra"}
	out := renderMacGoldenSetup(&p, "ssh-ed25519 AAAArunkey")
	for _, bad := range []string{"{{USER}}", "{{HOST}}", "{{PUBKEYS}}",
		"{{PASSWORD}}", "{{ALLOW_PW}}", "{{BOOTSTRAP_USER}}",
		"{{BOOTSTRAP_SSHD}}"} {
		if strings.Contains(out, bad) {
			t.Fatalf("unsubstituted %s in script", bad)
		}
	}
	for _, want := range []string{
		`USER='cocoon'`, `HOST='golden-box'`, `PASS='s3cret'`,
		`ALLOW_PW=no`, "ssh-ed25519 AAAArunkey", "ssh-rsa AAAAextra",
		"dscl localhost", "authorized_keys", "NOPASSWD",
		// sshd drop-in keeps password auth for the bootstrap account so a
		// resumed bootstrap-ssh can re-authenticate as cocoon. The Match
		// line is a printf %s fed by the {{BOOTSTRAP_SSHD}} arg.
		"Match User %s", "PasswordAuthentication yes", "Match all",
		`"cocoon"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("script missing %q", want)
		}
	}
	// The run key must come before profile keys in authorized_keys.
	if strings.Index(out, "AAAArunkey") > strings.Index(out, "AAAAextra") {
		t.Fatal("run key must precede profile keys")
	}
}

// bootstrapSSH fails fast (before any network wait) when the rendered
// script is absent — a prepare/launch ordering bug surfaces as an
// error, not a silent skip.
func TestMacosGoldenBootstrapMissingScript(t *testing.T) {
	dir := t.TempDir()
	var p Profile
	kp, err := genKeypair(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := &runCtx{
		artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, kp: kp, sshPort: 1,
	}
	if err := (&macosGolden{}).bootstrapSSH(context.Background(), r); err == nil {
		t.Fatal("bootstrapSSH should fail without the setup script")
	}
}

// readConf parses key="value" lines into a map for assertions.
func readConf(t *testing.T, path string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		kv := strings.SplitN(l, "=", 2)
		if len(kv) == 2 {
			m[strings.TrimSpace(kv[0])] = strings.Trim(strings.TrimSpace(kv[1]), `"`)
		}
	}
	return m
}

// bootstrapSSHBudget drives the whole guest-side bootstrap against
// the in-process sshd: TCP probe → password login → script staging
// (stdin visible) → sudo exec → cleanup. The budget seam keeps the
// deadline paths testable in milliseconds.
func TestMacosGoldenBootstrapSSH(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho golden-setup\n"
	if err := os.WriteFile(filepath.Join(dir, "macgolden-setup.sh"),
		[]byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	var staged []byte
	var cmds []string
	srv := startSSHServerPassword(t, nil)
	srv.handlerIO = func(cmd string, stdin []byte) (string, int) {
		cmds = append(cmds, cmd)
		if strings.Contains(cmd, "cat > /tmp/qp-goldensetup.sh") {
			staged = append([]byte(nil), stdin...)
			return "", 0
		}
		return "", 0
	}
	var p Profile
	p.Automation.SSHTimeoutMin = 1
	r := &runCtx{
		artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, sshPort: srv.port(),
	}
	if err := (&macosGolden{}).bootstrapSSHBudget(
		context.Background(), r, 30*time.Second); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if string(staged) != script {
		t.Fatalf("staged script = %q", staged)
	}
	// The sudo exec must carry the bootstrap password, shell-quoted.
	var sawSudo bool
	for _, c := range cmds {
		if strings.Contains(c, "sudo -S") &&
			strings.Contains(c, "qp-goldensetup.sh") {
			sawSudo = true
		}
	}
	if !sawSudo {
		t.Fatalf("no sudo exec in %v", cmds)
	}
	// Staging + sudo + cleanup all ran.
	if len(cmds) != 3 {
		t.Fatalf("commands = %v", cmds)
	}
}

// sshd never answers TCP → the wait loop exhausts the budget and
// reports the last dial error.
func TestMacosGoldenBootstrapUnreachable(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "macgolden-setup.sh"),
		[]byte("#!/bin/sh\n"), 0o644)
	var p Profile
	// Port 1 is privileged/closed — dial refuses instantly.
	r := &runCtx{
		artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, sshPort: 1,
	}
	err := (&macosGolden{}).bootstrapSSHBudget(
		context.Background(), r, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("err = %v", err)
	}
}

// TCP answers but password auth is unavailable (pubkey-only server)
// → the login loop exhausts its budget with the auth error.
func TestMacosGoldenBootstrapLoginFail(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "macgolden-setup.sh"),
		[]byte("#!/bin/sh\n"), 0o644)
	srv := startSSHServer(t, func(string) (string, int) { return "", 0 })
	var p Profile
	r := &runCtx{
		artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, sshPort: srv.port(),
	}
	err := (&macosGolden{}).bootstrapSSHBudget(
		context.Background(), r, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "bootstrap login") {
		t.Fatalf("err = %v", err)
	}
}

// A cancelled context aborts both wait loops with ctx.Err.
func TestMacosGoldenBootstrapCtxCancel(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "macgolden-setup.sh"),
		[]byte("#!/bin/sh\n"), 0o644)
	var p Profile
	r := &runCtx{
		artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, sshPort: 1,
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (&macosGolden{}).bootstrapSSHBudget(
		ctx, r, time.Minute); err == nil {
		t.Fatal("cancelled ctx should error")
	}
}
