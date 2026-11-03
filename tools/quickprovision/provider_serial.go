package main

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// --- Alpine ISO unattended setup-alpine --------------------------------
//
// alpineUnattended drives the canonical apkovl flow: the overlay is
// injected into the initramfs (alpine-virt's initrd has no DHCP, so a
// URL can't be fetched) and `apkovl=<path>` resolves it locally. The
// overlay enables networking + a local.d hook running
// `setup-alpine -ef /etc/answers`, which sys-installs to /dev/vda and
// powers off. The earlier `unattended ssh_key=` cmdline only fed the
// firstboot service — it never ran the installer and firstboot raced
// networking, so the guest landed on a login prompt.
type alpineUnattended struct{}

func (a *alpineUnattended) id() string                 { return "alpine-unattended" }
func (a *alpineUnattended) needsSecondBoot() bool      { return true }
func (a *alpineUnattended) interactive() bool          { return false }
func (a *alpineUnattended) completionMode() string     { return "poweroff" }
func (a *alpineUnattended) postInstallFiles() []string { return nil }
func (a *alpineUnattended) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (a *alpineUnattended) sshUser(p *Profile) string { return "root" }

func (a *alpineUnattended) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this an Alpine ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	// Alpine ships per-image kernel flavours — alpine-virt carries
	// vmlinuz-virt, standard/extended carry vmlinuz-lts — so the
	// suffix is discovered, not assumed.
	flav, err := alpineKernelFlavor(iso)
	if err != nil {
		return fmt.Errorf("alpine boot files: %w", err)
	}
	kernel, initrd := "vmlinuz-"+flav, "initramfs-"+flav
	got, err := extractBootfiles(iso, "boot", r.vmDir,
		[]string{kernel, initrd})
	if err != nil {
		return fmt.Errorf("alpine boot files: %w", err)
	}
	var keys strings.Builder
	for _, k := range append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...) {
		keys.WriteString(strings.TrimSpace(k) + "\n")
	}
	ovlPath := filepath.Join(r.artDir, "setup.apkovl")
	if err := writeAlpineApkovl(ovlPath, r.p, keys.String(),
		alpineRelease(iso)); err != nil {
		return fmt.Errorf("alpine apkovl: %w", err)
	}
	ovl, err := os.ReadFile(ovlPath)
	if err != nil {
		return err
	}
	// The alpine-virt initramfs has no DHCP built in, so an apkovl
	// URL can never be fetched. Inject the overlay into the initrd
	// and pass a literal path instead — prepare_apkovl() resolves
	// bare paths with no networking at all.
	if err := injectInitramfsFile(got[initrd],
		"setup.apkovl.tar.gz", ovl, 0o644); err != nil {
		return fmt.Errorf("alpine apkovl inject: %w", err)
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got[kernel]
	edits["initrd"] = got[initrd]
	edits["boot_args"] =
		"console=ttyS0 modules=loop,squashfs,sd-mod,usb-storage " +
			"alpine_dev=cdrom:iso9660 apkovl=/setup.apkovl.tar.gz"
	return confSet(r.confPath, edits)
}

// --- Arch Linux serial-driven pacstrap ---------------------------------
//
// serialDriver is the opt-in capability for providers with no answer
// file at all: they steer the live install environment by typing
// commands on the serial console. awaitInstall hands them control
// instead of waiting for a completion signal.
type serialDriver interface {
	driveInstall(ctx context.Context, r *runCtx) error
}

// archPacstrap: the arch ISO drops to a root shell on console — there
// is no unattended boot param. We extract the kernel+initramfs, boot
// with console=ttyS0 so the shell lives on the serial socket, wait for
// the archiso prompt, type a fetch-and-run of the install script the
// embedded HTTP server is holding, and let the script's `poweroff`
// be the completion signal. pacstrap rather than archinstall: the
// latter's config schema moves between releases, base+linux+pacstrap
// is stable since forever.
type archPacstrap struct{}

func (a *archPacstrap) id() string                 { return "arch-pacstrap" }
func (a *archPacstrap) needsSecondBoot() bool      { return true }
func (a *archPacstrap) interactive() bool          { return false }
func (a *archPacstrap) completionMode() string     { return "poweroff" }
func (a *archPacstrap) postInstallFiles() []string { return nil }
func (a *archPacstrap) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (a *archPacstrap) sshUser(p *Profile) string { return p.Identity.Username }

