package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// provider_serial_nixos.go — serial-console installer driver.

// --- NixOS serial-driven nixos-install --------------------------------
//
// nixosSerial: the minimal ISO drops to a root shell on console, and
// the whole install is declarative — the run types fetch+run of a
// script that partitions, generates the hardware config, pulls our
// configuration.nix over slirp and nixos-installs. poweroff is the
// completion signal.
type nixosSerial struct{}

func (n *nixosSerial) id() string                 { return "nixos-serial" }
func (n *nixosSerial) needsSecondBoot() bool      { return true }
func (n *nixosSerial) interactive() bool          { return false }
func (n *nixosSerial) completion() completion     { return completion{kind: completePoweroff} }
func (n *nixosSerial) postInstallFiles() []string { return nil }
func (n *nixosSerial) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (n *nixosSerial) sshUser(p *Profile) string { return p.Identity.Username }

func (n *nixosSerial) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a NixOS ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractNixosBootfiles(iso, r.vmDir)
	if err != nil {
		return fmt.Errorf("nixos boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderNixosInstall(r.p, port)), 0o644); err != nil {
		return err
	}
	// Two bootloader variants — the live script picks by
	// /sys/firmware/efi: systemd-boot for OVMF, grub for SeaBIOS.
	for _, v := range []struct {
		name string
		efi  bool
	}{{"configuration-efi.nix", true}, {"configuration-bios.nix", false}} {
		if err := os.WriteFile(filepath.Join(r.artDir, v.name),
			[]byte(renderNixosConfig(r.p, hash, keys, v.efi)), 0o644); err != nil {
			return err
		}
	}
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got["bzImage"]
	edits["initrd"] = got["initrd"]
	// The initrd needs the store-path init= which only exists in the
	// ISO's own boot config — nixosBootArgs lifts the default APPEND.
	edits["boot_args"] = nixosBootArgs(iso) + " console=ttyS0"
	return confSet(r.confPath, edits)
}

func (n *nixosSerial) driveInstall(ctx context.Context, r *runCtx) error {
	// NixOS ≥26 minimal media autologin the nixos user — no getty
	// question, no root shell: the driver elevates with passwordless
	// sudo once `[nixos@nixos ~]$` shows. Older releases still reach
	// `nixos login:` and answer `root` directly, landing on the same
	// root prompt.
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint: `nixos login:`, loginReply: "root\n",
		prompt:  `nixos@nixos.{0,30}\$|root@nixos`,
		elevate: "sudo -i\n", rootPrompt: `root@nixos`})
}
