package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"golang.org/x/crypto/ssh"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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
		// artDir hardlinks of payload pieces (prepare() serves them
		// over the seed HTTP) pin the same inode — removing only the
		// vmDir name frees nothing. The server is already closed.
		_ = os.Remove(filepath.Join(r.artDir, f))
	}
	return confDrop(r.confPath, r.prov.dropConfKeys()...)
}

// sudoPollInterval paces the privilege-tool wait below; tests shrink
// it so the absent-sudo path doesn't take five minutes.
var (
	sudoPollInterval = 10 * time.Second
	cloudInitWaitMax = 10 * time.Minute
)

// dialSSH connects to the guest with the run's auth — the ephemeral
// run key by default, or the profile's own credentials when `auth` is
// set (reconfigure runs, AUT-MID-002).
func (r *runCtx) dialSSH() (*ssh.Client, error) {
	if len(r.auth) > 0 {
		return sshDialAuth(r.sshPort, r.prov.sshUser(r.p), r.auth...)
	}
	if r.kp == nil || r.kp.signer == nil {
		return nil, fmt.Errorf("no SSH credentials configured")
	}
	return sshDial(r.sshPort, r.prov.sshUser(r.p), r.kp.signer)
}

// provisionSkip is one provision item the guest dialect could not
// honour — exported to provision-results.json so "the machine is
// configured" stays measurable instead of anecdotal: a declared
// section that silently does nothing is evidence, not a log line.
type provisionSkip struct {
	Section string `json:"section"`           // packages|sysctl|files|commands|services|users
	Item    string `json:"item,omitempty"`    // package/command/file name when item-scoped
	Detail  string `json:"detail,omitempty"`  // the ignored facet (mode/owner/as/env)
	Reason  string `json:"reason"`            // why the dialect cannot apply it
	Items   int    `json:"items,omitempty"`   // count for whole-section skips
	Dialect string `json:"dialect,omitempty"` // posix|windows|routeros
}

// recordSkip reports an ignored provision item: a `provision.skip`
// event for the stream plus a row in provision-results.json.
func (r *runCtx) recordSkip(skip provisionSkip) {
	r.e.emit("provision.skip", map[string]any{
		"section": skip.Section, "item": skip.Item,
		"detail": skip.Detail, "reason": skip.Reason,
		"items": skip.Items, "dialect": skip.Dialect})
	r.skipsMu.Lock()
	r.provSkips = append(r.provSkips, skip)
	r.skipsMu.Unlock()
}

// writeProvisionSkips exports the collected skips — run once after
// the provision step regardless of outcome (a failed provision still
// leaves its skips on record).
func (r *runCtx) writeProvisionSkips() {
	r.skipsMu.Lock()
	skips := append([]provisionSkip{}, r.provSkips...)
	r.skipsMu.Unlock()
	b, err := json.MarshalIndent(map[string]any{"skips": skips}, "", "  ")
	if err == nil {
		_ = os.WriteFile(filepath.Join(r.artDir, "provision-results.json"), b, 0o644)
	}
}

// provision applies packages/services/files/commands over SSH. The
// package manager is detected on the guest — a guest without one
// gets a warning, not a failure (CirrOS has no apt).
func (r *runCtx) provision(ctx context.Context) error {
	c, err := r.dialSSH()
	if err != nil {
		return err
	}
	defer c.Close()
	switch r.guestDialect(c) {
	case "routeros":
		return r.provisionRouterOS(ctx, c)
	case "windows":
		return r.provisionWindows(ctx, c)
	}
	priv := r.priv(c)
	r.waitCloudInit(c, priv)
	r.provisionIdentity(c, priv)
	if err := r.provisionPackages(c, priv); err != nil {
		return err
	}
	r.installGuestAgent(c, priv)
	r.provisionServices(c, priv)
	if err := r.provisionUsers(c, priv); err != nil {
		return err
	}
	if err := r.provisionSysctl(c, priv); err != nil {
		return err
	}
	if err := r.provisionFiles(c, priv); err != nil {
		return err
	}
	r.provisionDesktop(c, priv)
	// After provisionDesktop, not before: on a bare guest its
	// graphical-stack probe finds no xsessions until the DM/session
	// install lands — running earlier skipped spice-vdagent on the
	// exact guests that needed it (proven on the Alpine install).
	r.installDesktopAgent(c, priv)
	return r.provisionCommands(ctx, c, priv)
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
		// Wait for whichever escalation the guest offers — a
		// doas-only guest (Alpine stock) otherwise burns the whole
		// poll window probing a binary it will never have.
		// Root login IS the privilege — NetBSD-style sshUser=root
		// guests burn the whole five-minute window probing for
		// escalation tools they will never install.
		if _, rc, _ := sshExec(c, "[ \"$(id -u)\" = 0 ] || command -v sudo >/dev/null || command -v doas >/dev/null"); rc == 0 {
			break
		}
		if i == 29 {
			r.e.progress("provision", "sudo/doas still absent after cloud-init — installs may fail")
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
	pm := r.pkgMgr(c)
	if pm == "" {
		r.e.progress("provision", "no supported package manager — skipping packages")
		r.recordSkip(provisionSkip{Section: "packages", Items: len(pkgs),
			Dialect: "posix", Reason: "no supported package manager detected on guest"})
		return nil
	}
	r.e.progress("provision", "package manager: "+pm)
	for i, pkg := range pkgs {
		real := pkgTranslate(pm, pkg)
		if len(real) == 0 {
			r.e.progress("provision", pkg+" already in base on "+pm+" — nothing to install")
			continue
		}
		if len(real) != 1 || real[0] != pkg {
			r.e.progress("provision", pkg+" → "+strings.Join(real, ", ")+" ("+pm+")")
		}
		for _, name := range real {
			r.e.emit("step.progress", map[string]any{
				"step": "provision", "current": i + 1,
				"total": len(pkgs), "message": "installing " + name})
			cmd, aerr := pkgInstallCmd(pm, name, priv)
			if aerr != nil {
				return aerr
			}
			out, rc, err := sshExec(c, cmd)
			if err != nil || rc != 0 {
				return fmt.Errorf("install %s (rc=%d): %s", name, rc, tailLines(out, 5))
			}
		}
	}
	return nil
}

// provisionIdentity enforces the profile's hostname and timezone
// inside the guest — they're install-time inputs on every provider,
// but a reconfigure/resume should be able to CHANGE them, which only
// works if provisioning applies them post-install too. Each setting
// dispatches across init/OS tooling: hostnamectl→scutil→uci→rc.conf,
// timedatectl→systemsetup→setup-timezone→zoneinfo symlink.
func (r *runCtx) provisionIdentity(c *ssh.Client, priv string) {
	if h := r.p.Identity.Hostname; h != "" {
		cmd := "{ command -v hostnamectl >/dev/null && hostnamectl set-hostname " + shellQ(h) + "; }" +
			" || { command -v scutil >/dev/null && scutil --set HostName " + shellQ(h) +
			" && scutil --set LocalHostName " + shellQ(h) + " && scutil --set ComputerName " + shellQ(h) + "; }" +
			" || { command -v uci >/dev/null && uci set system.@system[0].hostname=" + shellQ(h) +
			" && uci commit system && /etc/init.d/system reload >/dev/null 2>&1; }" +
			" || { hostname " + shellQ(h) + " && { [ -f /etc/myname ] && echo " + shellQ(h) + " > /etc/myname" +
			" || { [ -f /etc/rc.conf ] && { grep -q '^hostname=' /etc/rc.conf && sed -i.bak 's/^hostname=.*/hostname=" + shellQ(h) + "/' /etc/rc.conf" +
			" || echo hostname=" + shellQ(h) + " >> /etc/rc.conf; }; }" +
			" || echo " + shellQ(h) + " > /etc/hostname; }; }"
		out, rc, _ := sshExec(c, priv+"sh -c "+shellQ(cmd)+" 2>&1")
		if rc == 0 {
			r.e.progress("provision", "hostname: "+h)
		} else {
			r.e.progress("provision", "hostname "+h+" not applied: "+tailLines(out, 1))
		}
	}
	if tz := r.p.Locale.Timezone; tz != "" {
		cmd := "{ command -v timedatectl >/dev/null && timedatectl set-timezone " + shellQ(tz) + "; }" +
			" || { command -v systemsetup >/dev/null && systemsetup -settimezone " + shellQ(tz) + "; }" +
			" || { command -v setup-timezone >/dev/null && setup-timezone -z " + shellQ(tz) + "; }" +
			" || { [ -f " + shellQ("/usr/share/zoneinfo/"+tz) + " ] && ln -sf " + shellQ("/usr/share/zoneinfo/"+tz) +
			" /etc/localtime && { [ -f /etc/timezone ] && echo " + shellQ(tz) + " > /etc/timezone; true; }; }" +
			" || { command -v uci >/dev/null && uci set system.@system[0].timezone=" + shellQ(tz) + " && uci commit; }"
		out, rc, _ := sshExec(c, priv+"sh -c "+shellQ(cmd)+" 2>&1")
		if rc == 0 {
			r.e.progress("provision", "timezone: "+tz)
		} else {
			r.e.progress("provision", "timezone "+tz+" not applied: "+tailLines(out, 1))
		}
	}
}

// provisionServices enables the profile's services under whatever
// init the guest actually runs — systemd, openrc, runit, BSD rc.d,
// rcctl, procd or a bare sysv service(8).
func (r *runCtx) provisionServices(c *ssh.Client, priv string) {
	if len(r.p.Provision.Services) == 0 {
		return
	}
	mgr := r.svcMgr(c)
	if mgr == "" {
		r.e.progress("provision", "no service manager detected — skipping services")
		return
	}
	pm := r.pkgMgr(c)
	for _, declared := range r.p.Provision.Services {
		svc := svcTranslate(pm, declared)
		if svc != declared {
			r.e.progress("provision", declared+" → "+svc+" ("+pm+")")
		}
		out, _, _ := sshExec(c, svcEnableCmd(mgr, svc, priv)+" 2>&1 || true")
		r.e.progress("provision", svc+" ("+mgr+"): "+tailLines(out, 1))
	}
}

// fileSrcHash resolves a provision.files source exactly like the
// transfer loops do and fingerprints "size:sha256" — "" when the
// source can't be read.
func (r *runCtx) fileSrcHash(src string) string {
	if !filepath.IsAbs(src) {
		src = filepath.Join(r.profileDir, src)
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%x", len(b), sha256.Sum256(b))
}

// snapshotProvisionSources fingerprints every declared file source
// at run start (AUT-FILE-004) so provisionFiles/provisionWindows can
// flag a source that changed while the installer ran.
func (r *runCtx) snapshotProvisionSources() {
	r.srcHash = map[string]string{}
	for _, f := range r.p.Provision.Files {
		if h := r.fileSrcHash(f.Source); h != "" {
			r.srcHash[f.Destination] = h
		}
	}
}

// warnSourceChanged emits SOURCE_CHANGED when the bytes about to be
// uploaded no longer match the run-start fingerprint.
func (r *runCtx) warnSourceChanged(dest string, b []byte) {
	want, ok := r.srcHash[dest]
	if !ok {
		return
	}
	cur := fmt.Sprintf("%d:%x", len(b), sha256.Sum256(b))
	if want != cur {
		r.e.emit("warning", map[string]any{
			"code": "SOURCE_CHANGED",
			"message": fmt.Sprintf(
				"provision file %s changed since the run started — "+
					"uploading current content", dest)})
	}
}

// provisionFiles uploads the profile's files — relative sources
// resolve against the profile directory. Each transfer emits
// provision.file.started/completed|failed (AUT-FILE-005).
func (r *runCtx) provisionFiles(c *ssh.Client, priv string) error {
	for i, f := range r.p.Provision.Files {
		src := f.Source
		if !filepath.IsAbs(src) {
			src = filepath.Join(r.profileDir, src)
		}
		r.e.emit("provision.file", map[string]any{
			"destination": f.Destination, "index": i + 1,
			"total": len(r.p.Provision.Files), "status": "started"})
		b, err := os.ReadFile(src)
		if err != nil {
			r.e.emit("provision.file", map[string]any{
				"destination": f.Destination, "status": "failed",
				"error": "read source: " + err.Error()})
			return fmt.Errorf("provision file %s: %w", src, err)
		}
		r.warnSourceChanged(f.Destination, b)
		mode := f.Mode
		if mode == "" {
			mode = "0644"
		}
		if err := sshWrite(c, f.Destination, mode, b); err != nil {
			r.e.emit("provision.file", map[string]any{
				"destination": f.Destination, "status": "failed",
				"error": err.Error()})
			return fmt.Errorf("write %s: %w", f.Destination, err)
		}
		if f.Owner != "" {
			_, _, _ = sshExec(c, priv+"chown "+shellQ(f.Owner)+" "+shellQ(f.Destination))
		}
		r.e.emit("provision.file", map[string]any{
			"destination": f.Destination, "status": "completed",
			"bytes": len(b), "sha256": fmt.Sprintf("%x", sha256.Sum256(b)),
			"mode": mode, "owner": f.Owner})
	}
	return nil
}

// provisionCommands runs the profile's commands, honouring `as:` —
// each failure aborts the run after emitting its event. AUT-CMD-004:
// provCmdApplicable gates a provision command to its declared guest
// families — a mismatched guest emits notApplicable and the command
// is skipped, so POSIX payloads can never reach a Windows/RouterOS
// shell by classification accident. Same vocabulary as verify.
func (r *runCtx) provCmdApplicable(cmd ProvCommand, i int) bool {
	if len(cmd.Platforms) == 0 {
		return true
	}
	plat := guestPlatform(r.p.System.OS)
	if slices.Contains(cmd.Platforms, plat) {
		return true
	}
	r.e.emit("provision.command", map[string]any{
		"name": cmd.Name, "status": "notApplicable",
		"index": i + 1, "total": len(r.p.Provision.Commands),
		"platform": plat, "platforms": cmd.Platforms})
	return false
}

// commands emit the same lifecycle shape as provision.file — a
// started record before exec, then completed|failed carrying
// rc/output/durationMs. Consumers keyed by `name` fold the pair into
// one row; the legacy single-shot record (rc, no status) still parses.
func (r *runCtx) provisionCommands(ctx context.Context, c *ssh.Client, priv string) error {
	envPrefix := r.provisionEnvPrefix()
	for i, cmd := range r.p.Provision.Commands {
		if !r.provCmdApplicable(cmd, i) {
			continue
		}
		run := envPrefix + cmd.Run
		effAs := "user"
		if cmd.As == "root" {
			effAs = "root"
			// Elevation goes through the probed prefix (sudo|doas) —
			// as:root that skips it would silently run unprivileged
			// while the event claims root.
			run = priv + "sh -c " + shellQ(envPrefix+cmd.Run)
		} else if cmd.As != "" {
			effAs = cmd.As
			// The export must live inside the target user's sh -c —
			// `sudo -u`/`doas -u` starts a fresh shell that would
			// otherwise never see the variables. A root login has no
			// escalation binary — su - covers it.
			if priv != "" {
				run = priv + "-u " + shellQ(cmd.As) + " sh -c " + shellQ(envPrefix+cmd.Run)
			} else {
				run = "su - " + shellQ(cmd.As) + " -c " + shellQ(envPrefix+cmd.Run)
			}
		}
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "as": effAs, "status": "started",
			"index": i + 1, "total": len(r.p.Provision.Commands)})
		t0 := time.Now()
		out, rc, err := sshExec(c, run)
		st := "completed"
		if err != nil || rc != 0 {
			st = "failed"
		}
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "rc": rc, "as": effAs, "status": st,
			"index": i + 1, "total": len(r.p.Provision.Commands),
			"durationMs": time.Since(t0).Milliseconds(),
			"output":     r.redact(tailLines(out, 10)),
			"truncated":  len(out) > len(tailLines(out, 10))})
		if st == "failed" {
			return fmt.Errorf("command %s failed (rc=%d)", cmd.Name, rc)
		}
		if cmd.Reboot {
			r.e.emit("provision.command", map[string]any{
				"name": cmd.Name, "as": effAs, "status": "rebooting",
				"index": i + 1, "total": len(r.p.Provision.Commands)})
			c, err = r.rebootRedial(ctx, c)
			if err != nil {
				return fmt.Errorf("command %s: %w", cmd.Name, err)
			}
			defer c.Close()
		}
	}
	return nil
}

// provisionUsers creates the profile's extra accounts — `id` probe
// keeps reruns idempotent; sudoers.d entries and authorized_keys are
// (re)applied either way so a resumed run still converges.
func (r *runCtx) provisionUsers(c *ssh.Client, priv string) error {
	for i, u := range r.p.Provision.Users {
		r.e.emit("provision.user", map[string]any{
			"name": u.Name, "status": "started",
			"index": i + 1, "total": len(r.p.Provision.Users)})
		out, rc, err := sshExec(c, priv+"sh -c "+shellQ(userProvisionCmd(u)))
		st := "completed"
		if err != nil || rc != 0 {
			st = "failed"
		}
		r.e.emit("provision.user", map[string]any{
			"name": u.Name, "rc": rc, "status": st,
			"index": i + 1, "total": len(r.p.Provision.Users),
			"output": r.redact(tailLines(out, 10))})
		if st == "failed" {
			return fmt.Errorf("user %s failed (rc=%d)", u.Name, rc)
		}
	}
	return nil
}

