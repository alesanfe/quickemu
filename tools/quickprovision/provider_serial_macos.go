package main

// provider_serial_macos.go: macOS has no serial console — the OpenCore
// picker, recoveryOS Terminal, the installer reboots and Setup
// Assistant are all GUI. Everything is driven through the QEMU HMP
// monitor socket (screendump + sendkey), the same primitives the
// proven osx-proxmox-next unattended installer uses on Proxmox/QEMU.
//
// Flow (all inside driveInstall):
//  1. OpenCore picker → recoveryOS → Utilities → Terminal
//  2. Terminal: diskutil eraseDisk APFS + startosinstall --nointeraction
//  3. First installer reboot → power-cycle with RecoveryImage detached
//     so the picker can only boot the installer volume
//  4. Ride the install reboots until the guest sits at Setup Assistant
//  5. Power off, re-attach RecoveryImage, open Terminal again and run
//     macsetup.sh (seed ISO or curl fallback): dscl user, .AppleSetupDone,
//     sshd enable, SSH host keys/TCC, hostname LaunchDaemon, sudoers
//  6. Power off — reconfigure() drops img/seed and launch-installed
//     boots the finished system straight to sshd.
import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// macosRecovery is the provider id used by profile.go's static map.
type macosRecovery struct{}

func (m *macosRecovery) id() string { return "macos-recovery" }

func (m *macosRecovery) needsSecondBoot() bool { return true }

func (m *macosRecovery) interactive() bool { return false }

func (m *macosRecovery) completion() completion {
	return completion{kind: completePoweroff}
}

func (m *macosRecovery) postInstallFiles() []string {
	// Once await-install completes, nothing in the VM dir is consumed
	// again: the installer payload was staged into the guest during
	// the install, RecoveryImage detached after the first reboot, and
	// macsetup.iso only rides the setup boot. Re-downloadable via
	// QE_MACOS_PAYLOAD / the osrecovery handshake if a fresh run
	// needs them — keeping ~7–13 GB per release is pure dead weight.
	return []string{
		"RecoveryImage.img",
		"macsetup.iso",
		"InstallESDDmg.pkg", "InstallESDDmg.chunklist",
		"InstallESD.dmg", "InstallESD.chunklist",
		"InstallAssistant.pkg",
		"InstallInfo.plist",
	}
}

func (m *macosRecovery) dropConfKeys() []string {
	return []string{"img", "iso", "kernel", "initrd", "boot_args",
		"fixed_iso", "seed", "keep_media"}
}

func (m *macosRecovery) sshUser(p *Profile) string { return p.Identity.Username }

