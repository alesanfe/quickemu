package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// provider_serial_calculate.go — serial-console installer driver.

// --- Calculate Linux serial cl-install --------------------------------
//
// calculateClinstall: Calculate's live media ships cl-install, a
// genuinely scriptable installer — `cl-install -d /dev/vda` does the
// whole disk install non-interactively. The serial shell then does
// user/sshd by chroot.
type calculateClinstall struct{}

func (c *calculateClinstall) id() string                 { return "calculate-clinstall" }
func (c *calculateClinstall) needsSecondBoot() bool      { return true }
func (c *calculateClinstall) interactive() bool          { return false }
func (c *calculateClinstall) completion() completion     { return completion{kind: completePoweroff} }
func (c *calculateClinstall) postInstallFiles() []string { return nil }
func (c *calculateClinstall) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (c *calculateClinstall) sshUser(p *Profile) string { return p.Identity.Username }

func (c *calculateClinstall) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Calculate ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractCandidates(iso, r.vmDir, [][]string{
		{"boot", "calculate", "initrd"},
		{"boot", "vmlinuz", "initrd"},
		{"boot", "kernel", "initramfs"},
	})
	if err != nil {
		return fmt.Errorf("calculate boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderCalculateInstall(r.p, hash, keys)), 0o644); err != nil {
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
	edits["kernel"] = firstOf(got, "calculate", "vmlinuz", "kernel")
	edits["initrd"] = firstOf(got, "initrd", "initramfs")
	// The live initrd is dracut: with no root= it drops to a debug
	// shell (verified on the real KVM run — dracut FATAL then a
	// curl-less emergency env). Inherit the ISO's own bootloader
	// args (root=live:CDLABEL=… and friends) and add serial.
	if args, ok := isoAppendArgs(iso); ok {
		edits["boot_args"] = args + " console=ttyS0"
	} else {
		lbl, _ := isoVolumeID(iso)
		if lbl == "" {
			lbl = "CALCULATE"
		}
		edits["boot_args"] = "root=live:CDLABEL=" + lbl + " console=ttyS0"
	}
	return confSet(r.confPath, edits)
}

func (c *calculateClinstall) driveInstall(ctx context.Context, r *runCtx) error {
	// calculate live: login root, empty password accepted by pressing
	// enter — "root\n\n" covers both no-password and password-free
	// getty variants.
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint: `login:`, loginReply: "root\n",
		prompt: `root@.*#|]#`})
}