// provisionSysctl writes the declared kernel parameters where the
// guest actually reads them: /etc/sysctl.d on Linux, appended
// (idempotently, under a marker block) to /etc/sysctl.conf on
// FreeBSD/NetBSD/OpenBSD/macOS. Sorted for deterministic artifacts; a
// guest without sysctl is a no-op.
func (r *runCtx) provisionSysctl(c *ssh.Client, priv string) error {
	if len(r.p.Provision.Sysctl) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(r.p.Provision.Sysctl))
	var b strings.Builder
	// sysctl.d exists on systemd/sysvinit Linux; BSDs and macOS read a
	// flat /etc/sysctl.conf where name=value lines merge at boot. The
	// marker block keeps re-runs idempotent — grep + sed replace.
	b.WriteString("if [ -d /etc/sysctl.d ]; then ")
	b.WriteString("cat > /etc/sysctl.d/99-quickprovision.conf <<'QP-EOF'\n")
	for _, k := range keys {
		b.WriteString(k + " = " + r.p.Provision.Sysctl[k] + "\n")
	}
	b.WriteString("QP-EOF\n")
	b.WriteString("sysctl --system >/dev/null 2>&1 || sysctl -p /etc/sysctl.d/99-quickprovision.conf;")
	b.WriteString(" elif command -v sysctl >/dev/null; then ")
	b.WriteString("sed -i.bak '/# BEGIN quickprovision/,/# END quickprovision/d' /etc/sysctl.conf 2>/dev/null;")
	b.WriteString(" cat >> /etc/sysctl.conf <<'QP-EOF'\n# BEGIN quickprovision\n")
	for _, k := range keys {
		// BSD sysctl.conf uses name=value without spaces.
		b.WriteString(k + "=" + r.p.Provision.Sysctl[k] + "\n")
	}
	b.WriteString("# END quickprovision\nQP-EOF\n")
	b.WriteString("while IFS='=' read -r k v; do [ -n \"$k\" ] && sysctl -w \"$k=$v\" >/dev/null 2>&1; done <<'QP-EOF'\n")
	for _, k := range keys {
		b.WriteString(k + "=" + r.p.Provision.Sysctl[k] + "\n")
	}
	b.WriteString("QP-EOF\nfi")
	r.e.emit("provision.sysctl", map[string]any{
		"count": len(keys), "status": "started"})
	out, rc, err := sshExec(c, priv+"sh -c "+shellQ(b.String()))
	st := "completed"
	if err != nil || rc != 0 {
		st = "failed"
	}
	r.e.emit("provision.sysctl", map[string]any{
		"count": len(keys), "rc": rc, "status": st,
		"output": r.redact(tailLines(out, 10))})
	if st == "failed" {
		return fmt.Errorf("sysctl failed (rc=%d)", rc)
	}
	return nil
}

// provisionEnvPrefix builds `export NAME='v'; …` for the host env vars
// the profile declares in provision.env — secrets travel inside the
// SSH channel payload, never on a command line visible to `ps`, and an
// unset/empty host var is silently skipped so runs degrade gracefully.
func (r *runCtx) provisionEnvPrefix() string {
	var b strings.Builder
	for _, name := range r.p.Provision.Env {
		if v, ok := os.LookupEnv(name); ok && v != "" {
			b.WriteString("export ")
			b.WriteString(name)
			b.WriteByte('=')
			b.WriteString(shellQ(v))
			b.WriteString("; ")
		}
	}
	return b.String()
}

// scrubGuest wipes guest-unique state after verify and before shutdown
// (finalize.scrub) — the virt-sysprep pass a sealed/golden image needs
// so clones don't share machine-id and SSH host keys. Every item is
// best-effort: partial failures are reported per item, never fatal.
func (r *runCtx) scrubGuest(ctx context.Context) error {
	c, err := r.dialSSH()
	if err != nil {
		return err
	}
	defer c.Close()
	priv := r.priv(c)
	items := []struct{ name, script string }{
		// An EMPTY /etc/machine-id is regenerated by systemd at boot;
		// dbus keeps a real-file copy that must go too.
		{"machine-id", "truncate -s0 /etc/machine-id 2>/dev/null || : > /etc/machine-id 2>/dev/null; if [ ! -L /var/lib/dbus/machine-id ]; then rm -f /var/lib/dbus/machine-id 2>/dev/null; fi; true"},
		// Host keys are removed ONLY once a first-boot regen path is
		// in place — a guest that cannot rebuild them loses SSH for
		// good. systemd gets a oneshot unit; OpenRC gets local.d;
		// anything else keeps its keys and says so.
		{"ssh-host-keys", "if command -v systemctl >/dev/null 2>&1; then printf '[Unit]\\nDescription=Regenerate SSH host keys\\nBefore=ssh.service sshd.service\\n[Service]\\nType=oneshot\\nExecStart=/usr/bin/ssh-keygen -A\\n[Install]\\nWantedBy=multi-user.target\\n' > /etc/systemd/system/ssh-keygen-regen.service && systemctl enable ssh-keygen-regen.service >/dev/null 2>&1 && rm -f /etc/ssh/ssh_host_*; elif command -v rc-update >/dev/null 2>&1; then mkdir -p /etc/local.d && printf '#!/bin/sh\\nssh-keygen -A\\n' > /etc/local.d/ssh-keygen-regen.start && chmod +x /etc/local.d/ssh-keygen-regen.start && rc-update add local default >/dev/null 2>&1 && rm -f /etc/ssh/ssh_host_*; elif [ -x /etc/rc.d/sshd ] || [ -x /usr/libexec/sshd-keygen-wrapper ]; then rm -f /etc/ssh/ssh_host_*; else echo 'no regen path — host keys kept'; fi"},
		{"package-cache", "command -v apt-get >/dev/null && apt-get clean; command -v dnf >/dev/null && dnf clean all >/dev/null 2>&1; command -v apk >/dev/null && rm -rf /var/cache/apk/*; command -v pacman >/dev/null && pacman -Scc --noconfirm >/dev/null 2>&1; command -v xbps-remove >/dev/null && xbps-remove -yoO >/dev/null 2>&1; command -v pkg >/dev/null && pkg clean -ay >/dev/null 2>&1; rm -rf /var/opkg-lists/* /tmp/opkg-lists/* 2>/dev/null; true"},
		{"logs", "command -v journalctl >/dev/null && journalctl --rotate --vacuum-time=1s >/dev/null 2>&1; find /var/log -type f \\( -name '*.gz' -o -name '*.[0-9]' \\) -delete 2>/dev/null; true"},
		{"tmp", "find /tmp /var/tmp -mindepth 1 -delete 2>/dev/null; true"},
		{"history", "rm -f /root/.bash_history /root/.zsh_history /home/*/.bash_history /home/*/.zsh_history 2>/dev/null; true"},
		{"udev-net-rules", "rm -f /etc/udev/rules.d/70-persistent-net.rules /etc/udev/rules.d/75-persistent-net-generator.rules 2>/dev/null; true"},
		// cloud-init does its own scrub when present — machine-id
		// included — so this doubles the items above on purpose.
		{"cloud-init-clean", "command -v cloud-init >/dev/null 2>&1 && cloud-init clean --logs --machine-id >/dev/null 2>&1; true"},
	}
	var partial []string
	for _, it := range items {
		out, rc, _ := sshExecDeadline(c, priv+"sh -c "+shellQ(it.script), 60*time.Second)
		st := "done"
		if rc != 0 {
			st = "partial"
			partial = append(partial, it.name)
		}
		r.e.emit("provision.scrub", map[string]any{
			"item": it.name, "status": st,
			"output": r.redact(tailLines(out, 4)),
		})
	}
	if len(partial) > 0 {
		r.e.progress("scrub", "partial items: "+strings.Join(partial, ","))
	}
	return nil
}

// rebootRedial reboots the guest and re-establishes the SSH session —
// a provision command marked `reboot = true` (kernel/init changes)
// kills this session by design. The uptime probe guards against
// re-dialing the still-alive pre-reboot system on slow guests.
func (r *runCtx) rebootRedial(ctx context.Context, c *ssh.Client) (*ssh.Client, error) {
	// The session normally dies mid-command — the error is expected.
	_, _, _ = sshExecDeadline(c,
		"sudo -n reboot 2>/dev/null || sudo reboot 2>/dev/null || reboot",
		10*time.Second)
	_ = c.Close()
	// Let the guest actually go down before re-dialing.
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(8 * time.Second):
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		nc, err := r.dialSSH()
		if err == nil {
			out, rc, _ := sshExec(nc, "cut -d. -f1 /proc/uptime")
			if rc == 0 {
				if up, perr := strconv.Atoi(strings.TrimSpace(out)); perr == nil && up < 180 {
					return nc, nil
				}
			}
			_ = nc.Close()
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("guest did not return from reboot within 3m")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// verifyRuns is the structured outcome of one check — also the row
// written to verify-results.json, the exported evidence artifact.
type verifyRuns struct {
	Name      string `json:"name"`
	Status    string `json:"status"` // passed|failed|timedOut|blocked
	Severity  string `json:"severity"`
	RC        int    `json:"rc"`
	TimedOut  bool   `json:"timedOut,omitempty"`
	BlockedBy string `json:"blockedBy,omitempty"`
	Attempts  int    `json:"attempts"`
	Duration  int64  `json:"durationMs"`
	Matched   bool   `json:"matched"`
	Expected  string `json:"expected,omitempty"`
	Output    string `json:"output,omitempty"`
	// Repaired marks a check that failed, ran its `repair` command
	// and passed on re-check — evidence the fix actually worked.
	Repaired bool `json:"repaired,omitempty"`
	// RepairPending means a declared repair exists but its level
	// wasn't approved for auto-run (safe-confirm/privileged-confirm)
	// or is manual-only — the action is reported, not executed.
	RepairPending bool   `json:"repairPending,omitempty"`
	RepairLevel   string `json:"repairLevel,omitempty"`
	// RebootRequired marks a run repair whose re-check still fails
	// and which declared requires-reboot — the fix likely needs a
	// fresh boot before it can prove out.
	RebootRequired bool `json:"rebootRequired,omitempty"`
	// PostRepairOf names the check whose repair triggered this
	// re-verification — the row is a fresh verdict replacing a stale
	// failure, not the check's own first run.
	PostRepairOf string `json:"postRepairOf,omitempty"`
	// Phase is the verify pass the row belongs to — "install" or
	// "post-reboot" — so merged evidence stays attributable when a
	// profile declares persistence checks.
	Phase string `json:"phase,omitempty"`
	// Capability groups the check in the readiness rollup/UI.
	Capability string `json:"capability,omitempty"`
}

// verify runs the profile's checks with a bounded-parallel scheduler
// (max 4 in flight over the multiplexed SSH connection). Dependencies
// must name earlier checks, so readiness resolves without a sort: a
// check whose needs didn't pass is "blocked", not failed — the run
// reports one root cause instead of ten phantom errors. Only
// failed/timed-out "required" checks fail the run; results are
// exported to verify-results.json as evidence.
func (r *runCtx) verify(ctx context.Context) error {
	return r.verifyPhase(ctx, "")
}

// verifyPostReboot runs only the checks declared phase="post-reboot"
// — the persistence pass after guest-reboot → ssh-return. The
// install pass's final statuses pre-seed the dependency map so a
// post-reboot check can needs-reference an install-phase check.
func (r *runCtx) verifyPostReboot(ctx context.Context) error {
	return r.verifyPhase(ctx, "post-reboot")
}

// verifyPhaseLabel normalises the phase vocabulary — "" and "install"
// are the same pass.
func verifyPhaseLabel(p string) string {
	if p == "install" {
		return ""
	}
	return p
}

func (r *runCtx) verifyPhase(ctx context.Context, phase string) error {
	// In-phase set: the ready loop still iterates r.p.Verify (indices
	// feed runVerifyCheck) but only counts/runs checks of this phase.
	inPhase := map[string]bool{}
	phaseTotal := 0
	for _, chk := range r.p.Verify {
		if verifyPhaseLabel(chk.Phase) == phase {
			inPhase[chk.Name] = true
			phaseTotal++
		}
	}
	if phaseTotal == 0 {
		r.e.progress("verify", "no checks declared for phase "+phase)
		return nil
	}
	c, err := r.dialSSH()
	if err != nil {
		return err
	}
	defer c.Close()
	var (
		status  = map[string]string{}
		results []verifyRuns
	)
	if phase == "post-reboot" && r.lastVerifyStatus != nil {
		// Pre-seed: install-phase checks are already terminal —
		// dependents of them resolve immediately instead of
		// deadlocking on a status that will never be re-emitted.
		for k, v := range r.lastVerifyStatus {
			status[k] = v
		}
	}
	vs := &verifyShared{status: status, results: &results,
		index: map[string]int{}, claimed: map[string]bool{}}
	for i, chk := range r.p.Verify {
		vs.index[chk.Name] = i
	}
	r.vs = vs
	defer func() { r.vs = nil }()
	remaining := phaseTotal
	for remaining > 0 {
		// Ready = all needs have a terminal status. Blocked checks
		// are only FINALISED when nothing else can run — a repair's
		// post_repair_checks can flip a failed dep back to passed
		// and un-block them; finalising eagerly would strand the
		// cascade even though the root cause got fixed.
		var batch []int
		var pendingBlocked []int
		for i, chk := range r.p.Verify {
			if !inPhase[chk.Name] {
				continue
			}
			if _, done := status[chk.Name]; done {
				continue
			}
			ready, blockedBy := true, ""
			for _, dep := range chk.Needs {
				st, done := status[dep]
				if !done {
					ready = false
					break
				}
				if st != "passed" {
					blockedBy = dep
				}
			}
			if !ready {
				continue
			}
			sev := chk.Severity
			if sev == "" {
				sev = "required"
			}
			// Platform gate — a check restricted to another guest
			// family resolves to notApplicable without executing.
			if len(chk.Platforms) > 0 &&
				!slices.Contains(chk.Platforms, guestPlatform(r.p.System.OS)) {
				status[chk.Name] = "notApplicable"
				results = append(results, verifyRuns{
					Name: chk.Name, Status: "notApplicable",
					Severity: sev, RC: -1, Phase: phaseLabel(phase),
					Output: "platform " + guestPlatform(r.p.System.OS) +
						" not in " + strings.Join(chk.Platforms, ",")})
				r.e.emit("verify.result", map[string]any{
					"name": chk.Name, "status": "notApplicable",
					"pass": true, "type": chk.Type, "severity": sev,
					"platform":  guestPlatform(r.p.System.OS),
					"platforms": chk.Platforms,
					"index":     i + 1, "total": len(r.p.Verify)})
				remaining--
				continue
			}
			// Manual checks are human review points — never executed,
			// never counted as failure; the event carries the
			// instructions so the UI can surface them.
			if chk.Type == "manual" {
				status[chk.Name] = "needsManualReview"
				results = append(results, verifyRuns{
					Name: chk.Name, Status: "needsManualReview",
					Severity: sev, RC: -1, Phase: phaseLabel(phase),
					Output: r.redact(chk.Run)})
				r.e.emit("verify.result", map[string]any{
					"name": chk.Name, "status": "needsManualReview",
					"pass": false, "type": "manual", "severity": sev,
					"instructions": r.redact(chk.Run),
					"output":       r.redact(chk.Run),
					"index":        i + 1, "total": len(r.p.Verify)})
				remaining--
				continue
			}
			if blockedBy != "" {
				pendingBlocked = append(pendingBlocked, i)
				continue
			}
			batch = append(batch, i)
		}
		if len(batch) == 0 {
			if len(pendingBlocked) == 0 {
				break // unreachable — validation forbids cycles
			}
			for _, i := range pendingBlocked {
				chk := r.p.Verify[i]
				blockedBy := ""
				for _, dep := range chk.Needs {
					if status[dep] != "passed" {
						blockedBy = dep
						break
					}
				}
				if blockedBy == "" {
					continue // dep re-passed via a post-repair re-check
				}
				sev := chk.Severity
				if sev == "" {
					sev = "required"
				}
				status[chk.Name] = "blocked"
				res := verifyRuns{
					Name: chk.Name, Status: "blocked", Severity: sev,
					BlockedBy: blockedBy, Attempts: 0, RC: -1, Matched: false,
					Phase: phaseLabel(phase),
				}
				results = append(results, res)
				r.e.emit("verify.result", map[string]any{
					"name": chk.Name, "status": "blocked", "pass": false,
					"severity": sev, "blockedBy": blockedBy,
					"index": i + 1, "total": phaseTotal})
				// Blocked never joins the failure list — the
				// dependency's own verdict already decides the run;
				// reporting the dep cascade as failures would hide
				// the root cause again.
				remaining--
			}
			continue
		}
		if len(batch) > 4 {
			batch = batch[:4]
		}
		var wg sync.WaitGroup
		for _, i := range batch {
			i := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				res := r.runVerifyCheck(c, i)
				vs.mu.Lock()
				status[res.Name] = res.Status
				results = append(results, res)
				vs.mu.Unlock()
			}()
		}
		wg.Wait()
		remaining -= len(batch)
	}
	// Accumulate across phases — the post-reboot pass appends to the
	// install pass's rows so verify-results.json always carries the
	// complete evidence set, phase-tagged per row.
	r.verifyAll = append(r.verifyAll, results...)
	r.lastVerifyStatus = maps.Clone(status)
	r.exportVerifyEvidence(phase)
	// failed/warned derive from the FINAL status map — a post-repair
	// re-verification can flip an earlier failure to passed, and the
	// summary must reflect the verdict that stands, not the first.
	// In-phase only: the post-reboot pass's status map is pre-seeded
	// with install results, which must not re-fail this pass.
	var failed, warned []string
	for _, chk := range r.p.Verify {
		if !inPhase[chk.Name] {
			continue
		}
		st := status[chk.Name]
		if st != "failed" && st != "timedOut" {
			continue
		}
		sev := chk.Severity
		if sev == "" {
			sev = "required"
		}
		if sev == "required" {
			failed = append(failed, chk.Name)
		} else {
			warned = append(warned, chk.Name)
		}
	}
	counts := map[string]int{}
	for name, s := range status {
		if inPhase[name] {
			counts[s]++
		}
	}
	r.e.emit("verify.summary", map[string]any{
		"phase": phaseLabel(phase), "total": phaseTotal, "counts": counts,
		"failed": failed, "warned": warned})
	if len(failed) > 0 {
		return fmt.Errorf("checks failed: %s", strings.Join(failed, ", "))
	}
	return nil
}

// phaseLabel is the human-facing phase name for rows/events —
// "install" reads better than an empty string in evidence files.
func phaseLabel(phase string) string {
	if phase == "" {
		return "install"
	}
	return phase
}

// exportVerifyEvidence writes the verify artifact set after each
// pass: verify-results.json (merged rows, phase-tagged),
// verify-graph.dot (needs-graph for Graphviz/GUIs), verify-drift.json
// (diff vs the previous run of this VM) and verify-report.json (the
// versioned envelope consumers should parse — results+drift).
//
// Row order contract (VER-001): verifyAll accumulates rows in
// completion order, which is nondeterministic under the bounded-
// parallel scheduler. The EXPORTED artifacts always carry rows
// sorted by sortVerifyRows — phase (install, then post-reboot), then
// profile declaration order — so evidence diffs and consumers never
// depend on scheduling. Rows sharing a check name (initial run plus
// post-repair re-verifications) keep chronological order.
func (r *runCtx) exportVerifyEvidence(phase string) {
	if len(r.verifyAll) == 0 {
		return
	}
	rows := sortVerifyRows(r.verifyAll, r.p.Verify)
	art := r.artDir
	if b, err := json.MarshalIndent(rows, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(art, "verify-results.json"), b, 0o644)
	}
	writeVerifyGraph(filepath.Join(art, "verify-graph.dot"),
		r.p.Verify, rows)
	drift := computeVerifyDrift(r, rows)
	if b, err := json.MarshalIndent(drift, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(art, "verify-drift.json"), b, 0o644)
	}
	report := map[string]any{
		"version":     1,
		"runId":       r.runID,
		"vm":          r.vmName,
		"generatedAt": time.Now().UTC().Format(time.RFC3339),
		"phase":       phaseLabel(phase),
		"results":     rows,
		"drift":       drift,
	}
	if b, err := json.MarshalIndent(report, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(art, "verify-report.json"), b, 0o644)
	}
	if drift != nil {
		r.e.emit("verify.drift", drift)
	}
}