// prepare renders macsetup.sh, packs it as an ISO9660 volume the
// launcher attaches as a virtio cdrom (seed=), starts the slirp HTTP
// server as a curl fallback, and floors RAM at the 8G macOS needs.
func (m *macosRecovery) prepare(r *runCtx) error {
	script := renderMacSetup(r.p, r.kp.pub)
	scriptPath := filepath.Join(r.artDir, "macsetup.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		return err
	}
	// qpinst.sh carries the phase-2 payload watcher + the install
	// command itself. The recovery Terminal accepts short typed lines
	// reliably, but multi-hundred-char typeText loses keystrokes on
	// this guest (kbd queue saturates — verified live: 500-char lines
	// echoed nothing, only rets landed). A ~30-char
	// "bash /Volumes/*/qpinst.sh" fetches the real command from the
	// seed ISO instead.
	// The seed server must come up BEFORE qpinst.sh is rendered —
	// the script bakes r.artPort into its 10.0.2.2 fetch URLs, and a
	// zero port used to curl straight into the void (guest logged
	// "curl http://10.0.2.2:0/InstallAssistant.pkg" verbatim).
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	instPath := filepath.Join(r.artDir, "qpinst.sh")
	if err := os.WriteFile(instPath,
		[]byte(m.renderInstallScript(r)), 0o755); err != nil {
		return err
	}
	iso := filepath.Join(r.vmDir, "macsetup.iso")
	if err := writeFilesISO(iso, "MACSETUP",
		map[string]string{"/macsetup.sh": scriptPath,
			"/qpinst.sh": instPath}); err != nil {
		return fmt.Errorf("macsetup.iso: %w", err)
	}
	// Full-installer payload pieces live in the VM dir (quickget's
	// QE_MACOS_PAYLOAD pass or a user-staged copy) — the recovery
	// image's SharedSupport is empty, so the watcher fetches them
	// over slirp. Hardlinking into artDir puts them on the seed
	// server without duplicating ~5G.
	staged := 0
	for _, pat := range []string{"InstallESD*", "InstallInfo.plist",
		"InstallAssistant.pkg"} {
		matches, _ := filepath.Glob(filepath.Join(r.vmDir, pat))
		for _, src := range matches {
			dst := filepath.Join(r.artDir, filepath.Base(src))
			if _, err := os.Stat(dst); err == nil {
				staged++
				continue
			}
			if err := os.Link(src, dst); err != nil {
				_ = streamCopy(src, dst)
			}
			staged++
		}
	}
	r.e.progress("prepare", fmt.Sprintf(
		"macsetup.sh on seed ISO + http://10.0.2.2:%d/macsetup.sh (%d payload files)",
		port, staged))

	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["seed"] = iso
	// quickget emits RecoveryImage.img as disk_img — the only disk.
	// The install needs a separate target: move the recovery image to
	// img= (ahci.1, emitMacStorage's RecoveryImage slot) and point
	// disk_img at a fresh SystemDisk.qcow2 the launcher creates at
	// disk_size. keep_media=on stops prepareStorage from detaching
	// installer media — the value must be a confOn boolean ("on"), not
	// "1": confOn rejects "1", so the old value silently let
	// prepareStorage strip img= and the guest booted to a black screen
	// with no RecoveryImage attached (verified live on monterey).
	// img= on the used disk during the phase-B recovery pass.
	if confGet(r.confPath, "img") == "" {
		if cur := confGet(r.confPath, "disk_img"); strings.HasSuffix(cur, "RecoveryImage.img") {
			edits["img"] = filepath.Join(r.vmDir, filepath.Base(cur))
			edits["disk_img"] = filepath.Join(r.vmDir, "SystemDisk.qcow2")
			edits["disk_format"] = "qcow2"
			if confGet(r.confPath, "disk_size") == "" {
				edits["disk_size"] = "128G"
			}
		}
	}
	edits["keep_media"] = "on"
	// The OSX-KVM OpenCore ESP this provider boots ships no NIC kext
	// at all (verified: Kexts/ carries no network driver and the
	// config's IntelMausi entry is disabled and absent on disk), so
	// VirtioNet/e1000-82545em is the only model Apple's own kext can
	// claim — plain e1000 (8086:100e) is claimed by nothing and the
	// guest comes up NIC-less in RecoveryOS and the installed system.
	edits["macos_net"] = "e1000-82545em"
	// RAM floor is release-aware: modern macOS (Big Sur+) stalls or
	// panics mid-install under 8G, but the legacy installer userlands
	// run in far less — High Sierra's install+SSH was verified
	// end-to-end at 6G, and recoveryOS-era code predates the
	// multi-GB WindowServer. The launcher only warns, so the provider
	// enforces the floor.
	floor := 6
	if macosVirtioNet(r.p.System.Release) {
		floor = 8
	}
	if g := ramGiB(r.p.Machine.RAM); g < floor {
		edits["ram"] = fmt.Sprintf("%dG", floor)
	}
	return confSet(r.confPath, edits)
}

// ramGiB parses "8G"/"8192M"-style RAM to GiB; 0 on miss.
func ramGiB(s string) int {
	s = strings.TrimSpace(strings.ToUpper(s))
	if s == "" {
		return 0
	}
	if strings.HasSuffix(s, "G") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "G")); err == nil {
			return n
		}
	}
	if strings.HasSuffix(s, "M") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "M")); err == nil {
			return (n + 1023) / 1024
		}
	}
	return 0
}

// ---------- HMP screen client ----------

