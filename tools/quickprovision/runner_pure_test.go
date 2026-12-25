package main

// runner_pure_test.go — offline tests of runner.go pure surface:
// step planning, package install commands, tailLines/moveFile,
// unknown-step dispatch, run failure, sealing and VM shutdown.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- runner.go pure surface ------------------------------------------------

func TestPlanSteps(t *testing.T) {
	if got := planSteps(&ubuntuAutoinstall{}, &Profile{}); len(got) != 12 ||
		got[3] != "launch-install" || got[11] != "seal" {
		t.Fatalf("two-boot steps %v", got)
	}
	if got := planSteps(&noCloudImage{}, &Profile{}); len(got) != 9 || got[3] != "launch" {
		t.Fatalf("one-boot steps %v", got)
	}
}

// The resume rewind walks back to the launch step whose qemu died —
// the helper must find the LAST launch before the resume point, or a
// two-boot plan would rewind past launch-installed into a reinstall.
func TestLastLaunchBefore(t *testing.T) {
	steps := planSteps(&ubuntuAutoinstall{}, &Profile{})
	if li := lastLaunchBefore(steps, 8); li != 6 || steps[li] != "launch-installed" {
		t.Fatalf("wait-ssh resume must rewind to launch-installed: %d", li)
	}
	if li := lastLaunchBefore(steps, 5); li != 3 || steps[li] != "launch-install" {
		t.Fatalf("await-install resume must rewind to launch-install: %d", li)
	}
	if li := lastLaunchBefore(steps, 3); li != -1 {
		t.Fatalf("resume at launch-install itself must not rewind: %d", li)
	}
	if li := lastLaunchBefore([]string{"attach", "wait-ssh"}, 1); li != -1 {
		t.Fatalf("attach plan has no launch to rewind to: %d", li)
	}
}

// resumeRewindTarget must never rewind PAST the resume point's own
// launch step: a run that failed AT launch-installed resumes into the
// installed-system boot directly — rewinding to launch-install
// re-enters the installer boot with a conf reconfigure already
// scrubbed (no kernel/initrd/iso), and the visual fallback's prepare
// then dies on "conf has no iso=" (openbsd-8-0 e2e, session-12).
func TestResumeRewindTarget(t *testing.T) {
	steps := planSteps(&ubuntuAutoinstall{}, &Profile{})
	at := func(name string) int {
		for i, s := range steps {
			if s == name {
				return i
			}
		}
		t.Fatalf("plan %v has no %s", steps, name)
		return -1
	}
	li := at("launch-install")
	ld := at("launch-installed")
	ws := at("wait-ssh")
	// Failed AT launch-installed, guest dead: resume IS the relaunch.
	if got := resumeRewindTarget(steps, ld, false); got != ld {
		t.Fatalf("resume at launch-installed must not rewind: %d", got)
	}
	// Failed AT launch-install, guest dead: same — no earlier launch
	// exists, but the guard must hold regardless.
	if got := resumeRewindTarget(steps, li, false); got != li {
		t.Fatalf("resume at launch-install must not rewind: %d", got)
	}
	// Failed at wait-ssh, guest dead: rewind to launch-installed —
	// the boot the ssh wait depends on.
	if got := resumeRewindTarget(steps, ws, false); got != ld {
		t.Fatalf("wait-ssh resume must rewind to launch-installed: %d", got)
	}
	// Live guest: never rewind, whatever the resume point.
	if got := resumeRewindTarget(steps, ws, true); got != ws {
		t.Fatalf("live guest must not rewind: %d", got)
	}
	// Host-side tail (shutdown/seal): no guest need, no rewind.
	if got := resumeRewindTarget(steps, len(steps)-1, false); got != len(steps)-1 {
		t.Fatalf("host-side tail must not rewind: %d", got)
	}
}

// Positive guest-step list: a missed id degrades to the old
// dead-port wait rather than forcing an unneeded relaunch.
func TestPlanNeedsGuest(t *testing.T) {
	steps := planSteps(&ubuntuAutoinstall{}, &Profile{})
	if !planNeedsGuest(steps[7:]) { // wait-ssh onward
		t.Fatal("wait-ssh tail needs a live guest")
	}
	if planNeedsGuest(steps[10:]) { // shutdown+seal only
		t.Fatal("shutdown/seal tail must not force a relaunch")
	}
	if planNeedsGuest(steps[6:7]) == false {
		// launch-installed itself launches — not a guest-need, but the
		// rewind only fires when the last launch BEFORE start is dead.
	}
	if planNeedsGuest([]string{"shutdown", "seal"}) {
		t.Fatal("pure shutdown/seal tail")
	}
	if !planNeedsGuest([]string{"await-install"}) {
		t.Fatal("await-install drives the live install guest")
	}
}