// verifyStatusFinal folds verifyRuns rows to name→last-status —
// post-repair re-verification appends a fresh row for the same name
// and the LAST row is the standing verdict.
func verifyStatusFinal(rows []verifyRuns) map[string]string {
	out := map[string]string{}
	for _, row := range rows {
		out[row.Name] = row.Status
	}
	return out
}

// sortVerifyRows returns a deterministically ordered copy of rows for
// evidence export (VER-001). Sort key: phase rank (install "" first,
// then declared phases alphabetically), then the check's index in the
// profile's Verify declaration, then name — names absent from the
// profile sort last, alphabetically. The sort is STABLE, so rows that
// share a check name (initial run, post-repair re-verification)
// remain in append/chronological order and verifyStatusFinal's
// last-row-wins semantics are preserved.
func sortVerifyRows(rows []verifyRuns, checks []VerifyCheck) []verifyRuns {
	decl := map[string]int{}
	for i, chk := range checks {
		if _, ok := decl[chk.Name]; !ok {
			decl[chk.Name] = i
		}
	}
	phaseRank := func(p string) int {
		switch verifyPhaseLabel(p) {
		case "":
			return 0
		case "post-reboot":
			return 1
		default:
			return 2
		}
	}
	out := slices.Clone(rows)
	slices.SortStableFunc(out, func(a, b verifyRuns) int {
		if c := cmp.Compare(phaseRank(a.Phase), phaseRank(b.Phase)); c != 0 {
			return c
		}
		ia, oka := decl[a.Name]
		ib, okb := decl[b.Name]
		if oka != okb {
			if oka {
				return -1
			}
			return 1
		}
		if oka && ia != ib {
			return cmp.Compare(ia, ib)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// verifyRowByName returns the standing (last, chronologically) row
// for a check — the lookup consumers should use instead of indexing
// into the exported array positionally.
func verifyRowByName(rows []verifyRuns, name string) (verifyRuns, bool) {
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Name == name {
			return rows[i], true
		}
	}
	return verifyRuns{}, false
}

// writeVerifyGraph emits a Graphviz DOT digraph of the check
// needs-graph — nodes coloured by final status, edges dep→check.
// Render with `dot -Tsvg verify-graph.dot`; GUIs can parse the same
// structure for the blocked-dependency view.
func writeVerifyGraph(path string, checks []VerifyCheck, rows []verifyRuns) {
	final := verifyStatusFinal(rows)
	colors := map[string]string{
		"passed": "#2e7d32", "failed": "#c62828", "timedOut": "#b71c1c",
		"blocked": "#ef6c00", "notApplicable": "#9e9e9e",
		"needsManualReview": "#6a1b9a", "skipped": "#90a4ae",
	}
	var b strings.Builder
	b.WriteString("digraph verify {\n  rankdir=TB;\n  node [shape=box, style=filled];\n")
	for _, chk := range checks {
		st := final[chk.Name]
		if st == "" {
			st = "pending"
		}
		color := colors[st]
		if color == "" {
			color = "#eceff1"
		}
		label := chk.Name
		if chk.Severity != "" && chk.Severity != "required" {
			label += "\\n(" + chk.Severity + ")"
		}
		fmt.Fprintf(&b, "  %q [label=%q, fillcolor=%q];\n",
			chk.Name, label, color)
		for _, dep := range chk.Needs {
			fmt.Fprintf(&b, "  %q -> %q;\n", dep, chk.Name)
		}
	}
	b.WriteString("}\n")
	_ = os.WriteFile(path, []byte(b.String()), 0o644)
}

// verifyDrift is the run-over-run diff of check verdicts — the
// "did this VM get better or worse" evidence the history view needs.
type verifyDrift struct {
	PreviousRun string           `json:"previousRun,omitempty"`
	Counts      map[string]int   `json:"counts"`
	Changes     []verifyDriftRow `json:"changes,omitempty"`
}

type verifyDriftRow struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}

// computeVerifyDrift compares this run's final check statuses against
// the newest previous run of the same VM. Returns nil when no prior
// verify-results.json exists (first provision — nothing to diff).
func computeVerifyDrift(r *runCtx, rows []verifyRuns) *verifyDrift {
	prev, prevRun := loadPrevVerifyResults(r.vmDir, r.runID)
	if len(prev) == 0 {
		return nil
	}
	prevStatus := verifyStatusFinal(prev)
	curStatus := verifyStatusFinal(rows)
	dr := &verifyDrift{PreviousRun: prevRun,
		Counts: map[string]int{}}
	for name, to := range curStatus {
		from, existed := prevStatus[name]
		if !existed {
			dr.Counts["added"]++
			dr.Changes = append(dr.Changes,
				verifyDriftRow{Name: name, From: "", To: to})
			continue
		}
		if from == to {
			dr.Counts["unchanged"]++
			continue
		}
		dr.Changes = append(dr.Changes,
			verifyDriftRow{Name: name, From: from, To: to})
		switch {
		case (from == "failed" || from == "timedOut") && to == "passed":
			dr.Counts["fixed"]++
		case from == "passed" && (to == "failed" || to == "timedOut"):
			dr.Counts["regressed"]++
		default:
			dr.Counts["changed"]++
		}
	}
	for name, from := range prevStatus {
		if _, ok := curStatus[name]; !ok {
			dr.Counts["removed"]++
			dr.Changes = append(dr.Changes,
				verifyDriftRow{Name: name, From: from, To: ""})
		}
	}
	// Deterministic order — evidence diffs must be reproducible.
	slices.SortFunc(dr.Changes, func(a, b verifyDriftRow) int {
		return strings.Compare(a.Name, b.Name)
	})
	return dr
}

// loadPrevVerifyResults finds the newest sibling run's
// verify-results.json under <vmDir>/.quickprovision — excluding the
// current run — and decodes it. Old files are bare []verifyRuns
// arrays; the decoder tolerates both that and the report envelope.
func loadPrevVerifyResults(vmDir, runID string) ([]verifyRuns, string) {
	base := filepath.Join(vmDir, ".quickprovision")
	ents, err := os.ReadDir(base)
	if err != nil {
		return nil, ""
	}
	var best string
	var bestT time.Time
	for _, e := range ents {
		if !e.IsDir() || e.Name() == runID {
			continue
		}
		if _, err := os.Stat(filepath.Join(base, e.Name(),
			"verify-results.json")); err != nil {
			continue
		}
		if t, ok := runIDStart(e.Name()); ok && t.After(bestT) {
			bestT, best = t, e.Name()
		}
	}
	if best == "" {
		return nil, ""
	}
	b, err := os.ReadFile(filepath.Join(base, best, "verify-results.json"))
	if err != nil {
		return nil, ""
	}
	var rows []verifyRuns
	if json.Unmarshal(b, &rows) != nil {
		return nil, ""
	}
	return rows, best
}

// osFamilies maps catalogue OS codes that are NOT linux to their
// platform family. Everything unlisted falls through to "linux" —
// the catalogue is overwhelmingly Linux and every non-Linux code is
// enumerated here, so that's a positive identification rather than
// an optimistic default. Defensive substring catches below handle
// family codes added to the catalogue later.
var osFamilies = map[string]string{
	"mikrotik-chr": "routeros",
	// BSDs and BSD-derived appliances (pf/OPNsense, *nas, bsdrp are
	// all FreeBSD-based).
	"freebsd": "freebsd", "ghostbsd": "freebsd", "nomadbsd": "freebsd",
	"furybsd": "freebsd", "midnightbsd": "freebsd", "hardenedbsd": "freebsd",
	"bastillebsd": "freebsd", "bsdrp": "freebsd", "freenas": "freebsd",
	"truenas-core": "freebsd", "pfsense": "freebsd", "opnsense": "freebsd",
	"m0n0wall": "freebsd", "t1n1wall": "freebsd",
	"openbsd":      "openbsd",
	"netbsd":       "netbsd",
	"dragonflybsd": "dragonflybsd",
	// illumos + Solaris lineage.
	"omnios": "illumos", "smartos": "illumos", "openindiana": "illumos",
	"tribblix": "illumos", "solaris": "illumos", "illumos": "illumos",
	"haiku": "haiku",
	// Exotic non-POSIX guests — no shell dialect the verify atoms can
	// speak. "unknown" matches no platforms[] value, so every gated
	// check resolves honestly to notApplicable instead of failing on
	// a guest that can't run it anyway.
	"reactos": "unknown", "freedos": "unknown", "plan9": "unknown",
	"9front": "unknown", "9legacy": "unknown", "harvey": "unknown",
	"kolibrios": "unknown", "templeos": "unknown", "shrine": "unknown",
	"minix": "unknown", "beos": "unknown", "gnu-hurd": "unknown",
	"redoxos": "unknown", "helenos": "unknown", "moros": "unknown",
	"vinix": "unknown", "jnode": "unknown", "rou2exos": "unknown",
	"lateralus": "unknown", "asterinas": "unknown", "ponyos": "unknown",
	"os2warp": "unknown", "syllable": "unknown", "toaruos": "unknown",
	"sortix": "unknown", "memtest86plus": "unknown", "ipxe": "unknown",
	"netboot": "unknown", "ventoy": "unknown", "supergrub2": "unknown",
	"hirens": "windows", // WinPE — powershell dialect if SSH lands
}

// guestPlatform maps the profile's OS code to the platforms[]
// vocabulary — fine-grained families so a FreeBSD or RouterOS guest
// never receives Linux-machinery checks.
func guestPlatform(osCode string) string {
	low := strings.ToLower(osCode)
	if f, ok := osFamilies[low]; ok {
		return f
	}
	switch {
	case strings.Contains(low, "windows"):
		return "windows"
	case strings.Contains(low, "macos"):
		return "macos"
	case strings.Contains(low, "solaris"), strings.Contains(low, "illumos"):
		return "illumos"
	case strings.Contains(low, "routeros"), strings.Contains(low, "mikrotik"):
		return "routeros"
	case strings.Contains(low, "bsd"):
		// A BSD code not in the map — don't guess which family.
		return "unknown"
	default:
		return "linux"
	}
}

// metricCmd returns the guest command printing one number for a
// metric name, or "" for an unknown metric (validation rejects those).
func metricCmd(name string) string {
	switch name {
	case "cpu-count":
		// nproc is GNU coreutils; BSD/macOS answer via sysctl.
		return "nproc 2>/dev/null || sysctl -n hw.ncpu"
	case "mem-total-mb":
		// free -m is Linux-only; macOS answers hw.memsize, FreeBSD/
		// NetBSD hw.physmem — both in bytes. A pipeline's rc is the
		// awk's (always 0), so detection must gate on the binary, not
		// on the pipeline result.
		return `if command -v free >/dev/null; then free -m | awk '/^Mem:/ {print $2}'; else echo $(( $(sysctl -n hw.memsize 2>/dev/null || sysctl -n hw.physmem 2>/dev/null) / 1048576 )); fi`
	case "mem-avail-mb":
		// free -m on Linux; FreeBSD answers free pages × page size,
		// macOS vm_stat needs free+inactive pages × its page size
		// (16384 on arm64 — never assume 4K).
		return `if command -v free >/dev/null; then free -m | awk '/^Mem:/ {print $7}'; elif B=$(sysctl -n vm.stats.vm.v_free_count 2>/dev/null) && P=$(sysctl -n hw.pagesize 2>/dev/null); then echo $((B*P/1048576)); else vm_stat 2>/dev/null | awk '/page size of/ {ps=$4} /Pages free/ {f=$3} /Pages inactive/ {i=$3} END {gsub(/[^0-9]/,"",f); gsub(/[^0-9]/,"",i); if(ps>0) print int((f+i)*ps/1048576)}'; fi`
	case "disk-free-pct":
		return `df -P / | awk 'NR==2 {gsub("%","",$5); print 100-$5}'`
	case "inode-free-pct":
		return `df -Pi / | awk 'NR==2 {gsub("%","",$5); print 100-$5}'`
	case "load1":
		// /proc/loadavg is Linux; BSD/macOS print "{ 1.23 2.34 3.45 }"
		// via vm.loadavg (field 2 is the 1-minute average).
		return `cut -d' ' -f1 /proc/loadavg 2>/dev/null || sysctl -n vm.loadavg 2>/dev/null | awk '{print $2}'`
	case "load5":
		return `cut -d' ' -f2 /proc/loadavg 2>/dev/null || sysctl -n vm.loadavg 2>/dev/null | awk '{print $3}'`
	case "load15":
		return `cut -d' ' -f3 /proc/loadavg 2>/dev/null || sysctl -n vm.loadavg 2>/dev/null | awk '{print $4}'`
	case "disk-free-mb":
		// Absolute free MiB on / — the small-disk threshold the
		// percentage metrics can't express. df -Pm is POSIX;
		// busybox df lacks -m, so -k/1024 is the fallback.
		return `df -Pm / 2>/dev/null | awk 'NR==2 {print $4}' || df -kP / 2>/dev/null | awk 'NR==2 {print int($4/1024)}'`
	case "mem-psi":
		// Linux PSI memory pressure: avg10 of the "some" stall line
		// (0-100). Non-Linux guests have no /proc/pressure — the
		// empty output fails metricValue honestly rather than
		// reporting a fake zero.
		return `awk '/^some/ {for(i=1;i<=NF;i++) if($i ~ /^avg10=/) {sub("avg10=","",$i); print $i; exit}}' /proc/pressure/memory 2>/dev/null`
	}
	return ""
}

// cmpOp applies a metric comparison — op is validated to one of the
// six operators by the profile loader.
func cmpOp(v float64, op string, want float64) bool {
	switch op {
	case "<":
		return v < want
	case "<=":
		return v <= want
	case ">":
		return v > want
	case ">=":
		return v >= want
	case "==":
		return v == want
	case "!=":
		return v != want
	}
	return false
}

// retryBackoff is the sleep before retry attempt+1: 1s doubling to a
// 30s cap, jittered ±25% so parallel checks don't retry in lockstep.
func retryBackoff(failedAttempt int) time.Duration {
	shift := failedAttempt - 1
	if shift > 5 {
		shift = 5
	}
	d := time.Second << shift // 1,2,4,8,16,32s
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	j := 75 + rand.IntN(51) // 75..125 percent
	return d * time.Duration(j) / 100
}

// metricValue extracts the leading numeric field a metric probe
// prints. Empty or non-numeric output yields ok=false — callers must
// never index Fields()[0] on it: an SSH deadline or session failure
// returns "" and the bare index panicked the whole run.
func metricValue(out string) (float64, bool) {
	f := strings.Fields(strings.TrimSpace(out))
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	return v, err == nil
}

// verifyCmd compiles a typed check into the guest command it maps to.
// Every probe degrades across init systems and package managers —
// first responder wins, none → rc 1 — so one check covers systemd
// Linux, busybox Alpine, runit Void, BSD rc.d/rcctl and macOS alike.
// Values are single-quoted so profiles can't inject shell
// metacharacters through parameters.
func verifyCmd(chk VerifyCheck) string {
	return verifyCmdFor(chk, "", "")
}

// verifyCmdFor compiles a typed check like verifyCmd, but service and
// package checks consult the DETECTED manager first — a guest whose
// caps probe resolved (say) runit gets exactly the sv probe, never a
// systemd-first ||-chain that an init.d compat script could answer
// divergently. An empty pm/svc falls back to the multi-tool chain.
func verifyCmdFor(chk VerifyCheck, pm, svcMgr string) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	switch chk.Type {
	case "service":
		st := chk.State
		if st == "" {
			st = "active"
		}
		s := q(chk.Service)
		if st == "enabled" {
			if cmd := svcEnabledCmd(svcMgr, chk.Service); cmd != "" {
				return cmd
			}
			return "{ command -v systemctl >/dev/null && systemctl is-enabled --quiet " + s + "; }" +
				" || { command -v rc-update >/dev/null && rc-update show default 2>/dev/null | grep -qw " + s + "; }" +
				" || { test -d /etc/sv && { test -L /var/service/" + s + " || test -L /run/runit/service/" + s + "; }; }" +
				" || { command -v sysrc >/dev/null && sysrc -n " + q(rcvar(chk.Service)) + " 2>/dev/null | grep -qi yes; }" +
				" || { command -v rcctl >/dev/null && rcctl ls on 2>/dev/null | grep -qw " + s + "; }" +
				" || { test -x /sbin/procd && ls /etc/rc.d/ 2>/dev/null | grep -qE 'S[0-9]+" + s + "$'; }" +
				" || { command -v launchctl >/dev/null && launchctl print system/" + s + " >/dev/null 2>&1 && ! launchctl print-disabled system 2>/dev/null | grep -qw " + s + "; }" +
				" || { command -v herd >/dev/null && herd status " + s + " 2>/dev/null | grep -qi 'is enabled'; }" +
				" || { ls /etc/rc*.d/S*" + s + " 2>/dev/null | grep -q .; }"
		}
		if st == "failed" {
			if cmd := svcFailedCmd(svcMgr, chk.Service); cmd != "" {
				return cmd
			}
			// Only init systems with an explicit failed/crashed
			// state can answer — a merely-stopped service is NOT
			// failed, so no probe treats "down" as failure.
			return "{ command -v systemctl >/dev/null && systemctl is-failed --quiet " + s + "; }" +
				" || { command -v rc-service >/dev/null && rc-service " + s + " status 2>&1 | grep -qiE 'fail|crash'; }" +
				" || { test -x /etc/init.d/" + s + " && /etc/init.d/" + s + " status 2>&1 | grep -qiE 'fail|crash'; }" +
				" || { command -v service >/dev/null && service " + s + " status 2>&1 | grep -qiE 'fail|crash'; }" +
				" || { command -v svcs >/dev/null && svcs -H -o state " + s + " 2>/dev/null | grep -q '^faulted$'; }"
		}
		if st == "inactive" {
			// "Not active under any manager" — the negation of the
			// whole active probe, so activating/failed/unknown all
			// read as not-running. Parens keep ||-chains grouped.
			if cmd := svcActiveCmd(svcMgr, chk.Service); cmd != "" {
				return "! ( " + cmd + " )"
			}
			return "! ( { command -v systemctl >/dev/null && systemctl is-active --quiet " + s + "; }" +
				" || { command -v rc-service >/dev/null && rc-service " + s + " status 2>/dev/null | grep -qw started; }" +
				" || { command -v sv >/dev/null && sv status " + s + " 2>/dev/null | grep -q '^run:'; }" +
				" || { command -v rcctl >/dev/null && rcctl check " + s + "; }" +
				" || { command -v launchctl >/dev/null && launchctl print system/" + s + " >/dev/null 2>&1; }" +
				" || { command -v herd >/dev/null && herd status " + s + " 2>/dev/null | grep -qi 'is running'; }" +
				" || { command -v service >/dev/null && service " + s + " status >/dev/null 2>&1; }" +
				" || { test -x /etc/init.d/" + s + " && /etc/init.d/" + s + " status >/dev/null 2>&1; } )"
		}
		if cmd := svcActiveCmd(svcMgr, chk.Service); cmd != "" {
			return cmd
		}
		return "{ command -v systemctl >/dev/null && systemctl is-active --quiet " + s + "; }" +
			" || { command -v rc-service >/dev/null && rc-service " + s + " status 2>/dev/null | grep -qw started; }" +
			" || { command -v sv >/dev/null && sv status " + s + " 2>/dev/null | grep -q '^run:'; }" +
			" || { command -v rcctl >/dev/null && rcctl check " + s + "; }" +
			" || { command -v launchctl >/dev/null && launchctl print system/" + s + " >/dev/null 2>&1; }" +
			" || { command -v herd >/dev/null && herd status " + s + " 2>/dev/null | grep -qi 'is running'; }" +
			" || { command -v service >/dev/null && service " + s + " status >/dev/null 2>&1; }" +
			" || { test -x /etc/init.d/" + s + " && /etc/init.d/" + s + " status >/dev/null 2>&1; }"
	case "file":
		if chk.Absent {
			// Pure absence probe — content/mode/owner probes are
			// meaningless on a path that must not exist.
			return "! test -e " + q(chk.Path)
		}
		var cmd string
		switch chk.Kind {
		case "", "file":
			cmd = "test -f " + q(chk.Path)
		case "dir":
			cmd = "test -d " + q(chk.Path)
		case "symlink":
			cmd = "test -L " + q(chk.Path)
		case "any":
			cmd = "test -e " + q(chk.Path)
		default:
			// validation rejects unknown kinds; a hand-built check
			// degrades to the file probe rather than emitting junk.
			cmd = "test -f " + q(chk.Path)
		}
		if chk.Contains != "" {
			cmd += " && grep -q " + q(chk.Contains) + " " + q(chk.Path)
		}
		if chk.Mode != "" {
			// GNU stat prints %a, BSD/macOS stat prints %Lp.
			cmd += " && test \"$(stat -c %a " + q(chk.Path) + " 2>/dev/null || stat -f %Lp " + q(chk.Path) + ")\" = " + q(chk.Mode)
		}
		if chk.Owner != "" {
			// %U is the owner NAME on GNU; BSD/macOS stat prints it
			// via %Su. Names compare literally — a renamed account
			// with the same uid fails honestly.
			cmd += " && test \"$(stat -c %U " + q(chk.Path) + " 2>/dev/null || stat -f %Su " + q(chk.Path) + ")\" = " + q(chk.Owner)
		}
		if chk.Group != "" {
			cmd += " && test \"$(stat -c %G " + q(chk.Path) + " 2>/dev/null || stat -f %Sg " + q(chk.Path) + ")\" = " + q(chk.Group)
		}
		if chk.SHA256 != "" {
			// sha256sum (Linux/coreutils) → shasum (perl, macOS/BSD)
			// → openssl dgst (universal fallback). command -v gates
			// each link — a bare `tool | awk` pipeline would mask a
			// missing binary behind awk's rc=0.
			cmd += " && h=$( { command -v sha256sum >/dev/null && sha256sum " + q(chk.Path) + " 2>/dev/null | awk '{print $1}'; }" +
				" || { command -v shasum >/dev/null && shasum -a 256 " + q(chk.Path) + " 2>/dev/null | awk '{print $1}'; }" +
				" || { command -v openssl >/dev/null && openssl dgst -sha256 " + q(chk.Path) + " 2>/dev/null | awk '{print $NF}'; } )" +
				"; test \"$h\" = " + q(chk.SHA256)
		}
		return cmd
	case "port":
		host := chk.Host
		if host == "" {
			host = "127.0.0.1"
		}
		// nc first — busybox guests (alpine/openwrt) often have nc but
		// no bash; bash /dev/tcp stays as the fallback.
		return fmt.Sprintf("{ command -v nc >/dev/null && nc -z -w 5 %s %d; }"+
			" || { command -v bash >/dev/null && bash -c 'exec 3<>/dev/tcp/%s/%d'; }"+
			" || exit 1", q(host), chk.Port, host, chk.Port)
	case "http":
		url := chk.URL
		if url == "" {
			host := chk.Host
			if host == "" {
				host = "127.0.0.1"
			}
			url = fmt.Sprintf("http://%s:%d/", host, chk.Port)
		}
		// Depth expectations (status/body/header) need a real HTTP
		// client that reports the status line and can dump headers —
		// only curl does all three, so the probe is curl-only and a
		// curl-less guest fails honestly instead of passing blind.
		if chk.ExpectStatus > 0 || chk.ExpectBody != "" || chk.ExpectHeader != "" {
			args := "-sS --max-time 15 -o \"$d/b\" -w '%{http_code}'"
			if chk.ExpectHeader != "" {
				args += " -D \"$d/h\""
			}
			if chk.Insecure {
				args += " -k"
			}
			cmd := "d=$(mktemp -d) && c=$(curl " + args + " " + q(url) + ")"
			if chk.ExpectStatus > 0 {
				cmd += " && test \"$c\" = " + strconv.Itoa(chk.ExpectStatus)
			} else {
				// No explicit status — still require a transport-
				// level success (curl rc 0 covers connect+HTTP).
				cmd += " && test -n \"$c\""
			}
			if chk.ExpectBody != "" {
				cmd += " && grep -q " + q(chk.ExpectBody) + " \"$d/b\""
			}
			if chk.ExpectHeader != "" {
				cmd += " && grep -iq " + q(chk.ExpectHeader) + " \"$d/h\""
			}
			cmd += "; rc=$?; rm -rf \"$d\" 2>/dev/null; exit $rc"
			return cmd
		}
		// curl → wget → fetch → ftp: curl-less guests (BSD base,
		// macOS pre-curl-minimal, busybox) still get a real probe.
		return "curl -fsS -o /dev/null --max-time 15 " + q(url) + " 2>/dev/null" +
			" || wget -q -O /dev/null -T 15 " + q(url) + " 2>/dev/null" +
			" || fetch -qo /dev/null -T 15 " + q(url) + " 2>/dev/null" +
			" || ftp -V -o /dev/null " + q(url) + " 2>/dev/null"
	case "package":
		// Detected manager → its single presence query; the fallback
		// chain probes every family in turn — each link prints
		// something version-bearing (expect can pin a version
		// substring) and its rc is what actually reflects
		// "installed": pipelines end in grep so grep's rc is the
		// verdict, braces keep the ||-chain left-associative-correct,
		// and ls globs double as existence probes (unmatched → rc!=0).
		if cmd := pkgQueryCmd(pm, chk.Package); cmd != "" {
			return cmd
		}
		p := q(chk.Package)
		return "dpkg-query -W -f='${Version}' " + p + " 2>/dev/null" +
			" || rpm -q --qf '%{VERSION}\\n' " + p + " 2>/dev/null" +
			" || apk info -e " + p + " 2>/dev/null" +
			" || pacman -Q " + p + " 2>/dev/null" +
			" || xbps-query -p pkgver " + p + " 2>/dev/null" +
			" || { command -v pkg >/dev/null && pkg info -q " + p + " 2>/dev/null; }" +
			" || { command -v pkg_info >/dev/null && pkg_info -q 2>/dev/null | grep -m1 " + q("^"+chk.Package+"-[0-9]") + "; }" +
			" || { command -v brew >/dev/null && brew list --versions " + p + " 2>/dev/null | grep -m1 .; }" +
			" || { command -v opkg >/dev/null && opkg status " + p + " 2>/dev/null | grep -m1 '^Version:'; }" +
			" || { command -v eopkg >/dev/null && eopkg info -s " + p + " 2>/dev/null | grep -m1 .; }" +
			" || ls -d /var/db/pkg/*/\"" + chk.Package + "\"-* 2>/dev/null" +
			" || { command -v nix-env >/dev/null && nix-env -q " + p + " 2>/dev/null | grep -m1 .; }" +
			" || { command -v guix >/dev/null && guix package -I " + p + " 2>/dev/null | grep -m1 .; }" +
			" || ls /var/log/packages/\"" + chk.Package + "\"-* 2>/dev/null" +
			" || exit 1"
	case "binary":
		// The presence atom — PATH lookup only; "does it run" is a
		// separate atom by design.
		return "command -v " + q(chk.Bin) + " >/dev/null 2>&1" +
			" || type " + q(chk.Bin) + " >/dev/null 2>&1"
	case "process":
		return "pgrep -f " + q(chk.Process) + " >/dev/null 2>&1" +
			" || ps -Ao args 2>/dev/null | grep -q " + q(chk.Process) +
			" || ps aux 2>/dev/null | grep -v grep | grep -q " + q(chk.Process)
	case "metric":
		return metricCmd(chk.Metric)
	case "mount":
		// "Is a filesystem mounted AT path" — findmnt prints the
		// exact target list (grep -x so /mnt doesn't match /mnt/x),
		// /proc/mounts is the busybox-safe fallback.
		return "{ command -v findmnt >/dev/null && findmnt -n -o TARGET 2>/dev/null | grep -qxF " + q(chk.Path) + "; }" +
			" || mount 2>/dev/null | grep -qF " + q(" on "+chk.Path+" ") +
			" || grep -qF " + q(" "+chk.Path+" ") + " /proc/mounts 2>/dev/null"
	case "listener":
		// A socket LISTENING on port locally — distinct from `port`
		// which connects: ss first, netstat for older/busybox guests.
		return fmt.Sprintf("{ command -v ss >/dev/null && ss -lntH 'sport = :%d' 2>/dev/null | grep -q .; }"+
			" || { command -v ss >/dev/null && ss -lnt 2>/dev/null | grep -q ':%d '; }"+
			" || { command -v netstat >/dev/null && netstat -lnt 2>/dev/null | grep -q ':%d '; }",
			chk.Port, chk.Port, chk.Port)
	case "dns":
		// Resolution through whatever resolver the guest has. The
		// primary probes PRINT the first resolved answer so expect
		// can pin an address substring; the rc-only fallbacks cover
		// guests whose tools can't yield a clean answer line (a
		// non-empty "resolved" still satisfies an empty expect, but
		// can't fake-match a pinned IP).
		h := q(chk.Host)
		answer := func(tool string) string {
			return "{ r=$(" + tool + " " + h + " 2>/dev/null | head -1); test -n \"$r\" && echo \"$r\"; }"
		}
		if chk.Record != "" {
			// Explicit record type — dig/drill only; getent/nslookup
			// don't speak PTR/TXT/SRV.
			return answer("dig +short -t "+q(chk.Record)) +
				" || " + answer("drill -t "+q(chk.Record)) +
				" || exit 1"
		}
		return answer("getent hosts") +
			" || " + answer("dig +short") +
			" || { command -v nslookup >/dev/null && nslookup " + h + " >/dev/null 2>&1 && echo resolved; }" +
			" || { command -v host >/dev/null && host " + h + " >/dev/null 2>&1 && echo resolved; }" +
			" || { command -v drill >/dev/null && drill " + h + " 2>/dev/null | grep -q . && echo resolved; }" +
			" || exit 1"
	case "version":
		// First dotted-version token from `<bin> --version` vs
		// expect, compared component-wise — sort -t. -k N,n is the
		// portable semantic sort (BSD/macOS sort lacks GNU -V).
		cmp := "lo=$(printf '%s\\n%s\\n' \"$v\" " + q(chk.Expect) +
			" | sort -t. -k1,1n -k2,2n -k3,3n -k4,4n | head -n1); "
		switch chk.Op {
		case "==":
			cmp += "test \"$v\" = " + q(chk.Expect)
		case "!=":
			cmp += "test \"$v\" != " + q(chk.Expect)
		case ">=":
			cmp += "test \"$lo\" = " + q(chk.Expect)
		case ">":
			cmp += "test \"$lo\" = " + q(chk.Expect) + " && test \"$v\" != " + q(chk.Expect)
		case "<=":
			cmp += "test \"$lo\" = \"$v\""
		case "<":
			cmp += "test \"$lo\" = \"$v\" && test \"$v\" != " + q(chk.Expect)
		}
		return "v=$( " + q(chk.Bin) + " --version 2>&1 | " +
			"grep -oE '[0-9]+(\\.[0-9]+)+' | head -n1 ); " +
			"test -n \"$v\" && " + cmp + "; rc=$?; echo \"actual: $v\"; exit $rc"
	case "log":
		// "No entries at-or-above severity in the last window" —
		// journald only; a guest without journalctl can't have
		// journal errors, so the atom vacuously passes.
		sev := chk.State
		if sev == "" {
			sev = "err"
		}
		window := int64(chk.Value)
		if window == 0 {
			window = 600
		}
		unit := ""
		if chk.Service != "" {
			unit = " -u " + q(chk.Service)
		}
		return "{ command -v journalctl >/dev/null || exit 0; } && " +
			fmt.Sprintf("if journalctl -q --no-pager -p %s --since \"-%d sec\"%s 2>/dev/null | grep -m5 .; then exit 1; fi",
				sev, window, unit)
	case "sysctl":
		// The knob exists and reports a value — expect pins the
		// value substring (e.g. expect=0 on vm.swappiness).
		return "sysctl -n " + q(chk.Path) + " 2>/dev/null"
	default:
		return chk.Run
	}
}

// verifyCmdRos compiles a check into RouterOS CLI — every field is
// double-quoted via rosQ so a profile can't break out of the value.
// :error aborts the SSH exec with a non-zero rc plus the message in
// the output (visible as the check's evidence). Concepts RouterOS
// genuinely lacks (TCP connects, process inspection, inodes) emit a
// literal :error naming the limitation rather than a command that
// can't parse — the check then fails as the authored severity, with
// the reason in evidence.
func verifyCmdRos(chk VerifyCheck) string {
	err := func(msg string) string { return `:error ` + rosQ(msg) }
	switch chk.Type {
	case "service":
		// /ip service is the only RouterOS "service" namespace —
		// enabled means disabled=no; there is no separate active.
		return `:if ( [/ip service print count-only where name=` + rosQ(chk.Service) + ` disabled=no] > 0 ) ` +
			`do={ :put enabled } else={ ` + err("service "+chk.Service+" disabled or missing") + ` }`
	case "file":
		cmd := `:if ( [/file print count-only where name=` + rosQ(chk.Path) + `] = 0 ) do={ ` +
			err("file missing") + ` }`
		if chk.Contains != "" {
			// :find returns nothing on miss — :typeof gates it.
			cmd += `:local c [/file get ` + rosQ(chk.Path) + ` contents]; ` +
				`:if ([:typeof [:find $c ` + rosQ(chk.Contains) + `]] = "nothing") do={ ` +
				err("content missing") + ` } else={ :put found }`
		}
		if chk.Mode != "" {
			return err("file.mode is POSIX octal — not applicable on RouterOS")
		}
		return cmd
	case "port":
		return err("guest-side port checks unsupported on RouterOS — use type=tcp (host-side)")
	case "http":
		u := chk.URL
		if u == "" {
			host := chk.Host
			if host == "" {
				host = "127.0.0.1"
			}
			u = fmt.Sprintf("http://%s:%d/", host, chk.Port)
		}
		// fetch rc is the verdict; check-certificate=no because ROS
		// ships no CA bundle — the check answers "reachable", TLS
		// validation isn't RouterOS-scriptable.
		return `/tool fetch url=` + rosQ(u) + ` mode=http output=none as-value check-certificate=no; :put ok`
	case "package":
		// RouterOS "packages" are feature bundles (container, tr069).
		return `:if ( [/system package print count-only where name=` + rosQ(chk.Package) + ` disabled=no] > 0 ) ` +
			`do={ :put installed } else={ ` + err("package "+chk.Package+" missing or disabled") + ` }`
	case "binary":
		return err("binary probing unsupported on RouterOS")
	case "process":
		return err("process inspection unsupported on RouterOS")
	case "mount":
		// RouterOS disks appear under /disk when mounted.
		return `:if ( [/disk print count-only where name=` + rosQ(chk.Path) + `] > 0 ) ` +
			`do={ :put mounted } else={ ` + err("nothing mounted at "+chk.Path) + ` }`
	case "listener":
		return err("local listener probe — use type=tcp against this host")
	case "dns":
		// :resolve throws on NX — on-error carries the verdict.
		return `:do { :local a [:resolve ` + rosQ(chk.Host) + `]; :put resolved } ` +
			`on-error={ ` + err("resolve failed: "+chk.Host) + ` }`
	case "version":
		return err("version comparison is POSIX-shell — not applicable on RouterOS")
	case "log":
		// severity<=3 covers critical+error+warning on ROS logs.
		return `:if ( [/log print count-only where severity<=3] > 0 ) ` +
			`do={ ` + err("log has error-level entries") + ` } else={ :put clean }`
	case "sysctl":
		return err("sysctl is a POSIX concept — not applicable on RouterOS")
	case "metric":
		// /system resource get answers RouterOS's own knobs.
		m := map[string]string{
			"cpu-count":      `:put [/system resource get cpu-count]`,
			"mem-total-mb":   `:put ([/system resource get total-memory] / 1048576)`,
			"mem-avail-mb":   `:put ([/system resource get free-memory] / 1048576)`,
			"disk-free-pct":  `:put (100 - (100 * [/system resource get free-hdd-space] / [/system resource get total-hdd-space]))`,
			"load1":          `:put [/system resource get cpu-load]`,
			"inode-free-pct": err("inode metrics unsupported on RouterOS"),
		}
		if c, ok := m[chk.Metric]; ok {
			return c
		}
		return err("unknown metric " + chk.Metric)
	default:
		return chk.Run
	}
}

// verifyCmdWin compiles a check into Windows PowerShell — the SSH
// session IS powershell (Windows OpenSSH default), so raw PS with a
// trailing exit carries the verdict. Every profile field is escaped
// by psQ; unsupported POSIX-only concepts emit a named error so the
// failure evidence says why instead of a bare rc=1.
func verifyCmdWin(chk VerifyCheck) string {
	p := func(s string) string { return "'" + psq(s) + "'" }
	fail := func(msg string) string {
		return "Write-Error " + p(msg) + "; exit 1"
	}
	switch chk.Type {
	case "service":
		s := p(chk.Service)
		if chk.State == "enabled" {
			return "if ((Get-Service -Name " + s + " -ErrorAction SilentlyContinue).StartType -like 'Automatic*') { exit 0 } else { exit 1 }"
		}
		return "if ((Get-Service -Name " + s + " -ErrorAction SilentlyContinue).Status -eq 'Running') { exit 0 } else { exit 1 }"
	case "file":
		fp := p(chk.Path)
		if chk.Mode != "" {
			return fail("file.mode is POSIX octal — not applicable on Windows")
		}
		if chk.Contains != "" {
			return "if ((Test-Path -LiteralPath " + fp + ") -and " +
				"(Select-String -LiteralPath " + fp + " -SimpleMatch -Pattern " + p(chk.Contains) + " -Quiet)) { exit 0 } else { exit 1 }"
		}
		return "if (Test-Path -LiteralPath " + fp + ") { exit 0 } else { exit 1 }"
	case "port":
		host := chk.Host
		if host == "" {
			host = "127.0.0.1"
		}
		return fmt.Sprintf("if (Test-NetConnection -ComputerName %s -Port %d -InformationLevel Quiet -WarningAction SilentlyContinue) { exit 0 } else { exit 1 }",
			p(host), chk.Port)
	case "http":
		u := chk.URL
		if u == "" {
			host := chk.Host
			if host == "" {
				host = "127.0.0.1"
			}
			u = fmt.Sprintf("http://%s:%d/", host, chk.Port)
		}
		return "try { $r = Invoke-WebRequest -Uri " + p(u) + " -UseBasicParsing -TimeoutSec 15; " +
			"if ($r.StatusCode -lt 400) { exit 0 } else { exit 1 } } catch { exit 1 }"
	case "package":
		// winget when present, PackageManagement as the universal
		// fallback (covers msi/programs/choco providers).
		return "$p=" + p(chk.Package) + "; $ok=$false; " +
			"if (Get-Command winget -ErrorAction SilentlyContinue) { " +
			"winget list -e --id $p --disable-interactivity --accept-source-agreements 2>$null | " +
			"Select-String -SimpleMatch $p | ForEach-Object { $ok = $true } }; " +
			"if (-not $ok) { $ok = [bool](Get-Package -Name $p -ErrorAction SilentlyContinue | Select-Object -First 1) }; " +
			"exit (1 - [int]$ok)"
	case "binary":
		return "if (Get-Command -Name " + p(chk.Bin) +
			" -ErrorAction SilentlyContinue) { exit 0 } else { exit 1 }"
	case "process":
		// CIM CommandLine LIKE — closest PS equivalent to pgrep -f.
		// WQL can't carry a quote: strip them from the pattern.
		n := strings.NewReplacer(`'`, "", `"`, "").Replace(chk.Process)
		return "if (Get-CimInstance Win32_Process -Filter \"CommandLine LIKE '%" + n + "%'\" -ErrorAction SilentlyContinue) { exit 0 } else { exit 1 }"
	case "mount":
		// Windows "mount" = drive root or reparse-point mountpoint.
		fp := p(chk.Path)
		return "if ((Get-PSDrive -PSProvider FileSystem -ErrorAction SilentlyContinue).Root -contains " + fp +
			" -or (Get-Item -LiteralPath " + fp + " -ErrorAction SilentlyContinue).LinkType -ne $null)" +
			" { exit 0 } else { exit 1 }"
	case "listener":
		return fmt.Sprintf("if (Get-NetTCPConnection -State Listen -LocalPort %d -ErrorAction SilentlyContinue)"+
			" { exit 0 } else { exit 1 }", chk.Port)
	case "dns":
		return "try { Resolve-DnsName -Name " + p(chk.Host) +
			" -ErrorAction Stop | Out-Null; exit 0 } catch { exit 1 }"
	case "version":
		vop := map[string]string{
			"<": "-lt", "<=": "-le", ">": "-gt",
			">=": "-ge", "==": "-eq", "!=": "-ne"}[chk.Op]
		return "$out = & " + p(chk.Bin) + " --version 2>&1 | Out-String; " +
			"if ($out -match '([0-9]+\\.[0-9.]+)') { " +
			"$v = [version]$Matches[1]; " +
			"if ($v " + vop + " [version]" + p(chk.Expect) + ") { exit 0 } else { exit 1 } " +
			"} else { exit 1 }"
	case "log":
		// System-log Error/Critical entries in the window.
		window := int64(chk.Value)
		if window == 0 {
			window = 600
		}
		return fmt.Sprintf("try { $n = (Get-WinEvent -FilterHashtable "+
			"@{LogName='System'; Level=@(1,2); StartTime=(Get-Date).AddSeconds(-%d)} "+
			"-ErrorAction Stop | Measure-Object).Count; "+
			"if ($n -eq 0) { exit 0 } else { exit 1 } } catch { exit 0 }", window)
	case "sysctl":
		return fail("sysctl is a POSIX concept — not applicable on Windows")
	case "metric":
		m := map[string]string{
			"cpu-count":    `$env:NUMBER_OF_PROCESSORS`,
			"mem-total-mb": `[int]((Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory / 1MB)`,
			"mem-avail-mb": `[int]((Get-CimInstance Win32_OperatingSystem).FreePhysicalMemory / 1KB)`,
			"disk-free-pct": `$d = Get-CimInstance Win32_LogicalDisk -Filter "DeviceID='C:'"; ` +
				`[int](100 - ($d.FreeSpace * 100 / $d.Size))`,
			"load1":          `(Get-CimInstance Win32_Processor).LoadPercentage`,
			"inode-free-pct": fail("inode metrics are POSIX — not applicable on Windows"),
		}
		if c, ok := m[chk.Metric]; ok {
			return c
		}
		return fail("unknown metric " + chk.Metric)
	default:
		return chk.Run
	}
}

// rcvar maps a service name to its BSD rc.conf variable — service
// scripts use underscores where the package uses dashes
// (qemu-guest-agent → qemu_guest_agent_enable).
func rcvar(svc string) string {
	return strings.ReplaceAll(svc, "-", "_") + "_enable"
}

// svcActiveCmd/svcEnabledCmd emit the single-manager probe for the
// init the caps detection found — "" on an unknown/empty manager so
// the caller emits the multi-tool fallback chain instead.
func svcActiveCmd(mgr, svc string) string {
	q := shellQ(svc)
	switch mgr {
	case "systemd":
		return "systemctl is-active --quiet " + q
	case "openrc":
		return "rc-service " + q + " status 2>/dev/null | grep -qw started"
	case "runit":
		return "sv status " + q + " 2>/dev/null | grep -q '^run:'"
	case "rc.d":
		return "service " + q + " status >/dev/null 2>&1"
	case "rcctl":
		return "rcctl check " + q
	case "procd":
		return "/etc/init.d/" + q + " status >/dev/null 2>&1"
	case "launchd":
		return "launchctl print system/" + q + " >/dev/null 2>&1"
	case "shepherd":
		return "herd status " + q + " 2>/dev/null | grep -qi 'is running'"
	case "smf":
		return "svcs -H -o state " + q + " 2>/dev/null | grep -q '^online$'"
	case "sysv":
		return "service " + q + " status >/dev/null 2>&1"
	case "dinit":
		// is-started is the deterministic rc probe — no output parse.
		return "dinitctl is-started " + q + " 2>/dev/null"
	case "s6":
		// svstat's first token is the state word; scanned dirs are
		// /var/service (s6-svscan) or /run/service (s6-rc layout).
		return "s6-svstat /var/service/" + q + " 2>/dev/null | grep -q '^up' || " +
			"s6-svstat /run/service/" + q + " 2>/dev/null | grep -q '^up'"
	}
	return ""
}

// svcFailedCmd emits the failed-state probe for the detected init —
// "" for managers with no explicit failed state (runit/s6/launchd
// can't distinguish crashed from stopped), so the caller emits the
// generic grep-based chain instead. Only systemd and SMF expose a
// real faulted/failed query; the rc-script managers get a best-
// effort status-output grep.
func svcFailedCmd(mgr, svc string) string {
	q := shellQ(svc)
	switch mgr {
	case "systemd":
		return "systemctl is-failed --quiet " + q
	case "smf":
		return "svcs -H -o state " + q + " 2>/dev/null | grep -q '^faulted$'"
	case "openrc":
		return "rc-service " + q + " status 2>&1 | grep -qiE 'fail|crash'"
	case "rc.d":
		return "service " + q + " status 2>&1 | grep -qiE 'fail|crash'"
	case "procd":
		return "/etc/init.d/" + q + " status 2>&1 | grep -qiE 'fail|crash'"
	case "sysv":
		return "service " + q + " status 2>&1 | grep -qiE 'fail|crash'"
	}
	return ""
}

func svcEnabledCmd(mgr, svc string) string {
	q := shellQ(svc)
	switch mgr {
	case "systemd":
		return "systemctl is-enabled --quiet " + q
	case "openrc":
		return "rc-update show default 2>/dev/null | grep -qw " + q
	case "runit":
		return "test -L /var/service/" + q + " || test -L /run/runit/service/" + q
	case "rc.d":
		return "sysrc -n " + shellQ(rcvar(svc)) + " 2>/dev/null | grep -qi yes"
	case "rcctl":
		return "rcctl ls on 2>/dev/null | grep -qw " + q
	case "procd":
		return "ls /etc/rc.d/ 2>/dev/null | grep -qE 'S[0-9]+" + q + "$'"
	case "launchd":
		return "launchctl print system/" + q + " >/dev/null 2>&1 && " +
			"! launchctl print-disabled system 2>/dev/null | grep -qw " + q
	case "shepherd":
		return "herd status " + q + " 2>/dev/null | grep -qi 'is enabled'"
	case "smf":
		return "svcprop -p general/enabled " + q + " 2>/dev/null | grep -qi true"
	case "sysv":
		return "ls /etc/rc*.d/S*" + q + " 2>/dev/null | grep -q ."
	case "dinit":
		// dinitctl enable materialises a boot.d entry — its presence
		// IS the enabled state (chimera-linux service docs).
		return "test -L /etc/dinit.d/boot.d/" + q + " || " +
			"test -e /etc/dinit.d/boot.d/" + q
	case "s6":
		return "test -L /var/service/" + q + " || test -L /run/service/" + q
	}
	return ""
}

// pkgQueryCmd emits the presence probe for the detected package
// manager — each prints a version-bearing line whose rc honestly
// reflects "installed" (grep's rc inside a pipeline, ls's glob
// rc for the filesystem-native databases).
func pkgQueryCmd(pm, pkg string) string {
	q := shellQ(pkg)
	switch pm {
	case "apt":
		return "dpkg-query -W -f='${Version}' " + q + " 2>/dev/null"
	case "dnf", "zypper", "urpmi", "tdnf":
		return "rpm -q --qf '%{VERSION}\\n' " + q + " 2>/dev/null"
	case "apk":
		return "apk info -e " + q + " 2>/dev/null"
	case "pacman":
		return "pacman -Q " + q + " 2>/dev/null"
	case "xbps":
		return "xbps-query -p pkgver " + q + " 2>/dev/null"
	case "pkg":
		// Same ambiguity as the install path: `pkg info -q` is FreeBSD
		// pkg(8); illumos IPS answers `pkg list` instead.
		return "if [ \"$(uname -s)\" = SunOS ]; then " +
			"pkg list " + q + " 2>/dev/null | grep -m1 .; " +
			"else pkg info -q " + q + " 2>/dev/null; fi"
	case "pkgin", "pkg_add":
		// PATH prefix: NetBSD's ssh-exec default lacks /usr/sbin
		// where pkg_info lives.
		return "export PATH=/usr/local/sbin:/usr/pkg/sbin:/usr/sbin:/sbin:$PATH; " +
			"pkg_info -q 2>/dev/null | grep -m1 " + shellQ("^"+pkg+"-[0-9]")
	case "brew":
		return "brew list --versions " + q + " 2>/dev/null | grep -m1 ."
	case "opkg":
		return "opkg status " + q + " 2>/dev/null | grep -m1 '^Version:'"
	case "eopkg":
		return "eopkg info -s " + q + " 2>/dev/null | grep -m1 ."
	case "emerge":
		return "ls -d /var/db/pkg/*/\"" + pkg + "\"-* 2>/dev/null"
	case "slackpkg":
		return "ls /var/log/packages/\"" + pkg + "\"-* 2>/dev/null"
	case "swupd":
		return "swupd bundle-list 2>/dev/null | grep -qw " + q
	case "nix-env":
		return "nix-env -q " + q + " 2>/dev/null | grep -m1 ."
	case "guix":
		return "guix package -I " + q + " 2>/dev/null | grep -m1 ."
	}
	return ""
}

// hostCheckType marks the checks that run on the HOST side of the
// socket instead of inside the guest — they stay honest when SSH is
// down precisely because that's what they measure (vm-running,
// ssh-port-open, guest-agent-alive in the catalogue's graph).
func hostCheckType(t string) bool {
	switch t {
	case "tcp", "qmp", "qmp-probe", "proc", "snapshot", "manifest",
		"tls", "banner":
		return true
	}
	return false
}

// hostCheck executes one host-side probe, returning the same
// (out, rc, err) shape sshExecDeadline produces — a transport failure
// is a failed check (rc 1), not a runner error.
func (r *runCtx) hostCheck(chk VerifyCheck, d time.Duration) (string, int, error) {
	switch chk.Type {
	case "tcp":
		host := chk.Host
		if host == "" {
			host = "127.0.0.1"
		}
		port := chk.Port
		if port == 0 {
			port = r.sshPort
		}
		conn, err := net.DialTimeout("tcp",
			net.JoinHostPort(host, strconv.Itoa(port)), d)
		if err != nil {
			return "unreachable: " + err.Error(), 1, nil
		}
		_ = conn.Close()
		return "open", 0, nil
	case "proc":
		pid := int(r.qemuPID.Load())
		if pid <= 0 {
			pid = readPidFile(r.vmDir, r.vmName)
		}
		if pid <= 0 {
			return "no pidfile", 1, nil
		}
		if err := syscall.Kill(pid, 0); err != nil {
			return fmt.Sprintf("pid %d dead", pid), 1, nil
		}
		return fmt.Sprintf("pid %d alive", pid), 0, nil
	case "banner":
		return hostBanner(chk, d)
	case "tls":
		return hostTLS(chk, d)
	case "qmp":
		return r.qmpGuestPing()
	case "qmp-probe":
		return r.qmpNegotiate()
	case "snapshot":
		return r.hostSnapshot(chk)
	case "manifest":
		return r.hostManifest()
	}
	return "unknown host check " + chk.Type, 1, nil
}

// hostBanner grabs the protocol banner a TCP service emits on
// connect — SSH "SSH-2.0-…", FTP "220 …", SMTP "220 …". The read is
// deadline-bounded and capped at 4 KiB; a service that sends nothing
// fails rather than hanging the check.
func hostBanner(chk VerifyCheck, d time.Duration) (string, int, error) {
	host := chk.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := chk.Port
	if port == 0 {
		port = 22
	}
	conn, err := net.DialTimeout("tcp",
		net.JoinHostPort(host, strconv.Itoa(port)), d)
	if err != nil {
		return "unreachable: " + err.Error(), 1, nil
	}
	defer conn.Close()
	if d > 10*time.Second {
		d = 10 * time.Second
	}
	_ = conn.SetReadDeadline(time.Now().Add(d))
	var b strings.Builder
	buf := make([]byte, 4096)
	for b.Len() < 4096 {
		n, err := conn.Read(buf)
		if n > 0 {
			b.Write(buf[:n])
			if strings.Contains(b.String(), "\n") {
				break
			}
		}
		if err != nil {
			break
		}
	}
	banner := strings.TrimSpace(b.String())
	if banner == "" {
		return "no banner", 1, nil
	}
	return banner, 0, nil
}

// hostTLS performs a real TLS handshake from the host and inspects
// the peer certificate chain — the certificate checks (expiry,
// hostname, issuer, SANs) can't be answered by a guest-side probe
// because the trust decision happens HERE, at the client. A failed
// handshake (bad chain, wrong hostname, protocol mismatch) is the
// check's failure with the TLS error as evidence. chk.Value is the
// minimum days-to-expiry gate; chk.Expect substring-matches the
// cert summary line.
func hostTLS(chk VerifyCheck, d time.Duration) (string, int, error) {
	host := chk.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := chk.Port
	if port == 0 {
		port = 443
	}
	serverName := chk.TLSServerName
	if serverName == "" {
		serverName = host
	}
	conn, err := net.DialTimeout("tcp",
		net.JoinHostPort(host, strconv.Itoa(port)), d)
	if err != nil {
		return "unreachable: " + err.Error(), 1, nil
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(d))
	tconn := tls.Client(conn, &tls.Config{
		ServerName:         serverName,
		InsecureSkipVerify: chk.Insecure, // #nosec G402 — profile-declared lab mode
		MinVersion:         tls.VersionTLS12,
	})
	if err := tconn.HandshakeContext(context.Background()); err != nil {
		return "handshake: " + err.Error(), 1, nil
	}
	state := tconn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return "no peer certificates", 1, nil
	}
	leaf := state.PeerCertificates[0]
	daysLeft := int(time.Until(leaf.NotAfter).Hours() / 24)
	summary := fmt.Sprintf(
		"subject=%q issuer=%q dns=%s notAfter=%s daysLeft=%d verified=%v",
		leaf.Subject.String(), leaf.Issuer.String(),
		strings.Join(leaf.DNSNames, ","),
		leaf.NotAfter.UTC().Format("2006-01-02"), daysLeft,
		!chk.Insecure)
	if chk.Value > 0 && float64(daysLeft) < chk.Value {
		return fmt.Sprintf("%s — expires in %d days (< %g)",
			summary, daysLeft, chk.Value), 1, nil
	}
	return summary, 0, nil
}