func (m *macosRecovery) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	deadline := time.Now().Add(timeout)
	scr, err := newHmpScreen(r)
	if err != nil {
		return err
	}
	// Closure form: bootToTerminal can power-cycle and hand back a new
	// hmpScreen — the deferred close must follow the variable, not the
	// connection that existed at defer time.
	defer func() { scr.close() }()

	// The first stable screen IS the OpenCore picker — calibrate its
	// signature (PPM dims) so later phases can tell picker frames from
	// macOS frames without absolute size assumptions.
	picker := m.calibratePicker(ctx, r, scr, deadline)

	r.e.progress("await-install", "macOS: waiting for OpenCore picker")
	scr, err = m.bootToTerminal(ctx, r, scr, deadline, picker, 0)
	if err != nil {
		return err
	}

	// Pre-Big-Sur installers have no startosinstall — the install is
	// the InstallAssistant GUI wizard. IA-era wizard releases with a
	// provisioned InstallAssistant.pkg take the expand path instead
	// (renderInstallScript emits macExpandInstallCommand): there is no
	// GUI to drive, and driveWizard would ret-spam a Terminal it
	// misclassifies as the Language page (verified live on monterey).
	if macosWizardInstall(r.p.System.Release) && !m.expandInstallPath(r) {
		return m.driveWizardInstall(ctx, r, scr, deadline, picker)
	}

	// Stage the phase-2 payload watcher first — on legacy full
	// installers the staged "macOS Install Data" references
	// InstallESDDmg.pkg with a relative URL but never carries the
	// payload itself, and phase 2 then dies with "error loading
	// installer resources". The watcher copies the pkg in as soon as
	// the directory appears. Verified end-to-end on high-sierra.
	// The full install command ships inside the seed ISO — typing
	// 500+ chars drops keystrokes on this guest, a ~100-char fetch
	// line lands reliably and leaves the same observable result.
	r.e.progress("await-install",
		"macOS: fetching qpinst.sh (watcher + startosinstall)")
	if !scr.typeLine(macFetchInstallCmd(r.artPort), macTypeDelay) {
		return fmt.Errorf("macOS: install fetch never reached the shell")
	}

	// First installer reboot → detach recovery so the picker has a
	// single bootable entry (blind selection can then never pick the
	// wrong volume — the failure mode osx-proxmox-next documented).
	if err := m.waitFirstReboot(ctx, r, scr, deadline, picker); err != nil {
		return err
	}
	img := confGet(r.confPath, "img")
	// A picker frame means the guest really rebooted — but if the
	// install target was never written the "install" did not run and
	// detaching recovery would only move the failure to an unbootable
	// disk. Surface the screen and fail here instead.
	if !r.systemDiskWritten() {
		scr.saveFrame(filepath.Join(r.artDir, "install-empty-disk.ppm"))
		return fmt.Errorf("macOS: installer rebooted but target disk is empty — install did not run")
	}
	r.e.progress("await-install",
		"macOS: first reboot — detaching recovery media")
	if err := m.detachRecovery(ctx, r); err != nil {
		return err
	}

	if err := m.rideReboots(ctx, r, scr, deadline, picker); err != nil {
		return err
	}
	return m.runGuestSetup(ctx, r, deadline, img)
}

// waitStill holds until the screen stops animating (3 identical
// frames) or the still-max elapses.
func (m *macosRecovery) waitStill(ctx context.Context, r *runCtx,
	scr *hmpScreen, sig *pickerSig) {
	deadline := time.Now().Add(macStillMax)
	seen := ""
	still := 0
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if m.isPicker(scr, sig) {
			return // picker came back — caller's loop handles it
		}
		time.Sleep(macPollInterval)
		_, _, cur, _ := scr.frameInfo()
		if cur != "" && cur == seen {
			still++
			if still >= macStillFrames {
				return
			}
		} else {
			seen, still = cur, 1
		}
	}
	r.e.progress("await-install",
		"macOS: recovery screen still moving — navigating anyway")
}

// systemDiskWritten reports whether the install-target disk has grown
// well past a fresh qcow2 — proof the installer actually wrote to it.
// The recovery flow drops installer media before the second boot, so
// an empty target means the install never ran and detaching recovery
// would strand the guest on an unbootable disk. A never-written qcow2
// is ~197 KB (header + a few metadata clusters) and a bare eraseDisk
// APFS container stays in the low tens of MB; a real install writes
// GBs, so 256 MiB cleanly separates "only partitioned" from "install
// ran".
func (r *runCtx) systemDiskWritten() bool {
	d := confGet(r.confPath, "disk_img")
	if d == "" {
		return false
	}
	if !filepath.IsAbs(d) {
		d = filepath.Join(r.vmDir, d)
	}
	fi, err := os.Stat(d)
	if err != nil {
		return false
	}
	return fi.Size() > 256<<20
}

// guestActive reports recent guest-side I/O or seed traffic — proof the
// guest is alive even when the framebuffer reads static. A frozen
// display (or a dead QSHB heartbeat) parks frameInfo's hash while the
// installer keeps working; power-cycling on that alone strands a live
// install — observed live on monterey, where the guest was still
// polling InstallAssistant.pkg (HTTP 416 retries in http.log) at the
// moment the still-detector fired. Two cheap signals cover the phases
// a single check misses: the seed http.log mtime advances on every
// guest fetch (the pkg retry loop polls it ~once a minute) and the
// target qcow2's mtime advances while curl streams the pkg and
// pkgutil expands iax onto the volume — a multi-GB download is ONE
// HTTP request, so http.log alone would look idle mid-transfer.
func (r *runCtx) guestActive() bool {
	const window = 150 * time.Second
	now := time.Now()
	if fi, err := os.Stat(filepath.Join(r.artDir, "http.log")); err == nil &&
		now.Sub(fi.ModTime()) < window {
		return true
	}
	d := confGet(r.confPath, "disk_img")
	if d == "" {
		return false
	}
	if !filepath.IsAbs(d) {
		d = filepath.Join(r.vmDir, d)
	}
	fi, err := os.Stat(d)
	return err == nil && now.Sub(fi.ModTime()) < window
}

