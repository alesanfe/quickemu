package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// provider_serial_um.go — Ultramarine's -live-anaconda ISOs.
//
// These are Fedora-live hybrids: /boot/vmlinuz + initramfs.img boot a
// live desktop (EROFS rootfs) that carries anaconda and the product
// repos, but there is no installer dracut stage — inst.ks on the
// kernel cmdline is ignored and the machine lands on a login prompt.
// The flow is therefore interactive-serial: log in as liveuser
// (empty-password sudo), fetch the kickstart over slirp and run
// `anaconda -T -C` ourselves. Completion is the ks `poweroff`
// directive (guest exit) or the RC marker we echo afterwards.
type ultramarineLive struct{}

func (u *ultramarineLive) id() string                 { return "ultramarine-live" }
func (u *ultramarineLive) needsSecondBoot() bool      { return true }
func (u *ultramarineLive) interactive() bool          { return false }
func (u *ultramarineLive) completion() completion     { return completion{kind: completePoweroff} }
func (u *ultramarineLive) postInstallFiles() []string { return nil }
func (u *ultramarineLive) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (u *ultramarineLive) sshUser(p *Profile) string { return p.Identity.Username }

func (u *ultramarineLive) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this an Ultramarine ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	vol, err := isoVolumeID(iso)
	if err != nil {
		return fmt.Errorf("ultramarine ISO label: %w", err)
	}
	got, err := extractBootfiles(iso, "boot", r.vmDir,
		[]string{"vmlinuz", "initramfs.img"})
	if err != nil {
		return fmt.Errorf("ultramarine boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	// No cdrom/url source line: anaconda inside the live image uses
	// the product repos it was built with (ultramarine.repo & co).
	if err := os.WriteFile(filepath.Join(r.artDir, "ks.cfg"),
		[]byte(renderKickstart(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got["vmlinuz"]
	edits["initrd"] = got["initramfs.img"]
	// root=live:CDLABEL=<ISO volume id> mounts the EROFS live rootfs;
	// rd.live.image tells dracut to find LiveOS/squashfs.img on it.
	edits["boot_args"] = fmt.Sprintf(
		"root=live:CDLABEL=%s rd.live.image console=ttyS0", vol)
	return confSet(r.confPath, edits)
}

// driveInstall logs into the live session and runs the kickstart.
// The guest either powers off itself (ks `poweroff`) or returns to
// the login shell where we echo a marker and power off manually —
// the poll below accepts either ending.
func (u *ultramarineLive) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	if err := r.waitSerialPattern(ctx, `login:`, 15*time.Minute); err != nil {
		return err
	}
	if err := r.ser.write("liveuser\n"); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	// liveuser has an empty password: if the getty asks Password: a
	// bare Enter satisfies it, and at a plain shell it is a no-op.
	time.Sleep(2 * time.Second)
	_ = r.ser.write("\n")
	time.Sleep(2 * time.Second)
	// Confirm the shell is up before typing the payload — the getty
	// can lag a few seconds behind the password-less login. The
	// marker is quoted so the tty echo can't satisfy the match.
	if err := r.ser.write("echo __UM_''RDY__\n"); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	if err := r.waitSerialPattern(ctx, `__UM_RDY__`, 3*time.Minute); err != nil {
		return err
	}
	time.Sleep(2 * time.Second)
	// anaconda -T -C prints progress on the console (captured in
	// serial.log); its rc lands in UMRC=<n> for post-mortems. ks.cfg
	// is fetched from the seed HTTP server over slirp.
	cmd := fmt.Sprintf(
		"curl -sf http://10.0.2.2:%d/ks.cfg -o /tmp/ks.cfg && "+
			"echo '' | sudo -S anaconda -T -C --kickstart /tmp/ks.cfg; "+
			"echo UM''RC=$?\n", r.artPort)
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "anaconda -T -C running from live session")
	re := regexp.MustCompile(`UMRC=[0-9]`)
	log := filepath.Join(r.artDir, "serial.log")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if pid := r.qemuPID; pid > 0 && !pidAlive(pid) {
			return nil // powered off — ks `poweroff` on success
		}
		if b, err := os.ReadFile(log); err == nil && re.Match(b[r.serMark:]) {
			// anaconda returned without powering off — shut down
			// ourselves so a failed run still ends cleanly.
			_ = r.ser.write("sync; poweroff\n")
			return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
		}
		time.Sleep(5 * time.Second)
	}
	return fmt.Errorf("anaconda did not finish within %s", timeout)
}