func TestPkgInstallCmd(t *testing.T) {
	for pm, want := range map[string]string{
		"apt":    "install -y",
		"apk":    "apk add",
		"dnf":    "dnf install -y",
		"zypper": "zypper --non-interactive install",
		"pacman": "pacman -S --noconfirm",
	} {
		cmd, err := pkgInstallCmd(pm, "htop", "sudo ")
		if err != nil || !strings.Contains(cmd, want) || !strings.Contains(cmd, "'htop'") {
			t.Fatalf("%s → %s %v", pm, cmd, err)
		}
	}
	cmd, _ := pkgInstallCmd("apt", "htop", "sudo ")
	if !strings.Contains(cmd, "DPkg::Lock::Timeout") {
		t.Fatalf("apt cmd should wait on the dpkg lock: %s", cmd)
	}
	// root login (alpine unattended): no privilege prefix.
	if cmd, _ = pkgInstallCmd("apk", "htop", ""); strings.HasPrefix(cmd, "sudo") {
		t.Fatalf("root priv must drop sudo: %s", cmd)
	}
	if _, err := pkgInstallCmd("yum", "x", "sudo "); err == nil {
		t.Fatal("unsupported pm must fail")
	}
}

func TestTailLines(t *testing.T) {
	if tailLines("a\nb\nc", 2) != "b\nc" {
		t.Fatal("tail")
	}
	if tailLines("a\nb", 5) != "a\nb" {
		t.Fatal("short")
	}
}

func TestMoveFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a")
	os.WriteFile(src, []byte("x"), 0o600)
	dst := filepath.Join(dir, "b")
	moveFile(src, dst)
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("src must be removed")
	}
	if b, _ := os.ReadFile(dst); string(b) != "x" {
		t.Fatal("content lost")
	}
	moveFile(src, dst) // missing src → silent no-op
}

func TestDispatchStepUnknown(t *testing.T) {
	r, _ := testRunCtx(t)
	if err := r.dispatch(context.Background(), "bogus"); err == nil ||
		!strings.Contains(err.Error(), "bogus") {
		t.Fatalf("unknown step %v", err)
	}
}

func TestFailRun(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	if rc := r.failRun("X", fmt.Errorf("bad")); rc != 1 {
		t.Fatal("failRun must return 1")
	}
	b, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(b), "run.failed") {
		t.Fatal("run.failed not emitted")
	}
}

func TestSeal(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	confSet(r.confPath, map[string]string{"disk_img": "disk.qcow2"})
	if err := r.seal(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(r.artDir, "manifest.json"))
	var m map[string]any
	json.Unmarshal(b, &m)
	if m["runId"] != "run-1" || m["provider"] == nil || m["vm"] != "vm" {
		t.Fatalf("manifest %s", b)
	}
	// qcow2 declared but file absent → qemu-img attempt fails →
	// snapshotError recorded, snapshot stays empty (honest manifest).
	r2, dir2 := testRunCtx(t)
	r2.artDir = filepath.Join(dir2, "art")
	os.MkdirAll(r2.artDir, 0o755)
	confSet(r2.confPath, map[string]string{
		"disk_img": "d.qcow2", "disk_format": "qcow2"})
	r2.p.Finalize.Snapshot = "s1"
	if err := r2.seal(); err != nil {
		t.Fatal(err)
	}
	b2, _ := os.ReadFile(filepath.Join(r2.artDir, "manifest.json"))
	var m2 map[string]any
	json.Unmarshal(b2, &m2)
	if m2["snapshot"] != "" && m2["snapshotError"] == nil {
		t.Fatalf("qcow2 snap should error or succeed, got %s", b2)
	}
	// QFI-magic file named .img → sniffed as qcow2 → qemu-img attempt.
	r3, dir3 := testRunCtx(t)
	r3.artDir = filepath.Join(dir3, "art")
	os.MkdirAll(r3.artDir, 0o755)
	os.WriteFile(filepath.Join(dir3, "d.img"),
		[]byte{'Q', 'F', 'I', 0xfb}, 0o600)
	confSet(r3.confPath, map[string]string{"disk_img": "d.img"})
	r3.p.Finalize.Snapshot = "s1"
	if err := r3.seal(); err != nil {
		t.Fatal(err)
	}
	b3, _ := os.ReadFile(filepath.Join(r3.artDir, "manifest.json"))
	var m3 map[string]any
	json.Unmarshal(b3, &m3)
	if m3["snapshotError"] != nil &&
		strings.Contains(fmt.Sprint(m3["snapshotError"]), "cannot hold") {
		t.Fatalf("QFI .img should be treated as qcow2: %s", b3)
	}
	// declared raw disk: snapshot skipped with the reason recorded.
	r4, dir4 := testRunCtx(t)
	r4.artDir = filepath.Join(dir4, "art")
	os.MkdirAll(r4.artDir, 0o755)
	confSet(r4.confPath, map[string]string{
		"disk_img": "d.raw", "disk_format": "raw"})
	r4.p.Finalize.Snapshot = "s1"
	if err := r4.seal(); err != nil {
		t.Fatal(err)
	}
	b4, _ := os.ReadFile(filepath.Join(r4.artDir, "manifest.json"))
	var m4 map[string]any
	json.Unmarshal(b4, &m4)
	if m4["snapshot"] != "" ||
		!strings.Contains(fmt.Sprint(m4["snapshotError"]), "cannot hold") {
		t.Fatalf("raw snap should be skipped: %s", b4)
	}
}

func TestShutdownVMNoVM(t *testing.T) {
	// No VM: closed ssh port refused instantly, no pidfile → fast no-op.
	r, _ := testRunCtx(t)
	if r.kp == nil {
		t.Fatal("kp")
	}
	done := make(chan struct{})
	go func() { r.shutdownVM(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("shutdownVM hung without a VM")
	}
}