func (a *archPacstrap) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this an Arch ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractBootfiles(iso, "arch/boot/x86_64", r.vmDir,
		[]string{"vmlinuz-linux", "initramfs-linux.img"})
	if err != nil {
		return fmt.Errorf("archiso boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	script := renderArchInstall(r.p, hash, keys)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(script), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port // driveInstall builds the fetch URL from this
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got["vmlinuz-linux"]
	edits["initrd"] = got["initramfs-linux.img"]
	// archisobasedir+archisodevice let initramfs mount the attached
	// ISO as the live root; console=ttyS0 puts the root shell on the
	// serial socket where driveInstall can type.
	edits["boot_args"] = "console=ttyS0 archisobasedir=arch archisodevice=/dev/sr0"
	return confSet(r.confPath, edits)
}

// driveInstall → shared serial-script driver below.
func (a *archPacstrap) driveInstall(ctx context.Context, r *runCtx) error {
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint: `archiso login:`, loginReply: "root\n", prompt: `root@archiso`})
}

// serialPrompt configures driveSerialScript's console dance.
type serialPrompt struct {
	loginHint  string // regex that identifies a getty login prompt
	loginReply string // bytes sent at login (may carry a password line)
	prompt     string // regex for the ready root shell
}

// driveSerialScript is the shared live-ISO steering for providers
// whose guests expose a root shell on the serial console: wait for
// the prompt (answering a bare login: if that's what shows), type the
// fetch-and-run of install.sh over slirp, then treat the script's
// poweroff as completion. Idempotent across resume — if the sent
// command already echoes in the log we go straight to waiting for
// poweroff instead of wiping a half-installed disk.
func driveSerialScript(ctx context.Context, r *runCtx, sp serialPrompt) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	cmd := fmt.Sprintf(
		"curl -sf http://10.0.2.2:%d/install.sh | sh\n", r.artPort)
	log := filepath.Join(r.artDir, "serial.log")
	if b, err := os.ReadFile(log); err == nil &&
		strings.Contains(string(b), "install.sh | sh") {
		r.e.progress("await-install", "install already started — waiting for poweroff")
		return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
	}
	if err := r.waitSerialPattern(ctx, sp.loginHint+`|`+sp.prompt,
		15*time.Minute); err != nil {
		return err
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), sp.loginHint) &&
		!strings.Contains(string(b), sp.prompt) && sp.loginReply != "" {
		if err := r.ser.write(sp.loginReply); err != nil {
			return fmt.Errorf("serial login: %w", err)
		}
		if err := r.waitSerialPattern(ctx, sp.prompt, 2*time.Minute); err != nil {
			return err
		}
	}
	// Let the shell settle past the motd, then send the command.
	time.Sleep(2 * time.Second)
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "install command sent — installer running")
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
}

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
func (n *nixosSerial) completionMode() string     { return "poweroff" }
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
	got, err := extractBootfiles(iso, "boot", r.vmDir,
		[]string{"bzImage", "initrd"})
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
	if err := os.WriteFile(filepath.Join(r.artDir, "configuration.nix"),
		[]byte(renderNixosConfig(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got["bzImage"]
	edits["initrd"] = got["initrd"]
	edits["boot_args"] = "console=ttyS0"
	return confSet(r.confPath, edits)
}

func (n *nixosSerial) driveInstall(ctx context.Context, r *runCtx) error {
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint: `nixos login:`, loginReply: "root\n", prompt: `root@nixos`})
}

// --- FreeBSD serial Live-CD install ------------------------------------
//
// freebsdShell navigates bsdinstall's start menu to the Live CD entry
// (arrow keys are escape sequences on serial), logs in as root, and
// runs the same fetch-and-run script pattern as arch/nixos — the
// script does gpart/newfs/tar extraction from the ISO's own dist sets.
type freebsdShell struct{}