// qmpNegotiate proves the monitor answers the QMP handshake even when
// no guest-agent channel exists — it stops after qmp_capabilities, so
// "QMP up, agent down" reads distinct from "QMP down" (which
// guest-agent-alive cannot distinguish).
func (r *runCtx) qmpNegotiate() (string, int, error) {
	conn, err := net.DialTimeout("unix",
		qelib.SockPath(r.vmDir, r.vmName, qelib.SockQMP), 2*time.Second)
	if err != nil {
		return "qmp socket: " + err.Error(), 1, nil
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
	rd := bufio.NewReader(conn)
	if _, err := rd.ReadBytes('\n'); err != nil { // QMP greeting
		return "greeting: " + err.Error(), 1, nil
	}
	if _, err := conn.Write([]byte(
		`{"execute":"qmp_capabilities"}` + "\n")); err != nil {
		return "capabilities write: " + err.Error(), 1, nil
	}
	resp, err := rd.ReadBytes('\n')
	if err != nil {
		return "capability negotiation: " + err.Error(), 1, nil
	}
	if !strings.Contains(string(resp), `"return"`) {
		return "capability negotiation: " +
			strings.TrimSpace(string(resp)), 1, nil
	}
	return "qmp negotiated", 0, nil
}

// hostSnapshot lists the disk's internal snapshots via qemu-img —
// chk.Expect (a snapshot name) is matched by the caller; with no
// Expect the check passes when at least one snapshot exists. The
// disk comes from the conf the way seal() resolves it.
func (r *runCtx) hostSnapshot(chk VerifyCheck) (string, int, error) {
	disk := confGet(r.confPath, "disk_img")
	if disk == "" {
		disk = confGet(r.confPath, "img")
	}
	if disk == "" {
		return "no disk in conf", 1, nil
	}
	out, err := exec.Command("qemu-img", "snapshot", "-l",
		resolveConfPath(r.confPath, disk)).CombinedOutput()
	if err != nil {
		return "qemu-img: " + strings.TrimSpace(string(out)), 1, nil
	}
	list := string(out)
	if chk.Expect != "" {
		return list, 0, nil // caller substring-matches the name
	}
	for _, l := range strings.Split(list, "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0][0] >= '0' && f[0][0] <= '9' {
			return strings.TrimSpace(list), 0, nil
		}
	}
	return "no snapshots", 1, nil
}