// qemuDead reports whether the QEMU process this run spawned is gone —
// a clean guest exit (shutdown, panic reset with -no-reboot, OOM kill)
// must abort the wait loops instead of leaving them polling frames of
// a dead VM. Verified live: a headless-shutdown script inside the
// install media made QEMU exit cleanly at ~2min and await-install sat
// through the whole settle window without noticing.
func (r *runCtx) qemuDead() bool {
	pid := int(r.qemuPID.Load())
	return pid > 0 && !pidAlive(pid)
}

// waitFirstReboot holds until the installer reboots the guest: a
// picker-dims frame, or a long-still screen (wedged EFI restart).
func (m *macosRecovery) waitFirstReboot(ctx context.Context, r *runCtx,
	scr *hmpScreen, deadline time.Time, sig pickerSig) error {
	r.e.progress("await-install",
		"macOS: installer running — waiting for first reboot")
	psig := sig
	// The expand path spends its early minutes off-screen: eraseDisk,
	// the DHCP gate, a multi-GB InstallAssistant.pkg curl and
	// pkgutil --expand-full all run inside one silent Terminal before
	// startosinstall even begins — 30 min is not enough headroom, so
	// the budget is path-aware (the wizard path reboots sooner after
	// driveWizard already saw disk writes).
	budget := macFirstRebootWait
	if m.expandInstallPath(r) {
		budget = macExpandRebootWait
	}
	inner := time.Now().Add(budget)
	if deadline.Before(inner) {
		inner = deadline
	}
	seen := ""
	lastChange := time.Now()
	stalledShot := false
	for time.Now().Before(inner) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if r.qemuDead() {
			return fmt.Errorf("macOS: guest exited during first reboot wait")
		}
		if m.isPicker(scr, &psig) {
			return nil
		}
		_, _, h, _ := scr.frameInfo()
		if h != "" && h != seen {
			seen, lastChange = h, time.Now()
		} else if h != "" && time.Since(lastChange) > macHungStill {
			// A still screen only means "rebooted" once the installer
			// has actually written the target disk — a static Terminal
			// (a stalled download, or an eraseDisk/startosinstall line
			// that failed) looks identical but leaves SystemDisk.qcow2
			// at its fresh ~197 KB size. Detaching recovery then would
			// strand the guest on an empty disk, so keep waiting and
			// grab a frame as evidence of what Terminal showed.
			if !r.systemDiskWritten() {
				if !stalledShot {
					stalledShot = true
					scr.saveFrame(filepath.Join(r.artDir, "install-stalled.ppm"))
					r.e.progress("await-install",
						"macOS: install screen still — target disk not written, waiting")
				}
				lastChange = time.Now()
				time.Sleep(macPollInterval)
				continue
			}
			// A still framebuffer is only a wedged restart when the
			// guest itself has gone quiet — recent seed fetches or disk
			// writes mean the installer is alive and the display just
			// froze, so keep waiting instead of power-cycling it.
			if r.guestActive() {
				time.Sleep(macPollInterval)
				continue
			}
			r.e.progress("await-install",
				"macOS: guest froze restarting — power-cycling")
			return nil
		}
		time.Sleep(macPollInterval)
	}
	return fmt.Errorf("macOS: no installer reboot within deadline")
}

// detachRecovery powers the VM off, drops img= from the conf and
// relaunches — the picker then has a single bootable entry.
func (m *macosRecovery) detachRecovery(ctx context.Context, r *runCtx) error {
	r.shutdownVM()
	if err := waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute); err != nil {
		return err
	}
	if err := confDrop(r.confPath, "img"); err != nil {
		return fmt.Errorf("drop img=: %w", err)
	}
	r.e.progress("await-install", "macOS: recovery detached — relaunching")
	return r.launch(ctx)
}

