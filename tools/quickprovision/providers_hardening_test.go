// providers_hardening_test.go — EPIC 15 security/robustness tests:
// seed-server allowlist (private key, logs, state never served),
// guest request logging, private-key cleanup at seal, SHA256SUMS
// integrity manifest, profile escaping for locale/machine fields,
// authorized_keys option-injection rejection, and timeout
// diagnostics.
package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- seed server confinement (QP-SEC-001/011) ----------------------------

// The FileServer must serve ONLY allowlisted payload basenames:
// id_ed25519 (ephemeral SSH private key), serial.log, run state and
// dotfiles are host-side material — before the allowlist the whole
// artDir was one GET away, including the private key.
func TestSeedServerAllowlist(t *testing.T) {
	dir := t.TempDir()
	// Sensitive files that must NEVER be served.
	for name, body := range map[string]string{
		"id_ed25519":    "PRIVATE KEY MATERIAL",
		"serial.log":    "guest console output",
		"events.jsonl":  `{"secret":"run state"}`,
		"state.json":    `{"state":1}`,
		"manifest.json": `{"manifest":1}`,
		".install-done": `{"done":true}`,
		"ks.cfg":        "install payload",
	} {
		if err := os.WriteFile(filepath.Join(dir, name),
			[]byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	port, srv, err := startSeedHTTPServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	for _, denied := range []string{
		"/id_ed25519", "/id_ed25519.pub", "/serial.log",
		"/events.jsonl", "/state.json", "/manifest.json",
		"/.install-done", "/http.log", "/", "/sub/ks.cfg",
		"/%2e%2e/profile.toml",
	} {
		resp, err := http.Get(base + denied)
		if err != nil {
			t.Fatalf("GET %s: %v", denied, err)
		}
		resp.Body.Close()
		if resp.StatusCode == 200 {
			t.Fatalf("GET %s served host-side file", denied)
		}
	}
	// Allowlisted payload still serves.
	resp, err := http.Get(base + "/ks.cfg")
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 64)
	n, _ := resp.Body.Read(b)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b[:n]), "payload") {
		t.Fatalf("ks.cfg status=%d body=%q", resp.StatusCode, b[:n])
	}
}

// Every guest fetch lands in http.log — method, path, status — the
// evidence QP-OBS-004/007 needs to reconstruct what the installer
// actually requested.
func TestSeedServerRequestLog(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ks.cfg"), []byte("x"), 0o644)
	port, srv, err := startSeedHTTPServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	http.Get(base + "/ks.cfg")
	http.Get(base + "/id_ed25519")     // denied — still logged
	time.Sleep(100 * time.Millisecond) // let the append land

	b, err := os.ReadFile(filepath.Join(dir, "http.log"))
	if err != nil {
		t.Fatalf("http.log: %v", err)
	}
	log := string(b)
	if !strings.Contains(log, "GET /ks.cfg 200") {
		t.Fatalf("http.log missing ks.cfg 200:\n%s", log)
	}
	if !strings.Contains(log, "GET /id_ed25519 404") {
		t.Fatalf("http.log missing denied 404:\n%s", log)
	}
}

// QP-SEC-012: http.log records r.URL.Path only — a guest (or a buggy
// installer) appending ?password=… to a seed URL must not land the
// secret in a published log.
func TestSeedServerLogOmitsQuerySecrets(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ks.cfg"), []byte("x"), 0o644)
	port, srv, err := startSeedHTTPServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	resp, err := http.Get(fmt.Sprintf(
		"http://127.0.0.1:%d/ks.cfg?token=S3CR3T-VALUE", port))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	time.Sleep(100 * time.Millisecond)
	b, err := os.ReadFile(filepath.Join(dir, "http.log"))
	if err != nil {
		t.Fatalf("http.log: %v", err)
	}
	if strings.Contains(string(b), "S3CR3T-VALUE") {
		t.Fatalf("query secret leaked into http.log:\n%s", b)
	}
	if !strings.Contains(string(b), "GET /ks.cfg 200") {
		t.Fatalf("http.log missing request:\n%s", b)
	}
}

// --- private-key lifecycle + integrity (QP-SEC-003/009) ------------------

