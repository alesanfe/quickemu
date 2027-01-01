package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// --- ubuntu-server autoinstall ------------------------------------------

// subiquityAbortRegex matches the two unrecoverable interactive
// states the subiquity/casper install lane can die into — neither
// powers the guest off nor prints the finish marker, so both used
// to burn the whole install timeout before the run noticed:
//   - subiquity's unhandled-exception shell ("install_qemu-guest-agent"
//     apt failures end here — ubuntu-server-20.04.6 e2e 2026-12-30,
//     where the prompt idled a full hour per attempt), and
//   - casper's live-media scan exhaustion, which drops to the
//     "interactive netboot" prompt (the typo'd "container" is
//     verbatim casper source).
const subiquityAbortRegex = `An error occurred\. Press enter to start a shell` +
	`|Unable to find a medium container a live file system`

// ubuntuAutoinstall drives the subiquity installer: casper kernel +
// initrd extracted from the ISO, an autoinstall answer file on the
// cidata seed, and `shutdown: poweroff` so the end of the install is
// an observable qemu exit rather than a serial-regex guess.
type ubuntuAutoinstall struct{}

func (u *ubuntuAutoinstall) id() string            { return "ubuntu-autoinstall" }
func (u *ubuntuAutoinstall) needsSecondBoot() bool { return true }
func (u *ubuntuAutoinstall) interactive() bool     { return false }
func (u *ubuntuAutoinstall) completion() completion {
	return completion{kind: completePoweroff, abortRegex: subiquityAbortRegex}
}
func (u *ubuntuAutoinstall) postInstallFiles() []string { return nil }

func (u *ubuntuAutoinstall) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso", "seed"}
}

func (u *ubuntuAutoinstall) sshUser(p *Profile) string { return p.Identity.Username }

func (u *ubuntuAutoinstall) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a server ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractBootfiles(iso, "casper", r.vmDir, []string{"vmlinuz", "initrd"})
	if err != nil {
		return err
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	if _, err := buildSeed(r.vmDir,
		renderUbuntuAutoinstall(r.p, hash, authKeysYAML(r.p, r.kp)),
		baseMetaData(r.p, r), ""); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	edits["kernel"] = got["vmlinuz"]
	edits["initrd"] = got["initrd"]
	edits["boot_args"] = "autoinstall ds=nocloud console=ttyS0"
	return confSet(r.confPath, edits)
}

// --- generic NoCloud disk image ------------------------------------------

// noCloudImage covers pre-imaged systems (CirrOS today, cloud images
// when the catalog gains them): nothing to install — the seed carries
// identity + SSH keys and the first boot IS the final system.
type noCloudImage struct{}

func (n *noCloudImage) id() string                 { return "nocloud-image" }
func (n *noCloudImage) needsSecondBoot() bool      { return false }
func (n *noCloudImage) interactive() bool          { return false }
func (n *noCloudImage) completion() completion     { return completion{kind: completePoweroff} }
func (n *noCloudImage) postInstallFiles() []string { return nil }
func (n *noCloudImage) dropConfKeys() []string {
	return []string{"seed"}
}

func (n *noCloudImage) sshUser(p *Profile) string {
	// Guests with a fixed built-in user must override via profile;
	// cirros ignores user-data users entirely.
	return p.Identity.Username
}

func (n *noCloudImage) prepare(r *runCtx) error {
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	ud := renderNoCloudUserData(r.p, hash,
		append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...))
	if _, err := buildSeed(r.vmDir, ud, baseMetaData(r.p, r), ""); err != nil {
		return err
	}
	if err := confSet(r.confPath, commonConfEdits(r)); err != nil {
		return err
	}
	return resizeDiskToSpec(r)
}

// --- ubuntu desktop (ubuntu-desktop-bootstrap) ----------------------

// ubuntuDesktopAutoinstall reuses the subiquity machinery — same
// casper kernel/initrd extraction and cidata seed — but the desktop
// installer's schema is narrower (no late-commands, no shutdown key)
// and it reboots instead of powering off. Completion is therefore a
// serial marker: the flutter installer logs its state transitions to
// journald, which console=ttyS0 + forward_to_console relay — DONE is
// the terminal state (curtin's own "Installation finished" fires once
// per internal invocation and cannot be used), then the run kills the
// guest
// itself (the conf still points at the installer kernel — a guest
// reboot would re-enter the installer and wipe again).
type ubuntuDesktopAutoinstall struct{}