// rideReboots keeps the picker advancing (ret on picker frames) until
// the guest sits quiet at Setup Assistant: no picker frames for
// macDoneQuiet while the screen still moves (menu-bar clock).
func (m *macosRecovery) rideReboots(ctx context.Context, r *runCtx,
	scr *hmpScreen, deadline time.Time, sig pickerSig) error {
	start := time.Now()
	boots := 0
	lastBig := time.Now()
	lastChange := time.Now()
	lastPress := time.Now().Add(-macPickerRepress)
	cycles := 0
	seen := ""
	psig := sig
	for time.Now().Before(deadline) && time.Since(start) < 3*time.Hour {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if r.qemuDead() {
			return fmt.Errorf("macOS: guest exited while riding reboots")
		}
		if m.isPicker(scr, &psig) {
			lastBig = time.Now()
			_, _, h, _ := scr.frameInfo()
			changed := h != "" && h != seen
			if changed {
				seen = h
				lastChange = time.Now()
				boots++
				time.Sleep(2 * time.Second)
				scr.sendkey("ret")
				lastPress = time.Now()
				r.e.progress("await-install",
					fmt.Sprintf("macOS: boot entry confirmed (%d)", boots))
				time.Sleep(macPickerRepress)
			} else if time.Since(lastPress) >= macPickerRepress {
				scr.sendkey("ret")
				lastPress = time.Now()
			}
		} else {
			_, _, h, _ := scr.frameInfo()
			if h != "" && h != seen {
				seen = h
				lastChange = time.Now()
			}
			if boots >= 1 && time.Since(lastBig) > macDoneQuiet &&
				time.Since(lastChange) <= macDoneMotion {
				r.e.progress("await-install",
					"macOS: install complete — Setup Assistant on console")
				return nil
			}
			if boots >= 1 && time.Since(lastChange) > macHungStill {
				if cycles >= macMaxPowerCycles {
					return fmt.Errorf("macOS: guest appears hung")
				}
				cycles++
				r.e.progress("await-install",
					"macOS: guest wedged — power-cycling")
				if err := m.powerCycle(ctx, r, &scr); err != nil {
					return err
				}
				lastChange, lastBig, seen = time.Now(), time.Now(), ""
			}
		}
		time.Sleep(macPollInterval)
	}
	return fmt.Errorf("macOS: install did not finish within budget")
}

// powerCycle stop/starts the VM (a reset can't clear an MP
// rendezvous wedge — only a full stop/start does) and reopens the
// monitor socket.
func (m *macosRecovery) powerCycle(ctx context.Context, r *runCtx,
	scr **hmpScreen) error {
	r.shutdownVM()
	if err := waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 2*time.Minute); err != nil {
		return err
	}
	if err := r.launch(ctx); err != nil {
		return err
	}
	(*scr).close()
	var err error
	*scr, err = newHmpScreen(r)
	return err
}

// runGuestSetup is phase B: power off the Setup-Assistant guest,
// re-attach RecoveryImage, boot recovery again, open Terminal and run
// macsetup.sh — creating the user, skipping Setup Assistant and
// enabling sshd before the installed system ever boots.
func (m *macosRecovery) runGuestSetup(ctx context.Context, r *runCtx,
	deadline time.Time, img string) error {
	r.e.progress("await-install",
		"macOS: powering off to re-enter recovery for guest setup")
	r.shutdownVM()
	if err := waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute); err != nil {
		return err
	}
	if img != "" {
		if err := confSet(r.confPath, map[string]string{"img": img}); err != nil {
			return fmt.Errorf("re-attach img=: %w", err)
		}
	}
	if err := r.launch(ctx); err != nil {
		return err
	}
	scr, err := newHmpScreen(r)
	if err != nil {
		return err
	}
	defer func() { scr.close() }()

	sig := m.calibratePicker(ctx, r, scr, deadline)
	// Two bootable entries now (recovery + installed macOS): try each
	// picker position until Terminal verification proves recoveryOS —
	// the installed system has no Utilities menu, so a wrong entry
	// simply fails the Terminal check and we power-cycle to the next.
	inRecovery := false
	for pos := 0; pos < 3 && !inRecovery; pos++ {
		if time.Now().After(deadline) {
			return fmt.Errorf("macOS: guest-setup deadline")
		}
		r.e.progress("await-install",
			fmt.Sprintf("macOS: guest setup — trying picker entry %d", pos+1))
		var berr error
		scr, berr = m.bootToTerminal(ctx, r, scr, deadline, sig, pos)
		if berr != nil {
			r.e.progress("await-install",
				"macOS: not recoveryOS — trying next picker entry")
			if err := m.powerCycle(ctx, r, &scr); err != nil {
				return err
			}
			sig = m.calibratePicker(ctx, r, scr, deadline)
			continue
		}
		inRecovery = true
	}
	if !inRecovery {
		return fmt.Errorf("macOS: could not reach recoveryOS for guest setup")
	}

	// Terminal open in recoveryOS — fetch and run macsetup.sh. The
	// seed ISO mounts at /Volumes/MACSETUP when virtio-cdrom works;
	// curl over slirp is the fallback.
	// Only run in recoveryOS — /Install macOS *.app exists solely in
	// the recovery ramdisk. If a wrong picker entry landed on the
	// installed system this guard exits instead of running the
	// payload against the live volumes.
	setupCmd := fmt.Sprintf(
		`ls -d "/Install macOS "*.app >/dev/null 2>&1 && { `+
			`f=$(ls /Volumes/*/macsetup.sh 2>/dev/null | head -1); `+
			`if [ -n "$f" ]; then bash "$f"; `+
			`else curl -fsS http://10.0.2.2:%d/macsetup.sh | bash; fi; `+
			`} || echo "__NOT_RECOVERY__"`,
		r.artPort)
	r.e.progress("await-install", "macOS: running macsetup.sh in recovery")
	if !scr.typeLine(setupCmd, macTypeDelay) {
		return fmt.Errorf("macOS: setup command never reached the shell")
	}

	// The script ends with `shutdown -h now`; if it doesn't take,
	// power off from the host after a grace window.
	wait := time.Now().Add(8 * time.Minute)
	for time.Now().Before(wait) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if pid := readPidFile(r.vmDir, r.vmName); pid > 0 && !pidAlive(pid) {
			r.e.progress("await-install",
				"macOS: guest setup complete — VM off")
			return nil
		}
		time.Sleep(5 * time.Second)
	}
	r.e.progress("await-install",
		"macOS: setup script did not power off — forcing")
	r.shutdownVM()
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
}

