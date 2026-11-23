package main

// runner_vm_test.go — runner_vm.go/wait.go: QMP captureScreen, waitPIDGone, serialFailLine, awaitInstall dispatch, installDiagnostics, acquireMacPayload, waitSerialMatch.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---- captureScreen: fake QMP over the unix socket ---------------------

// A minimal QMP peer: greeting, then {"return":{}} per command. The
// screendump handshake must produce a screen-*.ppm artifact name.
func TestCaptureScreenQMP(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, qelib.SockSubdir), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix",
		qelib.SockPath(dir, "vm", qelib.SockQMP))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		fmt.Fprintf(c, `{"QMP": {"version": {"qemu": {"major": 8}}}}`+"\n")
		rd := bufio.NewReader(c)
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			if strings.Contains(line, "qmp_capabilities") ||
				strings.Contains(line, "screendump") {
				fmt.Fprintf(c, `{"return": {}}`+"\n")
			}
		}
	}()
	r := &runCtx{vmDir: dir, vmName: "vm", artDir: dir,
		e: newEmitter("r", "vm", dir, dir, true), p: &Profile{}}
	name := r.captureScreen()
	if !strings.HasPrefix(name, "screen-") ||
		!strings.HasSuffix(name, ".ppm") {
		t.Fatalf("captureScreen=%q", name)
	}
}

// No socket at all → empty name, no error, no hang.
func TestCaptureScreenNoSocket(t *testing.T) {
	dir := t.TempDir()
	r := &runCtx{vmDir: dir, vmName: "vm", artDir: dir,
		e: newEmitter("r", "vm", dir, dir, true), p: &Profile{}}
	if got := r.captureScreen(); got != "" {
		t.Fatalf("captureScreen=%q want empty", got)
	}
}

// ---- waitPIDGone: pidfile/pid/ctx matrix ------------------------------

func TestWaitPIDGoneMatrix(t *testing.T) {
	dir := t.TempDir()
	e := newEmitter("r", "vm", dir, dir, true)

	// No pidfile at all → VM considered gone.
	if err := waitPIDGone(context.Background(), e, dir, "vm", time.Second); err != nil {
		t.Fatalf("missing pidfile: %v", err)
	}

	// A dead pid → gone.
	dead := filepath.Join(dir, "vm.pid")
	os.WriteFile(dead, []byte("99999999\n"), 0o644)
	if err := waitPIDGone(context.Background(), e, dir, "vm", time.Second); err != nil {
		t.Fatalf("dead pid: %v", err)
	}

	// Live pid past the deadline → named error (the 5s poll sleep makes
	// this the slowest case in the file — one shot only).
	os.WriteFile(dead, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644)
	err := waitPIDGone(context.Background(), e, dir, "vm", 100*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("live pid err=%v", err)
	}

	// A cancelled context returns before touching the pidfile.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	os.Remove(dead)
	if err := waitPIDGone(ctx, e, dir, "vm", time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx err=%v", err)
	}
}

// driveInstall resume: a serial.log that already shows the fetch line
// means a previous launch got the install going — the driver skips
// straight to waiting for poweroff (no menu traffic on the wire).
func TestNetbsdDriveInstallResume(t *testing.T) {
	r, c2, _ := newSerialRun(t,
		"... ftp -o - http://10.0.2.2:1234/install.sh | sh")
	defer c2.Close()
	if err := (&netbsdSets{}).driveInstall(context.Background(), r); err != nil {
		t.Fatalf("resume driveInstall: %v", err)
	}
}

// ---- serialFailLine + awaitInstall dispatch ---------------------------

