package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// provider_serial_gentoo.go — serial-console installer driver.

// --- Gentoo serial stage3 install --------------------------------------
//
// gentooStage3: minimal ISO drops to a root shell; the script does a
// textbook manual install — partition, fetch+untar stage3, chroot
// emerge of kernel-bin/grub/sshd, bootloader. Long but deterministic.
type gentooStage3 struct{}

func (g *gentooStage3) id() string                 { return "gentoo-stage3" }
func (g *gentooStage3) needsSecondBoot() bool      { return true }
func (g *gentooStage3) interactive() bool          { return false }
func (g *gentooStage3) completion() completion     { return completion{kind: completePoweroff} }
func (g *gentooStage3) postInstallFiles() []string { return nil }
func (g *gentooStage3) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (g *gentooStage3) sshUser(p *Profile) string { return p.Identity.Username }

func (g *gentooStage3) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Gentoo ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractCandidates(iso, r.vmDir, [][]string{
		{"boot", "gentoo", "gentoo.igz"},
		{"boot", "kernel-gentoo", "initramfs-gentoo"},
		{"boot", "vmlinuz", "initrd"},
	})
	if err != nil {
		return fmt.Errorf("gentoo boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderGentooInstall(r.p, hash, keys)), 0o644); err != nil {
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
	edits["kernel"] = firstOf(got, "gentoo", "kernel-gentoo", "vmlinuz")
	edits["initrd"] = firstOf(got, "gentoo.igz", "initramfs-gentoo", "initrd")
	edits["boot_args"] = "console=ttyS0 dokeymap"
	return confSet(r.confPath, edits)
}

func (g *gentooStage3) driveInstall(ctx context.Context, r *runCtx) error {
	// gentoo minimal autologins root — no login dance.
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint: `login:`, loginReply: "",
		prompt: `livecd.*#|root@livecd`})
}
