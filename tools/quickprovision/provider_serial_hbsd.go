package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// provider_serial_hbsd.go — HardenedBSD serial install driver.
//
// The HBSD install ISO boots the stock FreeBSD loader menu whose
// bsdinstall wizard cannot be driven over serial (bsddialog reads
// ESC-prefixed arrow keys as cancel). The supported headless path is
// the loader's own "Boot Single user" entry: SPACE pauses the
// autoboot countdown, '2' selects single-user, RETURN at the shell
// pathname prompt drops to a root shell on ttyu0. From there the
// provider fetches install.sh over slirp and the script does the
// whole install with plain gpart/newfs/tar — bsdinstall's
// scriptedpart segfaults on this build after partitioning, so the
// script replicates the post-scriptedpart steps itself (mount, dist
// extraction, bootconfig-equivalent ESP copy, fstab/rc.conf).
type hardenedBSDShell struct{}

func (h *hardenedBSDShell) id() string            { return "hardenedbsd-shell" }
func (h *hardenedBSDShell) needsSecondBoot() bool { return true }
func (h *hardenedBSDShell) interactive() bool     { return false }
func (h *hardenedBSDShell) completion() completion {
	return completion{kind: completePoweroff}
}
func (h *hardenedBSDShell) postInstallFiles() []string { return nil }
func (h *hardenedBSDShell) dropConfKeys() []string {
	return []string{"iso", "fixed_iso"}
}

// Root login: the base system ships no sudo and pkg has no offline
// repo on the media — key-only root is the only privilege path that
// exists, and priv() returns "" for it.
func (h *hardenedBSDShell) sshUser(p *Profile) string { return "root" }

func (h *hardenedBSDShell) prepare(r *runCtx) error {
	if confGet(r.confPath, "iso") == "" {
		return fmt.Errorf("conf %s has no iso= — is this a HardenedBSD ISO VM?", r.confPath)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderHardenedBSDInstall(r.p, keys)), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	// The ISO stays attached: it is the boot device AND the source of
	// /usr/freebsd-dist. dropConfKeys removes it for the second boot.
	return confSet(r.confPath, edits)
}

// driveInstall: loader menu → SPACE pause → '2' single-user → RETURN
// at the shell-path prompt → root shell → tmpfs+dhclient → fetch and
// run install.sh. Serial input is canonical — every write stays well
// under the line limit and keypresses are paced.
func (h *hardenedBSDShell) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	log := filepath.Join(r.artDir, "serial.log")
	if b, err := os.ReadFile(log); err == nil &&
		strings.Contains(string(b), "install.sh") {
		return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
	}
	// The loader menu offers "2. Boot Single user". SPACE pauses the
	// 10s autoboot countdown — spam it so the pause lands even if the
	// menu redraws mid-count.
	if _, err := r.waitSerialMatch(ctx,
		`Boot Single user|Autoboot in|Console type`, 15*time.Minute); err != nil {
		return err
	}
	for i := 0; i < 30; i++ {
		if err := r.ser.write(" "); err != nil {
			return fmt.Errorf("serial pause: %w", err)
		}
		time.Sleep(120 * time.Millisecond)
	}
	time.Sleep(time.Second)
	// '5' flips "Cons: Dual (Video primary)" to serial-only — without
	// it /dev/console stays on the (headless) framebuffer and the
	// single-user shell prompt never reaches the serial socket.
	if err := r.ser.write("5"); err != nil {
		return fmt.Errorf("serial console toggle: %w", err)
	}
	time.Sleep(time.Second)
	// '2' boots single-user directly (loader menu takes the digit, no
	// ENTER needed). The kernel then asks for the shell pathname.
	if err := r.ser.write("2"); err != nil {
		return fmt.Errorf("serial single-user: %w", err)
	}
	line, err := r.waitSerialMatch(ctx,
		`pathname of shell|root@`, 5*time.Minute)
	if err != nil {
		return err
	}
	if strings.Contains(line, "pathname") {
		if err := r.ser.write("\r"); err != nil {
			return fmt.Errorf("serial shell path: %w", err)
		}
		if err := r.waitSerialPattern(ctx, `root@`, 3*time.Minute); err != nil {
			return err
		}
	}
	// Single-user root is the live env on a read-only ISO root:
	// dhclient needs writable /var/run+/var/db and the fetched script
	// needs /tmp — all tmpfs (verified: /tmp stays read-only here).
	time.Sleep(2 * time.Second)
	// The FAI''L quoting keeps the literal marker out of the tty echo —
	// waitSerialMatch scans the log and a plain 'echo __HBSD_INSTALL_
	// FAIL__' in the command line would false-positive before the
	// script even runs.
	cmd := fmt.Sprintf(
		"for d in /tmp /var/run /var/db; do mount -t tmpfs tmpfs $d 2>/dev/null; done; "+
			"dhclient vtnet0; "+
			"fetch -qo - http://10.0.2.2:%d/install.sh > /tmp/install.sh && "+
			"sh /tmp/install.sh || echo __HBSD_INSTALL_FAI''L__fetch\n",
		r.artPort)
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "hardenedbsd install running")
	line, err = r.waitSerialMatch(ctx,
		`__HBSD_INSTALL_DONE__|__HBSD_INSTALL_FAIL__`, timeout)
	if err != nil {
		return err
	}
	if strings.Contains(line, "__HBSD_INSTALL_FAIL__") {
		return fmt.Errorf("hardenedbsd install failed: %s", strings.TrimSpace(line))
	}
	// install.sh ends with poweroff — the qemu exit is the completion.
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
}
