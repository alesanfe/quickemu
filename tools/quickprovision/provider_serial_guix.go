package main

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// provider_serial_guix.go — serial-console installer driver.

// --- Guix serial guix system init -------------------------------------
//
// guixSerial mirrors nixos-serial: the install image's shepherd spawns
// a root getty on the console; a fetched script partitions, cow-stores
// and guix system init's the rendered config.scm. Kernel and initrd
// sit under /gnu/store/<hash>-… — the paths are parsed out of the
// ISO's own grub.cfg so any release layout resolves, then extracted
// by their store dir.
type guixSerial struct{}

func (g *guixSerial) id() string                 { return "guix-serial" }
func (g *guixSerial) needsSecondBoot() bool      { return true }
func (g *guixSerial) interactive() bool          { return false }
func (g *guixSerial) completion() completion     { return completion{kind: completePoweroff} }
func (g *guixSerial) postInstallFiles() []string { return nil }
func (g *guixSerial) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (g *guixSerial) sshUser(p *Profile) string { return p.Identity.Username }

// grubLinuxRe/grubInitrdRe match the first menuentry's kernel and
// initrd lines in an ISO grub.cfg: `linux <store path> <args…>`.
var (
	grubLinuxRe  = regexp.MustCompile(`(?m)^\s*linux\s+(\S+)\s*(.*)$`)
	grubInitrdRe = regexp.MustCompile(`(?m)^\s*initrd\s+(\S+)\s*$`)
)

func (g *guixSerial) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Guix ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	cfgFile, err := extractBootfiles(iso, "grub", r.vmDir, []string{"grub.cfg"})
	if err != nil {
		return fmt.Errorf("guix grub.cfg: %w", err)
	}
	cfg, err := os.ReadFile(cfgFile["grub.cfg"])
	if err != nil {
		return fmt.Errorf("guix grub.cfg: %w", err)
	}
	kPath, kArgs, iPath := "", "", ""
	if m := grubLinuxRe.FindStringSubmatch(string(cfg)); m != nil {
		kPath, kArgs = m[1], strings.TrimSpace(m[2])
	}
	if m := grubInitrdRe.FindStringSubmatch(string(cfg)); m != nil {
		iPath = m[1]
	}
	if kPath == "" || iPath == "" {
		return fmt.Errorf("guix grub.cfg: no linux/initrd entries found")
	}
	// dirMatch's contains-test finds the store dirs by basename — the
	// hash prefix is part of the name so the match is precise.
	kern, err := extractBootfiles(iso, path.Base(path.Dir(kPath)), r.vmDir,
		[]string{path.Base(kPath)})
	if err != nil {
		return fmt.Errorf("guix kernel: %w", err)
	}
	init, err := extractBootfiles(iso, path.Base(path.Dir(iPath)), r.vmDir,
		[]string{path.Base(iPath)})
	if err != nil {
		return fmt.Errorf("guix initrd: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	keysFile := filepath.Join(r.artDir, "keys.pub")
	if err := os.WriteFile(keysFile,
		[]byte(strings.TrimSpace(strings.Join(keys, "\n"))+"\n"), 0o644); err != nil {
		return err
	}
	for _, f := range [][2]string{
		{"install.sh", renderGuixInstall(r.artPort)},
		{"config-efi.scm", renderGuixConfig(r.p, hash, true)},
		{"config-bios.scm", renderGuixConfig(r.p, hash, false)},
	} {
		if err := os.WriteFile(filepath.Join(r.artDir, f[0]), []byte(f[1]), 0o644); err != nil {
			return err
		}
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	r.e.progress("prepare",
		fmt.Sprintf("guix artifacts at http://10.0.2.2:%d/", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = kern[path.Base(kPath)]
	edits["initrd"] = init[path.Base(iPath)]
	// The ISO's own --root/--system/--load args boot the live system;
	// console=ttyS0 puts shepherd's getty on the serial socket.
	edits["boot_args"] = kArgs + " console=ttyS0"
	return confSet(r.confPath, edits)
}

func (g *guixSerial) driveInstall(ctx context.Context, r *runCtx) error {
	// The install image runs the guided newt installer on tty1 and a
	// getty on the serial console — root has no password there. If a
	// release puts the installer on serial instead, the prompt wait
	// times out loudly rather than typing into menus.
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint: `guix login:|login:`, loginReply: "root\n",
		// Hostname-bearing prompt only — `]#`/`.*#` alternatives can
		// match kernel/boot chatter seconds after launch.
		prompt: `root@guix`})
}
