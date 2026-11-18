package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"golang.org/x/crypto/ssh"
	"io"
	"os"
	"os/exec"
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

// provision applies packages/services/files/commands over SSH. The
// package manager is detected on the guest — a guest without one
// gets a warning, not a failure (CirrOS has no apt).
func (r *runCtx) provision(ctx context.Context) error {
	c, err := r.dialSSH()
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
	r.installGuestAgent(c, priv)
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
// commands emit the same lifecycle shape as provision.file — a
// started record before exec, then completed|failed carrying
// rc/output/durationMs. Consumers keyed by `name` fold the pair into
// one row; the legacy single-shot record (rc, no status) still parses.
func (r *runCtx) provisionCommands(c *ssh.Client) error {
	for i, cmd := range r.p.Provision.Commands {
		run := cmd.Run
		effAs := "user"
		if cmd.As == "root" {
			effAs = "root"
		} else if cmd.As != "" {
			effAs = cmd.As
			run = "sudo -u " + shellQ(cmd.As) + " sh -c " + shellQ(cmd.Run)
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
	}
	return nil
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
}

// verify runs the profile's checks with a bounded-parallel scheduler
// (max 4 in flight over the multiplexed SSH connection). Dependencies
// must name earlier checks, so readiness resolves without a sort: a
// check whose needs didn't pass is "blocked", not failed — the run
// reports one root cause instead of ten phantom errors. Only
// failed/timed-out "required" checks fail the run; results are
// exported to verify-results.json as evidence.
func (r *runCtx) verify(ctx context.Context) error {
	if len(r.p.Verify) == 0 {
		r.e.progress("verify", "no checks declared")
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
		mu      sync.Mutex
		failed  []string
		warned  []string
	)
	remaining := len(r.p.Verify)
	for remaining > 0 {
		// Ready = all needs have a terminal status. Resolve blocked
		// checks inline; run the rest concurrently, capped at 4.
		var batch []int
		for i, chk := range r.p.Verify {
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
					Severity: sev, RC: -1,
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
					Severity: sev, RC: -1, Output: r.redact(chk.Run)})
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
				status[chk.Name] = "blocked"
				res := verifyRuns{
					Name: chk.Name, Status: "blocked", Severity: sev,
					BlockedBy: blockedBy, Attempts: 0, RC: -1, Matched: false,
				}
				results = append(results, res)
				r.e.emit("verify.result", map[string]any{
					"name": chk.Name, "status": "blocked", "pass": false,
					"severity": sev, "blockedBy": blockedBy,
					"index": i + 1, "total": len(r.p.Verify)})
				// Blocked never joins the failure list — the
				// dependency's own verdict already decides the run;
				// reporting the dep cascade as failures would hide
				// the root cause again.
				remaining--
				continue
			}
			batch = append(batch, i)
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
				mu.Lock()
				status[res.Name] = res.Status
				results = append(results, res)
				if res.Status == "failed" || res.Status == "timedOut" {
					if res.Severity == "required" {
						failed = append(failed, res.Name)
					} else {
						warned = append(warned, res.Name)
					}
				}
				mu.Unlock()
			}()
		}
		wg.Wait()
		remaining -= len(batch)
	}
	// Export evidence: one JSON row per check for diagnostics and the
	// run manifest — written even when checks failed (that's when the
	// evidence matters most).
	if b, err := json.MarshalIndent(results, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(r.artDir, "verify-results.json"), b, 0o644)
	}
	counts := map[string]int{}
	for _, s := range status {
		counts[s]++
	}
	r.e.emit("verify.summary", map[string]any{
		"total": len(r.p.Verify), "counts": counts,
		"failed": failed, "warned": warned})
	if len(failed) > 0 {
		return fmt.Errorf("checks failed: %s", strings.Join(failed, ", "))
	}
	return nil
}

// guestPlatform maps the profile's OS code to the platforms[]
// vocabulary — windows and macos are explicit, every other guest is
// POSIX-side and counts as linux.
func guestPlatform(osCode string) string {
	low := strings.ToLower(osCode)
	switch {
	case strings.Contains(low, "windows"):
		return "windows"
	case strings.Contains(low, "macos"):
		return "macos"
	default:
		return "linux"
	}
}