// streamCopy copies src→dst in 4MiB chunks — the cross-filesystem
// fallback when hardlinking a multi-GB payload piece into artDir.
func streamCopy(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	cerr := out.Close()
	if err != nil {
		os.Remove(dst)
		return err
	}
	return cerr
}

// ---------- helpers ----------

// confDiskSizeGB reads disk_size= ("64G") and returns the decimal GB
// string diskutil prints (GiB × 1.073741824, one decimal) — the awk
// match in the erase command needs that exact rendering.
func confDiskSizeGB(confPath string) string {
	d := confGet(confPath, "disk_size")
	if d == "" {
		d = "128G"
	}
	g := ramGiB(d) // same GiB parser
	if g <= 0 {
		return ""
	}
	return strconv.FormatFloat(float64(g)*1.073741824, 'f', 1, 64)
}

// expandInstallPath reports whether qpinst.sh will run the
// expand+startosinstall command rather than the GUI wizard — true for
// every IA-era release, and for wizard-listed big-sur/monterey when a
// full InstallAssistant.pkg is provisioned. renderInstallScript and
// driveInstall MUST agree on this predicate: a script that expands in
// Terminal while the driver waits for a wizard GUI dies on the
// wizLanguage stall guard, and vice versa.
func (m *macosRecovery) expandInstallPath(r *runCtx) bool {
	rel := r.p.System.Release
	if macosWizardInstall(rel) {
		return macosIAEra(rel) && macPkgProvisioned(r)
	}
	return macosIAEra(rel)
}

// renderInstallScript builds qpinst.sh: the payload watcher plus the
// release-appropriate install command (wizard vs startosinstall),
// resolved against the conf's target disk size.
func (m *macosRecovery) renderInstallScript(r *runCtx) string {
	diskGB := confDiskSizeGB(r.confPath)
	cmd := macEraseInstallCommand(diskGB)
	if m.expandInstallPath(r) {
		cmd = macExpandInstallCommand(diskGB, r.artPort)
	} else if macosWizardInstall(r.p.System.Release) {
		cmd = macWizardInstallCommand(diskGB)
	}
	return "#!/bin/bash\nset -x\n" + macPayloadWatcher(r.artPort) + "\n" + cmd + "\n"
}

// macPkgProvisioned reports whether quickget staged a full
// InstallAssistant.pkg into the VM dir — the payload the expand path
// curls over slirp.
func macPkgProvisioned(r *runCtx) bool {
	matches, _ := filepath.Glob(filepath.Join(r.vmDir, "InstallAssistant.pkg"))
	return len(matches) > 0
}

// macFetchInstallCmd is the short Terminal line that runs qpinst.sh
// from the seed ISO, with the slirp HTTP server as fallback — short
// enough to type reliably on recoveryOS.
func macFetchInstallCmd(port int) string {
	return fmt.Sprintf(
		`f=$(ls /Volumes/*/qpinst.sh 2>/dev/null|head -1);`+
			`[ -n "$f" ]&&bash "$f"||curl -fs http://10.0.2.2:%d/qpinst.sh|bash`, port)
}