// seal() must remove the ephemeral private key and leave a
// SHA256SUMS covering the remaining payloads — verifiable with
// sha256sum -c.
func TestSealRemovesKeyAndHashes(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = dir
	r.e = newEmitter("r", "vm", dir, dir, true)
	// Simulate the artifacts a finished run leaves behind.
	os.WriteFile(filepath.Join(dir, "id_ed25519"),
		[]byte("PRIVATE"), 0o600)
	os.WriteFile(filepath.Join(dir, "ks.cfg"), []byte("payload"), 0o644)
	os.WriteFile(filepath.Join(dir, "serial.log"), []byte("log"), 0o644)
	r.kp = &keypair{privPath: filepath.Join(dir, "id_ed25519")}

	if err := r.seal(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "id_ed25519")); !os.IsNotExist(err) {
		t.Fatal("private key must not survive seal()")
	}
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatalf("SHA256SUMS: %v", err)
	}
	s := string(sums)
	if !strings.Contains(s, "ks.cfg") || strings.Contains(s, "serial.log") ||
		strings.Contains(s, "id_ed25519") {
		t.Fatalf("SHA256SUMS wrong membership:\n%s", s)
	}
	// Verify the hash actually matches — not just a filename list.
	want := fmt.Sprintf("%x", sha256Of([]byte("payload")))
	if !strings.Contains(s, want+"  ks.cfg") {
		t.Fatalf("SHA256SUMS missing correct ks.cfg hash:\n%s", s)
	}
}

// seal() must hand back a launchable VM, not the headless automation
// launch: display/vnc_listen are dropped so the sealed conf falls
// through to the caller's display choice, while monitor/serial
// sockets stay for console plumbing.
func TestSealRestoresDisplay(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = dir
	r.e = newEmitter("r", "vm", dir, dir, true)
	conf := `guest_os="linux"
display="vnc"
vnc_listen="localhost:3"
monitor="socket"
serial="socket"
`
	if err := os.WriteFile(r.confPath, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.seal(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(r.confPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, gone := range []string{`display=`, `vnc_listen`} {
		if strings.Contains(got, gone) {
			t.Fatalf("sealed conf must not keep %s:\n%s", gone, got)
		}
	}
	for _, keep := range []string{`monitor="socket"`, `serial="socket"`} {
		if !strings.Contains(got, keep) {
			t.Fatalf("sealed conf must keep %s:\n%s", keep, got)
		}
	}
}

func sha256Of(b []byte) [32]byte {
	return sha256.Sum256(b)
}

// --- profile escaping (QP-SEC-004/005) ------------------------------------

// Locale/machine fields are sanitized at load: they land unquoted in
// shell (zoneinfo ln -sf), YAML answer files, Nix strings, kickstart
// and the quickemu conf — metacharacters must not survive.
func TestLoadProfileSanitizesLocale(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "loc.toml")
	os.WriteFile(conf, []byte(`
[system]
os = "linux"
release = "1"
[locale]
lang = "en_US.UTF-8\"; rm -rf /"
keyboard = "us\nEVIL"
timezone = "UTC; touch /tmp/pwned"
[machine]
ram = "4G\";evil"
disk_size = "50G\nINJECT"
boot = "efi"
`), 0o600)
	p, err := loadProfile(conf)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct{ name, got string }{
		{"lang", p.Locale.Lang}, {"keyboard", p.Locale.Keyboard},
		{"timezone", p.Locale.Timezone}, {"ram", p.Machine.RAM},
		{"disk_size", p.Machine.DiskSize}, {"boot", p.Machine.Boot},
	} {
		if strings.ContainsAny(f.got, "\"';\n\r`$(){}[]<>&|\\") {
			t.Fatalf("%s %q still carries shell metacharacters", f.name, f.got)
		}
	}
	// AUT-TOML-004: a hostile boot value that survives sanitization as
	// an invalid enum member is rejected outright — never reaches QEMU.
	raw, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(raw), `boot = "efi"`,
		`boot = "efi\";evil"`, 1)
	badPath := filepath.Join(t.TempDir(), "bad.toml")
	if err := os.WriteFile(badPath, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadProfile(badPath); err == nil ||
		!strings.Contains(err.Error(), "machine.boot") {
		t.Fatalf("hostile boot must fail validation, got %v", err)
	}
	if p.Locale.Lang != "en_US.UTF-8rm-rf" {
		t.Fatalf("lang %q", p.Locale.Lang)
	}
	// '/' survives — it is legitimate zoneinfo syntax (Europe/Madrid).
	if p.Locale.Timezone != "UTCtouch/tmp/pwned" {
		t.Fatalf("timezone %q", p.Locale.Timezone)
	}
	if p.Machine.RAM != "4Gevil" {
		t.Fatalf("ram %q", p.Machine.RAM)
	}
}

// authorized_keys option injection: "command=" prefixes, embedded
// newlines and multi-line smuggling must be dropped — only the
// strict "type base64 [comment]" shape survives (leading whitespace
// is trimmed first and is harmless: it carries no options).
func TestCleanSSHKeysRejectsOptions(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "keys.toml")
	os.WriteFile(conf, []byte(`
[system]
os = "linux"
release = "1"
[identity]
ssh_authorized_keys = [
  "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKx good@example",
  "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKx deploy key (prod)",
  "command=\"id\" ssh-ed25519 AAAA injected",
  "environment=\"PATH=/x\" ssh-rsa AAAA injected2",
  "ssh-ed25519 AAAA\nssh-ed25519 BBBB newline",
  "ssh-ed25519 AAAA x\"; touch /tmp/pwn; \"",
  "ssh-ed25519 AAAA $(id)",
  "ssh-ed25519 AAAA x'; id; '",
]
`), 0o600)
	p, err := loadProfile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Identity.SSHAuthorizedKeys) != 2 {
		t.Fatalf("keys %v — only the strict shape may survive", p.Identity.SSHAuthorizedKeys)
	}
	if !strings.HasPrefix(p.Identity.SSHAuthorizedKeys[0], "ssh-ed25519 AAAA") {
		t.Fatalf("surviving key %q", p.Identity.SSHAuthorizedKeys[0])
	}
	if p.Identity.SSHAuthorizedKeys[1] != "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKx deploy key (prod)" {
		t.Fatalf("comment charset key %q", p.Identity.SSHAuthorizedKeys[1])
	}
}

