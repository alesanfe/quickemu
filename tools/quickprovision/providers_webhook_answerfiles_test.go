// providers_webhook_answerfiles_test.go — EPIC 10-11 offline tests: proxmox
// webhook completion + seed-server /done endpoint, Windows
// autounattend XML validation/escaping, visual provider contract,
// and the profile identity sanitisation that keeps answer-file
// renderers injection-free.
package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- webhook completion (QP-PRO-006/007 offline slice) -----------------

// A .install-done marker in the artifacts dir completes the run —
// shutdownVM is a no-op without ssh/pid, waitPIDGone sees no pidfile.
func TestAwaitWebhookMarker(t *testing.T) {
	dir := t.TempDir()
	var p Profile
	kp, err := genKeypair(filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p,
		prov: &proxmoxAutoInstall{}, kp: kp, sshPort: 1}
	if err := os.WriteFile(filepath.Join(dir, ".install-done"),
		[]byte(`{"stage":"done"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.awaitWebhook(context.Background(), time.Minute); err != nil {
		t.Fatalf("marker present but awaitWebhook: %v", err)
	}
}

// A guest that powered itself off (dead pid in the pidfile) also
// completes — reboot-mode=poweroff honoured by the installer.
func TestAwaitWebhookGuestPoweroff(t *testing.T) {
	dir := t.TempDir()
	var p Profile
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, prov: &proxmoxAutoInstall{}}
	dead := deadPID(t)
	if err := os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(dead)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.awaitWebhook(context.Background(), time.Minute); err != nil {
		t.Fatalf("guest poweroff but awaitWebhook: %v", err)
	}
}

// A missing pidfile means the VM never launched — return nil rather
// than burning the webhook timeout.
func TestAwaitWebhookNoPidfile(t *testing.T) {
	dir := t.TempDir()
	var p Profile
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, prov: &proxmoxAutoInstall{}}
	if err := r.awaitWebhook(context.Background(), time.Minute); err != nil {
		t.Fatalf("no pidfile should complete cleanly: %v", err)
	}
}

// Live guest + no marker + ctx cancel → bounded ctx error, not a hang.
func TestAwaitWebhookCtxCancel(t *testing.T) {
	dir := t.TempDir()
	var p Profile
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer sleeper.Process.Kill()
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, prov: &proxmoxAutoInstall{}}
	if err := os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(sleeper.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := r.awaitWebhook(ctx, time.Hour); err == nil {
		t.Fatal("cancelled ctx must error")
	}
}

// The deadline path itself: live guest, marker never arrives → the
// exact "no install-done webhook" error after the timeout.
func TestAwaitWebhookDeadline(t *testing.T) {
	dir := t.TempDir()
	var p Profile
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer sleeper.Process.Kill()
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, prov: &proxmoxAutoInstall{}}
	if err := os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(sleeper.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	// One 5s poll tick then the deadline fires.
	err := r.awaitWebhook(context.Background(), 5200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "no install-done webhook") {
		t.Fatalf("err=%v want webhook deadline", err)
	}
}

// --- proxmox interactive prompts (EULA) ---------------------------------

// answerSerialPrompts must answer only NEW serial output: bytes before
// serMark are stale scrollback and must never fire a keystroke.
func TestAnswerSerialPrompts(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "serial.log")
	stale := "old boot <I agree> scrollback\n"
	if err := os.WriteFile(log, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	var p Profile
	r := &runCtx{artDir: dir, serMark: int64(len(stale)),
		e: newEmitter("r", "vm", dir, dir, true), p: &p}
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	r.ser = &serialTap{}
	r.ser.set(c1)
	// Fresh chunk: an ANSI frame carrying the EULA button.
	f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\x1b[?1049h frame <Abort> <I agree>\x1b[24;1H\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 16)
		n, _ := c2.Read(buf)
		got <- string(buf[:n])
	}()
	r.answerSerialPrompts(log, []serialExpect{
		{pattern: `I agree`, keys: "\r", settle: 0}})
	select {
	case s := <-got:
		if s != "\r" {
			t.Fatalf("keystrokes %q want CR", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("prompt matched but no keystrokes written")
	}
	if r.serMark <= int64(len(stale)) {
		t.Fatal("serMark did not advance past the match")
	}
	// A second pass over the same frame must not re-fire — the match
	// was consumed through its line.
	_ = c2.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	r.answerSerialPrompts(log, []serialExpect{
		{pattern: `I agree`, keys: "\r", settle: 0}})
	buf := make([]byte, 16)
	if n, err := c2.Read(buf); err == nil && n > 0 {
		t.Fatalf("prompt re-fired on consumed output: %q", buf[:n])
	}
}

// awaitWebhookPrompts answers a pending EULA while the completion
// watch runs — here ctx cancel ends the wait after the reply lands.
func TestAwaitWebhookPromptsAnswersEULA(t *testing.T) {
	dir := t.TempDir()
	var p Profile
	p.Automation.InstallTimeoutMin = 5
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer sleeper.Process.Kill()
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, prov: &proxmoxAutoInstall{}}
	if err := os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte("TUI frame <Abort> <I agree>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(sleeper.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	r.ser = &serialTap{}
	r.ser.set(c1)
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 16)
		n, _ := c2.Read(buf)
		got <- string(buf[:n])
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(500 * time.Millisecond)
		cancel()
	}()
	err := r.awaitWebhookPrompts(ctx, time.Hour, []serialExpect{
		{pattern: `I agree`, keys: "\r", settle: 0}})
	if err == nil {
		t.Fatal("cancelled ctx must error")
	}
	select {
	case s := <-got:
		if s != "\r" {
			t.Fatalf("EULA keystrokes %q want CR", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EULA prompt never answered during webhook wait")
	}
}

// A resumed await-install has no live serial console (r.ser nil —
// launch was skipped): driveInstall must not touch the tap, just take
// the completion watch which reads the missing pidfile as done.
func TestProxmoxDriveInstallNoSerial(t *testing.T) {
	dir := t.TempDir()
	var p Profile
	p.Automation.InstallTimeoutMin = 5
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, prov: &proxmoxAutoInstall{}}
	if err := (&proxmoxAutoInstall{}).driveInstall(
		context.Background(), r); err != nil {
		t.Fatalf("nil serial tap must take the webhook path: %v", err)
	}
}

// --- seed HTTP server: file-serving confinement -------------------------
// (/done endpoint itself is covered by TestSeedServerDoneEndpoint in
// providers_runtime_test.go.)

// The file server must serve payloads but never escape the artifact
// dir: ../ traversal and encoded-dotdot both land on 404/redirect,
// never on host files.
func TestSeedServerTraversal(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ks.cfg"), []byte("payload"), 0o644)
	port, srv, err := startSeedHTTPServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	// Legit fetch works.
	resp, err := http.Get(base + "/ks.cfg")
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 64)
	n, _ := resp.Body.Read(b)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b[:n]) != "payload" {
		t.Fatalf("ks.cfg fetch status=%d body=%q", resp.StatusCode, b[:n])
	}

	for _, p := range []string{"/../etc/passwd", "/%2e%2e/%2e%2e/etc/passwd",
		"/..%2f..%2fetc%2fpasswd", "/ks.cfg/../../etc/passwd"} {
		resp, err := http.Get(base + p)
		if err != nil {
			continue // client-side path cleaning may refuse first
		}
		body := make([]byte, 4096)
		n, _ := resp.Body.Read(body)
		resp.Body.Close()
		if resp.StatusCode == 200 && strings.Contains(string(body[:n]), "root:") {
			t.Fatalf("traversal %q served host file", p)
		}
	}
}

// --- proxmox answer files ------------------------------------------------

// answer.toml must parse as real TOML and carry the webhook URL the
// installer POSTs to — a malformed answer file means a silent
// interactive fallback on real media.
func TestProxmoxAnswerTOML(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed — TOML check unavailable")
	}
	var p Profile
	p.Identity.Username = "dev"
	p.Locale.Lang = "es_ES.UTF-8"
	p.Locale.Keyboard = "es"
	p.Locale.Timezone = "Europe/Madrid"
	ans := renderProxmoxAnswer(&p, "$6$salt$hash",
		[]string{"ssh-ed25519 AAAA", "ssh-ed25519 BBBB"}, 4321)
	script := `import sys, tomllib
d = tomllib.loads(sys.stdin.read())
assert d["global"]["fqdn"] == "quickprovision.local"
assert d["global"]["keyboard"] == "es"
assert d["global"]["country"] == "es"
assert d["global"]["timezone"] == "Europe/Madrid"
assert d["global"]["root-password-hashed"] == "$6$salt$hash"
assert d["global"]["root-ssh-keys"] == ["ssh-ed25519 AAAA", "ssh-ed25519 BBBB"]
assert d["global"]["reboot-mode"] == "power-off"
assert d["network"]["source"] == "from-dhcp"
assert d["disk-setup"]["filesystem"] == "ext4"
assert d["first-boot"]["ordering"] == "network-online"
assert d["first-boot"]["source"] == "from-iso"
assert "url" not in d["first-boot"]
assert d["post-installation-webhook"]["url"] == "http://10.0.2.2:4321/done"
`
	cmd := exec.Command(py, "-c", script)
	cmd.Stdin = strings.NewReader(ans)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("answer.toml invalid: %v\n%s\n---\n%s", err, out, ans)
	}
}

// firstboot.sh must be POSIX-sh clean (bash -n) and the hostname must
// be quoted — an unquoted hostname is a shell injection into the
// guest's root context.
func TestProxmoxFirstbootSyntax(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed — syntax check unavailable")
	}
	var p Profile
	p.Identity.Hostname = "vm-host"
	fb := renderProxmoxFirstboot(&p, []string{"ssh-ed25519 AAAA"})
	dir := t.TempDir()
	f := filepath.Join(dir, "firstboot.sh")
	if err := os.WriteFile(f, []byte(fb), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bash, "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("firstboot.sh syntax: %v\n%s", err, out)
	}
	if !strings.Contains(fb, "set-hostname 'vm-host'") {
		t.Fatalf("hostname not single-quoted in firstboot:\n%s", fb)
	}
	if !strings.Contains(fb, "ssh-ed25519 AAAA") {
		t.Fatal("pubkey missing from authorized_keys heredoc")
	}
}

// --- Windows autounattend ------------------------------------------------

// The rendered XML must be well-formed even with hostile profile
// characters — xmlEscape covers & < > " ' in every interpolated
// field, and a real parser must accept the document.
func TestAutounattendXMLEscape(t *testing.T) {
	var p Profile
	p.Identity.Username = `ad&m<in>'"`
	p.Identity.Hostname = `ho"st&<x>`
	p.Identity.Password = `p@ss"w&rd<`
	p.System.OS = "windows"
	p.System.Release = "11"
	p.Locale.Lang = "en_US.UTF-8"
	doc := renderAutounattend(&p, "ssh-ed25519 AAAA")

	// Well-formedness via a real XML parser.
	dec := xml.NewDecoder(strings.NewReader(doc))
	for {
		if _, err := dec.Token(); err != nil {
			if err.Error() == "EOF" {
				break
			}
			t.Fatalf("autounattend.xml not well-formed: %v", err)
		}
	}
	// Hostile chars must appear escaped, never raw.
	for _, bad := range []string{`ho"st`, `ad&m`, `p@ss"w`} {
		if strings.Contains(doc, "<ComputerName>"+bad) ||
			strings.Contains(doc, ">"+bad+"<") {
			t.Fatalf("unescaped %q in XML", bad)
		}
	}
	for _, want := range []string{"&quot;", "&amp;", "&lt;", "&apos;"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("missing entity %s", want)
		}
	}
	// Structure pins: the passes a Windows install needs.
	for _, want := range []string{
		`pass="windowsPE"`, `pass="offlineServicing"`,
		`pass="generalize"`, `pass="specialize"`,
		"Microsoft-Windows-Setup", "WillWipeDisk",
		"FirstLogonCommands", "EnableLUA",
	} {
		if !strings.Contains(doc, want) {
			t.Fatalf("autounattend missing %q", want)
		}
	}
}

// Windows Server eval media must install unattended: the answer file
// pins the eval image index, omits the UserData product key (a GVLK
// there filters the image list to zero), and picks an OpenSSH path the
// release actually supports — 2016 predates the in-box capability and
// needs the Win32-OpenSSH MSI. The rendered XML must stay well-formed
// for every server release.
func TestAutounattendServerReleases(t *testing.T) {
	for _, tc := range []struct {
		release     string
		wantOpenSSH string
		wantAbsent  string
	}{
		// Every server release uses the Win32-OpenSSH MSI — the
		// OpenSSH.Server FoD capability proved unreliable on real
		// eval media (Windows-Update dependency, no sshd on 2019).
		{"2016", "OpenSSH-Win64-v9.8.3.0.msi", "Add-WindowsCapability"},
		{"2019", "OpenSSH-Win64-v9.8.3.0.msi", "Add-WindowsCapability"},
		{"2022", "OpenSSH-Win64-v9.8.3.0.msi", "Add-WindowsCapability"},
	} {
		var p Profile
		p.Identity.Username = "Admin"
		p.Identity.Hostname = "srv" + tc.release
		p.Identity.Password = "Quickemu#2026"
		p.System.OS = "windows-server"
		p.System.Release = tc.release
		p.Locale.Lang = "en_US.UTF-8"
		doc := renderAutounattend(&p, "ssh-ed25519 AAAA")

		dec := xml.NewDecoder(strings.NewReader(doc))
		for {
			if _, err := dec.Token(); err != nil {
				if err.Error() == "EOF" {
					break
				}
				t.Fatalf("server %s XML not well-formed: %v", tc.release, err)
			}
		}
		// FirstLogonCommands carry shell CommandLines — semantic
		// tokens (MSI name, capability cmdlet) live in the unescaped
		// command text, not just the raw XML.
		haystack := doc + "\n" + strings.Join(commandLines(t, doc), "\n")
		for _, want := range []string{
			"/IMAGE/INDEX", "<Value>4</Value>",
			tc.wantOpenSSH, "shutdown /s",
		} {
			if !strings.Contains(haystack, want) {
				t.Fatalf("server %s autounattend missing %q", tc.release, want)
			}
		}
		if tc.wantAbsent != "" && strings.Contains(haystack, tc.wantAbsent) {
			t.Fatalf("server %s autounattend has %q", tc.release, tc.wantAbsent)
		}
		// Eval media gets no UserData product key — a volume-channel
		// GVLK filters the setup image list to "No images available".
		if strings.Contains(doc, "<AcceptEula>true</AcceptEula>\n        <FullName>Admin</FullName>\n        <Organization>Quickemu Project</Organization>\n        <ProductKey>") {
			t.Fatalf("server %s leaked a UserData ProductKey", tc.release)
		}
	}
}

// --- identity sanitisation (EPIC 15 seed) --------------------------------

// loadProfile must scrub explicit identity fields — they land
// unquoted in shell (proxmox firstboot, preseed late_command), Nix
// attrnames, sudoers paths and JSON answer files.
func TestLoadProfileSanitizesIdentity(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "evil.toml")
	os.WriteFile(conf, []byte(`
[profile]
name = "evil"
[system]
os = "linux"
release = "1"
[identity]
hostname = "Bad;Host Name$(x)"
username = "Bad User;rm -rf"
`), 0o600)
	p, err := loadProfile(conf)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{";", " ", "$", "(", ")", "/"} {
		if strings.ContainsAny(p.Identity.Hostname, bad) {
			t.Fatalf("hostname %q still has %q", p.Identity.Hostname, bad)
		}
		if strings.ContainsAny(p.Identity.Username, bad) {
			t.Fatalf("username %q still has %q", p.Identity.Username, bad)
		}
	}
	// ';' and '$()' are dropped outright; ' ' maps to '-' — the result
	// is whatever DNS-safe residue remains.
	if p.Identity.Hostname != "badhost-namex" {
		t.Fatalf("hostname %q", p.Identity.Hostname)
	}
	if p.Identity.Username != "bad-userrm--rf" {
		t.Fatalf("username %q", p.Identity.Username)
	}
}