// hostManifest validates that a sealed run manifest exists under the
// vmDir — the install really completed (seal writes manifest.json
// last). reconf-* artifact dirs never hold one by design.
func (r *runCtx) hostManifest() (string, int, error) {
	matches, _ := filepath.Glob(filepath.Join(r.vmDir,
		".quickprovision", "*", "manifest.json"))
	var newest string
	var mt time.Time
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && st.ModTime().After(mt) {
			mt, newest = st.ModTime(), m
		}
	}
	if newest == "" {
		return "no sealed manifest", 1, nil
	}
	b, err := os.ReadFile(newest)
	if err != nil {
		return "manifest unreadable: " + err.Error(), 1, nil
	}
	var mf struct {
		RunID string `json:"runId"`
		VM    string `json:"vm"`
	}
	if err := json.Unmarshal(b, &mf); err != nil || mf.RunID == "" {
		return "manifest invalid: " + filepath.Base(newest), 1, nil
	}
	return "manifest " + mf.RunID, 0, nil
}

// qmpGuestPing does the real `guest-ping` over the VM's QMP socket —
// "guest agent alive" as QEMU sees it, not the guest's claim. The
// handshake is greeting → qmp_capabilities → guest-ping; an error
// response means QEMU is up but no agent channel is connected.
func (r *runCtx) qmpGuestPing() (string, int, error) {
	conn, err := net.DialTimeout("unix",
		qelib.SockPath(r.vmDir, r.vmName, qelib.SockQMP), 2*time.Second)
	if err != nil {
		return "qmp socket: " + err.Error(), 1, nil
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
	rd := bufio.NewReader(conn)
	if _, err := rd.ReadBytes('\n'); err != nil { // QMP greeting
		return "greeting: " + err.Error(), 1, nil
	}
	send := func(cmd string) (string, bool) {
		if _, err := conn.Write([]byte(cmd + "\n")); err != nil {
			return "", false
		}
		l, err := rd.ReadBytes('\n')
		return string(l), err == nil
	}
	if _, ok := send(`{"execute":"qmp_capabilities"}`); !ok {
		return "capability negotiation failed", 1, nil
	}
	resp, ok := send(`{"execute":"guest-ping"}`)
	if !ok {
		return "guest-ping transport failed", 1, nil
	}
	if strings.Contains(resp, `"return"`) {
		return "guest-ping ok", 0, nil
	}
	return "agent channel: " + strings.TrimSpace(resp), 1, nil
}

// runVerifyCheck executes one check (timeout + retries), emits its
// verify.result event and returns the structured row. Runs under the
// bounded-parallel scheduler — the emitter is mutex-guarded.
func (r *runCtx) runVerifyCheck(c *ssh.Client, i int) verifyRuns {
	chk := r.p.Verify[i]
	sev := chk.Severity
	if sev == "" {
		sev = "required"
	}
	timeout := time.Duration(chk.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = time.Minute
	}
	attempts, pass, timedOut := 1+chk.Retries, false, false
	var out string
	var rc int
	var execErr error
	var matched bool
	started := time.Now()
	// Detected caps resolve to the single-manager probe — the
	// multi-tool chain only serves guests whose caps never probed.
	// Non-POSIX dialects compile their own syntax entirely.
	guestCmd := r.guestVerifyCmd(c, chk)
	expected := chk.Expect
	if chk.Type == "metric" {
		expected = chk.Op + " " + strconv.FormatFloat(chk.Value, 'f', -1, 64)
	} else if chk.Type == "version" {
		expected = chk.Op + " " + chk.Expect
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		if hostCheckType(chk.Type) {
			out, rc, execErr = r.hostCheck(chk, timeout)
		} else {
			out, rc, execErr = sshExecDeadline(c, guestCmd, timeout)
		}
		timedOut = errors.Is(execErr, errSSHDeadline)
		if chk.Type == "metric" {
			v, ok := metricValue(out)
			matched = ok && cmpOp(v, chk.Op, chk.Value)
		} else if chk.Type == "version" {
			// expect is the compiled comparison operand, not an
			// output substring — the rc IS the verdict.
			matched = true
		} else {
			matched = chk.Expect == "" || strings.Contains(out, chk.Expect)
		}
		pass = execErr == nil && rc == 0 && matched
		if pass {
			break
		}
		if attempt < attempts {
			// Exponential backoff + jitter — a flat 1s sleep makes
			// every scheduled check retry in lockstep and stampede a
			// guest that is still booting; doubling spreads them.
			time.Sleep(retryBackoff(attempt))
		}
	}
	st := "passed"
	if timedOut {
		st = "timedOut"
	} else if !pass {
		st = "failed"
	}
	res := verifyRuns{
		Name: chk.Name, Status: st, Severity: sev, RC: rc,
		TimedOut: timedOut, Attempts: attempts,
		Duration: time.Since(started).Milliseconds(),
		Matched:  matched, Expected: expected,
		Output:     r.redact(tailLines(out, 5)),
		Phase:      phaseLabel(chk.Phase),
		Capability: chk.Capability,
	}
	// repair: a failed check with a corrective action runs it and
	// re-checks once — the verdict reports whether the repair
	// actually fixed the failure rather than leaving a "repair
	// available" hint nobody acted on. Two shapes: repair_packages
	// installs canonical packages through the provision install
	// path ("don't just check it's installed — install it"), and
	// repair runs a declared guest command for everything packages
	// can't express (curl|sh installers, service restarts).
	// A bare `binary` check repairs itself: the probed executable is
	// the package to install when repair_packages isn't spelled out.
	repairPkgs := chk.RepairPkgs
	if len(repairPkgs) == 0 && chk.Type == "binary" && chk.Bin != "" {
		repairPkgs = []string{chk.Bin}
	}
	if st != "passed" && (chk.Repair != "" || len(repairPkgs) > 0) {
		level := chk.RepairLevel
		if level == "" {
			level = "safe-auto"
		}
		if !r.repairApproved(level) {
			// Gated repair — report the action so an operator (or a
			// confirming UI) can apply it; the check stays failed.
			// manual-only is reported as manual-required because no
			// approval path will ever auto-run it.
			gated := "pending-approval"
			if level == "manual-only" {
				gated = "manual-required"
			}
			r.e.emit("verify.repair", map[string]any{
				"name": chk.Name, "status": gated, "level": level,
				"repairId":         repairID(chk),
				"risk":             chk.RepairRisk,
				"flags":            chk.RepairFlags,
				"command":          chk.Repair,
				"packages":         repairPkgs,
				"rollback":         chk.RepairRollback,
				"postRepairChecks": chk.RepairPost})
			res.RepairPending = true
			res.RepairLevel = level
		} else {
			r.e.emit("verify.repair", map[string]any{
				"name": chk.Name, "status": "running", "level": level,
				"repairId": repairID(chk)})
			res.RepairLevel = level
			r.runRepair(c, chk, repairPkgs)
			// Re-check once — the verdict reports whether the repair
			// actually fixed the failure rather than leaving a
			// "repair available" hint nobody acted on.
			reout, rerc, reErr := r.probeCheck(c, chk, guestCmd, timeout)
			reMatched := matched
			if chk.Type == "metric" {
				v, ok := metricValue(reout)
				reMatched = ok && cmpOp(v, chk.Op, chk.Value)
			} else if chk.Expect != "" {
				reMatched = strings.Contains(reout, chk.Expect)
			}
			if reErr == nil && rerc == 0 && reMatched {
				st, pass, rc, out = "passed", true, rerc, reout
				res.Status, res.RC, res.Output =
					st, rerc, r.redact(tailLines(reout, 5))
				res.Repaired = true
				r.reverifyPostRepair(c, chk)
			} else if slices.Contains(chk.RepairFlags, "requires-reboot") {
				// The fix may only apply across a fresh boot — flag
				// the verdict so consumers can offer reboot+reverify
				// (reconfigure) instead of reporting a dead end.
				res.RebootRequired = true
			}
		}
	}
	// AUT-VER-003: structured verdict — consumers distinguish exec
	// failure, timeout and expect-mismatch without parsing output.
	r.e.emit("verify.result", map[string]any{
		"name": chk.Name, "status": st, "pass": pass, "rc": rc,
		"type":     chk.Type,
		"severity": sev, "expected": expected, "matched": matched,
		"attempts": attempts, "timedOut": timedOut,
		"durationMs": res.Duration,
		"repaired":   res.Repaired,
		"capability": chk.Capability,
		"index":      i + 1, "total": len(r.p.Verify),
		"output": res.Output,
		// Repair policy verdicts — repairPending means a declared
		// fix exists but its level wasn't approved; rebootRequired
		// flags repairs whose fix needs a fresh boot to prove out.
		"repairPending":  res.RepairPending,
		"repairLevel":    res.RepairLevel,
		"rebootRequired": res.RebootRequired})
	return res
}

// guestVerifyCmd compiles chk's probe for the guest's detected
// dialect — shared by the scheduled run and post-repair re-probes.
func (r *runCtx) guestVerifyCmd(c *ssh.Client, chk VerifyCheck) string {
	switch r.guestDialect(c) {
	case "routeros":
		return verifyCmdRos(chk)
	case "windows":
		return verifyCmdWin(chk)
	default:
		return verifyCmdFor(chk, r.pkgMgr(c), r.svcMgr(c))
	}
}

// probeCheck executes chk's compiled probe once — host-side checks
// run on the runner, everything else goes over SSH.
func (r *runCtx) probeCheck(c *ssh.Client, chk VerifyCheck,
	guestCmd string, timeout time.Duration) (string, int, error) {
	if hostCheckType(chk.Type) {
		return r.hostCheck(chk, timeout)
	}
	return sshExecDeadline(c, guestCmd, timeout)
}

// repairID is the repair action's stable identifier — the check name
// when the profile doesn't pin one.
func repairID(chk VerifyCheck) string {
	if chk.RepairID != "" {
		return chk.RepairID
	}
	return chk.Name
}

// repairApproved reports whether level may execute without operator
// confirmation — "" and "safe-auto" always run; confirm levels need
// their name (or "all") in automation.repair_approve; "manual-only"
// repairs are never auto-run.
func (r *runCtx) repairApproved(level string) bool {
	switch level {
	case "", "safe-auto":
		return true
	case "manual-only":
		return false
	}
	return slices.Contains(r.p.Automation.RepairApprove, "all") ||
		slices.Contains(r.p.Automation.RepairApprove, level)
}

// runRepair executes the check's repair actions — package installs
// through the provision install path ("don't just check it's
// installed — install it"), then the declared command — emitting one
// verify.repair record per action.
func (r *runCtx) runRepair(c *ssh.Client, chk VerifyCheck, repairPkgs []string) {
	if len(repairPkgs) > 0 {
		pm := r.pkgMgr(c)
		if pm == "" {
			r.e.emit("verify.repair", map[string]any{
				"name": chk.Name, "action": "package-install",
				"status": "skipped", "reason": "no-pkg-manager"})
		} else {
			for _, pkg := range repairPkgs {
				for _, name := range pkgTranslate(pm, pkg) {
					cmd, aerr := pkgInstallCmd(pm, name, r.priv(c))
					if aerr != nil {
						r.e.emit("verify.repair", map[string]any{
							"name": chk.Name, "action": "package-install",
							"package": name, "status": "failed",
							"output": aerr.Error()})
						continue
					}
					iout, irc, _ := sshExecDeadline(c, cmd, 3*time.Minute)
					status := "ok"
					if irc != 0 {
						status = "failed"
					}
					r.e.emit("verify.repair", map[string]any{
						"name": chk.Name, "action": "package-install",
						"package": name, "status": status, "rc": irc,
						"output": r.redact(tailLines(iout, 3))})
				}
			}
		}
	}
	if chk.Repair != "" {
		run := r.provisionEnvPrefix() + chk.Repair
		if chk.RepairAs == "root" {
			run = r.priv(c) + "sh -c " + shellQ(run)
		}
		rout, rrc, _ := sshExecDeadline(c, run, 2*time.Minute)
		status := "ok"
		if rrc != 0 {
			status = "failed"
		}
		r.e.emit("verify.repair", map[string]any{
			"name": chk.Name, "action": "command",
			"status": status, "rc": rrc,
			"output": r.redact(tailLines(rout, 3))})
	}
}

// reverifyPostRepair re-probes the earlier checks post_repair_checks
// names — probes that failed on the same root cause without a needs
// edge get a fresh verdict, and a flipped status un-blocks dependents
// the scheduler deferred. Only failed/timedOut verdicts re-probe (a
// blocked check never ran; its dep flipping is what un-defers it).
func (r *runCtx) reverifyPostRepair(c *ssh.Client, chk VerifyCheck) {
	vs := r.vs
	if vs == nil {
		return
	}
	for _, name := range chk.RepairPost {
		j, ok := vs.index[name]
		if !ok {
			continue
		}
		vs.mu.Lock()
		st, done := vs.status[name]
		claimed := vs.claimed[name]
		if !done || (st != "failed" && st != "timedOut") || claimed {
			vs.mu.Unlock()
			continue
		}
		vs.claimed[name] = true
		vs.mu.Unlock()
		res := r.reprobeCheck(c, j, chk.Name)
		vs.mu.Lock()
		vs.status[name] = res.Status
		*vs.results = append(*vs.results, res)
		vs.mu.Unlock()
	}
}

// reprobeCheck re-executes check i once — no retries, no repair of
// its own — after another check's repair fixed the root cause. The
// fresh verdict replaces the stale failure in status and evidence.
func (r *runCtx) reprobeCheck(c *ssh.Client, i int, repairedBy string) verifyRuns {
	chk := r.p.Verify[i]
	sev := chk.Severity
	if sev == "" {
		sev = "required"
	}
	timeout := time.Duration(chk.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = time.Minute
	}
	started := time.Now()
	out, rc, execErr := r.probeCheck(c, chk, r.guestVerifyCmd(c, chk), timeout)
	timedOut := errors.Is(execErr, errSSHDeadline)
	var matched bool
	expected := chk.Expect
	if chk.Type == "metric" {
		expected = chk.Op + " " + strconv.FormatFloat(chk.Value, 'f', -1, 64)
		v, ok := metricValue(out)
		matched = ok && cmpOp(v, chk.Op, chk.Value)
	} else {
		matched = chk.Expect == "" || strings.Contains(out, chk.Expect)
	}
	pass := execErr == nil && rc == 0 && matched
	st := "passed"
	if timedOut {
		st = "timedOut"
	} else if !pass {
		st = "failed"
	}
	res := verifyRuns{
		Name: chk.Name, Status: st, Severity: sev, RC: rc,
		TimedOut: timedOut, Attempts: 1,
		Duration: time.Since(started).Milliseconds(),
		Matched:  matched, Expected: expected,
		Output:       r.redact(tailLines(out, 5)),
		Phase:        phaseLabel(chk.Phase),
		Capability:   chk.Capability,
		PostRepairOf: repairedBy,
	}
	r.e.emit("verify.result", map[string]any{
		"name": chk.Name, "status": st, "pass": pass, "rc": rc,
		"type": chk.Type, "severity": sev, "expected": expected,
		"matched": matched, "attempts": 1, "timedOut": timedOut,
		"durationMs": res.Duration, "postRepairOf": repairedBy,
		"capability": chk.Capability,
		"index":      i + 1, "total": len(r.p.Verify),
		"output": res.Output})
	return res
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
	// Attach runs borrow the user's VM — never power it off, even on
	// failure or cancel. The run's steps end at verify for the same
	// reason.
	if r.prov != nil && r.prov.id() == "attach" {
		return
	}
	if c, err := r.dialSSH(); err == nil {
		// Windows OpenSSH lands on PowerShell 5.1, which has no ||
		// operator — the whole line would fail to parse and nothing
		// would run. `;` tolerates the bogus commands on both shells:
		// unknown poweroff/halt are non-terminating errors in PS and
		// the first working variant ends the session anyway.
		// sudo -n: a password prompt (devuan/sysvinit, non-NOPASSWD
		// sudoers) would block the session read forever — fail fast
		// and let the SIGTERM path below power the guest off. The
		// deadline bounds a wedged remote shell just the same.
		p := strings.Replace(r.priv(c), "sudo ", "sudo -n ", 1)
		_, _, _ = sshExecDeadline(c, p+"poweroff; "+p+"halt; shutdown /s /t 0; true", 45*time.Second)
		c.Close()
	}
	// Kill only the pid this run spawned — a pidfile read now could
	// name a qemu a *different* run just launched (resume overlap).
	pid := int(r.qemuPID.Load())
	if pid <= 0 {
		pid = readPidFile(r.vmDir, r.vmName)
	}
	if pid > 0 && qemuProc(pid) {
		// give ACPI 30s, then TERM, then KILL
		for i := 0; i < 6 && pidAlive(pid); i++ {
			time.Sleep(5 * time.Second)
		}
		if pidAlive(pid) {
			qelib.ProcessSignal(pid, syscall.SIGTERM)
			for i := 0; i < 6 && pidAlive(pid); i++ {
				time.Sleep(5 * time.Second)
			}
		}
		if pidAlive(pid) {
			qelib.KillProcess(pid)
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
	// The sealed VM must launch like a normal quickemu one: drop the
	// automation launch surface — a headless VNC display pinned to a
	// probed port — so the caller's display choice applies instead of
	// a black screen that has to be fixed in settings. monitor/serial
	// sockets stay: the GUI's console plumbing speaks them too.
	_ = confDrop(r.confPath, "display", "vnc_listen")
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
	if !r.startedAt.IsZero() {
		manifest["durationSeconds"] = int(time.Since(r.startedAt).Seconds())
	}
	if snapErr != "" {
		manifest["snapshotError"] = snapErr
	}
	b, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(filepath.Join(r.artDir, "manifest.json"), b, 0o644); err != nil {
		return err
	}
	// QP-SEC-003: the ephemeral SSH private key has done its job —
	// the sealed VM is reached with the profile's own authorized
	// keys, not the automation credential. It must not outlive the
	// run inside the artifacts (where it also sat one GET away from
	// the seed server before the allowlist).
	if r.kp != nil && r.kp.privPath != "" {
		_ = os.Remove(r.kp.privPath)
	}
	// QP-SEC-009: integrity evidence — sha256 of every payload file
	// left in the artifacts so a tampered answer file or extracted
	// payload is detectable after the fact.
	writeSHA256SUMS(r.artDir)
	// QP-OBS-006: the summary set (txt/json/md/junit) alongside the
	// machine-readable manifest — interpretable without opening
	// every log. Written before the inventory so the files are
	// listed as artifacts too.
	writeRunSummary(r, manifest, snapErr)
	// HP-15: optional external countersignature of the evidence set —
	// QE_SIGN_CMD unset means SHA256SUMS stays the only integrity
	// layer (self-generated); set means a third party vouches too.
	if err := r.signArtifacts(); err != nil {
		return err
	}
	// AUT-EVI-001: the sealed artifact inventory as a structured
	// event — consumers render an evidence browser without scanning
	// the filesystem or parsing SHA256SUMS themselves.
	r.emitArtifactsManifest(true)
	return nil
}

// artifactType classifies an evidence file into the normalized
// vocabulary of AUT-EVI-002; unknown names stay "unknown" so the GUI
// renders them without failing.
func artifactType(name string) string {
	switch {
	case name == "events.jsonl":
		return "event-log"
	case name == "serial.log":
		return "serial-log"
	case name == "http.log":
		return "http-log"
	case name == "summary.txt" || name == "summary.json" ||
		name == "summary.md":
		return "summary"
	case name == "junit.xml":
		return "test-report"
	case name == "SHA256SUMS":
		return "checksums"
	case name == "state.json":
		return "state"
	case strings.HasPrefix(name, "screen-") && strings.HasSuffix(name, ".ppm"):
		return "screenshot"
	case strings.HasSuffix(name, ".toml"):
		return "profile"
	case strings.HasSuffix(name, ".plan.json"):
		return "plan"
	default:
		return "unknown"
	}
}

// emitArtifactsManifest publishes the artifact inventory as an
// `artifacts` event. sealed reflects whether SHA256SUMS was written;
// on failure paths a partial manifest (sealed=false) still lists
// whatever evidence exists. Paths stay relative to artDir and never
// escape it — only direct children are listed.
func (r *runCtx) emitArtifactsManifest(sealed bool) {
	if r.artDir == "" || r.e == nil {
		return
	}
	entries, err := os.ReadDir(r.artDir)
	if err != nil {
		return
	}
	files := []any{}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		rel := ent.Name()
		f := map[string]any{
			"path": rel,
			"type": artifactType(rel),
			"size": info.Size(),
		}
		// Hash from SHA256SUMS when present so the manifest agrees
		// with the sealed checksums file byte-for-byte.
		if sealed {
			if h := sha256FromSums(r.artDir, rel); h != "" {
				f["sha256"] = h
			}
		}
		files = append(files, f)
	}
	r.e.emit("artifacts", map[string]any{
		"directory": r.artDir,
		"sealed":    sealed,
		"files":     files,
	})
}

// sha256FromSums extracts one file's digest from a SHA256SUMS file
// ("<hex>  <name>" lines). Returns "" when absent or unparseable.
func sha256FromSums(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasSuffix(line, "  "+name) {
			return strings.Fields(line)[0]
		}
	}
	return ""
}

// writeRunSummary emits summary.txt: the at-a-glance record of what
// ran, how long it took and where the evidence lives.
func writeRunSummary(r *runCtx, manifest map[string]any, snapErr string) {
	var b strings.Builder
	fmt.Fprintf(&b, "quickprovision run %s\n", r.runID)
	fmt.Fprintf(&b, "  profile:   %s (%s %s)\n",
		r.p.Profile.Name, r.p.System.OS, r.p.System.Release)
	fmt.Fprintf(&b, "  provider:  %s\n", r.prov.id())
	fmt.Fprintf(&b, "  vm:        %s (%s)\n", r.vmName, r.vmDir)
	if d, ok := manifest["durationSeconds"]; ok {
		fmt.Fprintf(&b, "  duration:  %ds\n", d)
	}
	if snap, ok := manifest["snapshot"].(string); ok && snap != "" {
		fmt.Fprintf(&b, "  snapshot:  %s\n", snap)
	}
	if snapErr != "" {
		fmt.Fprintf(&b, "  snapshot error: %s\n", snapErr)
	}
	fmt.Fprintf(&b, "  ssh port:  %d (user %s)\n",
		r.sshPort, r.prov.sshUser(r.p))
	fmt.Fprintf(&b, "  artifacts: %s\n", r.artDir)
	fmt.Fprintf(&b, "  evidence:  events.jsonl (phases), serial.log (console), "+
		"http.log (seed requests), SHA256SUMS (payload integrity)\n")
	_ = os.WriteFile(filepath.Join(r.artDir, "summary.txt"),
		[]byte(b.String()), 0o644)
	writeRunSummaries(r, manifest)
}

// artifactSkip lists run-state/transient files excluded from
// SHA256SUMS — logs and markers aren't payloads.
var artifactSkip = map[string]bool{
	"serial.log": true, "http.log": true, "events.jsonl": true,
	"state.json": true, ".install-done": true, "SHA256SUMS": true,
}

// writeSHA256SUMS hashes every regular file in dir (non-recursive)
// into a SHA256SUMS manifest — the same format sha256sum -c reads.
func writeSHA256SUMS(dir string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var b strings.Builder
	for _, e := range ents {
		if e.IsDir() || artifactSkip[e.Name()] {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "%x  %s\n", sha256.Sum256(data), e.Name())
	}
	_ = os.WriteFile(filepath.Join(dir, "SHA256SUMS"),
		[]byte(b.String()), 0o644)
}

func (r *runCtx) failRun(code string, err error) int {
	// AUT-ERR-002: structured failure fields — consumers decide from
	// `code`, never by parsing `error`. `error`/`message` stay
	// duplicated for one transition window (AUT-DIA-002).
	r.e.emit("run.failed", map[string]any{
		"error":   err.Error(),
		"message": err.Error(),
		"code":    code,
		"phase":   r.curStep,
		"recoverable": code == "STEP_FAILED" ||
			code == "INSTALL_TIMEOUT" || code == "CANCELLED",
		"resumable":            code == "STEP_FAILED",
		"diagnosticsAvailable": r.diagDone,
	})
	// QP-OBS-006: the failure path leaves the same summary set —
	// a run that dies at step 3 still gets a JUnit report and a
	// markdown postmortem. Written before the inventory so the
	// files are listed.
	writeFailureSummary(r, code, err)
	// AUT-EVI-001: partial evidence manifest on failure — whatever
	// was captured before the abort is still listed for the GUI.
	r.emitArtifactsManifest(false)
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
// psQ single-quotes a PowerShell string literal — PS escapes the
// quote by doubling it.
func psQ(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// winUserCmd builds the PowerShell fragment that converges one local
// account: create when absent (idempotent via Get-LocalUser), join
// declared groups, elevate to Administrators on sudo, and land the
// authorized_keys line where Windows sshd actually reads it —
// C:\ProgramData\ssh\administrators_authorized_keys for admins,
// ~\.ssh\authorized_keys for standard users, icacls-tight either way.
func winUserCmd(u ProvUser) string {
	name := psQ(u.Name)
	isAdmin := u.Sudo
	for _, g := range u.Groups {
		if strings.EqualFold(g, "Administrators") {
			isAdmin = true
		}
	}
	var b strings.Builder
	b.WriteString("if (-not (Get-LocalUser -Name " + name +
		" -ErrorAction SilentlyContinue)) { New-LocalUser -Name " + name +
		" -NoPassword -Description 'quickprovision' | Out-Null }; ")
	if isAdmin {
		b.WriteString("Add-LocalGroupMember -Group 'Administrators' -Member " + name +
			" -ErrorAction SilentlyContinue; ")
	}
	for _, g := range u.Groups {
		if strings.EqualFold(g, "Administrators") {
			continue
		}
		b.WriteString("Add-LocalGroupMember -Group " + psQ(g) + " -Member " + name +
			" -ErrorAction SilentlyContinue; ")
	}
	if u.Key != "" {
		kf := "Join-Path (Join-Path 'C:\\Users' " + name + ") '.ssh\\authorized_keys'"
		if isAdmin {
			kf = "'C:\\ProgramData\\ssh\\administrators_authorized_keys'"
		}
		b.WriteString("$k = " + kf + "; " +
			"New-Item -ItemType Directory -Force -Path (Split-Path $k) | Out-Null; " +
			"if (-not (Test-Path $k) -or -not (Select-String -Path $k -SimpleMatch " + psQ(u.Key) + " -Quiet)) { Add-Content -Path $k -Value " + psQ(u.Key) + " }; " +
			"if (-not (Test-Path $k)) { exit 1 }; " +
			"icacls $k /inheritance:r /grant 'SYSTEM:F' /grant 'Administrators:F' " +
			"/grant " + psQ(u.Name+":F") + " | Out-Null")
	}
	return b.String()
}

func (r *runCtx) provisionWindows(ctx context.Context, c *ssh.Client) error {
	if r.p.Identity.Hostname != "" {
		r.recordSkip(provisionSkip{Section: "identity", Item: r.p.Identity.Hostname,
			Dialect: "windows", Reason: "Rename-Computer needs a reboot — out of scope"})
	}
	if r.p.Locale.Timezone != "" {
		r.recordSkip(provisionSkip{Section: "locale", Item: r.p.Locale.Timezone,
			Dialect: "windows", Reason: "Set-TimeZone via tzutil out of scope"})
	}
	if len(r.p.Provision.Env) > 0 {
		r.e.progress("provision", "provision.env ignored on Windows (export prefix is POSIX syntax)")
		r.recordSkip(provisionSkip{Section: "env", Items: len(r.p.Provision.Env),
			Dialect: "windows", Reason: "provision.env is a POSIX export prefix — not applied"})
	}
	if pkgs := r.p.Provision.Packages; len(pkgs) > 0 {
		// winget ships with newer builds only; chocolatey covers the
		// images where App Installer is absent (Server Core, LTSC).
		installer := ""
		if _, rc, _ := sshExec(c, "where.exe winget"); rc == 0 {
			installer = "winget"
		} else if _, rc, _ := sshExec(c, "where.exe choco"); rc == 0 {
			installer = "choco"
		}
		if installer == "" {
			r.e.progress("provision", "no winget/choco present — skipping packages")
			r.recordSkip(provisionSkip{Section: "packages", Items: len(pkgs),
				Dialect: "windows", Reason: "no winget/choco present on guest"})
		} else {
			for i, pkg := range pkgs {
				r.e.emit("step.progress", map[string]any{
					"step": "provision", "current": i + 1,
					"total": len(pkgs), "message": "installing " + pkg})
				var cmd string
				if installer == "winget" {
					cmd = "winget install --id " + pkg +
						" -e --silent --accept-package-agreements --accept-source-agreements --disable-interactivity"
				} else {
					cmd = "choco install -y --no-progress " + pkg
				}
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
	if len(r.p.Provision.Sysctl) > 0 {
		r.e.progress("provision", "sysctl ignored on Windows (registry knobs out of scope)")
		r.recordSkip(provisionSkip{Section: "sysctl", Items: len(r.p.Provision.Sysctl),
			Dialect: "windows", Reason: "sysctl has no Windows equivalent — registry knobs out of scope"})
	}
	for i, u := range r.p.Provision.Users {
		r.e.emit("provision.user", map[string]any{
			"name": u.Name, "status": "started",
			"index": i + 1, "total": len(r.p.Provision.Users)})
		// -Command '<script>' — single-quoted so the parent shell can't
		// interpolate the script's $vars; inner literals escape as ''.
		out, rc, err := sshExec(c,
			"powershell -NoProfile -Command '"+
				strings.ReplaceAll(winUserCmd(u), "'", "''")+"'")
		st := "completed"
		if err != nil || rc != 0 {
			st = "failed"
		}
		r.e.emit("provision.user", map[string]any{
			"name": u.Name, "rc": rc, "status": st,
			"index": i + 1, "total": len(r.p.Provision.Users),
			"output": r.redact(tailLines(out, 10))})
		if st == "failed" {
			return fmt.Errorf("user %s failed (rc=%d)", u.Name, rc)
		}
	}
	for i, f := range r.p.Provision.Files {
		src := f.Source
		if !filepath.IsAbs(src) {
			src = filepath.Join(r.profileDir, src)
		}
		r.e.emit("provision.file", map[string]any{
			"destination": f.Destination, "index": i + 1,
			"total": len(r.p.Provision.Files), "status": "started"})
		b, err := os.ReadFile(src)
		if err != nil {
			r.e.emit("provision.file", map[string]any{
				"destination": f.Destination, "status": "failed",
				"error": "read source: " + err.Error()})
			return fmt.Errorf("provision file %s: %w", src, err)
		}
		r.warnSourceChanged(f.Destination, b)
		if err := sshWriteWin(c, f.Destination, b); err != nil {
			r.e.emit("provision.file", map[string]any{
				"destination": f.Destination, "status": "failed",
				"error": err.Error()})
			return fmt.Errorf("write %s: %w", f.Destination, err)
		}
		if f.Mode != "" || f.Owner != "" {
			r.e.progress("provision", f.Destination+": mode/owner ignored on Windows (NTFS ACLs)")
			r.recordSkip(provisionSkip{Section: "files", Item: f.Destination,
				Detail: "mode/owner", Dialect: "windows",
				Reason: "POSIX mode/owner not portable to NTFS ACLs"})
		}
		r.e.emit("provision.file", map[string]any{
			"destination": f.Destination, "status": "completed",
			"bytes": len(b), "sha256": fmt.Sprintf("%x", sha256.Sum256(b))})
	}
	if r.p.Identity.Autologin {
		// The unattend already seeds AutoLogon on fresh installs — this
		// keeps attach/reconfigure runs and hand-built images in parity.
		// The identity user is ensured, not assumed: an attach profile
		// can name an account the image never had, and autologon to a
		// missing user is a failed-logon loop. New-LocalUser with the
		// profile password (-NoPassword otherwise) + Administrators
		// mirrors the install-time identity.
		usr := r.p.Identity.Username
		pw := r.p.Identity.Password
		var mk strings.Builder
		mk.WriteString(`powershell -NoProfile -Command "if (-not (Get-LocalUser -Name '` + usr +
			`' -ErrorAction SilentlyContinue)) { `)
		if pw != "" {
			mk.WriteString(`New-LocalUser -Name '` + usr + `' -Password (ConvertTo-SecureString '` +
				pw + `' -AsPlainText -Force) -FullName '` + usr + `'`)
		} else {
			mk.WriteString(`New-LocalUser -Name '` + usr + `' -NoPassword`)
		}
		mk.WriteString(` | Out-Null; Add-LocalGroupMember -Group 'Administrators' -Member '` + usr + `'; ` +
			`Write-Output 'created' } else { Write-Output 'exists' }"`)
		if out, _, _ := sshExec(c, mk.String()+" 2>NUL"); strings.Contains(out, "created") {
			r.e.progress("provision", "identity user "+usr+" created (autologin)")
		}
		// DefaultPassword only when the profile carries one: a blank
		// value would lock the account into a failed-logon loop.
		wl := `HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon`
		cmds := []string{
			`reg add "` + wl + `" /v AutoAdminLogon /t REG_SZ /d 1 /f`,
			`reg add "` + wl + `" /v DefaultUserName /t REG_SZ /d "` + r.p.Identity.Username + `" /f`,
		}
		if pw := r.p.Identity.Password; pw != "" {
			cmds = append(cmds,
				`reg add "`+wl+`" /v DefaultPassword /t REG_SZ /d "`+pw+`" /f`)
		}
		ok := true
		for _, cmd := range cmds {
			if _, rc, _ := sshExec(c, cmd+" >NUL 2>&1"); rc != 0 {
				ok = false
			}
		}
		r.e.emit("provision.desktop", map[string]any{
			"autologin": true, "user": r.p.Identity.Username,
			"dm": "winlogon", "rc": map[bool]int{true: 0, false: 1}[ok]})
		if ok {
			r.e.progress("provision", "autologin configured for "+r.p.Identity.Username+" (winlogon)")
		} else {
			r.e.progress("provision", "autologin not applied (winlogon writes failed)")
		}
		// Server Core has no desktop shell — autologon lands on a
		// console, which is worth saying rather than implying glass.
		if out, _, _ := sshExec(c, `powershell -NoProfile -Command "`+
			`(Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion'`+
			` -Name InstallationType -ErrorAction SilentlyContinue).InstallationType" 2>NUL`); strings.Contains(out, "Core") {
			r.e.progress("provision",
				"Server Core has no desktop shell — autologon reaches a console, not a desktop")
		}
	}
	for i, cmd := range r.p.Provision.Commands {
		if !r.provCmdApplicable(cmd, i) {
			continue
		}
		if cmd.As != "" && cmd.As != "root" {
			r.e.progress("provision", cmd.Name+": 'as' ignored on Windows (session is already the install user)")
			r.recordSkip(provisionSkip{Section: "commands", Item: cmd.Name,
				Detail: "as", Dialect: "windows",
				Reason: "no runas — session is already the install user"})
		}
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "as": cmd.As, "status": "started",
			"index": i + 1, "total": len(r.p.Provision.Commands)})
		t0 := time.Now()
		out, rc, err := sshExec(c, cmd.Run)
		st := "completed"
		if err != nil || rc != 0 {
			st = "failed"
		}
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "rc": rc, "as": cmd.As, "status": st,
			"index": i + 1, "total": len(r.p.Provision.Commands),
			"durationMs": time.Since(t0).Milliseconds(),
			"output":     r.redact(tailLines(out, 10)),
			"truncated":  len(out) > len(tailLines(out, 10))})
		if st == "failed" {
			return fmt.Errorf("command %s failed (rc=%d)", cmd.Name, rc)
		}
	}
	return nil
}

// rosQ double-quotes a RouterOS string literal — ROS escapes the
// quote with a backslash inside double quotes.
func rosQ(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

// provisionRouterOS is the MikroTik CHR path — the guest shell is
// RouterOS CLI, not POSIX and not PowerShell: packages/sysctl/report
// themselves skipped (features are toggles, not installable units),
// identity lands via /system identity + /system clock, users via
// /user + /user ssh-keys import, services via /ip service, files via
// a throwaway HTTP server + /tool fetch pull (RouterOS can't mkdir —
// destinations land by basename in flash), and commands run as raw
// RouterOS syntax with env/as reported ignored.
func (r *runCtx) provisionRouterOS(ctx context.Context, c *ssh.Client) error {
	if r.p.Identity.Autologin {
		r.e.progress("provision",
			"identity.autologin declared but RouterOS has no desktop — console/Winbox only")
		r.recordSkip(provisionSkip{Section: "identity", Item: "autologin",
			Dialect: "routeros", Reason: "RouterOS guests are headless appliances — no display manager"})
	}
	if len(r.p.Provision.Packages) > 0 {
		r.e.progress("provision", "RouterOS bundles features — no package manager, skipping packages")
		r.recordSkip(provisionSkip{Section: "packages", Items: len(r.p.Provision.Packages),
			Dialect: "routeros", Reason: "RouterOS bundles features — no package manager"})
	}
	if len(r.p.Provision.Sysctl) > 0 {
		r.e.progress("provision", "sysctl ignored on RouterOS (/ip settings knobs out of scope)")
		r.recordSkip(provisionSkip{Section: "sysctl", Items: len(r.p.Provision.Sysctl),
			Dialect: "routeros", Reason: "sysctl not portable — /ip settings knobs out of scope"})
	}
	if len(r.p.Provision.Env) > 0 {
		r.e.progress("provision", "provision.env ignored on RouterOS (export prefix is POSIX syntax)")
		r.recordSkip(provisionSkip{Section: "env", Items: len(r.p.Provision.Env),
			Dialect: "routeros", Reason: "provision.env is a POSIX export prefix — not applied"})
	}
	if h := r.p.Identity.Hostname; h != "" {
		out, rc, _ := sshExec(c, "/system identity set name="+rosQ(h))
		if rc == 0 {
			r.e.progress("provision", "hostname: "+h)
		} else {
			r.e.progress("provision", "hostname "+h+" not applied: "+tailLines(out, 1))
		}
	}
	if tz := r.p.Locale.Timezone; tz != "" {
		out, rc, _ := sshExec(c, "/system clock set time-zone-name="+rosQ(tz))
		if rc == 0 {
			r.e.progress("provision", "timezone: "+tz)
		} else {
			r.e.progress("provision", "timezone "+tz+" not applied: "+tailLines(out, 1))
		}
	}
	for i, u := range r.p.Provision.Users {
		r.e.emit("provision.user", map[string]any{
			"name": u.Name, "status": "started",
			"index": i + 1, "total": len(r.p.Provision.Users)})
		// RouterOS groups: full/write/read — sudo or an admin-ish
		// group names full, declared groups map to write, bare to read.
		grp := "read"
		if u.Sudo {
			grp = "full"
		} else if len(u.Groups) > 0 {
			grp = "write"
		}
		for _, g := range u.Groups {
			if strings.EqualFold(g, "full") || strings.EqualFold(g, "administrators") ||
				strings.EqualFold(g, "wheel") {
				grp = "full"
			}
		}
		// /user add is upsert-safe via find — remove+add when present
		// keeps the run idempotent.
		cmd := ":if ( [/user print count-only where name=" + rosQ(u.Name) + "] = 0 ) do={ " +
			"/user add name=" + rosQ(u.Name) + " group=" + grp + " password=\"\" comment=\"quickprovision\" " +
			"} else={ /user set [find name=" + rosQ(u.Name) + "] group=" + grp + " }"
		out, rc, err := sshExec(c, cmd)
		st := "completed"
		if err != nil || rc != 0 {
			st = "failed"
		}
		// Key upload: RouterOS imports ssh keys from a file on its own
		// filesystem — push the .pub through stdin? No shell exists;
		// write via the same fetch path used for provision.files.
		if st == "completed" && u.Key != "" {
			if kerr := r.rosImportKey(c, u); kerr != nil {
				out += " key:" + kerr.Error()
				st = "failed"
			}
		}
		r.e.emit("provision.user", map[string]any{
			"name": u.Name, "rc": rc, "status": st,
			"index": i + 1, "total": len(r.p.Provision.Users),
			"output": r.redact(tailLines(out, 10))})
		if st == "failed" {
			return fmt.Errorf("user %s failed (rc=%d)", u.Name, rc)
		}
	}
	for _, svc := range r.p.Provision.Services {
		out, _, _ := sshExec(c,
			"/ip service set [find name="+rosQ(svc)+"] disabled=no")
		r.e.progress("provision", svc+" (ros): "+tailLines(out, 1))
	}
	// Files: a throwaway HTTP server hands each payload to the
	// guest's /tool fetch — slirp reaches the host at 10.0.2.2.
	if files := r.p.Provision.Files; len(files) > 0 {
		if err := r.rosPushFiles(c); err != nil {
			return err
		}
	}
	for i, cmd := range r.p.Provision.Commands {
		if !r.provCmdApplicable(cmd, i) {
			continue
		}
		if cmd.As != "" {
			r.e.progress("provision", cmd.Name+": 'as' ignored on RouterOS (session policy is group-based)")
			r.recordSkip(provisionSkip{Section: "commands", Item: cmd.Name,
				Detail: "as", Dialect: "routeros",
				Reason: "session policy is group-based — no per-command account"})
		}
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "as": cmd.As, "status": "started",
			"index": i + 1, "total": len(r.p.Provision.Commands)})
		t0 := time.Now()
		out, rc, err := sshExec(c, cmd.Run)
		st := "completed"
		if err != nil || rc != 0 {
			st = "failed"
		}
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "rc": rc, "as": cmd.As, "status": st,
			"index": i + 1, "total": len(r.p.Provision.Commands),
			"durationMs": time.Since(t0).Milliseconds(),
			"output":     r.redact(tailLines(out, 10)),
			"truncated":  len(out) > len(tailLines(out, 10))})
		if st == "failed" {
			return fmt.Errorf("command %s failed (rc=%d)", cmd.Name, rc)
		}
	}
	return nil
}

