package main

// serial_guest_test.go — guest serial interaction: driveSerialScript, prompt answering, walkDialog/driveSerialDialog, openbsd driveInstall, serial pure helpers.

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- driveSerialScript: login resend + elevate paths -------------------

// After the login reply the prompt never arrives — the resend branch
// must fire once, then the run fails fast on the cancelled context.
func TestDriveSerialScriptLoginResend(t *testing.T) {
	r, c2, _ := newSerialRun(t, "login: ")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	sp := serialPrompt{prompt: `#`, loginHint: `login:`, loginReply: "root\n"}
	errCh := make(chan error, 1)
	go func() { errCh <- driveSerialScript(ctx, r, sp) }()

	// First wire write: the login reply.
	if got := readSerial(t, c2); got != "root\n" {
		t.Fatalf("login write %q", got)
	}
	// Prompt wait expires → resend is "\n" + reply.
	if got := readSerial(t, c2); got != "\nroot\n" {
		t.Fatalf("resend write %q", got)
	}
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected failure after resend")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("login resend path hung")
	}
}

// elevate+rootPrompt set and the shell prompt already present: the
// login block is skipped, elevate is typed, its root prompt never
// shows → bounded failure naming the elevate step.
func TestDriveSerialScriptElevate(t *testing.T) {
	r, c2, _ := newSerialRun(t, "user@x $ ")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	sp := serialPrompt{
		prompt: `\$`, loginHint: `login:`, loginReply: "u\np\n",
		elevate: "sudo -i\n", rootPrompt: `root@`,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- driveSerialScript(ctx, r, sp) }()

	// No login reply — prompt already matched. First write is elevate.
	if got := readSerial(t, c2); got != "sudo -i\n" {
		t.Fatalf("elevate write %q", got)
	}
	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "root prompt") {
			t.Fatalf("err=%v want root-prompt failure", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("elevate path hung")
	}
}

// ---- answerSerialPrompts: matrix edges --------------------------------
// (serMark staleness and the ANSI-frame path live in
// providers_webhook_answerfiles_test.go's TestAnswerSerialPrompts.)

func TestAnswerSerialPromptsMatrix(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "serial.log")
	os.WriteFile(log, []byte("banner\n"), 0o644)
	r := &runCtx{artDir: dir, ser: &serialTap{},
		e: newEmitter("r", "vm", dir, dir, true)}
	// nil prompts and a nil-conn tap are both safe no-ops.
	r.answerSerialPrompts(log, nil)
	r.answerSerialPrompts(log, []serialExpect{{pattern: "x", keys: "y"}})

	// Earliest match wins across alternatives; an invalid regex is
	// skipped rather than failing the poll. net.Pipe is synchronous —
	// the reader must run concurrently with the write.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	tap := &serialTap{}
	tap.set(c1)
	r.ser = tap
	os.WriteFile(log, []byte("aaa hit1\nbbb hit2\n"), 0o644)
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 16)
		c2.SetReadDeadline(time.Now().Add(5 * time.Second))
		if n, err := c2.Read(buf); err == nil {
			got <- string(buf[:n])
		}
	}()
	r.answerSerialPrompts(log, []serialExpect{
		{pattern: "[unclosed", keys: "BAD"},
		{pattern: "hit2", keys: "second"},
		{pattern: "hit1", keys: "first"},
	})
	select {
	case s := <-got:
		if s != "first" {
			t.Fatalf("earliest match wrote %q want first", s)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("prompt keys never reached the wire")
	}

	// A dead tap logs the failure instead of erroring the run.
	r.ser = &serialTap{}
	os.WriteFile(log, []byte("hit3\n"), 0o644)
	r.serMark = int64(len("aaa hit1\nbbb hit2\n"))
	r.answerSerialPrompts(log, []serialExpect{
		{pattern: "hit3", keys: "x"},
	})
}