// safeUsername edge cases: digit-first gets a prefix, empty collapses,
// 32-char cap holds.
func TestSafeUsernameEdges(t *testing.T) {
	for in, want := range map[string]string{
		"9lives":                      "u9lives",
		"":                            "user",
		"!!!":                         "user",
		"John.Doe":                    "john-doe",
		"a_b-c9":                      "a_b-c9",
		"x" + strings.Repeat("y", 40): "x" + strings.Repeat("y", 31),
	} {
		if got := safeUsername(in); got != want {
			t.Fatalf("safeUsername(%q)=%q want %q", in, got, want)
		}
	}
}

// --- visual provider ------------------------------------------------------

// The visual provider's plan ends at launch — no await-install,
// reconfigure or second boot — and prepare wires the display/serial
// sockets plus the ssh forward the user will need post-install.
func TestVisualProviderPlanAndPrepare(t *testing.T) {
	v := &visualProvider{}
	steps := planSteps(v, &Profile{})
	if len(steps) != 4 || steps[len(steps)-1] != "launch" {
		t.Fatalf("visual plan %v — must end at launch", steps)
	}
	for _, s := range steps {
		if s == "await-install" || s == "reconfigure" {
			t.Fatalf("visual plan contains %q", s)
		}
	}

	r, dir := testRunCtx(t)
	r.artDir = dir
	r.e = newEmitter("r", "vm", dir, dir, true)
	r.sshPort = 2222
	if err := v.prepare(r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`monitor="socket"`, `serial="socket"`, `ram="4G"`,
		`cpu_cores="2"`, `port_forwards="2222:22"`,
	} {
		b, _ := os.ReadFile(r.confPath)
		if !strings.Contains(string(b), want) {
			t.Fatalf("conf missing %q:\n%s", want, b)
		}
	}
}