func (u *ubuntuDesktopAutoinstall) id() string            { return "ubuntu-desktop-autoinstall" }
func (u *ubuntuDesktopAutoinstall) needsSecondBoot() bool { return true }
func (u *ubuntuDesktopAutoinstall) interactive() bool     { return false }
func (u *ubuntuDesktopAutoinstall) completion() completion {
	// DONE fires when the flutter client logs subiquity_status to
	// journald (ubuntu, budgie, studio, edubuntu). Snap-delivered
	// variants (xubuntu) never log that — their installer reboots
	// the guest instead, so match the kernel shutdown lines too.
	return completion{kind: completeSerial,
		// \b on every alternative: "ApplicationState.DONEe" or
		// "reboot: Restarting systemd-…" must not complete a run —
		// the corpus test pins the boundary.
		serialRegex: `ApplicationState\.DONE\b|reboot: Restarting system\b|reboot: Power down\b`,
		abortRegex:  subiquityAbortRegex}
}
func (u *ubuntuDesktopAutoinstall) postInstallFiles() []string { return nil }

func (u *ubuntuDesktopAutoinstall) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso", "seed"}
}

func (u *ubuntuDesktopAutoinstall) sshUser(p *Profile) string { return p.Identity.Username }

func (u *ubuntuDesktopAutoinstall) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a desktop ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractBootfiles(iso, "casper", r.vmDir, []string{"vmlinuz", "initrd"})
	if err != nil {
		return err
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	ud := renderDesktopAutoinstall(r.p, hash, authKeysYAML(r.p, r.kp))
	if _, err := buildSeed(r.vmDir, ud, baseMetaData(r.p, r), ""); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	edits["kernel"] = got["vmlinuz"]
	edits["initrd"] = got["initrd"]
	// journald forwarding guarantees the install-finished line lands
	// on ttyS0 even when the desktop installer skips kernel logging.
	edits["boot_args"] = "autoinstall ds=nocloud console=ttyS0 " +
		"systemd.journald.forward_to_console=1"
	return confSet(r.confPath, edits)
}

// --- Fedora CoreOS fw_cfg ignition -------------------------------------
//
// coreosIgnition: the qcow2 image needs no install boot at all — an
// Ignition config passed via -fw_cfg on first boot creates the user,
// keys and hostname (the documented opt/com.coreos/config channel).
// extra_args is the launcher's escape hatch — zero launcher changes.
// combustionConfig: openSUSE MicroOS ships a prebuilt kvm-and-xen
// qcow2 — the combustion dracut module reads the script passed via
// QEMU fw_cfg on first boot and applies it in a transactional-update
// shell. Same single-boot shape as coreos-ignition.
type combustionConfig struct{}

func (c *combustionConfig) id() string                 { return "combustion" }
func (c *combustionConfig) needsSecondBoot() bool      { return false }
func (c *combustionConfig) interactive() bool          { return false }
func (c *combustionConfig) completion() completion     { return completion{kind: completePoweroff} }
func (c *combustionConfig) postInstallFiles() []string { return nil }
func (c *combustionConfig) dropConfKeys() []string     { return []string{"extra_args"} }
func (c *combustionConfig) sshUser(p *Profile) string  { return p.Identity.Username }