func TestSerialPureHelpers(t *testing.T) {
	if got := squashWS(" a\tb\r\nc "); got != "abc" {
		t.Fatalf("squashWS=%q", got)
	}
	// stripSerialEscapes removes CSI, charset and NUL bytes.
	dirty := []byte("ok\x1b[31mRED\x1b[0m\x1b(B\x00end")
	if got := string(stripSerialEscapes(dirty)); got != "okREDend" {
		t.Fatalf("strip=%q", got)
	}
	// failTail finds the LAST __UM_INSTALL_FAIL__ line.
	b := []byte("noise\n__UM_INSTALL_FAIL__ step3 died\nmore\n__UM_INSTALL_FAIL__ final\n")
	if got := failTail(b); got != "__UM_INSTALL_FAIL__ final" {
		t.Fatalf("failTail=%q", got)
	}
	if got := failTail([]byte("clean\n")); got != "unknown" {
		t.Fatalf("failTail clean=%q", got)
	}
	if got := firstOf(map[string]string{"a": "", "b": "hit"}, "a", "b", "c"); got != "hit" {
		t.Fatalf("firstOf=%q", got)
	}
	if got := firstOf(map[string]string{}, "x"); got != "" {
		t.Fatalf("firstOf empty=%q", got)
	}
	if abs3(-7) != 7 || abs3(7) != 7 || abs3(0) != 0 {
		t.Fatal("abs3 wrong")
	}
	if min3(3, 1, 2) != 1 || min3(1, 2, 0) != 0 || min3(5, 4, 9) != 4 {
		t.Fatal("min3 wrong")
	}
	if itoa(42) != "42" || itoa(-3) != "-3" {
		t.Fatal("itoa wrong")
	}
	if got := joinKeys([]string{" ssh-ed25519 AAAA c1 ", "ssh-rsa BBBB"}); got != "ssh-ed25519 AAAA c1\nssh-rsa BBBB\n" {
		t.Fatalf("joinKeys=%q", got)
	}
	// macosIAEra: named releases only.
	for _, rel := range []string{"sonoma", " Big-Sur ", "SEQUOIA", "tahoe"} {
		if !macosIAEra(rel) {
			t.Fatalf("macosIAEra(%q)=false", rel)
		}
	}
	for _, rel := range []string{"catalina", "", "latest", "11"} {
		if macosIAEra(rel) {
			t.Fatalf("macosIAEra(%q)=true", rel)
		}
	}
	// seedFetchedInstall reads the seed http.log.
	art := t.TempDir()
	if seedFetchedInstall(art) {
		t.Fatal("no http.log must be false")
	}
	os.WriteFile(filepath.Join(art, "http.log"),
		[]byte("GET /install.sh 200\n"), 0o644)
	if !seedFetchedInstall(art) {
		t.Fatal("200 install.sh must be true")
	}
	os.WriteFile(filepath.Join(art, "http.log"),
		[]byte("GET /install.sh 404\n"), 0o644)
	if seedFetchedInstall(art) {
		t.Fatal("404 install.sh must be false")
	}
}

// walkDialog: pattern→reply pump over serial.log + serialTap —
// replies go to the tap, empty-reply steps just advance the mark.

func TestWalkDialog(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.p.Automation.InstallTimeoutMin = 1

	// serialTap over net.Pipe — replies must be drained or write
	// blocks forever.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	r.ser = &serialTap{}
	r.ser.set(c1)
	replies := make(chan string, 4)
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := c2.Read(buf)
			if err != nil {
				return
			}
			replies <- string(buf[:n])
		}
	}()

	// Pre-seed serial.log with every prompt — the walker matches
	// each in order and only the reply steps write.
	os.WriteFile(filepath.Join(r.artDir, "serial.log"),
		[]byte("Welcome\nPress ENTER\nCountry list\nInstall now\n"), 0o644)

	steps := []dialogStep{
		{pattern: "Press ENTER", reply: "\r"},
		{pattern: "Country list", reply: ""},
		{pattern: "Install now", reply: "yes\r"},
	}
	if err := walkDialog(context.Background(), r, steps); err != nil {
		t.Fatalf("walkDialog: %v", err)
	}
	got := []string{<-replies, <-replies}
	if got[0] != "\r" || got[1] != "yes\r" {
		t.Fatalf("replies=%q", got)
	}
	select {
	case extra := <-replies:
		t.Fatalf("unexpected extra reply %q", extra)
	case <-time.After(100 * time.Millisecond):
	}
}

// walkDialog failure: a missing prompt times out fast via a tiny
// step timeout, and a failed tap write surfaces wrapped.