// rosFetch spins a one-shot HTTP server over the given payloads and
// runs /tool fetch on the guest — RouterOS has no scp/sftp/tee path;
// pulling over slirp's 10.0.2.2 is the only channel that exists.
func (r *runCtx) rosFetch(c *ssh.Client, payloads map[string][]byte, dst func(string) string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/f/", func(w http.ResponseWriter, req *http.Request) {
		b, ok := payloads[path.Base(req.URL.Path)]
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(b)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	for name := range payloads {
		out, rc, _ := sshExec(c,
			fmt.Sprintf("/tool fetch url=\"http://10.0.2.2:%d/f/%s\" dst-path=\"%s\" mode=http",
				port, name, dst(name)))
		if rc != 0 {
			return fmt.Errorf("fetch %s: %s", name, tailLines(out, 3))
		}
	}
	return nil
}

// rosImportKey uploads one user's authorized-key line as a .pub and
// imports it into /user ssh-keys — RouterOS's only key path.
func (r *runCtx) rosImportKey(c *ssh.Client, u ProvUser) error {
	name := "qp-" + u.Name + ".pub"
	err := r.rosFetch(c, map[string][]byte{name: []byte(u.Key + "\n")},
		func(string) string { return name })
	if err != nil {
		return err
	}
	out, rc, _ := sshExec(c,
		"/user ssh-keys import public-key-file="+rosQ(name)+
			" user="+rosQ(u.Name)+"; /file remove "+rosQ(name))
	if rc != 0 {
		return fmt.Errorf("ssh-keys import: %s", tailLines(out, 3))
	}
	return nil
}

