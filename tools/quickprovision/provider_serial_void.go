package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// provider_serial_void.go — serial-console installer driver.

// --- Void Linux serial xbps install ------------------------------------
//
// voidXbps: live ISO login root/voidlinux → root shell → script does
// sfdisk/mkfs/xbps-install -r /mnt base-system from the void mirror.
type voidXbps struct{}

func (v *voidXbps) id() string                 { return "void-xbps" }
func (v *voidXbps) needsSecondBoot() bool      { return true }
func (v *voidXbps) interactive() bool          { return false }
func (v *voidXbps) completion() completion     { return completion{kind: completePoweroff} }
func (v *voidXbps) postInstallFiles() []string { return nil }
func (v *voidXbps) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (v *voidXbps) sshUser(p *Profile) string { return p.Identity.Username }

func (v *voidXbps) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Void ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractCandidates(iso, r.vmDir, [][]string{
		{"boot", "vmlinuz", "initrd"},
		{"boot", "vmlinuz", "initramfs"},
		{"boot", "vmlinux", "initrd"},
	})
	if err != nil {
		return fmt.Errorf("void boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	// musl editions pull from a different repo path.
	musl := strings.Contains(strings.ToLower(r.p.System.Edition), "musl")
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderVoidInstall(r.p, hash, keys, musl)), 0o644); err != nil {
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
	edits["kernel"] = firstOf(got, "vmlinuz", "vmlinux")
	edits["initrd"] = firstOf(got, "initrd", "initramfs")
	// The live initramfs is dracut: without root=live:CDLABEL=<volid>
	// it cannot find the squashfs on the CD and drops to a debug
	// shell. Read the real volume id — respins/editions rename it.
	lbl, _ := isoVolumeID(iso)
	if lbl == "" {
		lbl = "VOID_LIVE"
	}
	edits["boot_args"] = "root=live:CDLABEL=" + lbl + " ro init=/sbin/init" +
		" rd.luks=0 rd.md=0 rd.dm=0 rd.live.overlay.overlayfs=1 console=ttyS0"
	return confSet(r.confPath, edits)
}

func (v *voidXbps) driveInstall(ctx context.Context, r *runCtx) error {
	// void-live login is root/voidlinux — two lines sent as one reply.
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint:     `void-live login:|login:`,
		loginReply:    "root\n",
		passwordHint:  `[Pp]assword:`,
		passwordReply: "voidlinux\n",
		// A bare `]#`/`$` alternative matches boot chatter before any
		// shell exists — the prompt alternative must carry the host
		// name (flatcar's kernel banner fired `flatcar.*#` live).
		// void-live is the probe-verified exception: root's shell on
		// the live serial console is sh, not bash, so the post-login
		// prompt is a bare newline-hash-space — `root@void-live` never
		// prints and the driver re-typed the login into the open shell
		// ("-sh: 2: root: not found"). The bare-hash alternative is
		// safe here because the boot chatter never emits it: the motd
		// banner is 79 consecutive hashes (no hash-space) and the
		// scan of a real boot log shows zero pre-login hits.
		prompt: `root@void-live|\n# `})
	// No pre/fetch override needed: void-live ships no curl/wget/
	// busybox at all (probe-verified on 20250202 — the stock chain
	// died with three not-founds), but it DOES ship python3 and the
	// default chain now closes with a python3-urllib fallback that
	// needs no installs. The alternative — bootstrapping curl over
	// xbps — was abandoned after two probe-verified dependency-hell
	// escalations: xbps refuses to install until xbps itself updates
	// (fine), then repo curl/libcurl demand newer libssh2 than the
	// live rootfs carries and the transaction aborts with unresolved
	// dependencies; the rolling repo cannot be satisfied against a
	// frozen live image without a full system upgrade that would
	// blow the tmpfs budget.
}

// firstOf returns the extracted path for the first key present.
func firstOf(got map[string]string, keys ...string) string {
	for _, k := range keys {
		if got[k] != "" {
			return got[k]
		}
	}
	return ""
}
