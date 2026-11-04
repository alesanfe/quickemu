package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// provider_serial_slackware.go — serial-console installer driver.

// --- Slackware serial install ----------------------------------------
//
// slackwareLive: the install media boots to a bare `slackware login:`
// (root, no password); the script partitions, installpkg's every
// series from the mounted CD (Slackware's recommended full install),
// writes lilo.conf/elilo.conf, and enables sshd+DHCP by hand — no
// dialog tools needed.
type slackwareLive struct{}

func (s *slackwareLive) id() string                 { return "slackware-live" }
func (s *slackwareLive) needsSecondBoot() bool      { return true }
func (s *slackwareLive) interactive() bool          { return false }
func (s *slackwareLive) completion() completion     { return completion{kind: completePoweroff} }
func (s *slackwareLive) postInstallFiles() []string { return nil }
func (s *slackwareLive) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (s *slackwareLive) sshUser(p *Profile) string { return p.Identity.Username }

func (s *slackwareLive) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Slackware ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	// The ISO ships kernels/{hugesmp.s,huge.s,generic.s}/bzImage — the
	// immediate parent dir is what the prefix matcher sees, and
	// hugesmp.s (SMP, PATA+SATA builtin) is the right installer kernel.
	kern, err := extractBootfiles(iso, "hugesmp", r.vmDir,
		[]string{"bzimage"})
	if err != nil {
		return fmt.Errorf("slackware kernel: %w", err)
	}
	initrd, err := extractBootfiles(iso, "isolinux", r.vmDir,
		[]string{"initrd.img"})
	if err != nil {
		return fmt.Errorf("slackware initrd: %w", err)
	}
	got := map[string]string{"bzImage": kern["bzimage"], "initrd.img": initrd["initrd.img"]}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderSlackwareInstall(r.p, hash, keys)), 0o644); err != nil {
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
	edits["kernel"] = got["bzImage"]
	edits["initrd"] = got["initrd.img"]
	// Mirrors the ISO's isolinux append line minus the initrd key the
	// launcher adds itself.
	edits["boot_args"] = "console=ttyS0 load_ramdisk=1 prompt_ramdisk=0 rw " +
		"printk.time=0 SLACK_KERNEL=hugesmp.s"
	return confSet(r.confPath, edits)
}

func (s *slackwareLive) driveInstall(ctx context.Context, r *runCtx) error {
	// slackware login: root (no password on the install media).
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint:  `slackware login:|login:`,
		loginReply: "root\n",
		prompt:     `root@slackware|root@darkstar|/#`})
}
