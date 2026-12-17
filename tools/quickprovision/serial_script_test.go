// serial_script_test.go — EPIC 8-9 serial-protocol edge-case tests:
// the driveSerialScript login dance, prompt-spec matching semantics
// (fragmented appends, ANSI, CRLF, backspace), strictly-ordered
// consumption via serMark, guest-exit fast-fail, bounded ctx failure,
// and the resume echo-wrap case.
package main

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// deadPID returns a pid that is guaranteed reaped — waitSerialMatch
// must fast-fail on it instead of polling until the deadline.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("spawn: %v", err)
	}
	return cmd.Process.Pid
}

// The login dance: a getty "login:" with no shell prompt must get
// the provider's loginReply on the wire BEFORE install.sh — and a
// credentialed login (void: user then password) goes out as TWO
// writes: the password only after the getty's Password: prompt,
// because a "user\npass\n" blob loses the second line to the
// login→password input flush (Password: idled 60s → "login:
// timed out"). Pre-fix the branch compared the raw regex text with
// strings.Contains so "artixiso login:|login:" never matched
// literally and the reply was never sent — the install hung at the
// login prompt. (artix moved to the HMP/VGA channel; void-xbps now
// carries the split-credential case.)
func TestDriveSerialScriptLoginDance(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "void-live login:")
	errCh := make(chan error, 1)
	go func() { errCh <- (&voidXbps{}).driveInstall(ctx, r) }()

	if got := readSerial(t, c2); got != "root\n" {
		t.Fatalf("login reply %q want %q", got, "root\\n")
	}
	// Getty raises Password: — only then does the password go out.
	appendSerial(t, r, "Password:")
	if got := readSerial(t, c2); got != "voidlinux\n" {
		t.Fatalf("password reply %q want %q", got, "voidlinux\\n")
	}
	// Guest accepts credentials and prints its prompt.
	appendSerial(t, r, "root@void-live ~]#")
	cmd := readSerial(t, c2)
	if !strings.Contains(cmd, "install.sh | sh") || !strings.Contains(cmd, "1234") {
		t.Fatalf("install cmd %q lacks install.sh/port", cmd)
	}
	fakeSeedFetch(t, r)
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}

// Stale "login:" scrollback + a live prompt must NOT trigger the
// login reply — the prompt check is a regex too ("root.{0,40}@…#"
// never literal-matches), so pre-fix the single-hint providers sent a
// spurious "root\n" into an already-ready shell.
func TestDriveSerialScriptSkipsLoginWhenPromptSeeded(t *testing.T) {
	// arch's prompt regex carries .{0,60} — only regex matching sees it.
	r, c2, ctx := newSerialRun(t,
		"artixiso login:\nsome scrollback\nroot@archiso ~ #")
	errCh := make(chan error, 1)
	go func() { errCh <- (&archPacstrap{}).driveInstall(ctx, r) }()

	cmd := readSerial(t, c2)
	if strings.Contains(cmd, "root\n") && !strings.Contains(cmd, "install.sh") {
		t.Fatalf("spurious login reply sent to ready shell: %q", cmd)
	}
	if !strings.Contains(cmd, "install.sh | sh") {
		t.Fatalf("first wire bytes should be install.sh, got %q", cmd)
	}
	fakeSeedFetch(t, r)
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}

// loginReply == "" (gentoo autologin) must send NOTHING even when a
// "login:" string sits in the log — the wire stays silent until the
// real prompt arrives, then install.sh goes out.
func TestDriveSerialScriptEmptyLoginReply(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "gentoo login:")
	errCh := make(chan error, 1)
	go func() { errCh <- (&gentooStage3{}).driveInstall(ctx, r) }()

	// Nothing may be written while only "login:" is present.
	c2.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
	buf := make([]byte, 64)
	if n, err := c2.Read(buf); err == nil {
		t.Fatalf("unexpected wire bytes with empty loginReply: %q", buf[:n])
	}
	c2.SetReadDeadline(time.Time{})

	appendSerial(t, r, "livecd ~ #")
	cmd := readSerial(t, c2)
	if !strings.Contains(cmd, "install.sh | sh") {
		t.Fatalf("install cmd %q lacks install.sh", cmd)
	}
	fakeSeedFetch(t, r)
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}

