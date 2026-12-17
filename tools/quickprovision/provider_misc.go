package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// --- Proxmox unattended (VE, PBS, PMG, PDM) ---------------------------
//
// proxmoxAutoInstall rides Proxmox's own automated-installation
// protocol: prepare() rewrites the installer ISO with
// proxmox-auto-install-assistant (auto-installer-mode.toml selecting
// ISO mode + the answer.toml embedded at /answer.toml + an
// "Automated Installation" boot entry). A stock ISO cannot self-
// configure — unconfigured.sh only enters auto mode when
// /cdrom/auto-installer-mode.toml exists inside the installer media
// itself, and no second volume is scanned for it. Completion is the
// post-installation-webhook POST to /done (or a guest poweroff when
// reboot-mode is honoured) — the "webhook" completion mode. sshUser
// is root: the answer file has no user section.
type proxmoxAutoInstall struct{}

func (p *proxmoxAutoInstall) id() string             { return "proxmox-autoinstall" }
func (p *proxmoxAutoInstall) needsSecondBoot() bool  { return true }
func (p *proxmoxAutoInstall) interactive() bool      { return false }
func (p *proxmoxAutoInstall) completion() completion { return completion{kind: completeWebhook} }
func (p *proxmoxAutoInstall) postInstallFiles() []string {
	// proxmox-auto.iso is a full ~1.7GB rewritten installer image —
	// dead weight once the install finishes, same as the old
	// proxmox-answer.iso it replaces.
	return []string{"proxmox-auto.iso", "proxmox-answer.iso"}
}
func (p *proxmoxAutoInstall) dropConfKeys() []string {
	return []string{"iso", "fixed_iso"}
}
func (p *proxmoxAutoInstall) sshUser(pr *Profile) string { return "root" }

// driveInstall dismisses the installer GRUB menu — the stock menu
// has no timeout and waits forever (real KVM: PBS/PDM/PMG sat at the
// menu for the whole install window). The menu renders on ttyS0.
// The prepared ISO adds "Automated Installation" as its first entry,
// so a bare Enter selects it; an unprepared ISO (prepare-iso failed
// open elsewhere is impossible — prepare errors out — but an older
// cached conf may still carry the stock media) keeps the historical
// Down×2 to "Terminal UI, Serial Console". Completion stays the
// webhook/poweroff wait, with an expect loop for the EULA dialog
// some installer builds still show even in auto mode.
func (p *proxmoxAutoInstall) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	// A resumed run reaches await-install with the installer VM already
	// shut down and launch skipped — there is no serial console to
	// drive (r.ser is nil until launch runs). Skip to the completion
	// watch: it reads the missing pidfile as powered-off, and the run
	// then fails cleanly downstream instead of panicking on a nil tap.
	if r.ser == nil {
		return r.awaitWebhookPrompts(ctx, timeout, nil)
	}
	if _, err := r.waitSerialMatch(ctx,
		`Press enter to boot`, 10*time.Minute); err != nil {
		return fmt.Errorf("proxmox boot menu: %w", err)
	}
	// Let the menu finish drawing before sending keys — a partial
	// frame can swallow the first escape. Which menu we face is
	// decided by the conf, not serial text: prepare() points iso=
	// at proxmox-auto.iso (the prepare-iso rewrite), whose automated
	// entry is the default highlight — a bare Enter selects it (and
	// its 10s timeout would anyway). Anything else is stock media:
	// Down×2 reaches "Terminal UI, Serial Console".
	time.Sleep(1500 * time.Millisecond)
	keys := "\x1b[B\x1b[B\r"
	if strings.HasSuffix(confGet(r.confPath, "iso"), "proxmox-auto.iso") {
		keys = "\r"
	}
	if err := r.ser.write(keys); err != nil {
		return fmt.Errorf("proxmox menu select: %w", err)
	}
	r.e.progress("await-install",
		"boot menu answered — waiting for autoinstall")
	// Some installer builds still gate on the EULA dialog even in
	// auto mode — the webhook wait doubles as an expect loop that
	// answers known prompts. "<I agree>" ships pre-selected in every
	// proxmox-family installer, so Enter accepts; versions that
	// auto-accept simply never show the pattern.
	return r.awaitWebhookPrompts(ctx, timeout, []serialExpect{
		{pattern: `I agree`, keys: "\r",
			settle: 1200 * time.Millisecond},
		// PBS 4.2's post-install hook can fail AFTER a complete
		// install — "failed to find installed kernel image path"
		// fires even though kernel+grub+default-kernel all
		// configured (real KVM: 94.6% then a root shell, webhook
		// never POSTs). The hook already ran, so no /done is
		// coming: answer the installer shell with poweroff and let
		// the second boot prove the disk is bootable — a genuine
		// incomplete install fails honestly at wait-ssh instead of
		// burning the whole webhook timeout. The installer env is
		// NOT systemd ("System has not been booted with systemd"),
		// so bare `poweroff` dies in systemctl — chain the
		// sysvinit force flags and finish with the kernel sysrq
		// poweroff, which needs no init at all.
		{pattern: `(?s)Post-installation hook failed.*root@[^ ]+:/#`,
			keys: "(poweroff -f 2>/dev/null; halt -f 2>/dev/null; " +
				"echo o > /proc/sysrq-trigger 2>/dev/null)\n",
			settle: 1500 * time.Millisecond},
	})
}

