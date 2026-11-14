package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// provider_serial_freebsd.go — serial-console installer driver. (named *_fbsd/_netsets: bare _freebsd/_netbsd filename suffixes are GOOS build constraints)

// --- FreeBSD serial Live-CD install ------------------------------------
//
// freebsdShell navigates bsdinstall's start menu to the Live CD entry
// (arrow keys are escape sequences on serial), logs in as root, and
// runs the same fetch-and-run script pattern as arch/nixos — the
// script does gpart/newfs/tar extraction from the ISO's own dist sets.
type freebsdShell struct{}

func (f *freebsdShell) id() string                 { return "freebsd-shell" }
func (f *freebsdShell) needsSecondBoot() bool      { return true }
func (f *freebsdShell) interactive() bool          { return false }
func (f *freebsdShell) completion() completion     { return completion{kind: completePoweroff} }
func (f *freebsdShell) postInstallFiles() []string { return nil }
func (f *freebsdShell) dropConfKeys() []string {
	return []string{"iso", "fixed_iso"}
}
func (f *freebsdShell) sshUser(p *Profile) string { return p.Identity.Username }

func (f *freebsdShell) prepare(r *runCtx) error {
	if confGet(r.confPath, "iso") == "" {
		return fmt.Errorf("conf %s has no iso= — is this a FreeBSD ISO VM?", r.confPath)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderFreeBSDInstall(r.p, hash, keys)), 0o644); err != nil {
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
	// FreeBSD's loader reads /boot.config off the ISO — serial output
	// on the disc images is the default in current releases; if an
	// image ships vidconsole-only this provider will time out waiting.
	return confSet(r.confPath, edits)
}

// driveInstall: Welcome menu → Live CD (2×Down+Enter) → login root →
// fetch+run. The nav sequence goes out blind once the menu shows.
func (f *freebsdShell) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	log := filepath.Join(r.artDir, "serial.log")
	if b, err := os.ReadFile(log); err == nil &&
		strings.Contains(string(b), "install.sh | sh") {
		return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
	}
	// "Welcome to FreeBSD" also shows in the loader menu — wait for
	// bsdinstall's own menu items instead so the nav keys below land
	// on the real dialog. On serial the installer first asks for a
	// console type — Enter takes the vt100 default.
	line, err := r.waitSerialMatch(ctx,
		`Console type|Live CD|FreeBSD Installer`,
		15*time.Minute)
	if err != nil {
		return err
	}
	if strings.Contains(line, "Console type") {
		time.Sleep(time.Second)
		if err := r.ser.write("\n"); err != nil {
			return fmt.Errorf("serial term: %w", err)
		}
		if err := r.waitSerialPattern(ctx,
			`Live CD|FreeBSD Installer`,
			3*time.Minute); err != nil {
			return err
		}
	}
	// Menu order: Install, Shell, Live CD — down,down,enter. Extra
	// settle time so the dialog redraws before keys land.
	time.Sleep(4 * time.Second)
	if err := r.ser.write("\x1b[B\x1b[B\r"); err != nil {
		return fmt.Errorf("serial nav: %w", err)
	}
	if err := r.waitSerialPattern(ctx, `login:`, 3*time.Minute); err != nil {
		return err
	}
	if err := r.ser.write("root\n"); err != nil {
		return fmt.Errorf("serial login: %w", err)
	}
	if err := r.waitSerialPattern(ctx, `root@|#`, 2*time.Minute); err != nil {
		return err
	}
	time.Sleep(2 * time.Second)
	// The live env brings vtnet0 up empty — fetch can't reach slirp
	// until dhclient has run (the script also runs dhclient, but it
	// has to be downloaded first).
	cmd := fmt.Sprintf("dhclient vtnet0; "+
		"fetch -qo - http://10.0.2.2:%d/install.sh | sh\n", r.artPort)
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "install command sent — freebsd install running")
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
}
