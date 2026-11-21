package main

// main_lifecycle_test.go — main.go lifecycle helpers: quickprovisionPidAlive procfs/pid probing.

import (
	"os"
	"os/exec"
	"runtime"
	"testing"
)

// ---- quickprovisionPidAlive --------------------------------------------

func TestQuickprovisionPidAlive(t *testing.T) {
	// Our own test binary is named quickprovision.test — /proc cmdline
	// contains "quickprovision" → live.
	if !quickprovisionPidAlive(os.Getpid()) {
		t.Fatal("self pid must read as a live quickprovision")
	}
	// A dead pid is gone.
	if quickprovisionPidAlive(1 << 22) {
		t.Fatal("impossible pid must be dead")
	}
	// A live foreign process whose cmdline lacks the name → false on
	// the cmdline check even though kill -0 would pass.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skip("cannot spawn sleep")
	}
	defer cmd.Process.Kill()
	if quickprovisionPidAlive(cmd.Process.Pid) {
		t.Fatal("foreign sleep must not match the quickprovision cmdline")
	}
}

func TestQuickprovisionPidAliveLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("procfs path is linux-only")
	}
	// Our own test binary: .../quickprovision.test — matches.
	if !quickprovisionPidAlive(os.Getpid()) {
		t.Fatal("self pid must read as quickprovision")
	}
	// A foreign process whose cmdline lacks the marker.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skip("no sleep binary")
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()
	if quickprovisionPidAlive(cmd.Process.Pid) {
		t.Fatal("sleep must not read as quickprovision")
	}
	// Dead pid → /proc read fails → false.
	if quickprovisionPidAlive(999999) {
		t.Fatal("dead pid must be false")
	}
}

// openbsdAutoinstall.driveInstall end-to-end over the serial.log +
// serialTap harness — both entry shapes: the boot> countdown that
// needs the tty switch, and a boot that lands on the menu directly.
