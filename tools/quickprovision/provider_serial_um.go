package main

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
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
	// Fedora-live hybrids keep the boot pair in one of two layouts:
	// ultramarine's /boot/{vmlinuz,initramfs.img} or the classic
	// live ISO's /images/pxeboot/{vmlinuz,initrd.img} (risios).
	var got map[string]string
	for _, l := range []struct {
		dir   string
		names []string
	}{
		{"boot", []string{"vmlinuz", "initramfs.img"}},
		{"images/pxeboot", []string{"vmlinuz", "initrd.img"}},
		{"images/pxeboot", []string{"vmlinuz", "initramfs.img"}},
	} {
		if got, err = extractBootfiles(iso, l.dir, r.vmDir, l.names); err == nil {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("ultramarine boot files: %w", err)
	}
	if got["initramfs.img"] == "" {
		got["initramfs.img"] = got["initrd.img"]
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
	// install.sh is written after the server is up so it can embed the
	// seed port — the server reads files per request, so the late write
	// is still served.
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderUltramarineInstall(r.p, hash, keys, port)), 0o644); err != nil {
		return err
	}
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

// driveInstall logs into the live session and runs install.sh. The
// script uses anaconda as resolver+downloader — its libdnf5
// transaction wedges at "Preparing transaction" — then finishes with
// rpm --root on the RPM cache anaconda fetched. The guest powers off
// itself at the end; __UM_INSTALL_FAIL__ marks a dead end.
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
	cmd := fmt.Sprintf(
		"curl -sf http://10.0.2.2:%d/install.sh -o /tmp/install.sh && "+
			"echo '' | sudo -S bash /tmp/install.sh\n", r.artPort)
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "ultramarine install.sh running (anaconda+rpm fallback)")
	reFail := regexp.MustCompile(`__UM_INSTALL_FAIL__`)
	log := filepath.Join(r.artDir, "serial.log")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if pid := int(r.qemuPID.Load()); pid > 0 && !pidAlive(pid) {
			// powered off — clean unless the fail marker was logged
			if b, err := os.ReadFile(log); err == nil &&
				reFail.Match(b[r.serMark:]) {
				return fmt.Errorf("ultramarine install failed (see serial.log)")
			}
			return nil
		}
		if b, err := os.ReadFile(log); err == nil && reFail.Match(b[r.serMark:]) {
			return fmt.Errorf("ultramarine install failed: %s",
				failTail(b[r.serMark:]))
		}
		time.Sleep(5 * time.Second)
	}
	return fmt.Errorf("ultramarine install did not finish within %s", timeout)
}

// failTail extracts the most recent __UM_INSTALL_FAIL__ reason line.
func failTail(b []byte) string {
	lines := strings.Split(string(b), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "__UM_INSTALL_FAIL__") {
			return strings.TrimSpace(lines[i])
		}
	}
	return "unknown"
}

// renderUltramarineInstall emits the script run inside the live
// session. anaconda resolves the package set and downloads the
// payload RPMs, but its libdnf5 transaction wedges at "Preparing
// transaction" — reproduced on the manual probe and the e2e attempt
// (single-core spin, zero disk writes for 30+ min). The script
// therefore uses anaconda only as resolver+downloader: a watchdog
// kills it once the RPM cache stops growing, then rpm --root over
// the cached RPMs plus the kernel-install/grub2 steps a normal
// Fedora install performs does the real installation.
//
//go:embed install_ultramarine.sh.tmpl
var ultramarineInstallTmplText string

var ultramarineInstallTmpl = template.Must(
	template.New("ultramarine-install").Parse(ultramarineInstallTmplText))

// renderUltramarineInstall emits the script run inside the live
// environment; the body lives in install_ultramarine.sh.tmpl so the
// shell stays reviewable as shell instead of a Go literal.
func renderUltramarineInstall(p *Profile, hash string, keys []string, port int) string {
	lang := p.Locale.Lang
	if lang == "" {
		lang = "en_US.UTF-8"
	}
	kbd := p.Locale.Keyboard
	if kbd == "" {
		kbd = "us"
	}
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	var b strings.Builder
	// Parse+Execute at package init — a malformed template is a
	// compile-time-class failure, not a runtime surprise.
	_ = ultramarineInstallTmpl.Execute(&b, map[string]any{
		"User":     p.Identity.Username,
		"Hostname": p.Identity.Hostname,
		"Lang":     lang,
		"Kbd":      kbd,
		"Tz":       tz,
		"Hash":     hash,
		"Keys":     strings.Join(keys, "\n"),
		"Port":     fmt.Sprint(port),
	})
	return b.String()
}
