package main

import (
	"context"
	"encoding/json"
	"fmt"
	"golang.org/x/crypto/ssh"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// runner_provision.go: runCtx provisioning — SSH reconfigure,
// cloud-init wait, packages/services/files/commands, verify,
// shutdown/seal and the Windows path.

func (r *runCtx) reconfigure() error {
	if r.seedSrv != nil {
		_ = r.seedSrv.Close()
		r.seedSrv = nil
	}
	for _, f := range r.prov.postInstallFiles() {
		_ = os.Remove(filepath.Join(r.vmDir, f))
	}
	return confDrop(r.confPath, r.prov.dropConfKeys()...)
}

// sudoPollInterval paces the privilege-tool wait below; tests shrink
// it so the absent-sudo path doesn't take five minutes.
var (
	sudoPollInterval = 10 * time.Second
	cloudInitWaitMax = 10 * time.Minute
)

// provision applies packages/services/files/commands over SSH. The
// package manager is detected on the guest — a guest without one
// gets a warning, not a failure (CirrOS has no apt).
func (r *runCtx) provision(ctx context.Context) error {
	c, err := sshDial(r.sshPort, r.prov.sshUser(r.p), r.kp.signer)
	if err != nil {
		return err
	}
	defer c.Close()
	if guestIsWindows(c) {
		return r.provisionWindows(ctx, c)
	}
	priv := r.priv()
	r.waitCloudInit(c, priv)
	if err := r.provisionPackages(c, priv); err != nil {
		return err
	}
	r.provisionServices(c, priv)
	if err := r.provisionFiles(c, priv); err != nil {
		return err
	}
	return r.provisionCommands(c)
}

// waitCloudInit lets first boot finish so the apt lock is free (no
// cloud-init binary → instant no-op). Prefer sudo -n where it exists
// (Rocky ≥10 keeps /run/cloud-init root-only and an unprivileged
// `status --wait` never observes "done", spinning forever); doas-only
// images (Alpine) fall back to the plain wait. Bounded either way —
// a stuck remote command must not wedge the run. Then polls for sudo
// so package installs don't race its late arrival.
func (r *runCtx) waitCloudInit(c *ssh.Client, priv string) {
	_, _, _ = sshExecDeadline(c,
		"command -v cloud-init >/dev/null || exit 0; "+
			"if sudo -n true 2>/dev/null; then "+
			"exec sudo -n cloud-init status --wait; "+
			"else exec cloud-init status --wait; fi",
		cloudInitWaitMax)
	for i := 0; i < 30 && priv != ""; i++ {
		if _, rc, _ := sshExec(c, "command -v sudo >/dev/null"); rc == 0 {
			break
		}
		if i == 29 {
			r.e.progress("provision", "sudo still absent after cloud-init — installs may fail")
		}
		time.Sleep(sudoPollInterval)
	}
}

// provisionPackages installs the profile's packages with the
// detected package manager — a guest without one gets a warning,
// not a failure (CirrOS has no apt).
func (r *runCtx) provisionPackages(c *ssh.Client, priv string) error {
	pkgs := r.p.Provision.Packages
	if len(pkgs) == 0 {
		return nil
	}
	pm := detectPkgMgr(c)
	if pm == "" {
		r.e.progress("provision", "no supported package manager — skipping packages")
		return nil
	}
	for i, pkg := range pkgs {
		r.e.emit("step.progress", map[string]any{
			"step": "provision", "current": i + 1,
			"total": len(pkgs), "message": "installing " + pkg})
		cmd, aerr := pkgInstallCmd(pm, pkg, priv)
		if aerr != nil {
			return aerr
		}
		out, rc, err := sshExec(c, cmd)
		if err != nil || rc != 0 {
			return fmt.Errorf("install %s (rc=%d): %s", pkg, rc, tailLines(out, 5))
		}
	}
	return nil
}

// provisionServices enables the profile's services via systemd, or
// OpenRC when rc-service is the guest's service manager.
func (r *runCtx) provisionServices(c *ssh.Client, priv string) {
	svcMgr := "systemd"
	if len(r.p.Provision.Services) > 0 {
		if _, rc, _ := sshExec(c, "command -v rc-service >/dev/null"); rc == 0 {
			svcMgr = "openrc"
		}
	}
	for _, svc := range r.p.Provision.Services {
		cmd := priv + "systemctl enable --now " + shellQ(svc)
		if svcMgr == "openrc" {
			cmd = priv + "rc-update add " + shellQ(svc) + " default; " + priv + "rc-service " + shellQ(svc) + " start"
		}
		out, _, _ := sshExec(c, cmd+" 2>&1 || true")
		r.e.progress("provision", svc+": "+tailLines(out, 1))
	}
}

// provisionFiles uploads the profile's files — relative sources
// resolve against the profile directory.
func (r *runCtx) provisionFiles(c *ssh.Client, priv string) error {
	for _, f := range r.p.Provision.Files {
		src := f.Source
		if !filepath.IsAbs(src) {
			src = filepath.Join(r.profileDir, src)
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return fmt.Errorf("provision file %s: %w", src, err)
		}
		mode := f.Mode
		if mode == "" {
			mode = "0644"
		}
		if err := sshWrite(c, f.Destination, mode, b); err != nil {
			return fmt.Errorf("write %s: %w", f.Destination, err)
		}
		if f.Owner != "" {
			_, _, _ = sshExec(c, priv+"chown "+shellQ(f.Owner)+" "+shellQ(f.Destination))
		}
	}
	return nil
}

// provisionCommands runs the profile's commands, honouring `as:` —
// each failure aborts the run after emitting its event.
func (r *runCtx) provisionCommands(c *ssh.Client) error {
	for _, cmd := range r.p.Provision.Commands {
		run := cmd.Run
		if cmd.As != "" && cmd.As != "root" {
			run = "sudo -u " + shellQ(cmd.As) + " sh -c " + shellQ(cmd.Run)
		}
		out, rc, err := sshExec(c, run)
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "rc": rc, "output": tailLines(out, 10)})
		if err != nil || rc != 0 {
			return fmt.Errorf("command %s failed (rc=%d)", cmd.Name, rc)
		}
	}
	return nil
}