func TestWalkDialogFailures(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	os.WriteFile(filepath.Join(r.artDir, "serial.log"), []byte("hi\n"), 0o644)

	err := walkDialog(context.Background(), r, []dialogStep{
		{pattern: "never-appears", timeout: 200 * time.Millisecond},
	})
	if err == nil || !strings.Contains(err.Error(), "dialog step 0") {
		t.Fatalf("timeout err=%v", err)
	}

	// ser == nil → write panics? No — serialTap nil-write path:
	// check ser.write on a closed pipe instead.
	c1, c2 := net.Pipe()
	tap := &serialTap{}
	tap.set(c1)
	c2.Close() // peer gone → write fails
	if err := tap.write("x"); err == nil {
		t.Fatal("write to dead peer must fail")
	}
	c1.Close()
}

// driveSerialDialog: finishMarker already in serial.log skips the
// dialog entirely and goes straight to the pidfile wait (absent →
// immediate nil); without marker it walks then waits.

func TestDriveSerialDialogMarker(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.p.Automation.InstallTimeoutMin = 1
	r.ser = &serialTap{}

	// Marker already logged → walkDialog must NOT run (a failing
	// step would error if it did).
	os.WriteFile(filepath.Join(r.artDir, "serial.log"),
		[]byte("... QP-DONE-MARKER ...\n"), 0o644)
	err := driveSerialDialog(context.Background(), r, []dialogStep{
		{pattern: "impossible-pattern-xyz", timeout: time.Second},
	}, "QP-DONE-MARKER")
	if err != nil {
		t.Fatalf("marker path: %v", err)
	}

	// No marker → dialog runs; empty steps → straight to pid wait.
	os.WriteFile(filepath.Join(r.artDir, "serial.log"), []byte(""), 0o644)
	if err := driveSerialDialog(context.Background(), r, nil,
		"QP-DONE-MARKER"); err != nil {
		t.Fatalf("empty dialog: %v", err)
	}
}

// proxmox_grub low-level helpers: raw extent write and the two
// grub.cfg text predicates.

func TestOpenBSDDriveInstallSerial(t *testing.T) {
	setup := func(t *testing.T, script string) (*runCtx, func() string) {
		r, dir := testRunCtx(t)
		r.artDir = filepath.Join(dir, "art")
		os.MkdirAll(r.artDir, 0o755)
		r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
		r.p.Automation.InstallTimeoutMin = 1
		r.artPort = 8000
		os.WriteFile(filepath.Join(r.artDir, "serial.log"),
			[]byte(script), 0o644)

		c1, c2 := net.Pipe()
		t.Cleanup(func() { c1.Close(); c2.Close() })
		r.ser = &serialTap{}
		r.ser.set(c1)
		var sent []string
		var mu sync.Mutex
		go func() {
			buf := make([]byte, 512)
			for {
				n, err := c2.Read(buf)
				if err != nil {
					return
				}
				mu.Lock()
				sent = append(sent, string(buf[:n]))
				mu.Unlock()
			}
		}()
		t.Cleanup(func() { r.e.close() })
		return r, func() string {
			mu.Lock()
			defer mu.Unlock()
			return strings.Join(sent, "|")
		}
	}

	// Path A: boot> countdown → tty switch → boot → menu → url → done.
	r, getA := setup(t, "boot>\nboot>\n(A)utoinstall\nResponse file\nrebooting now\n")
	err := (&openbsdAutoinstall{}).driveInstall(context.Background(), r)
	if err != nil {
		t.Fatalf("driveInstall A: %v", err)
	}
	got := getA()
	for _, want := range []string{"set tty com0", "boot\r", "a\n",
		"http://10.0.2.2:8000/install.conf"} {
		if !strings.Contains(got, want) {
			t.Fatalf("path A missing %q in %q", want, got)
		}
	}

	// Path B: lands on the menu directly — no tty dance.
	r2, getB := setup(t, "(I)nstall\nLocation\ninstall done\n")
	err = (&openbsdAutoinstall{}).driveInstall(context.Background(), r2)
	if err != nil {
		t.Fatalf("driveInstall B: %v", err)
	}
	got2 := getB()
	if strings.Contains(got2, "set tty") {
		t.Fatalf("path B did tty dance: %q", got2)
	}
	for _, want := range []string{"a\n", "install.conf"} {
		if !strings.Contains(got2, want) {
			t.Fatalf("path B missing %q in %q", want, got2)
		}
	}
}