// waitSerialMatch must accumulate across appends: a pattern split
// over several writes still matches once complete (the matcher
// re-reads the whole log each poll — chunk boundaries are invisible).
func TestWaitSerialMatchFragmentedAppend(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "serial.log")
	os.WriteFile(log, []byte("boot:\nroo"), 0o644)
	var p Profile
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p}

	errCh := make(chan error, 1)
	go func() { errCh <- r.waitSerialPattern(context.Background(), `root@host #`, 10*time.Second) }()

	// Feed the pattern one fragment at a time — no single append
	// contains the full match.
	for _, frag := range []string{"t@ho", "st", " #\n"} {
		time.Sleep(300 * time.Millisecond)
		f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(frag)
		f.Close()
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("waitSerialPattern: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("fragmented pattern never matched")
	}
}

// Ordered consumption: each match advances serMark past the END of
// its line, so a second wait can never re-fire on the same line —
// even when one line carries two marker-shaped strings.
func TestWaitSerialMatchConsumesThroughLineEnd(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte("first DONE extra\nsecond DONE\n"), 0o644)
	var p Profile
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p}

	line, err := r.waitSerialMatch(context.Background(), `DONE`, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if line != "first DONE extra" {
		t.Fatalf("first match %q", line)
	}
	// The rest of line 1 ("extra") is consumed — next match is line 2.
	line, err = r.waitSerialMatch(context.Background(), `DONE`, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if line != "second DONE" {
		t.Fatalf("second match %q — serMark must consume through line end", line)
	}
	// Nothing left: a third wait must time out, not rematch scrollback.
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if _, err := r.waitSerialMatch(ctx, `DONE`, 10*time.Second); err == nil {
		t.Fatal("third match re-fired on consumed scrollback")
	}
}

// Prompt regexes must tolerate what real consoles emit: ANSI colour
// escapes inside the prompt (archiso's zsh wraps root in bold-red),
// CRLF endings and literal backspaces from line editing.
func TestWaitSerialMatchConsoleNoise(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		line    string
	}{
		{"ansi-bold-root", `root.{0,40}@.{0,60}#`,
			"\x1b[1;31mroot\x1b[0m@\x1b[1;31marchiso\x1b[0m ~ #"},
		{"crlf", `root@nixos`, "root@nixos:~#\r"},
		{"backspace-edit", `root@void-live|]#`, "root@v\x08oid-live ~]#"},
		{"nulls", `]#`, "noise\x00\x00]#\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "serial.log"),
				[]byte("banner\n"+tc.line+"\n"), 0o644)
			var p Profile
			r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
				e: newEmitter("r", "vm", dir, dir, true), p: &p}
			if _, err := r.waitSerialMatch(context.Background(),
				tc.pattern, 3*time.Second); err != nil {
				t.Fatalf("pattern %q vs %q: %v", tc.pattern, tc.line, err)
			}
		})
	}
}

// A guest that already exited can never print the marker — the wait
// must fail fast on the dead pid, not poll until the deadline.
func TestWaitSerialMatchGuestExit(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "serial.log"), []byte("nothing\n"), 0o644)
	var p Profile
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p}
	r.qemuPID.Store(int64(deadPID(t)))
	start := time.Now()
	if _, err := r.waitSerialMatch(context.Background(), `NEVER`,
		10*time.Minute); err == nil ||
		!strings.Contains(err.Error(), "guest exited") {
		t.Fatalf("err=%v want guest-exited failure", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("dead-guest check took %v — should fail on first poll", elapsed)
	}
}

// ctx cancellation must bound the wait — no install timeout is
// reachable when the run is cancelled.
func TestWaitSerialMatchCtxCancel(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "serial.log"), []byte("nothing\n"), 0o644)
	var p Profile
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := r.waitSerialMatch(ctx, `NEVER`, 10*time.Minute); err == nil {
		t.Fatal("cancelled ctx must return an error")
	}
}