func (f *freebsdShell) id() string                 { return "freebsd-shell" }
func (f *freebsdShell) needsSecondBoot() bool      { return true }
func (f *freebsdShell) interactive() bool          { return false }
func (f *freebsdShell) completionMode() string     { return "poweroff" }
func (f *freebsdShell) postInstallFiles() []string { return nil }
func (f *freebsdShell) dropConfKeys() []string {
	return []string{"iso", "fixed_iso"}
}
func (f *freebsdShell) sshUser(p *Profile) string { return p.Identity.Username }

func (f *freebsdShell) prepare(r *runCtx) error {
	if confGet(r.confPath, "iso") == "" {
		return fmt.Errorf("conf %s has no iso= — is this a FreeBSD ISO VM?", r.confPath)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderFreeBSDInstall(r.p, hash, keys)), 0o644); err != nil {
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
	// FreeBSD's loader reads /boot.config off the ISO — serial output
	// on the disc images is the default in current releases; if an
	// image ships vidconsole-only this provider will time out waiting.
	return confSet(r.confPath, edits)
}

// driveInstall: Welcome menu → Live CD (2×Down+Enter) → login root →
// fetch+run. The nav sequence goes out blind once the menu shows.
func (f *freebsdShell) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	log := filepath.Join(r.artDir, "serial.log")
	if b, err := os.ReadFile(log); err == nil &&
		strings.Contains(string(b), "install.sh | sh") {
		return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
	}
	if err := r.waitSerialPattern(ctx,
		`Welcome to FreeBSD|boot:`,
		15*time.Minute); err != nil {
		return err
	}
	// Menu order: Install, Shell, Live CD — down,down,enter. Extra
	// settle time so the dialog redraws before keys land.
	time.Sleep(3 * time.Second)
	if err := r.ser.write("\x1b[B\x1b[B\r"); err != nil {
		return fmt.Errorf("serial nav: %w", err)
	}
	if err := r.waitSerialPattern(ctx, `login:`, 3*time.Minute); err != nil {
		return err
	}
	if err := r.ser.write("root\n"); err != nil {
		return fmt.Errorf("serial login: %w", err)
	}
	if err := r.waitSerialPattern(ctx, `root@|#`, 2*time.Minute); err != nil {
		return err
	}
	time.Sleep(2 * time.Second)
	cmd := fmt.Sprintf("fetch -qo - http://10.0.2.2:%d/install.sh | sh\n", r.artPort)
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "install command sent — freebsd install running")
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
}

// --- Void Linux serial xbps install ------------------------------------
//
// voidXbps: live ISO login root/voidlinux → root shell → script does
// sfdisk/mkfs/xbps-install -r /mnt base-system from the void mirror.
type voidXbps struct{}

func (v *voidXbps) id() string                 { return "void-xbps" }
func (v *voidXbps) needsSecondBoot() bool      { return true }
func (v *voidXbps) interactive() bool          { return false }
func (v *voidXbps) completionMode() string     { return "poweroff" }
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
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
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
	// The live image mounts its own rootfs — console=ttyS0 puts the
	// login prompt on serial for driveInstall.
	edits["boot_args"] = "console=ttyS0"
	return confSet(r.confPath, edits)
}

func (v *voidXbps) driveInstall(ctx context.Context, r *runCtx) error {
	// void-live login is root/voidlinux — two lines sent as one reply.
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint:  `void-live login:|login:`,
		loginReply: "root\nvoidlinux\n",
		prompt:     `root@void-live|]#`})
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

// --- Gentoo serial stage3 install --------------------------------------
//
// gentooStage3: minimal ISO drops to a root shell; the script does a
// textbook manual install — partition, fetch+untar stage3, chroot
// emerge of kernel-bin/grub/sshd, bootloader. Long but deterministic.
type gentooStage3 struct{}

func (g *gentooStage3) id() string                 { return "gentoo-stage3" }
func (g *gentooStage3) needsSecondBoot() bool      { return true }
func (g *gentooStage3) interactive() bool          { return false }
func (g *gentooStage3) completionMode() string     { return "poweroff" }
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
func (s *slackwareLive) completionMode() string     { return "poweroff" }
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
func (a *artixBasestrap) completionMode() string     { return "poweroff" }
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
		prompt:     `root@artixiso|root@artix|]#`})
}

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
func (c *calculateClinstall) completionMode() string     { return "poweroff" }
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
	edits["boot_args"] = "console=ttyS0"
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
func (g *guixSerial) completionMode() string     { return "poweroff" }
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
		prompt: `root@guix|root@.*#|\]#`})
}

