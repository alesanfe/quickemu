package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// provider_serial_tkl.go — TurnKey's tkl-installer over serial.
//
// TurnKey 19+ boots a live-boot initramfs whose installer is
// /usr/bin/tkl-installer — a Python CLI installer with a real
// --unattended mode (--disk/--scheme/--force-wipe/-y plus a TOML
// config that adds chroot extra_commands and reboot_after). The live
// env only reaches a login prompt, so we boot init=/bin/sh for a
// direct root shell on the serial console, drop the TOML in, run the
// installer unattended and power the guest off on the completion
// marker.
type turnkeyLive struct{}

func (t *turnkeyLive) id() string                 { return "turnkey-live" }
func (t *turnkeyLive) needsSecondBoot() bool      { return true }
func (t *turnkeyLive) interactive() bool          { return false }
func (t *turnkeyLive) completion() completion     { return completion{kind: completePoweroff} }
func (t *turnkeyLive) postInstallFiles() []string { return nil }
func (t *turnkeyLive) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (t *turnkeyLive) sshUser(p *Profile) string { return p.Identity.Username }

func (t *turnkeyLive) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a TurnKey ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractBootfiles(iso, "live", r.vmDir,
		[]string{"vmlinuz", "initrd.gz"})
	if err != nil {
		return fmt.Errorf("turnkey boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.toml"),
		[]byte(renderTurnkeyInstall(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got["vmlinuz"]
	edits["initrd"] = got["initrd.gz"]
	// TurnKey 19's squashfs ships grub-pc ONLY — no grub-efi-amd64,
	// no efibootmgr, no shim (verified against
	// turnkey-core-19.0.5-trixie-amd64). Under OVMF tkl-installer
	// auto-detects UEFI and its grub-install --target=x86_64-efi
	// dies in the chroot → TKL_RC=1 right after the GRUB stage.
	// The ISO is boot_mode=both and the squashfs is a complete BIOS
	// boot chain, so default to the legacy lane unless the profile
	// explicitly asked for efi (same call mageia's drakx path makes
	// for its missing ESP).
	if r.p.Machine.Boot == "" && !r.p.Machine.SecureBoot {
		edits["boot"] = "legacy"
	}
	// init=/bin/sh skips systemd+logind — a root shell on ttyS0 with
	// the live rootfs already mounted read-write by live-boot.
	edits["boot_args"] = "boot=live root=/dev/ram rw noeject " +
		"net.ifnames=0 console=ttyS0 init=/bin/sh"
	return confSet(r.confPath, edits)
}

// driveInstall: wait for the PID-1 shell, push install.toml (base64 —
// serial-safe, no quoting escapes), run tkl-installer unattended and
// power off once the completion marker prints.
func (t *turnkeyLive) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	if err := r.waitSerialPattern(ctx,
		`can't access tty|/bin/sh|# `, 15*time.Minute); err != nil {
		return err
	}
	time.Sleep(3 * time.Second)
	toml, err := os.ReadFile(filepath.Join(r.artDir, "install.toml"))
	if err != nil {
		return fmt.Errorf("install.toml: %w", err)
	}
	enc := base64.StdEncoding.EncodeToString(toml)
	// PID-1 /bin/sh leaves /proc and /sys unmounted — tkl-installer
	// inspects mounts, so bring the pseudo-filesystems up first.
	// Unattended mode requires an explicit squashfs path (auto-detect
	// only runs interactively); live-boot keeps the ISO mounted at
	// /run/live/medium, where TurnKey ships live/10root.squashfs.
	// tkl-installer's warn/error/fatal all route through a blocking
	// dialog msgbox with no unattended bypass — neuter the underlying
	// call in the live guest only (the target system is unpacked from
	// the pristine squashfs on the ISO, so the patch never persists).
	// A pure no-op swallows fatal dialogs whole (seen: RC=1 right
	// after the TUI banner with zero diagnostics) — log the text to
	// stderr so it reaches the serial console, and return 'ok' so
	// callers branching on DIALOG_OK keep moving.
	// ok()/step() are log-only, so "Installation complete" never
	// reaches serial — bracket the run with an exit-code marker.
	cmd := "mount -t proc proc /proc 2>/dev/null; " +
		"mount -t sysfs sys /sys 2>/dev/null; " +
		"mount -t devtmpfs dev /dev 2>/dev/null\n" +
		"echo " + enc + " | base64 -d > /tmp/install.toml\n" +
		"SQ=\"\"; for d in /run/live/medium /run/initramfs/live/medium " +
		"/lib/live/mount/medium /live/medium /cdrom; do " +
		"SQ=$(ls $d/live/*.squashfs 2>/dev/null | head -1); " +
		"[ -n \"$SQ\" ] && break; done\n" +
		"for f in /usr/lib/python3*/dist-packages/tkl_installer/" +
		"ui_wrapper.py /usr/lib/python3*/site-packages/tkl_installer/" +
		"ui_wrapper.py /usr/local/lib/python3*/dist-packages/" +
		"tkl_installer/ui_wrapper.py; do " +
		"[ -f \"$f\" ] && sed -i \"s/self\\\\._d\\\\.msgbox(/" +
		"(lambda *a,**k: (print('TKL-DIALOG:',*a,str(k)," +
		"file=__import__('sys').stderr,flush=True),'ok')[1])(/\" " +
		"\"$f\" && break; done\n" +
		"tkl-installer --unattended -c /tmp/install.toml " +
		"--disk /dev/vda --scheme guided --force-wipe " +
		"--squashfs \"$SQ\" -y; echo \"TKL_RC=$?\"\n"
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "tkl-installer --unattended running")
	line, err := r.waitSerialMatch(ctx, `TKL_RC=[0-9]+`, timeout)
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`TKL_RC=(\d+)`).FindStringSubmatch(line)
	if len(m) < 2 || m[1] != "0" {
		return fmt.Errorf("tkl-installer failed: %s", line)
	}
	// The installer unmounted + synced already; power the guest off
	// from the PID-1 shell (no systemd — sysrq then a QEMU exit).
	if err := r.ser.write("sync; echo 1 > /proc/sys/kernel/sysrq; " +
		"echo o > /proc/sysrq-trigger\n"); err != nil {
		return fmt.Errorf("serial poweroff: %w", err)
	}
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
}
