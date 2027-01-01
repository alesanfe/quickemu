package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"golang.org/x/crypto/ssh"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// runner_phases.go: SSH reconfigure, cloud-init wait and the
// provision.* phases (packages/services/files/commands/users/sysctl).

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
	return sshDialAuth(r.sshPort, r.prov.sshUser(r.p), ssh.PublicKeys(r.kp.signers...))
}

// dialSSHWait is dialSSH with bounded retries. wait-ssh passing
// proves sshd answers eventually — not that every individual
// handshake lands inside the 5s dial budget: a freshly booted guest
// (Windows most of all, with first-boot update/orchestrator noise)
// can stall or drop single handshakes under host load, and one
// transitory timeout must not kill a run that cost an hour of
// install work. The reconnect-after-reboot loop already retries the
// same way; the phase-entry dials now match it.
func (r *runCtx) dialSSHWait(ctx context.Context, window time.Duration) (*ssh.Client, error) {
	deadline := time.Now().Add(window)
	for {
		c, err := r.dialSSH()
		if err == nil {
			return c, nil
		}
		if time.Now().After(deadline) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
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
	c, err := r.dialSSHWait(ctx, time.Minute)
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
	r.ensureGuestDNS(c, priv)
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
	// OEM-style convergence: the XDG user dirs exist before first
	// login, so the xdg-dirs envCheck is pass/fail evidence rather
	// than a permanent n/a on freshly provisioned desktops.
	r.precreateXdgDirs(c, priv)
	cerr := r.provisionCommands(ctx, c, priv)
	// Last of all: scrub leftovers ANY earlier step created —
	// package installs can drop .ucf-dist/.dpkg-new conffile
	// backups, so cleaning before them proved nothing.
	r.normalizeGuestFiles(c, priv)
	return cerr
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
			" || echo " + shellQ(h) + " > /etc/hostname; }" +
			" && { [ \"$(uname -s)\" = Linux ] && echo " + shellQ(h) + " > /etc/hostname; true; }; }"
		out, rc, _ := sshExec(c, priv+"sh -c "+shellQ(cmd)+" 2>&1")
		if rc == 0 {
			r.e.progress("provision", "hostname: "+h)
			// Read-back: the write must survive on disk, not just apply
			// to the live kernel name — void's boot-time re-read of
			// /etc/hostname once reverted a write the pipeline believed
			// landed, and the failure only surfaced post-reboot as an
			// acceptance mystery. Log the on-disk state so the events
			// stream carries decisive evidence either way.
			verify := "printf 'etc-hostname=%s rccfg=%s running=%s' " +
				"\"$(cat /etc/hostname 2>/dev/null)\" " +
				"\"$(grep '^hostname=' /etc/rc.conf 2>/dev/null | tail -1)\" " +
				"\"$(uname -n)\""
			if vout, _, verr := sshExec(c, priv+"sh -c "+shellQ(verify)+" 2>&1"); verr == nil {
				r.e.progress("provision", "hostname readback: "+tailLines(vout, 1))
			}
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
	c, err := r.dialSSHWait(ctx, time.Minute)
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