// awaitInstall's completion-kind dispatch: poweroff provider rides
// waitPIDGone + the dwell floor; a serial provider takes the marker
// path; a failRegex hit turns poweroff into an abort error.
func TestAwaitInstallDispatch(t *testing.T) {
	old := minPoweroffDwell
	minPoweroffDwell = time.Nanosecond
	t.Cleanup(func() { minPoweroffDwell = old })

	// completePoweroff — no pidfile → waitPIDGone instant → dwell ok.
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.prov = NewTestProvider(t, "debian-preseed")
	if err := r.awaitInstall(context.Background()); err != nil {
		t.Fatalf("poweroff awaitInstall: %v", err)
	}

	// The dwell floor itself: restore the real floor and an instant
	// poweroff must be reported as a boot failure, not success.
	// installLaunchedAt mirrors what dispatch records on launch-install
	// — a real run always has it, so the floor measures from launch.
	minPoweroffDwell = 30 * time.Second
	r2, dir2 := testRunCtx(t)
	r2.artDir = filepath.Join(dir2, "art")
	os.MkdirAll(r2.artDir, 0o755)
	r2.e = newEmitter(r2.runID, r2.vmName, r2.vmDir, r2.artDir, true)
	defer r2.e.close()
	r2.prov = NewTestProvider(t, "debian-preseed")
	r2.installLaunchedAt = time.Now()
	if err := r2.awaitInstall(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "too early") {
		t.Fatalf("dwell floor err=%v", err)
	}
	minPoweroffDwell = time.Nanosecond

	// completeWebhook — photon-kickstart has no driveInstall, so the
	// dispatch reaches awaitWebhook; no pidfile → instant completion.
	// (completeSerial is unreachable here by design: every provider
	// declaring it also implements serialDriver, which takes
	// precedence — awaitSerialMarker is covered directly in
	// providers_runtime_test.go.)
	r3, dir3 := testRunCtx(t)
	r3.artDir = filepath.Join(dir3, "art")
	os.MkdirAll(r3.artDir, 0o755)
	r3.e = newEmitter(r3.runID, r3.vmName, r3.vmDir, r3.artDir, true)
	defer r3.e.close()
	r3.prov = NewTestProvider(t, "photon-kickstart")
	if err := r3.awaitInstall(context.Background()); err != nil {
		t.Fatalf("webhook awaitInstall: %v", err)
	}

	// failRegex: poweroff + abort banner in serial.log → real error.
	r4, dir4 := testRunCtx(t)
	r4.artDir = filepath.Join(dir4, "art")
	os.MkdirAll(r4.artDir, 0o755)
	r4.e = newEmitter(r4.runID, r4.vmName, r4.vmDir, r4.artDir, true)
	defer r4.e.close()
	os.WriteFile(filepath.Join(r4.artDir, "serial.log"),
		[]byte("mandatory spokes are not completed: updates\n"), 0o644)
	r4.prov = NewTestProvider(t, "anaconda-kickstart")
	if err := r4.awaitInstall(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "installer aborted") {
		t.Fatalf("failRegex err=%v", err)
	}
}

// acquire's conf-reuse branch: an existing conf skips the whole
// quickget pipeline — op journal + identity event, then done.

func TestInstallDiagnostics(t *testing.T) {
	dir := t.TempDir()
	art := filepath.Join(dir, "art")
	os.MkdirAll(art, 0o755)
	// >6 serial lines → tail keeps the last 6, truncated=true.
	var sb strings.Builder
	for i := 0; i < 9; i++ {
		fmt.Fprintf(&sb, "serial-line-%d pw=SUPERSECRET123\n", i)
	}
	os.WriteFile(filepath.Join(art, "serial.log"), []byte(sb.String()), 0o644)
	// >4 http lines → tail keeps last 4.
	var hb strings.Builder
	for i := 0; i < 6; i++ {
		fmt.Fprintf(&hb, "2026-01-01T00:00:0%dZ GET /f%d 200\n", i, i)
	}
	os.WriteFile(filepath.Join(art, "http.log"), []byte(hb.String()), 0o644)

	r, _ := testRunCtx(t)
	r.artDir = art
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, art, true)
	defer r.e.close()
	r.p.Identity.Password = "SUPERSECRET123"
	diag := r.installDiagnostics()
	if diag.data["reason"] != "install-failed" {
		t.Fatalf("data=%v", diag.data)
	}
	ser := diag.data["serial"].(map[string]any)
	if ser["truncated"] != true {
		t.Fatalf("serial truncated=%v", ser["truncated"])
	}
	if !strings.Contains(fmt.Sprint(ser["tail"]), "serial-line-8") ||
		strings.Contains(fmt.Sprint(ser["tail"]), "serial-line-0") {
		t.Fatalf("serial tail=%v", ser["tail"])
	}
	// Secrets are redacted out of the evidence blob.
	if strings.Contains(diag.text, "SUPERSECRET123") {
		t.Fatal("secret leaked into diagnostics text")
	}
	seed := diag.data["seed"].(map[string]any)
	if seed["truncated"] != true {
		t.Fatalf("seed truncated=%v", seed["truncated"])
	}
	if !strings.Contains(diag.text, "seed requests") {
		t.Fatal("prose blob missing seed section")
	}

	// Missing logs → errors[] entries, no panic.
	art2 := filepath.Join(t.TempDir(), "art2")
	os.MkdirAll(art2, 0o755)
	r2, _ := testRunCtx(t)
	r2.artDir = art2
	r2.e = newEmitter(r2.runID, r2.vmName, r2.vmDir, art2, true)
	defer r2.e.close()
	d2 := r2.installDiagnostics()
	errs := d2.data["errors"].([]any)
	if len(errs) < 2 {
		t.Fatalf("missing-log errors=%v", errs)
	}
}