// verify runs the profile's checks; failures are collected so one
// bad check doesn't hide the rest — the run still fails at the end.
func (r *runCtx) verify(ctx context.Context) error {
	if len(r.p.Verify) == 0 {
		r.e.progress("verify", "no checks declared")
		return nil
	}
	c, err := sshDial(r.sshPort, r.prov.sshUser(r.p), r.kp.signer)
	if err != nil {
		return err
	}
	defer c.Close()
	var failed []string
	for _, chk := range r.p.Verify {
		out, rc, err := sshExec(c, chk.Run)
		pass := err == nil && rc == 0 &&
			(chk.Expect == "" || strings.Contains(out, chk.Expect))
		r.e.emit("verify.result", map[string]any{
			"name": chk.Name, "pass": pass, "rc": rc,
			"output": tailLines(out, 5)})
		if !pass {
			failed = append(failed, chk.Name)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("checks failed: %s", strings.Join(failed, ", "))
	}
	return nil
}

// shutdown asks the guest to power off over SSH, then escalates to a
// pid kill — a guest that won't die still ends the run.
func (r *runCtx) shutdown(ctx context.Context) error {
	r.shutdownVM()
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
}

// shutdownVM is the synchronous best-effort poweroff used by both the
// shutdown step and cancel/fail cleanup.
func (r *runCtx) shutdownVM() {
	if c, err := sshDial(r.sshPort, r.prov.sshUser(r.p), r.kp.signer); err == nil {
		// Windows OpenSSH lands on PowerShell 5.1, which has no ||
		// operator — the whole line would fail to parse and nothing
		// would run. `;` tolerates the bogus commands on both shells:
		// unknown poweroff/halt are non-terminating errors in PS and
		// the first working variant ends the session anyway.
		// sudo -n: a password prompt (devuan/sysvinit, non-NOPASSWD
		// sudoers) would block the session read forever — fail fast
		// and let the SIGTERM path below power the guest off. The
		// deadline bounds a wedged remote shell just the same.
		p := strings.Replace(r.priv(), "sudo ", "sudo -n ", 1)
		_, _, _ = sshExecDeadline(c, p+"poweroff; "+p+"halt; shutdown /s /t 0; true", 45*time.Second)
		c.Close()
	}
	// Kill only the pid this run spawned — a pidfile read now could
	// name a qemu a *different* run just launched (resume overlap).
	pid := r.qemuPID
	if pid <= 0 {
		pid = readPidFile(r.vmDir, r.vmName)
	}
	if pid > 0 && qemuProc(pid) {
		// give ACPI 30s, then TERM, then KILL
		for i := 0; i < 6 && pidAlive(pid); i++ {
			time.Sleep(5 * time.Second)
		}
		if pidAlive(pid) {
			syscall.Kill(pid, syscall.SIGTERM)
			for i := 0; i < 6 && pidAlive(pid); i++ {
				time.Sleep(5 * time.Second)
			}
		}
		if pidAlive(pid) {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// readPidFile parses <vmDir>/<vm>.pid; 0 on any miss.
func readPidFile(vmDir, vm string) int {
	b, err := os.ReadFile(filepath.Join(vmDir, vm+".pid"))
	if err != nil {
		return 0
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid); err != nil {
		return 0
	}
	return pid
}

// qemuProc reports whether pid still looks like a qemu process —
// /proc absent (tests, non-Linux) fails open so real kills proceed.
// The check must read /proc/pid/exe, not comm: QEMU renames itself
// to the -name argument (e.g. "kubuntu-22.04.5"), so comm never
// contains "qemu" and SIGTERM/SIGKILL were silently skipped.
func qemuProc(pid int) bool {
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return true
	}
	return strings.Contains(filepath.Base(exe), "qemu")
}

// seal snapshots the disk and writes the run manifest — the
// reproducibility record: profile, checks, artifacts, image names.
func (r *runCtx) seal() error {
	disk := confGet(r.confPath, "disk_img")
	if disk == "" {
		disk = confGet(r.confPath, "img")
	}
	snap := r.p.Finalize.Snapshot
	var snapErr, snapDone string
	if snap != "" && disk != "" {
		disk = resolveConfPath(r.confPath, disk)
		// Internal snapshots need a real qcow2 backing file — the
		// extension lies (cloudimg .img files ARE qcow2), so ask the
		// conf's declared format and fall back to the QFI magic.
		format := confGet(r.confPath, "disk_format")
		if format == "" {
			if f, err := os.Open(disk); err == nil {
				var hdr [4]byte
				if _, err := io.ReadFull(f, hdr[:]); err == nil &&
					hdr == [4]byte{'Q', 'F', 'I', 0xfb} {
					format = "qcow2"
				}
				f.Close()
			}
		}
		if format == "qcow2" {
			cmd := exec.Command("qemu-img", "snapshot", "-c", snap, disk)
			if out, err := cmd.CombinedOutput(); err != nil {
				snapErr = strings.TrimSpace(string(out))
			} else {
				snapDone = snap
			}
		} else {
			snapErr = fmt.Sprintf("disk format %q cannot hold internal snapshots", format)
		}
	}
	manifest := map[string]any{
		"runId": r.runID, "profile": r.p.Profile.Name,
		"os": r.p.System.OS, "release": r.p.System.Release,
		"provider": r.prov.id(), "vm": r.vmName, "vmDir": r.vmDir,
		"conf": r.confPath, "disk": disk, "snapshot": snapDone,
		"sshPort": r.sshPort, "finishedAt": time.Now().UTC().Format(time.RFC3339),
	}
	if snapErr != "" {
		manifest["snapshotError"] = snapErr
	}
	b, _ := json.MarshalIndent(manifest, "", "  ")
	return os.WriteFile(filepath.Join(r.artDir, "manifest.json"), b, 0o644)
}

func (r *runCtx) failRun(code string, err error) int {
	r.e.emit("run.failed", map[string]any{
		"error": err.Error(), "code": code})
	if r.opID != "" {
		opFail(r.vmDir, r.opID, code, err.Error())
	}
	return 1
}

// provisionWindows is the Windows guest path: the unattend file
// already created the admin user + OpenSSH with PowerShell as the
// default shell, so provisioning means winget packages, services via
// Set-Service and raw commands in the profile's own syntax. No sudo,
// no cloud-init — the concepts don't exist there.
func (r *runCtx) provisionWindows(ctx context.Context, c *ssh.Client) error {
	if pkgs := r.p.Provision.Packages; len(pkgs) > 0 {
		if _, rc, _ := sshExec(c, "where.exe winget"); rc != 0 {
			r.e.progress("provision", "winget not present — skipping packages")
		} else {
			for i, pkg := range pkgs {
				r.e.emit("step.progress", map[string]any{
					"step": "provision", "current": i + 1,
					"total": len(pkgs), "message": "installing " + pkg})
				cmd := "winget install --id " + pkg +
					" -e --silent --accept-package-agreements --accept-source-agreements --disable-interactivity"
				out, rc, err := sshExec(c, cmd)
				if err != nil || rc != 0 {
					return fmt.Errorf("install %s (rc=%d): %s", pkg, rc, tailLines(out, 5))
				}
			}
		}
	}
	for _, svc := range r.p.Provision.Services {
		cmd := "powershell -NoProfile -Command \"Set-Service -Name '" + svc +
			"' -StartupType Automatic; Start-Service '" + svc + "'\""
		out, _, _ := sshExec(c, cmd+" | Out-Null")
		r.e.progress("provision", svc+": "+tailLines(out, 1))
	}
	for _, f := range r.p.Provision.Files {
		src := f.Source
		if !filepath.IsAbs(src) {
			src = filepath.Join(r.profileDir, src)
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return fmt.Errorf("provision file %s: %w", src, err)
		}
		if err := sshWriteWin(c, f.Destination, b); err != nil {
			return fmt.Errorf("write %s: %w", f.Destination, err)
		}
		if f.Mode != "" || f.Owner != "" {
			r.e.progress("provision", f.Destination+": mode/owner ignored on Windows (NTFS ACLs)")
		}
	}
	for _, cmd := range r.p.Provision.Commands {
		if cmd.As != "" && cmd.As != "root" {
			r.e.progress("provision", cmd.Name+": 'as' ignored on Windows (session is already the install user)")
		}
		out, rc, err := sshExec(c, cmd.Run)
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "rc": rc, "output": tailLines(out, 10)})
		if err != nil || rc != 0 {
			return fmt.Errorf("command %s failed (rc=%d)", cmd.Name, rc)
		}
	}
	return nil
}

// guestIsWindows sniffs the guest shell: POSIX guests answer `uname`,
// Windows OpenSSH (PowerShell or cmd) fails it.
func guestIsWindows(c *ssh.Client) bool {
	_, rc, _ := sshExec(c, "uname -s")
	return rc != 0
}