// Resume robustness: the guest echoes the typed command into
// serial.log, and a console wrap can split "install.sh | sh" at ANY
// byte — even inside a token. The resume check must still recognise
// the echoed command and NOT re-send install.sh (a second pacstrap
// run would repartition a finished disk).
func TestDriveSerialScriptWrappedEchoResume(t *testing.T) {
	dir := t.TempDir()
	// Echo wrapped mid-token and mid-operator — the literal
	// "install.sh | sh" substring is gone.
	os.WriteFile(filepath.Join(dir, "serial.log"), []byte(
		"root@archiso ~ # curl -sf http://10.0.2.2:1234/install.s\r\n"+
			"h |\r\nsh\r\ninstall running\r\n"), 0o644)
	// AUT-SER-001: echo + fetch evidence — a real started install
	// necessarily pulled install.sh from the seed server.
	os.WriteFile(filepath.Join(dir, "http.log"),
		[]byte("2026-01-01T00:00:00Z GET /install.sh 200\n"), 0o644)
	var p Profile
	p.Automation.InstallTimeoutMin = 1
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	tap := &serialTap{}
	tap.set(c1)
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, ser: tap, artPort: 1234}

	errCh := make(chan error, 1)
	go func() {
		errCh <- driveSerialScript(context.Background(), r,
			serialPrompt{prompt: `#`})
	}()
	// No pidfile → waitPIDGone returns nil; nothing may hit the wire.
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("resume: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("resume path did not return")
	}
	c2.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	buf := make([]byte, 64)
	if n, err := c2.Read(buf); err == nil {
		t.Fatalf("wrapped echo not recognised — install.sh re-sent: %q", buf[:n])
	}
}

// A disconnected serial tap must surface as an error, not a silent
// drop — otherwise the run waits the full install timeout for a
// command that never left the host.
func TestDriveSerialScriptSendError(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "serial.log"), []byte("~ # "), 0o644)
	var p Profile
	p.Automation.InstallTimeoutMin = 1
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p,
		ser: &serialTap{}, artPort: 1} // no conn set → write fails
	if err := driveSerialScript(context.Background(), r,
		serialPrompt{prompt: `#`}); err == nil ||
		!strings.Contains(err.Error(), "serial send") {
		t.Fatalf("err=%v want serial-send failure", err)
	}
}