func (p *proxmoxAutoInstall) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Proxmox ISO VM?", r.confPath)
	}
	srcISO := resolveConfPath(r.confPath, iso)
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	ans := filepath.Join(r.artDir, "answer.toml")
	if err := os.WriteFile(ans,
		[]byte(renderProxmoxAnswer(r.p, hash, keys, port)), 0o644); err != nil {
		return err
	}
	fb := filepath.Join(r.artDir, "firstboot.sh")
	if err := os.WriteFile(fb,
		[]byte(renderProxmoxFirstboot(r.p, keys)), 0o644); err != nil {
		return err
	}
	// The installer only enters auto mode when the prepared ISO
	// carries auto-installer-mode.toml + answer.toml inside itself —
	// rewrite a copy so the downloaded source stays pristine.
	prepISO := filepath.Join(r.vmDir, "proxmox-auto.iso")
	r.e.progress("prepare", "rebuilding installer ISO for autoinstall (prepare-iso)")
	if err := prepareProxmoxISO(srcISO, ans, fb, prepISO, r.vmDir); err != nil {
		return fmt.Errorf("proxmox prepare-iso: %w", err)
	}
	// The automated entry ships without console=ttyS0 — patch it so
	// install progress lands in serial.log. Diagnostics-only: the
	// webhook completes the run either way, so a patch failure warns
	// instead of failing the whole prepare.
	if err := patchProxmoxSerialConsole(prepISO); err != nil {
		r.e.emit("warning", map[string]any{
			"code": "PROXMOX_SERIAL_PATCH",
			"message": fmt.Sprintf(
				"proxmox serial-console patch skipped: %v", err)})
	}
	r.e.progress("prepare",
		fmt.Sprintf("prepared ISO embedded; webhook on http://10.0.2.2:%d", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	// iso= now boots the rewritten media; fixed_iso stays dropped —
	// there is no second answer volume anymore.
	edits["iso"] = prepISO
	return confSet(r.confPath, edits)
}

// --- OpenBSD native autoinstall ----------------------------------------
//
// openbsdAutoinstall rides OpenBSD's own mechanism: with no VGA the
// kernel picks com0, the ISO's autoboot countdown lands on the
// (I)nstall/(A)utoinstall prompt, "a" then the install.conf URL runs
// a fully unattended install fetched over slirp. graphics=off goes in
// through the launcher's extra_args escape hatch — no QEMU flag
// support needed. Completion is the installer's reboot message.
type openbsdAutoinstall struct{}

func (o *openbsdAutoinstall) id() string            { return "openbsd-autoinstall" }
func (o *openbsdAutoinstall) needsSecondBoot() bool { return true }
func (o *openbsdAutoinstall) interactive() bool     { return false }
func (o *openbsdAutoinstall) completion() completion {
	return completion{kind: completeSerial, serialRegex: `rebooting|install.*(done|complete)|CONGRATULATIONS`}
}
func (o *openbsdAutoinstall) postInstallFiles() []string { return nil }
func (o *openbsdAutoinstall) dropConfKeys() []string {
	return []string{"iso", "fixed_iso", "extra_args"}
}

// sshUser is root: the install.conf authorises root's run key, and a
// stock OpenBSD install ships no /etc/doas.conf — the identity user
// would have no privilege escalation path at all (doas(8) needs a
// rule file nothing writes). Provisioning still converges the
// profile's identity account; it just doesn't depend on it for SSH.
func (o *openbsdAutoinstall) sshUser(p *Profile) string { return "root" }

func (o *openbsdAutoinstall) prepare(r *runCtx) error {
	if confGet(r.confPath, "iso") == "" {
		return fmt.Errorf("conf %s has no iso= — is this an OpenBSD ISO VM?", r.confPath)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	// The installer consumes only the FIRST occurrence of a repeated
	// question, so one answer must carry every key: autoinstall(8)
	// accepts a URL for the "Public ssh key" questions, served from
	// the same seed HTTP that hosts install.conf. Root keeps a
	// literal key too — it's the provisioning channel and must not
	// depend on the URL fetch succeeding.
	if err := os.WriteFile(filepath.Join(r.artDir, "authorized_keys"),
		[]byte(strings.Join(keys, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	conf := renderOpenBSDConf(r.p, keys, port)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.conf"),
		[]byte(conf), 0o644); err != nil {
		return err
	}
	r.e.progress("prepare",
		fmt.Sprintf("install.conf at http://10.0.2.2:%d/install.conf", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	// No VGA → com0: the documented way to get OpenBSD's installer on
	// serial. extra_args lands after -machine, so last-wins merges.
	edits["extra_args"] = "-machine graphics=off"
	return confSet(r.confPath, edits)
}

// driveInstall answers the ramdisk's two questions: autoinstall then
// the response-file URL. The install itself is fully unattended once
// install.conf is fetched — the serial marker catches its reboot.
//
// First though: the VM ships a VGA device, so the bsd.rd kernel picks
// pc0 as its console and goes silent on serial — the boot> countdown
// must be interrupted to `set tty com0`. The window is ~5s; the 1s
// poll catches it.
func (o *openbsdAutoinstall) driveInstall(ctx context.Context, r *runCtx) error {
	line, err := r.waitSerialMatch(ctx,
		`boot>|\(A\)utoinstall|\(I\)nstall`, 15*time.Minute)
	if err != nil {
		return err
	}
	if strings.Contains(line, "boot>") {
		if err := r.ser.write("set tty com0\r"); err != nil {
			return fmt.Errorf("serial set tty: %w", err)
		}
		// The console switch redraws boot> — bytes sent before that
		// redraw lands get eaten by the tty change (a one-shot
		// "…\rboot\r" lost the 'b' and booted kernel "ot").
		if err := r.waitSerialPattern(ctx, `boot>`, time.Minute); err != nil {
			return err
		}
		if err := r.ser.write("boot\r"); err != nil {
			return fmt.Errorf("serial boot: %w", err)
		}
		if err := r.waitSerialPattern(ctx,
			`\(A\)utoinstall|\(I\)nstall`, 5*time.Minute); err != nil {
			return err
		}
	}
	if err := r.ser.write("a\n"); err != nil {
		return fmt.Errorf("serial send autoinstall: %w", err)
	}
	if err := r.waitSerialPattern(ctx,
		`[Rr]esponse file|install\.conf|[Ll]ocation`, 3*time.Minute); err != nil {
		return err
	}
	if err := r.ser.write(fmt.Sprintf(
		"http://10.0.2.2:%d/install.conf\n", r.artPort)); err != nil {
		return fmt.Errorf("serial send url: %w", err)
	}
	r.e.progress("await-install", "install.conf sent — unattended install running")
	// Wait for the real install completion here: returning now would
	// close the seed server via reconfigure while the guest is still
	// fetching install.conf ("No response file found").
	return r.awaitSerialMarker(ctx,
		`rebooting|install.*(done|complete)|CONGRATULATIONS`,
		time.Duration(r.p.Automation.InstallTimeoutMin)*time.Minute)
}

// --- Flatcar serial flatcar-install -------------------------------------
//
// flatcarIgnition: ISO live env autologins `core`; the typed command
// fetches ignition.json over slirp and flatcar-install dd's the image
// to disk with it embedded. Reboot is the completion marker.
type flatcarIgnition struct{}

func (f *flatcarIgnition) id() string            { return "flatcar-ignition" }
func (f *flatcarIgnition) needsSecondBoot() bool { return true }
func (f *flatcarIgnition) interactive() bool     { return false }
func (f *flatcarIgnition) completion() completion {
	// QP-COMP-009/011: bare "reboot"/"Restarting"/"Powering" matched
	// any prose mention — a stray line could kill the install
	// mid-write. The canonical systemd-shutdown phrases are the
	// unambiguous completion signal.
	return completion{kind: completeSerial,
		serialRegex: `reboot: Restarting system|Powering off`}
}
func (f *flatcarIgnition) postInstallFiles() []string { return nil }
func (f *flatcarIgnition) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (f *flatcarIgnition) sshUser(p *Profile) string { return p.Identity.Username }

func (f *flatcarIgnition) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Flatcar ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	// Flatcar ISOs carry flatcar/vmlinuz + flatcar/cpio.gz (older
	// builds used vmlinuz-a/initrd) — accept either naming.
	got, err := extractCandidates(iso, r.vmDir, [][]string{
		{"flatcar", "vmlinuz-a", "initrd"},
		{"flatcar", "vmlinuz-a", "initrd.gz"},
		{"flatcar", "vmlinuz", "cpio.gz"},
		{"boot", "vmlinuz", "initrd"},
	})
	if err != nil {
		return fmt.Errorf("flatcar boot files: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	if err := os.WriteFile(filepath.Join(r.artDir, "ignition.json"),
		[]byte(renderFlatcarIgnition(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderFlatcarInstall(port)), 0o644); err != nil {
		return err
	}
	r.e.progress("prepare",
		fmt.Sprintf("ignition+script at http://10.0.2.2:%d/", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = firstOf(got, "vmlinuz-a", "vmlinuz")
	edits["initrd"] = firstOf(got, "initrd", "initrd.gz", "cpio.gz")
	// flatcar.autologin drops a root shell on the console — without it
	// the live system stops at a login the driver cannot answer.
	edits["boot_args"] = "flatcar.autologin console=ttyS0"
	return confSet(r.confPath, edits)
}

func (f *flatcarIgnition) driveInstall(ctx context.Context, r *runCtx) error {
	// flatcar live autologins `core` — sudo is passwordless inside.
	// Recent images drop a ROOT shell (OSC shows user=root): the
	// prompt ends '#', not '$' — accept either or the driver stalls
	// an hour at the already-ready shell (real KVM run, Nov-17).
	// `flatcar.*[$#]` is TOO greedy: the kernel banner
	// `6.12.114-flatcar ... #1 SMP` matches during boot and the
	// fetch-and-run is typed into a console with no reader (real KVM,
	// Nov-18 — the resend saved the lane). `core@` covers the user
	// shell; `flatcar ~ #` is the root-shell PS1.
	// flatcar-install ends in `reboot`, not poweroff: the marker is
	// its success line, then the driver stops the guest so
	// launch-installed boots the written disk (a bare reboot would
	// re-enter the live kernel — -kernel/-append are process args).
	// A real KVM run hung 1h waiting for a poweroff that never came.
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint: `login:`, loginReply: "",
		prompt:      `core@.*[$#]|flatcar ~ #`,
		doneMarker:  `is installed on`,
		doneReboots: true})
}

// --- visual / manual install ----------------------------------------

// visualProvider covers OSes with no unattended-install answer file
// (macOS above all): the run obtains the image, prepares the VM and
// launches it with a window — the user drives the installer. The run
// completes at launch; provisioning a manually-installed guest is a
// later phase.
type visualProvider struct{}

func (v *visualProvider) id() string                 { return "visual" }
func (v *visualProvider) needsSecondBoot() bool      { return false }
func (v *visualProvider) interactive() bool          { return true }
func (v *visualProvider) completion() completion     { return completion{kind: completePoweroff} }
func (v *visualProvider) postInstallFiles() []string { return nil }
func (v *visualProvider) dropConfKeys() []string     { return nil }
func (v *visualProvider) sshUser(p *Profile) string  { return p.Identity.Username }

func (v *visualProvider) prepare(r *runCtx) error {
	edits := map[string]string{
		"monitor":       "socket",
		"serial":        "socket",
		"ram":           r.p.Machine.RAM,
		"cpu_cores":     fmt.Sprint(r.p.Machine.CPUs),
		"port_forwards": fmt.Sprintf("%d:22", r.sshPort),
	}
	if r.p.Machine.Boot != "" {
		edits["boot"] = r.p.Machine.Boot
	}
	r.e.progress("prepare",
		"visual install — complete the setup in the VM window; "+
			"the run finishes once the VM is launched")
	return confSet(r.confPath, edits)
}

// selfCompleter marks providers whose run "completes" by launching a
// pre-imaged guest: there is no installer to drive, so the run ending
// at launch is the finished state — not a hand-over.
type selfCompleter interface{ selfCompletes() bool }

// applianceImage provisions a pre-imaged disk (raw/qcow2/ova): the
// downloaded image is the installed system. Same launch mechanics as
// visual — conf + launch — but the run completes at first boot, so
// the plan reports non-interactive, not "finish the installer".
type applianceImage struct{}

func (a *applianceImage) id() string            { return "appliance-image" }
func (a *applianceImage) needsSecondBoot() bool { return false }

// QP-CORE-006: only visual may be interactive — the appliance's
// launch-ends-the-run shape comes from selfCompleter, not this flag.
func (a *applianceImage) interactive() bool          { return false }
func (a *applianceImage) selfCompletes() bool        { return true }
func (a *applianceImage) completion() completion     { return completion{kind: completePoweroff} }
func (a *applianceImage) postInstallFiles() []string { return nil }
func (a *applianceImage) dropConfKeys() []string     { return nil }
func (a *applianceImage) sshUser(p *Profile) string  { return p.Identity.Username }

func (a *applianceImage) prepare(r *runCtx) error {
	edits := map[string]string{
		"monitor":       "socket",
		"serial":        "socket",
		"ram":           r.p.Machine.RAM,
		"cpu_cores":     fmt.Sprint(r.p.Machine.CPUs),
		"port_forwards": fmt.Sprintf("%d:22", r.sshPort),
	}
	if r.p.Machine.Boot != "" {
		edits["boot"] = r.p.Machine.Boot
	}
	r.e.progress("prepare",
		"pre-imaged appliance — the downloaded image is the installed "+
			"system; the run completes at first boot")
	if err := confSet(r.confPath, edits); err != nil {
		return err
	}
	return resizeDiskToSpec(r)
}