// Password CR/LF is stripped — it is typed verbatim into serial
// dialogs where a newline injects extra answers.
func TestLoadProfileStripsPasswordNewlines(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "pw.toml")
	os.WriteFile(conf, []byte(`
[system]
os = "linux"
release = "1"
[identity]
password = "line1\nline2\rline3"
`), 0o600)
	p, err := loadProfile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if p.Identity.Password != "line1line2line3" {
		t.Fatalf("password %q", p.Identity.Password)
	}
}

// Harvester's config.yaml quotes the cleartext password — a password
// containing ': ' or a quote must not break the YAML structure.
func TestHarvesterPasswordYAMLQuoted(t *testing.T) {
	var p Profile
	p.Identity.Username = "admin"
	p.Identity.Hostname = "hv1"
	p.Identity.Password = `p:a"ss\word`
	out := renderHarvesterConfig(&p, "hash", []string{"ssh-ed25519 AAAA"})
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "  password:") {
			if !strings.HasPrefix(strings.TrimSpace(line), `password: "`) {
				t.Fatalf("password not YAML-quoted: %q", line)
			}
			if !strings.Contains(line, `p:a\"ss\\word`) {
				t.Fatalf("password not escaped: %q", line)
			}
			return
		}
	}
	t.Fatal("password line missing")
}

// --- timeout diagnostics (QP-OBS-007) -------------------------------------

// A completion timeout must carry the last serial output and last
// seed requests — "timed out" alone is undebuggable.
func TestAwaitInstallTimeoutDiagnostics(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte("boot\ninstalling packages\nLASTLINE-MARKER\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "http.log"),
		[]byte("2026-01-01 GET /ks.cfg 200\n2026-01-01 GET /done 404\n"), 0o644)
	var p Profile
	p.Automation.InstallTimeoutMin = 0 // zero deadline → instant timeout
	// ubuntuDesktopAutoinstall is completeSerial WITHOUT a
	// serialDriver — it takes the awaitSerialMarker path (openbsd
	// and flatcar would route into driveInstall instead).
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p,
		prov: &ubuntuDesktopAutoinstall{}}
	err := r.awaitInstall(context.Background())
	if err == nil {
		t.Fatal("expected timeout error")
	}
	for _, want := range []string{
		"last serial output", "LASTLINE-MARKER",
		"last seed requests", "/ks.cfg 200",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("diagnostics missing %q:\n%v", want, err)
		}
	}
}
