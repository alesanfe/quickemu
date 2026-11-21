package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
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
	// distfiles drops no stage3-*-latest symlink — resolve the newest
	// dated tarball off the directory listing here, so the guest
	// fetches one concrete URL instead of 404ing mid-install.
	stage3, err := resolveGentooStage3()
	if err != nil {
		return fmt.Errorf("stage3 resolve: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderGentooInstall(r.p, hash, keys, stage3)), 0o644); err != nil {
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
	// Gentoo's minimal ISO is dracut live media — without
	// root=live:CDLABEL=<volid> + rd.live.squashimg the initramfs
	// loops on "Can't mount root filesystem" and drops to a debug
	// shell (real KVM run: 15min await-install timeout). The label
	// embeds the build stamp, so read it off the ISO's PVD instead
	// of hardcoding.
	args := "console=ttyS0 dokeymap cdroot nodhcp rd.live.dir=/ rd.live.squashimg=image.squashfs"
	if label, lerr := isoLabel(iso); lerr == nil && label != "" {
		args += " root=live:CDLABEL=" + strings.TrimSpace(label)
	}
	edits["boot_args"] = args
	return confSet(r.confPath, edits)
}

// gentooStage3Base is the autobuilds directory the stage3 tarball
// index is scraped from — kept as a var so tests can point it at a
// stub server.
var gentooStage3Base = "https://distfiles.gentoo.org/releases/amd64/" +
	"autobuilds/current-stage3-amd64-systemd/"

var gentooStage3Re = regexp.MustCompile(`stage3-amd64-systemd-\d{8}T\d{6}Z\.tar\.xz`)

// resolveGentooStage3 picks the newest dated stage3 tarball off the
// autobuilds index — names sort chronologically, so the last match
// is the freshest build.
func resolveGentooStage3() (string, error) {
	resp, err := http.Get(gentooStage3Base)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: %s", gentooStage3Base, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	names := map[string]bool{}
	for _, m := range gentooStage3Re.FindAll(body, -1) {
		names[string(m)] = true
	}
	if len(names) == 0 {
		return "", fmt.Errorf("no stage3 tarball listed at %s", gentooStage3Base)
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	return gentooStage3Base + sorted[len(sorted)-1], nil
}

func (g *gentooStage3) driveInstall(ctx context.Context, r *runCtx) error {
	// gentoo minimal autologins root — no login dance.
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint: `login:`, loginReply: "",
		prompt: `livecd.*#|root@livecd`})
}