// macPayloadWatcher is a self-contained background watcher run inside
// qpinst.sh before the install command: it waits for the staged
// "macOS Install Data" directory to appear on the target volume and
// fills it with the payload pieces phase 2 resolves through
// InstallInfo.plist's relative URLs. Two sources, in order: the
// recovery app's SharedSupport (empty on genuine recovery media —
// kept for assembled/full-installer images) and the seed HTTP server
// at 10.0.2.2 (quickget's sucatalog payload pass). Only missing files
// are written — the installer's own staged InstallInfo.plist wins.
// Verified live on high-sierra: staging InstallESDDmg.pkg turned
// "error loading installer resources" into a completed install.
func macPayloadWatcher(port int) string {
	// Bounded (~50 min) so a never-staged install doesn't leak a sleep
	// loop for the life of the boot. The fixed name list covers both
	// payload eras — InstallESDDmg.pkg (sierra+ full installers) and
	// bare InstallESD.dmg (lion..el-capitan) — plus the chunklist
	// InstallInfo.plist references on releases that verify chunks.
	return `( a=$(ls -d "/Install macOS "*.app 2>/dev/null | head -1); ` +
		`n=0; while [ ! -d "/Volumes/MACOS/macOS Install Data" ] && ` +
		`[ $n -lt 300 ]; do sleep 10; n=$((n+1)); done; sleep 5; ` +
		`D="/Volumes/MACOS/macOS Install Data"; ` +
		`for s in "$a/Contents/SharedSupport/"InstallESD*; do ` +
		`[ -f "$s" ] || continue; b=$(basename "$s"); ` +
		`[ -f "$D/$b" ] || { cp "$s" "$D/$b" && echo "QSPKG staged $b"; }; ` +
		`done; ` +
		`for b in InstallESDDmg.pkg InstallESDDmg.chunklist ` +
		`InstallESD.dmg InstallESD.chunklist InstallInfo.plist; do ` +
		`[ -f "$D/$b" ] && continue; ` +
		`curl -fs -o "$D/$b" http://10.0.2.2:` +
		fmt.Sprintf("%d", port) +
		`/$b && echo "QSPKG fetched $b"; ` +
		`done ) >/tmp/qpstage.log 2>&1 &`
}

// macEraseInstallCommand is one Terminal line: pick the target disk
// by its diskutil size (never a hardcoded device), erase it as APFS
// "MACOS", then run the non-interactive installer from the
// recovery-bundled Install macOS.app. The awk compares the size
// field numerically (substring regexes misfire on "1137.4"-style
// neighbours) and falls back to the largest GB disk — in these VMs
// the only big disk is the install target (recovery ~2 GB, OpenCore
// ESP ~240 MB).
// macosIAEra reports whether the release's installer payload arrives
// as InstallAssistant.pkg (big-sur onward) rather than InstallESD*
// pieces — mirrors quickget's sucatalog resolution.
func macosIAEra(release string) bool {
	switch strings.ToLower(strings.TrimSpace(release)) {
	case "big-sur", "monterey", "ventura", "sonoma", "sequoia", "tahoe":
		return true
	}
	return false
}