// --- NetBSD serial sysinst → shell → sets ----------------------------
//
// netbsdSets follows the documented headless path: the boot-com ISO
// is NetBSD's serial-console build of the same installer — fetched as
// a companion from the release's images dir (quickget's catalog ISO
// is the VGA build). Serial sysinst → Utility menu → /bin/sh gives a
// shell; the script partitions via GPT wedges, untars the sets off
// the CD, writes bootblocks/rc.conf and powers off.
type netbsdSets struct{}

func (n *netbsdSets) id() string                 { return "netbsd-sets" }
func (n *netbsdSets) needsSecondBoot() bool      { return true }
func (n *netbsdSets) interactive() bool          { return false }
func (n *netbsdSets) completionMode() string     { return "poweroff" }
func (n *netbsdSets) postInstallFiles() []string { return nil }
func (n *netbsdSets) dropConfKeys() []string {
	return []string{"iso", "fixed_iso"}
}
func (n *netbsdSets) sshUser(p *Profile) string { return p.Identity.Username }

func (n *netbsdSets) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a NetBSD ISO VM?", r.confPath)
	}
	// The serial build of the same release lives next to the catalog
	// ISO on the CDN — deterministic name per release.
	rel := r.p.System.Release
	com := filepath.Join(r.vmDir, "netbsd-boot-com.iso")
	if _, err := os.Stat(com); err != nil {
		url := fmt.Sprintf("https://cdn.netbsd.org/pub/NetBSD/NetBSD-%s/"+
			"images/NetBSD-%s-amd64-boot-com.iso", rel, rel)
		if err := fetchFile(url, com); err != nil {
			return fmt.Errorf("netbsd boot-com.iso: %w", err)
		}
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderNetbsdInstall(r.p, hash, keys)), 0o644); err != nil {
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
	edits["iso"] = com // the serial build replaces the VGA media for this boot
	return confSet(r.confPath, edits)
}

func (n *netbsdSets) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	log := filepath.Join(r.artDir, "serial.log")
	if b, err := os.ReadFile(log); err == nil &&
		strings.Contains(string(b), "install.sh") {
		r.e.progress("await-install", "install already started — waiting for poweroff")
		return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
	}
	// boot-com boots straight into sysinst on com0 — main menu items
	// take single-letter shortcuts: 'e' = Utility menu, then
	// 'a' = Run /bin/sh. Letter layouts held steady across 9/10/11;
	// a menu reshuffle fails loudly at the next pattern wait.
	if err := r.waitSerialPattern(ctx,
		`Install NetBSD to hard disk|Utility menu|sysinst`, 15*time.Minute); err != nil {
		return err
	}
	time.Sleep(3 * time.Second)
	if err := r.ser.write("e"); err != nil {
		return fmt.Errorf("serial nav: %w", err)
	}
	if err := r.waitSerialPattern(ctx,
		`Utility menu|/bin/sh`, 2*time.Minute); err != nil {
		return err
	}
	time.Sleep(time.Second)
	if err := r.ser.write("a"); err != nil {
		return fmt.Errorf("serial nav: %w", err)
	}
	if err := r.waitSerialPattern(ctx, `#`, 2*time.Minute); err != nil {
		return err
	}
	time.Sleep(2 * time.Second)
	// Bring slirp up statically (the installer env has no DHCP client
	// running yet): virtio-net is vioif0, e1000 would be wm0 — try
	// both, then ftp(1) pulls the script (NetBSD ftp does HTTP).
	cmd := fmt.Sprintf(
		"ifconfig vioif0 inet 10.0.2.15 netmask 255.255.255.0 up "+
			"|| ifconfig wm0 inet 10.0.2.15 netmask 255.255.255.0 up; "+
			"route add default 10.0.2.2 2>/dev/null; "+
			"ftp -o - http://10.0.2.2:%d/install.sh | sh\n", r.artPort)
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "install command sent — netbsd install running")
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
}