// metricCmd returns the guest command printing one number for a
// metric name, or "" for an unknown metric (validation rejects those).
func metricCmd(name string) string {
	switch name {
	case "cpu-count":
		return "nproc"
	case "mem-total-mb":
		return `free -m | awk '/^Mem:/ {print $2}'`
	case "mem-avail-mb":
		return `free -m | awk '/^Mem:/ {print $7}'`
	case "disk-free-pct":
		return `df -P / | awk 'NR==2 {gsub("%","",$5); print 100-$5}'`
	case "inode-free-pct":
		return `df -Pi / | awk 'NR==2 {gsub("%","",$5); print 100-$5}'`
	case "load1":
		return `cut -d' ' -f1 /proc/loadavg`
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

// verifyCmd compiles a typed check into the guest command it maps to.
// Everything is POSIX-sh + ubiquitous tools (systemctl, stat, bash
// /dev/tcp, curl); values are single-quoted so profiles can't inject
// shell metacharacters through parameters.
func verifyCmd(chk VerifyCheck) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	switch chk.Type {
	case "service":
		st := chk.State
		if st == "" {
			st = "active"
		}
		return "systemctl is-" + st + " --quiet " + q(chk.Service)
	case "file":
		cmd := "test -f " + q(chk.Path)
		if chk.Contains != "" {
			cmd += " && grep -q " + q(chk.Contains) + " " + q(chk.Path)
		}
		if chk.Mode != "" {
			cmd += " && test \"$(stat -c %a " + q(chk.Path) + ")\" = " + q(chk.Mode)
		}
		return cmd
	case "port":
		host := chk.Host
		if host == "" {
			host = "127.0.0.1"
		}
		return fmt.Sprintf("bash -c 'exec 3<>/dev/tcp/%s/%d'", host, chk.Port)
	case "http":
		url := chk.URL
		if url == "" {
			host := chk.Host
			if host == "" {
				host = "127.0.0.1"
			}
			url = fmt.Sprintf("http://%s:%d/", host, chk.Port)
		}
		return "curl -fsS -o /dev/null --max-time 15 " + q(url)
	case "metric":
		return metricCmd(chk.Metric)
	default:
		return chk.Run
	}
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
	guestCmd := verifyCmd(chk)
	expected := chk.Expect
	if chk.Type == "metric" {
		expected = chk.Op + " " + strconv.FormatFloat(chk.Value, 'f', -1, 64)
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		out, rc, execErr = sshExecDeadline(c, guestCmd, timeout)
		timedOut = errors.Is(execErr, errSSHDeadline)
		if chk.Type == "metric" {
			v, perr := strconv.ParseFloat(
				strings.Fields(strings.TrimSpace(out))[0], 64)
			matched = perr == nil && cmpOp(v, chk.Op, chk.Value)
		} else {
			matched = chk.Expect == "" || strings.Contains(out, chk.Expect)
		}
		pass = execErr == nil && rc == 0 && matched
		if pass {
			break
		}
		if attempt < attempts {
			time.Sleep(time.Second)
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
		Output: r.redact(tailLines(out, 5)),
	}
	// AUT-VER-003: structured verdict — consumers distinguish exec
	// failure, timeout and expect-mismatch without parsing output.
	r.e.emit("verify.result", map[string]any{
		"name": chk.Name, "status": st, "pass": pass, "rc": rc,
		"type":     chk.Type,
		"severity": sev, "expected": expected, "matched": matched,
		"attempts": attempts, "timedOut": timedOut,
		"durationMs": res.Duration,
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
	// AUT-EVI-001: the sealed artifact inventory as a structured
	// event — consumers render an evidence browser without scanning
	// the filesystem or parsing SHA256SUMS themselves.
	r.emitArtifactsManifest(true)
	// QP-OBS-006: a human-readable run summary alongside the
	// machine-readable manifest — interpretable without opening
	// every log.
	writeRunSummary(r, manifest, snapErr)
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
	case name == "summary.txt":
		return "summary"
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
		}
		r.e.emit("provision.file", map[string]any{
			"destination": f.Destination, "status": "completed",
			"bytes": len(b), "sha256": fmt.Sprintf("%x", sha256.Sum256(b))})
	}
	for i, cmd := range r.p.Provision.Commands {
		if cmd.As != "" && cmd.As != "root" {
			r.e.progress("provision", cmd.Name+": 'as' ignored on Windows (session is already the install user)")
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

// guestIsWindows sniffs the guest shell: POSIX guests answer `uname`,
// Windows OpenSSH (PowerShell or cmd) fails it.
func guestIsWindows(c *ssh.Client) bool {
	_, rc, _ := sshExec(c, "uname -s")
	return rc != 0
}