// macExpandInstallCommand is the InstallAssistant-era install: erase
// the target, fetch InstallAssistant.pkg over slirp, expand it with
// the recovery-bundled pkgutil, and run startosinstall from the
// fully-staged app. Falls back to the recovery stub app (online
// install) when the pkg was never provisioned — the guest still has
// network through slirp.
func macExpandInstallCommand(sizeGB string, port int) string {
	return fmt.Sprintf(
		`d=$(diskutil list | awk -v t='%s' `+
			`'$1 ~ /^[0-9]+:$/ {for(i=3;i<=NF;i++) if($i=="GB"){s=$(i-1); `+
			`gsub(/\*/,"",s); if(s+0>=t-0.05 && s+0<=t+0.05){print $NF; exit}}}'); `+
			`[ -n "$d" ] || `+
			`d=$(diskutil list | awk `+
			`'$1 ~ /^[0-9]+:$/ {for(i=3;i<=NF;i++) if($i=="GB"){s=$(i-1); `+
			`gsub(/\*/,"",s); if(s+0>m){m=s+0; id=$NF}}} END{print id}'); `+
			`echo "QSCMD disk=$d"; `+
			`[ -n "$d" ] && diskutil eraseDisk APFS MACOS "$d" && `+
			`echo "QSCMD erased" && a=""; i=0; `+
			// QSHB heartbeat: the pkg curl and pkgutil expand run
			// silently for many minutes — without motion on screen
			// waitFirstReboot's still-detector power-cycles the guest
			// mid-download (it only spares still screens while the
			// target disk stays unwritten, and ia.pkg crosses that
			// threshold almost immediately).
			`( while :; do echo "QSHB $(date +%%T)"; sleep 30; done ) & `+
			`while [ -z "$a" ] && [ $i -lt 90 ]; do `+
			// Poll for the lease FIRST and only touch the interfaces
			// when it is absent. Kicking `ipconfig set … DHCP` on every
			// pass flaps en0's address immediately before the grep, so
			// the gate never observes a stable 10.0.2.x and waits forever
			// on a link that is actually up (observed live: guest held
			// 10.0.2.15 with working outbound TCP yet never passed the
			// gate). recoveryOS does not auto-DHCP wired interfaces, so a
			// missing lease still needs the bring-up — but it runs once
			// per failed poll, backgrounded so a slow ipconfig cannot
			// stall the loop, and the sleep gives DHCP time to land
			// before the next check.
			`ifconfig 2>/dev/null | grep -q 'inet 10\.0\.2\.' || { `+
			`i=$((i+1)); echo "QSCMD net wait $i"; `+
			`for n in 0 1 2 3 4 5; do ifconfig en$n up 2>/dev/null; done; `+
			`for n in 0 1 2 3 4 5; do ipconfig set en$n DHCP 2>/dev/null & done; `+
			`sleep 55; continue; }; `+
			// Locate the app via its startosinstall binary rather than
			// guessing Payload paths — InstallAssistant.pkg nests
			// differently across releases and a path-glob miss used to
			// stall the loop forever.
			`a=$(find /Volumes/MACOS/iax -name startosinstall `+
			`-path "*.app/Contents/Resources/*" 2>/dev/null | head -1 `+
			`| sed 's#/Contents/Resources/startosinstall##'); `+
			`if [ -z "$a" ]; then `+
			`rm -rf /Volumes/MACOS/iax; `+
			// speed-limit aborts a stalled slirp stream so the retry
			// loop resumes it with -C - instead of hanging forever.
			`curl -fs -C - --speed-limit 1048576 --speed-time 60 `+
			`-o /Volumes/MACOS/ia.pkg `+
			`http://10.0.2.2:%d/InstallAssistant.pkg || true; `+
			// Decouple expand from curl: a completed ia.pkg makes the
			// resume answer 416, which must not skip the expand — the
			// old curl && pkgutil && ls chain then re-downloaded
			// forever without ever re-running pkgutil (observed live:
			// 50min of 416 retries, startosinstall never launched).
			`[ -s /Volumes/MACOS/ia.pkg ] && `+
			`pkgutil --expand-full /Volumes/MACOS/ia.pkg /Volumes/MACOS/iax; `+
			`a=$(find /Volumes/MACOS/iax -name startosinstall `+
			`-path "*.app/Contents/Resources/*" 2>/dev/null | head -1 `+
			`| sed 's#/Contents/Resources/startosinstall##'); `+
			`fi; `+
			`[ -z "$a" ] && { i=$((i+1)); echo "QSCMD pkg wait $i"; sleep 60; }; `+
			`done; `+
			// The loop is over — ia.pkg (multi-GB) has no further use
			// and startosinstall needs the room on a ~64 GiB target.
			`rm -f /Volumes/MACOS/ia.pkg; `+
			`[ -z "$a" ] && a=$(ls -d "/Install macOS "*.app | head -1); `+
			`echo "QSCMD app=$a"; `+
			`"$a/Contents/Resources/startosinstall" --agreetolicense `+
			`--volume /Volumes/MACOS --nointeraction`,
		sizeGB, port)
}

// macEraseInstallCommand is one Terminal line: pick the target disk
// by its diskutil size (never a hardcoded device), erase it as APFS
// "MACOS", then run the non-interactive installer from the
// recovery-bundled Install macOS.app. The awk compares the size
// field numerically (substring regexes misfire on "1137.4"-style
// neighbours) and falls back to the largest GB disk — in these VMs
// the only big disk is the install target (recovery ~2 GB, OpenCore
// ESP ~240 MB).
func macEraseInstallCommand(sizeGB string) string {
	return fmt.Sprintf(
		`a="/Install macOS "*.app; [ -d "$a" ] || `+
			`a=$(ls -d "/Install macOS "*.app 2>/dev/null | head -1); `+
			`echo "QSCMD app=$a"; `+
			`d=$(diskutil list | awk -v t='%s' `+
			`'$1 ~ /^[0-9]+:$/ {for(i=3;i<=NF;i++) if($i=="GB"){s=$(i-1); `+
			`gsub(/\*/,"",s); if(s+0>=t-0.05 && s+0<=t+0.05){print $NF; exit}}}'); `+
			`[ -n "$d" ] || `+
			`d=$(diskutil list | awk `+
			`'$1 ~ /^[0-9]+:$/ {for(i=3;i<=NF;i++) if($i=="GB"){s=$(i-1); `+
			`gsub(/\*/,"",s); if(s+0>m){m=s+0; id=$NF}}} END{print id}'); `+
			`echo "QSCMD disk=$d"; `+
			`[ -n "$d" ] && `+
			`diskutil eraseDisk APFS MACOS "$d" && `+
			`echo "QSCMD erased" && `+
			`"$a/Contents/Resources/startosinstall" --agreetolicense `+
			`--volume /Volumes/MACOS --nointeraction`,
		sizeGB)
}