// fetchFile HTTP failure branches: unreachable host, non-200 status,
// and an impossible destination dir.

func TestWaitSerialMatchBadRegex(t *testing.T) {
	dir := t.TempDir()
	r := &runCtx{artDir: dir, e: newEmitter("r", "vm", dir, dir, true)}
	if _, err := r.waitSerialMatch(context.Background(), "[unclosed",
		time.Second); err == nil ||
		!strings.Contains(err.Error(), "serial pattern") {
		t.Fatalf("bad regex err=%v", err)
	}
}

// provisionDesktopMac's FileVault warning: fdesetup reporting "On"
// must surface a progress note — autologin can't bypass pre-boot
// unlock and the run shouldn't imply it does.

func TestAcquireMacPayloadFakeTool(t *testing.T) {
	for _, tc := range []struct {
		name string
		rc   string
		fail bool
	}{
		{"success", "0", false},
		{"tool-error", "3", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			script := "#!/bin/sh\n" +
				"echo 'Downloading SharedSupport.dmg'\n" +
				"echo 'payload piece fetched' >&2\n" +
				"exit " + tc.rc + "\n"
			if err := os.WriteFile(filepath.Join(binDir, "quickget-vm"),
				[]byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			r, dir := testRunCtx(t)
			r.workdir = dir
			r.artDir = filepath.Join(dir, "art")
			os.MkdirAll(r.artDir, 0o755)
			r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
			t.Cleanup(func() { r.e.close() })
			r.vmDir = dir
			r.vmName = "vm"
			r.p.System.Release = "15"
			err := r.acquireMacPayload(context.Background())
			if tc.fail && err == nil {
				t.Fatal("expected tool error")
			}
			if !tc.fail && err != nil {
				t.Fatalf("acquireMacPayload: %v", err)
			}
		})
	}
}

// genKeypair's three crypto calls are seam vars — each failure must
// propagate as the run's KEYPAIR error.

// relocateRunKeys: all four keypair files must land in the new art
// dir and privPath must point at the moved private key. Regression:
// the old code updated privPath before moving the .pub, so the move
// became a no-op and the public key was stranded in the pre-VM dir.
func TestRelocateRunKeys(t *testing.T) {
	oldArt := t.TempDir()
	newArt := t.TempDir()
	oldPriv := filepath.Join(oldArt, "id_ed25519")
	for _, f := range []string{"id_ed25519", "id_ed25519.pub", "id_rsa", "id_rsa.pub"} {
		if err := os.WriteFile(filepath.Join(oldArt, f), []byte("x-"+f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kp := &keypair{privPath: oldPriv}
	relocateRunKeys(kp, oldArt, newArt)
	for _, f := range []string{"id_ed25519", "id_ed25519.pub", "id_rsa", "id_rsa.pub"} {
		if b, err := os.ReadFile(filepath.Join(newArt, f)); err != nil || string(b) != "x-"+f {
			t.Fatalf("%s not moved to newArt (err=%v)", f, err)
		}
		if _, err := os.Stat(filepath.Join(oldArt, f)); !os.IsNotExist(err) {
			t.Fatalf("%s left behind in oldArt", f)
		}
	}
	if kp.privPath != filepath.Join(newArt, "id_ed25519") {
		t.Fatalf("privPath = %q, want newArt/id_ed25519", kp.privPath)
	}
	relocateRunKeys(nil, oldArt, newArt)
	relocateRunKeys(&keypair{}, oldArt, newArt)
}
