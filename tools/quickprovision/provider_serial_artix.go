package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// provider_serial_artix.go — serial-console installer driver.

// --- Artix serial basestrap ------------------------------------------
//
// artixBasestrap is arch-pacstrap's cousin: artix ISOs (based on
// archiso-style media) boot to a root console; the script basestraps
// base + openrc from artix repos, then fstabgen + artix-chroot for
// user/grub/services.
type artixBasestrap struct{}

func (a *artixBasestrap) id() string                 { return "artix-basestrap" }
func (a *artixBasestrap) needsSecondBoot() bool      { return true }
func (a *artixBasestrap) interactive() bool          { return false }
func (a *artixBasestrap) completion() completion     { return completion{kind: completePoweroff} }
func (a *artixBasestrap) postInstallFiles() []string { return nil }
func (a *artixBasestrap) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (a *artixBasestrap) sshUser(p *Profile) string { return p.Identity.Username }

func (a *artixBasestrap) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this an Artix ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractCandidates(iso, r.vmDir, [][]string{
		{"boot", "vmlinuz-linux", "initramfs-linux.img"},
		{"artix", "boot", "x86_64", "vmlinuz", "artix.img"},
		{"boot", "x86_64", "vmlinuz", "initramfs"},
	})
	if err != nil {
		return fmt.Errorf("artix boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderArtixInstall(r.p, hash, keys)), 0o644); err != nil {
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
	// Same constraint as arch-pacstrap: single MBR partition, no ESP
	// — under OVMF the bootctl path fails and the installed disk
	// falls through to PXE on second boot. Force SeaBIOS for the
	// grub path unless the profile explicitly picks a firmware.
	if r.p.Machine.Boot == "" {
		edits["boot"] = "legacy"
	}
	edits["kernel"] = firstOf(got, "vmlinuz-linux", "vmlinuz")
	edits["initrd"] = firstOf(got, "initramfs-linux.img", "artix.img", "initramfs")
	edits["boot_args"] = "console=ttyS0"
	return confSet(r.confPath, edits)
}

func (a *artixBasestrap) driveInstall(ctx context.Context, r *runCtx) error {
	// root/artix — on autologin media the second line lands harmlessly
	// as a failed command.
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint:  `artixiso login:|login:`,
		loginReply: "root\nartix\n",
		prompt:     `root.{0,40}@artixiso|root.{0,40}@artix|]#`})
}