// rosPushFiles transfers every provision.files payload through
// rosFetch — RouterOS cannot create directories from the CLI, so a
// destination with a path lands under its basename in flash and the
// run says so.
func (r *runCtx) rosPushFiles(c *ssh.Client) error {
	payloads := map[string][]byte{}
	bases := map[string]string{}
	for i, f := range r.p.Provision.Files {
		src := f.Source
		if !filepath.IsAbs(src) {
			src = filepath.Join(r.profileDir, src)
		}
		r.e.emit("provision.file", map[string]any{
			"destination": f.Destination, "index": i + 1,
			"total": len(r.p.Provision.Files), "status": "started"})
		b, err := os.ReadFile(src)
		if err != nil {
			r.e.emit("provision.file", map[string]any{
				"destination": f.Destination, "status": "failed",
				"error": "read source: " + err.Error()})
			return fmt.Errorf("provision file %s: %w", src, err)
		}
		r.warnSourceChanged(f.Destination, b)
		base := filepath.Base(f.Destination)
		payloads["qp-f"+strconv.Itoa(i)] = b
		bases["qp-f"+strconv.Itoa(i)] = base
		if base != f.Destination {
			r.e.progress("provision", f.Destination+
				": RouterOS has no mkdir — landing as "+base)
		}
	}
	if err := r.rosFetch(c, payloads, func(k string) string { return bases[k] }); err != nil {
		r.e.emit("provision.file", map[string]any{
			"status": "failed", "error": err.Error()})
		return err
	}
	for i, f := range r.p.Provision.Files {
		r.e.emit("provision.file", map[string]any{
			"destination": f.Destination, "index": i + 1,
			"total": len(r.p.Provision.Files), "status": "completed",
			"bytes":  len(payloads["qp-f"+strconv.Itoa(i)]),
			"sha256": fmt.Sprintf("%x", sha256.Sum256(payloads["qp-f"+strconv.Itoa(i)]))})
	}
	return nil
}

