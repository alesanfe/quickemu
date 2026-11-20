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
		// 2026 artix layout: /boot/vmlinuz-x86_64 + initramfs-x86_64.img
		// (Rock Ridge spellings first, raw ISO9660 underscore names second)
		{"boot", "vmlinuz-x86_64", "initramfs-x86_64.img"},
		{"boot", "vmlinuz_x86_64", "initramfs_x86_64.img"},
		// archiso naming used by older media
		{"boot", "vmlinuz-linux", "initramfs-linux.img"},
		{"boot", "vmlinuz", "initramfs"},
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
	edits["kernel"] = firstOf(got, "vmlinuz-linux", "vmlinuz-x86_64", "vmlinuz_x86_64", "vmlinuz")
	edits["initrd"] = firstOf(got, "initramfs-linux.img", "initramfs-x86_64.img", "initramfs_x86_64.img", "artix.img", "initramfs")
	// The artix initramfs hook finds the live media by volume label
	// (/dev/disk/by-label/$label → LiveOS/rootfs.img); without it the
	// boot drops to a rootfs shell ("device did not show up").
	// init=/bin/sh skips openrc + its VGA-only getty entirely: the
	// initramfs mounts the live root then switch_root execs a root
	// PID1 shell on console=ttyS0 — serial-driven install, no login
	// dance and no sendkey races (the getty can land on either the
	// artix or root user, which silently bricked the VGA path).
	bootArgs := "console=ttyS0 init=/bin/sh"
	if label, lerr := isoLabel(iso); lerr == nil && label != "" {
		bootArgs += " label=" + label
	}
	edits["boot_args"] = bootArgs
	return confSet(r.confPath, edits)
}

func (a *artixBasestrap) driveInstall(ctx context.Context, r *runCtx) error {
	// init=/bin/sh (see prepare): PID1 bash lives on ttyS0, printing
	// its "no job control" banner then a bare sh-N.N# prompt — no
	// getty, no login. The script carries its own env preamble
	// (PATH, mounts, slirp static net) since PID1 gets env -i.
	return driveSerialScript(ctx, r, serialPrompt{
		// If the by-label symlink races udev coldplug the artix hook
		// drops to its [rootfs ~]# emergency shell — typing `exit`
		// re-runs poll_device, so the loginReply doubles as a retry
		// nudge rather than credentials.
		loginHint:  `login:|\[rootfs ~\]#`,
		loginReply: "exit\n",
		// serMark must land past the shell prompt itself (the
		// job-control banner precedes it) so the failMarker below
		// only sees a prompt that returns AFTER the install dies.
		prompt: `sh-[0-9.]+# `,
		// The fetch pipe runs curl BEFORE the script body — the
		// in-script net preamble would arrive too late, so the
		// slirp bring-up rides on the same typed line (pre runs
		// first). 10.0.2.x is qemu user-net's fixed range.
		pre: "export PATH=/usr/sbin:/usr/bin:/sbin:/bin; " +
			"for q in eth0 ens3 enp0s3 enp1s0; do ip link set $q up 2>/dev/null && break; done; " +
			"ip addr add 10.0.2.15/24 dev $q 2>/dev/null; " +
			"ip route add default via 10.0.2.2 dev $q 2>/dev/null; " +
			"echo nameserver 10.0.2.3 > /etc/resolv.conf",
		doneMarker: `QP-ARTIX-DONE`,
		// rc=[0-9] dodges the set -x trace of the trap itself
		// (which carries the literal "rc=$?" text); the prompt
		// alternative catches exits before the trap is armed.
		failMarker: `QP-ARTIX-FAILED rc=[0-9]+|sh-[0-9.]+# `,
	})
}