// Slackware's installer init gates on a keyboard-map question before
// getty starts ("Enter 1 to select a keyboard map:") — the real KVM
// run sat on it for the whole 15m login wait. The probe must answer
// Enter on NEW output only, without consuming serMark (the login
// dance still needs the fresh prompt), and bail when the getty
// arrives first.
func TestSlackwareKeyboardPrompt(t *testing.T) {
	var p Profile
	p.Automation.InstallTimeoutMin = 1

	// Case 1: prompt present → "\n" goes out on the wire.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "serial.log"), []byte(
		"boot noise\nEnter 1 to select a keyboard map: "), 0o644)
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	tap := &serialTap{}
	tap.set(c1)
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, ser: tap}
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 16)
		n, _ := c2.Read(buf)
		got <- string(buf[:n])
	}()
	if err := (&slackwareLive{}).answerKeyboardPrompt(
		context.Background(), r); err != nil {
		t.Fatalf("probe: %v", err)
	}
	select {
	case s := <-got:
		if s != "\n" {
			t.Fatalf("wire got %q want newline (US keyboard)", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no answer written to serial")
	}

	// Case 2: getty arrives first (media without the gate) → no write.
	dir2 := t.TempDir()
	os.WriteFile(filepath.Join(dir2, "serial.log"), []byte(
		"slackware login: "), 0o644)
	c3, c4 := net.Pipe()
	defer c3.Close()
	defer c4.Close()
	tap2 := &serialTap{}
	tap2.set(c3)
	r2 := &runCtx{artDir: dir2, vmDir: dir2, vmName: "vm",
		e: newEmitter("r", "vm", dir2, dir2, true), p: &p, ser: tap2}
	if err := (&slackwareLive{}).answerKeyboardPrompt(
		context.Background(), r2); err != nil {
		t.Fatalf("probe2: %v", err)
	}
	c4.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	buf := make([]byte, 16)
	if n, err := c4.Read(buf); err == nil {
		t.Fatalf("unexpected write on wire: %q", buf[:n])
	}

	// Case 3: stale prompt already consumed (serMark past it) → no
	// write — a resumed run must not answer an old question. The
	// probe keeps polling until ctx ends; the write check is what
	// matters.
	dir3 := t.TempDir()
	body := "Enter 1 to select a keyboard map: \nmore boot\n"
	os.WriteFile(filepath.Join(dir3, "serial.log"), []byte(body), 0o644)
	c5, c6 := net.Pipe()
	defer c5.Close()
	defer c6.Close()
	tap3 := &serialTap{}
	tap3.set(c5)
	r3 := &runCtx{artDir: dir3, vmDir: dir3, vmName: "vm",
		e: newEmitter("r", "vm", dir3, dir3, true), p: &p, ser: tap3,
		serMark: int64(len(body))} // everything already consumed
	ctx, cancel := context.WithTimeout(context.Background(),
		1200*time.Millisecond)
	defer cancel()
	_ = (&slackwareLive{}).answerKeyboardPrompt(ctx, r3) // ctx deadline expected
	c6.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, err := c6.Read(buf); err == nil {
		t.Fatalf("stale prompt retriggered: %q", buf[:n])
	}
}

// Proxmox family: the installer GRUB menu has no timeout — without a
// keypress the run burns the whole install window (real KVM: PBS and
// PDM sat at "Press enter to boot" for ~2h). driveInstall must send
// Down×2+Enter to reach "Terminal UI, Serial Console" (index 2 in
// every proxmox-family menu), then hand off to the webhook wait.
func TestProxmoxDriveInstallSelectsSerialEntry(t *testing.T) {
	dir := t.TempDir()
	menu := "GRUB version 2.12\nPress enter to boot the selected OS\n"
	if err := os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte(menu), 0o644); err != nil {
		t.Fatal(err)
	}
	// Pre-land the webhook marker so awaitWebhook returns at once —
	// this test covers the menu dance, not the install itself.
	if err := os.WriteFile(filepath.Join(dir, ".install-done"),
		[]byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	var p Profile
	p.Automation.InstallTimeoutMin = 1
	kp, err := genKeypair(dir)
	if err != nil {
		t.Fatal(err)
	}
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	tap := &serialTap{}
	tap.set(c1)
	prov := &proxmoxAutoInstall{}
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, ser: tap,
		kp: kp, prov: prov}
	errCh := make(chan error, 1)
	go func() { errCh <- prov.driveInstall(context.Background(), r) }()
	// The menu select must hit the wire as Down Down Enter.
	c2.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 16)
	n, err := c2.Read(buf)
	if err != nil {
		t.Fatalf("menu keys never sent: %v", err)
	}
	if got := string(buf[:n]); got != "\x1b[B\x1b[B\r" {
		t.Fatalf("menu keys = %q, want Down×2+Enter", got)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("driveInstall: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("driveInstall did not return after webhook marker")
	}
}

// A prepare-iso'd installer ISO (conf iso= → proxmox-auto.iso) lists
// the automated entry as the default highlight — a bare Enter
// selects it. Arrow keys would land on a later interactive entry
// instead, so detection keys off the conf path, not serial text.
func TestProxmoxDriveInstallSelectsAutomatedEntry(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	if err := os.WriteFile(conf,
		[]byte("iso=\""+filepath.Join(dir, "proxmox-auto.iso")+"\"\n"),
		0o644); err != nil {
		t.Fatal(err)
	}
	menu := "GRUB version 2.12\nPress enter to boot the selected OS\n" +
		"*Automated Installation\n Install Proxmox VE (Graphical)\n" +
		" Install Proxmox VE (Terminal UI)\n" +
		" Install Proxmox VE (Terminal UI, Serial Console)\n"
	if err := os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte(menu), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".install-done"),
		[]byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	var p Profile
	p.Automation.InstallTimeoutMin = 1
	kp, err := genKeypair(dir)
	if err != nil {
		t.Fatal(err)
	}
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	tap := &serialTap{}
	tap.set(c1)
	prov := &proxmoxAutoInstall{}
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm", confPath: conf,
		e: newEmitter("r", "vm", dir, dir, true), p: &p, ser: tap,
		kp: kp, prov: prov}
	errCh := make(chan error, 1)
	go func() { errCh <- prov.driveInstall(context.Background(), r) }()
	c2.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 16)
	n, err := c2.Read(buf)
	if err != nil {
		t.Fatalf("menu keys never sent: %v", err)
	}
	if got := string(buf[:n]); got != "\r" {
		t.Fatalf("menu keys = %q, want bare Enter for automated entry", got)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("driveInstall: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("driveInstall did not return after webhook marker")
	}
}