// windowsBanner/routerOSBanner classify the SSH server version
// string — pure so the matrix (OpenSSH_for_Windows, ROSSSH,
// vanilla OpenSSH) is unit-testable without a live client.
func windowsBanner(v string) bool {
	return strings.Contains(v, "OpenSSH_for_Windows")
}
func routerOSBanner(v string) bool {
	return strings.Contains(v, "ROSSSH")
}

// guestIsWindows detects Windows guests — the SSH banner says it
// outright (OpenSSH_for_Windows) on modern installs; the uname probe
// stays as fallback for banners that don't carry the marker.
func guestIsWindows(c *ssh.Client) bool {
	if windowsBanner(string(c.ServerVersion())) {
		return true
	}
	if guestIsRouterOS(c) {
		return false
	}
	_, rc, _ := sshExec(c, "uname -s")
	if rc == 0 {
		return false
	}
	// uname failed — could still be a RouterOS firmware with an
	// unexpected banner; its own CLI answers where POSIX can't.
	if _, rc2, _ := sshExec(c, "/system resource print"); rc2 == 0 {
		return false
	}
	return true
}

// guestIsRouterOS detects MikroTik CHR/router guests — their SSH
// daemon banners ROSSSH and uname doesn't exist there (a bare probe
// would misclassify them as Windows and route winget commands into
// the RouterOS CLI).
func guestIsRouterOS(c *ssh.Client) bool {
	return routerOSBanner(string(c.ServerVersion()))
}

// guestDialect resolves the guest's command dialect once per run —
// provision routes on it, verify compiles checks in it. "" means
// unprobed; the answer is cached because every verify check would
// otherwise re-run the uname probe.
func (r *runCtx) guestDialect(c *ssh.Client) string {
	r.detectMu.Lock()
	defer r.detectMu.Unlock()
	if r.dialect == "" {
		switch {
		case guestIsRouterOS(c):
			r.dialect = "routeros"
		case guestIsWindows(c):
			r.dialect = "windows"
		default:
			r.dialect = "posix"
		}
	}
	return r.dialect
}