func (c *combustionConfig) prepare(r *runCtx) error {
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	script := filepath.Join(r.vmDir, "combustion-script")
	if err := os.WriteFile(script,
		[]byte(renderCombustion(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["extra_args"] = fmt.Sprintf(
		"-fw_cfg name=opt/org.opensuse.combustion/script,file=%s", script)
	if err := confSet(r.confPath, edits); err != nil {
		return err
	}
	return resizeDiskToSpec(r)
}

type coreosIgnition struct{}

func (c *coreosIgnition) id() string                 { return "coreos-ignition" }
func (c *coreosIgnition) needsSecondBoot() bool      { return false }
func (c *coreosIgnition) interactive() bool          { return false }
func (c *coreosIgnition) completion() completion     { return completion{kind: completePoweroff} }
func (c *coreosIgnition) postInstallFiles() []string { return nil }
func (c *coreosIgnition) dropConfKeys() []string     { return []string{"extra_args"} }
func (c *coreosIgnition) sshUser(p *Profile) string  { return p.Identity.Username }

func (c *coreosIgnition) prepare(r *runCtx) error {
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	ign := filepath.Join(r.vmDir, "ignition.json")
	if err := os.WriteFile(ign,
		[]byte(renderCoreOSIgnition(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["extra_args"] = fmt.Sprintf(
		"-fw_cfg name=opt/com.coreos/config,file=%s", ign)
	if err := confSet(r.confPath, edits); err != nil {
		return err
	}
	return resizeDiskToSpec(r)
}

// renderUbuntuAutoinstall is the server autoinstall user-data —
// identity, SSH, direct storage layout, sudoers drop-in and the
// serial-console late commands. Same schema family as the desktop
// render but with server-only keys (late-commands, shutdown).
func renderUbuntuAutoinstall(p *Profile, hash, keysYAML string) string {
	user := p.Identity.Username
	var sb strings.Builder
	sb.WriteString("#cloud-config\nautoinstall:\n  version: 1\n  identity:\n")
	fmt.Fprintf(&sb, "    hostname: %s\n    username: %s\n    password: %s\n",
		p.Identity.Hostname, user, yamlQ(hash))
	if p.Locale.Lang != "" {
		fmt.Fprintf(&sb, "  locale: %s\n", p.Locale.Lang)
	}
	if p.Locale.Keyboard != "" {
		fmt.Fprintf(&sb, "  keyboard:\n    layout: %s\n", p.Locale.Keyboard)
	}
	if p.Locale.Timezone != "" {
		fmt.Fprintf(&sb, "  timezone: %s\n", p.Locale.Timezone)
	}
	sb.WriteString("  ssh:\n    install-server: true\n")
	fmt.Fprintf(&sb, "    allow-pw: %v\n", p.Identity.AllowPwAuth || p.Identity.Password != "")
	sb.WriteString("    authorized-keys:\n")
	sb.WriteString(keysYAML)
	sb.WriteString("  storage:\n    layout:\n      name: lvm\n")
	if strings.HasPrefix(p.System.Release, "20.04") {
		// focal's install-window apt is only the CD-ROM pool whenever
		// subiquity misdetects the network, and qemu-guest-agent lives in
		// universe — the package step then exits 100 before the install can
		// finish. Seed the release's universe pocket through the supported
		// apt.sources input so it is available either way.
		// focal also hits the ubuntu-advantage-tools → ubuntu-pro-client
		// rename during unattended-upgrades: u-u refuses packages with an
		// unresolved conffile prompt, exits 1 even after every other update
		// installs, and focal subiquity treats that as fatal (LP#1867912,
		// LP#2063268). curtin's apt.conf input lands in the configured apt
		// tree used for package installation and u-u. Force the standard
		// noninteractive conffile policy there — a fresh target has no
		// user-edited conffiles — then remove the temporary apt state below
		// before poweroff.
		sb.WriteString("  apt:\n    conf: |\n      Dpkg::Options {\n        \"--force-confdef\";\n        \"--force-confold\";\n      };\n    sources:\n      qp-focal-universe:\n        source: deb $MIRROR $RELEASE universe\n")
	}
	sb.WriteString("  packages:\n    - qemu-guest-agent\n")
	sb.WriteString("  late-commands:\n")
	if strings.HasPrefix(p.System.Release, "20.04") {
		sb.WriteString("    - 'rm -f /target/etc/apt/apt.conf.d/94curtin-config /target/etc/apt/sources.list.d/qp-focal-universe.list'\n")
	}
	fmt.Fprintf(&sb, "    - 'echo \"%s ALL=(ALL) NOPASSWD:ALL\" > /target/etc/sudoers.d/%s'\n", user, user)
	fmt.Fprintf(&sb, "    - 'chmod 440 /target/etc/sudoers.d/%s'\n", user)
	// Serial console survives into the installed system — otherwise the
	// second boot goes silent on -display none. Deliver it through a
	// grub.d drop-in, not a sed on /etc/default/grub: that file is
	// ucf-managed, so editing it leaves /etc/default/grub.ucf-dist
	// behind on the next package upgrade (cfg-leftover).
	sb.WriteString("    - 'mkdir -p /target/etc/default/grub.d && printf \"GRUB_CMDLINE_LINUX_DEFAULT=\\\"$GRUB_CMDLINE_LINUX_DEFAULT console=ttyS0\\\"\\n\" > /target/etc/default/grub.d/99-qp-console.cfg'\n")
	sb.WriteString("    - 'curtin in-target -- update-grub'\n")
	// Subiquity's curthooks system-upgrade diverges the ucf-managed
	// /etc/default/grub (serial console persistence) and leaves
	// .ucf-dist debris — remove packaging leftovers so the sealed
	// system ships clean (cfg-leftover).
	sb.WriteString("    - 'find /target/etc -maxdepth 3 \\( -name \"*.dpkg-dist\" -o -name \"*.ucf-dist\" -o -name \"*.dpkg-new\" -o -name \"*.rpmnew\" -o -name \"*.rpmsave\" -o -name \"*.pacnew\" -o -name \"*.pacsave\" \\) -delete'\n")
	// fw-active: ubuntu-server ships ufw present-but-inactive and the
	// envcheck battery treats a managed stack left inactive as a
	// defect — the sealed machine must not ship its firewall off.
	// ssh is allowed before enable so verification (and the user)
	// keeps its admin channel; ufw's default denies the rest of
	// inbound. || true keeps a chroot-time netfilter quirk from
	// killing the install — the boot-time unit reads ENABLED=yes
	// regardless, and the envcheck is the honest gate.
	sb.WriteString("    - 'curtin in-target -- sh -c \"command -v ufw >/dev/null 2>&1 && ufw allow ssh && ufw --force enable || true\"'\n")
	sb.WriteString("  shutdown: poweroff\n")
	return sb.String()
}

// renderNoCloudUserData is the cidata user-data for pre-imaged
// cloud/appliance disks: identity, sudo-capable user, both key sets,
// and the package line that guarantees sudo + qemu-guest-agent on
// bases that ship neither.
func renderNoCloudUserData(p *Profile, hash string, keys []string) string {
	var sb strings.Builder
	sb.WriteString("#cloud-config\n")
	fmt.Fprintf(&sb, "hostname: %s\nfqdn: %s\npreserve_hostname: false\n",
		p.Identity.Hostname, p.Identity.Hostname)
	fmt.Fprintf(&sb, "ssh_pwauth: %v\n", p.Identity.AllowPwAuth)
	if p.Locale.Timezone != "" {
		fmt.Fprintf(&sb, "timezone: %s\n", p.Locale.Timezone)
	}
	if p.Locale.Lang != "" {
		fmt.Fprintf(&sb, "locale: %s\n", p.Locale.Lang)
	}
	sb.WriteString("users:\n")
	fmt.Fprintf(&sb, "  - name: %s\n    groups: [sudo]\n    shell: /bin/sh\n",
		p.Identity.Username)
	sb.WriteString("    sudo: ALL=(ALL) NOPASSWD:ALL\n    lock_passwd: false\n")
	fmt.Fprintf(&sb, "    passwd: %s\n", yamlQ(hash))
	sb.WriteString("    ssh_authorized_keys:\n")
	for _, k := range keys {
		fmt.Fprintf(&sb, "      - %s\n", strings.TrimSpace(k))
	}
	// sudo is not guaranteed on the base image (Alpine ships doas);
	// every provision/verify step goes through it, so ask cloud-init
	// to install it during first boot on whichever PM the guest has.
	// qemu-guest-agent rides along — clean host shutdown beats an ACPI
	// nudge on every guest that has a package for it.
	sb.WriteString("packages: [sudo, qemu-guest-agent]\n")
	// fw-active parity with the autoinstall paths: ubuntu cloud
	// images ship ufw present-but-inactive, and the envcheck battery
	// treats a managed firewall left off as a defect of the sealed
	// machine. ssh is allowed before enable so verification keeps
	// its admin channel; the command-v guard makes this a no-op on
	// images that ship no ufw at all.
	sb.WriteString("runcmd:\n")
	sb.WriteString("  - 'command -v ufw >/dev/null 2>&1 && ufw allow ssh && ufw --force enable || true'\n")
	return sb.String()
}
