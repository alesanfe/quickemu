package main

// install_abort_test.go — installer-crash fast detection: the
// abortRegex scan on both completion lanes (poweroff + serial
// marker) and the resume-time disk reset that keeps a reinstall
// from running over the previous attempt's half-written system.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The poweroff lane must see a subiquity crash shell as it appears —
// the prompt never powers the guest off, so without the scan the wait
// burns the whole install timeout (ubuntu-server-20.04.6 e2e
// 2026-12-30: one full hour per attempt, twice).
func TestSerialAbortScan(t *testing.T) {
	r, dir := testRunCtx(t)
	r.prov = &ubuntuAutoinstall{}
	r.artDir = filepath.Join(dir, "art")
	if err := os.MkdirAll(r.artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scan := r.serialAbortScan()
	if got := scan(); got != "" {
		t.Fatalf("empty serial must not abort: %q", got)
	}
	log := filepath.Join(r.artDir, "serial.log")
	os.WriteFile(log, []byte("booting installer\n"), 0o600)
	if got := scan(); got != "" {
		t.Fatalf("clean boot output must not abort: %q", got)
	}

	crash := "start: subiquity/Install/x\n" +
		"An error occurred. Press enter to start a shell\n"
	f, _ := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(crash)
	f.Close()
	got := scan()
	if !strings.Contains(got, "Press enter to start a shell") {
		t.Fatalf("subiquity crash shell not detected: %q", got)
	}
	if !strings.Contains(got, "installer crashed") {
		t.Fatalf("abort report must name the crash: %q", got)
	}
	// The same bytes must not re-fire on the next poll — the wait
	// aborts on the first report, but a re-scan must stay quiet.
	if again := scan(); again != "" {
		t.Fatalf("consumed crash bytes re-fired: %q", again)
	}
}

// The scan must also trip on the casper live-media exhaustion — the
// netboot fallback prompt is as terminal as the crash shell.
func TestSerialAbortScanCasperMedia(t *testing.T) {
	r, dir := testRunCtx(t)
	r.prov = &ubuntuAutoinstall{}
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	os.WriteFile(filepath.Join(r.artDir, "serial.log"),
		[]byte("/init: line 49: can't open /dev/sr0: No medium found\n"+
			"Unable to find a medium container a live file system\n"), 0o600)
	if got := r.serialAbortScan()(); !strings.Contains(got, "Unable to find a medium") {
		t.Fatalf("casper media exhaustion not detected: %q", got)
	}
}

// A kernel panic is fatal on the poweroff lane exactly like on the
// serial lane — the guest can never power itself off afterwards.
func TestSerialAbortScanPanic(t *testing.T) {
	r, dir := testRunCtx(t)
	r.prov = &noCloudImage{} // no abortRegex — panic is universal
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	os.WriteFile(filepath.Join(r.artDir, "serial.log"),
		[]byte("[ 3.1] Kernel panic - not syncing: fatal exception\n"), 0o600)
	if got := r.serialAbortScan()(); !strings.Contains(got, "panic") {
		t.Fatalf("kernel panic not detected: %q", got)
	}
}

// The serial-marker lane shares the abort scan: a crashed installer
// never prints the finish marker either.
func TestWaitSerialMatchAbortRegex(t *testing.T) {
	r, dir := testRunCtx(t)
	r.prov = &ubuntuDesktopAutoinstall{}
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	os.WriteFile(filepath.Join(r.artDir, "serial.log"),
		[]byte("installer output\nAn error occurred. Press enter to start a shell\n"), 0o600)
	// A fake qemu pid keeps the liveness check quiet — the scan must
	// fire before any timeout. pidAlive(1) is true on unix test hosts
	// (init), so the wait would otherwise poll — keep it short.
	_, err := r.waitSerialMatch(t.Context(),
		`ApplicationState\.DONE\b`, 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), "installer crashed") {
		t.Fatalf("serial-lane abort not detected: %v", err)
	}
}

// Both ubuntu lanes must declare the crash markers — a provider that
// forgets them silently returns to full-timeout burns.
func TestUbuntuCompletionAbortRegex(t *testing.T) {
	for name, c := range map[string]completion{
		"server":  (&ubuntuAutoinstall{}).completion(),
		"desktop": (&ubuntuDesktopAutoinstall{}).completion(),
	} {
		if !strings.Contains(c.abortRegex, "start a shell") ||
			!strings.Contains(c.abortRegex, "medium container") {
			t.Fatalf("%s completion lacks crash markers: %q", name, c.abortRegex)
		}
	}
}

// A resume that re-runs launch-install must blank the install target:
// rebooting the installer over the previous attempt's half-written
// LVM/ext4 layout leaves the initramfs journal-recovering dirty
// partitions and subiquity's storage probing an existing system —
// the ubuntu-server-20.04.6 e2e (2026-12-30) never recovered from
// exactly that.
func TestResetInstallDiskIfReinstalling(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	confSet(r.confPath, map[string]string{"disk_img": "disk.qcow2"})
	steps := planSteps(&ubuntuAutoinstall{}, &Profile{})
	li := 0
	for i, s := range steps {
		if s == "launch-install" {
			li = i
		}
	}

	// Resuming INTO the installer launch (or rewound to it): the disk
	// from the failed attempt goes away.
	disk := filepath.Join(dir, "disk.qcow2")
	os.WriteFile(disk, []byte("half-installed-system"), 0o600)
	r.resetInstallDiskIfReinstalling(steps, li)
	if _, err := os.Stat(disk); !os.IsNotExist(err) {
		t.Fatal("reinstall resume must blank the install target")
	}
	b, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(b), "RESUME_DISK_RESET") {
		t.Fatal("the disk reset must be on the record")
	}

	// Resuming PAST the install (launch-installed lane): the disk is
	// the installed system — wiping it would destroy the run's output.
	os.WriteFile(disk, []byte("installed-system"), 0o600)
	r.resetInstallDiskIfReinstalling(steps, li+2)
	if b, err := os.ReadFile(disk); err != nil || string(b) != "installed-system" {
		t.Fatal("post-install resume must keep the disk")
	}

	// A missing disk is a no-op (fresh pipeline state), not an error.
	os.Remove(disk)
	r.resetInstallDiskIfReinstalling(steps, li)
}
