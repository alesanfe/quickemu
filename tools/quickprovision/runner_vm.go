package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// runner_vm.go: runCtx VM lifecycle — resource resolve, lock
// acquire, QEMU launch, serial waiters and post-install reboot
// handling.

func (r *runCtx) resolve() error {
	if r.vmDir != "" && r.opID == "" {
		if id, err := opNew(r.vmDir, r.vmName); err == nil {
			r.opID = id
		}
	}
	// B-002: pin the resolution — a "latest"/empty release resolves
	// to the concrete cell the variants API reports, so a resumed or
	// replayed campaign never re-resolves a moving alias. Best-effort:
	// an unresolvable probe records the request only.
	req := r.p.System.Release
	resRel, resEd, resArch := r.resolveVariant(req)
	r.resolvedRelease, r.resolvedEdition, r.resolvedArch = resRel, resEd, resArch
	r.e.emit("plan.resolved", map[string]any{
		"conf": r.confPath, "sshPort": r.sshPort,
		// AUT-STA-004/005: the ops-journal id + VM dir let consumers
		// poll `status` for THIS run without waiting for
		// run.completed to reveal the layout.
		"vmDir": r.vmDir, "opId": r.opID,
		"steps":            planSteps(r.prov, r.p),
		"requestedRelease": req, "requestedEdition": r.p.System.Edition,
		"resolvedRelease": resRel, "resolvedEdition": resEd,
		"resolvedArch": resArch})
	return nil
}

// resolveVariant asks `quickget --variants <os> <release>` which
// concrete cell the requested pin materialises into — the domain
// boundary for latest/empty aliases, so the runner never re-derives
// release resolution. Returns ""s when the probe fails or the entry
// resolves no matching row.
func (r *runCtx) resolveVariant(release string) (rel, ed, arch string) {
	bin, err := qelib.FindTool("quickget")
	if err != nil {
		return "", "", ""
	}
	args := []string{"--variants", r.p.System.OS}
	if release != "" {
		args = append(args, release)
	}
	out, err := exec.Command(bin, args...).Output()
	if err != nil {
		return "", "", ""
	}
	var env struct {
		Data struct {
			Variants []struct {
				Release   string `json:"release"`
				Edition   string `json:"edition"`
				Arch      string `json:"arch"`
				Available bool   `json:"available"`
			} `json:"variants"`
		} `json:"data"`
	}
	if json.Unmarshal(out, &env) != nil {
		return "", "", ""
	}
	wantEd := r.p.System.Edition
	wantArch := r.p.System.Arch
	if wantArch == "" {
		wantArch = "amd64"
	}
	for _, v := range env.Data.Variants {
		if !v.Available {
			continue
		}
		if wantEd != "" && v.Edition != wantEd {
			continue
		}
		if v.Arch != "" && v.Arch != wantArch {
			continue
		}
		return v.Release, v.Edition, v.Arch
	}
	return "", "", ""
}

// emitIdentity publishes the ops-journal identity as soon as it is
// known. plan.resolved carries it for pre-existing VMs; for fresh
// quickget downloads the VM dir only materialises in acquire(), and
// on resume the journal id comes from state.json — both cases emit
// run.identity so status pollers never wait for run.completed.
func (r *runCtx) emitIdentity() {
	if r.vmDir == "" || r.opID == "" {
		return
	}
	r.e.emit("run.identity", map[string]any{
		"vmDir": r.vmDir, "opId": r.opID})
}

// acquire pulls the OS image via quickget — sibling binary, same
// trust/hash pipeline a manual download would take.
func (r *runCtx) acquire(ctx context.Context) error {
	// macos-recovery needs the full-installer payload pieces in the VM
	// dir — the recovery image's SharedSupport ships empty. The env
	// flag tells quickget to pull them from Apple's sucatalog.
	macPayload := r.prov.id() == "macos-recovery"
	if r.confPath != "" {
		r.e.progress("acquire-image", "reusing existing "+r.confPath)
		if r.vmDir != "" && r.opID == "" {
			if id, err := opNew(r.vmDir, r.vmName); err == nil {
				r.opID = id
			}
		}
		// Conf reuse skips the quickget pipeline entirely — a VM dir
		// handed to macos-recovery may still lack the payload, so
		// fill it with a --no-conf pass that leaves the conf alone.
		if macPayload {
			if err := r.acquireMacPayload(ctx); err != nil {
				return err
			}
		}
		r.emitIdentity()
		return nil
	}
	// --cache routes the ISO fetch through the shared dl cache —
	// back-to-back provisions of the same release dedupe the download
	// instead of re-pulling gigabytes per run. --arch is mandatory:
	// without it quickget resolves the host-default amd64 image even
	// for arm64 profiles, so aarch64 guests silently ran x86_64
	// (cpu-arch envCheck caught it — uname -m reported x86_64).
	args := []string{"--disable-unattended", "--cache",
		"--arch", normArch(r.p.System.Arch),
		r.p.System.OS, r.p.System.Release}
	if r.p.System.Edition != "" {
		args = append(args, r.p.System.Edition)
	}
	var env []string
	if macPayload {
		env = []string{"QE_MACOS_PAYLOAD=1"}
	}
	// Flaky mirrors stall mid-body (stall-watchdog cuts at 60s, and a
	// run of bad connections still ends in exit 1) — the staged .part
	// survives in the VM dir, so a whole-step retry RESUMES rather
	// than restarting the download.
	var err error
	for attempt := 1; ; attempt++ {
		err = toolRunEnv(ctx, r.workdir, "quickget", env, func(line string) {
			if strings.Contains(line, "%") || strings.Contains(line, "Downloading") {
				r.e.progress("acquire-image", line)
			}
		}, args...)
		if err == nil || attempt == 3 {
			break
		}
		r.e.progress("acquire-image",
			fmt.Sprintf("quickget attempt %d failed (%v) — retrying, .part resumes", attempt, err))
		time.Sleep(5 * time.Second)
	}
	if err != nil {
		return fmt.Errorf("quickget: %w", err)
	}
	confPath, vmDir, vmName, err := findVMConf(r.workdir)
	if err != nil {
		return err
	}
	r.confPath, r.vmDir, r.vmName = confPath, vmDir, vmName
	r.e.setVM(vmName, vmDir)
	// artifacts move next to the real VM dir now that it exists
	newArt := filepath.Join(vmDir, ".quickprovision", r.runID)
	if r.artDir != newArt {
		os.MkdirAll(newArt, 0o755)
		relocateRunKeys(r.kp, r.artDir, newArt)
		r.artDir = newArt
		r.e.close()
		r.e = newEmitter(r.runID, vmName, vmDir, r.artDir, false)
	}
	if id, err := opNew(vmDir, vmName); err == nil {
		r.opID = id
	}
	r.emitIdentity()
	if r.p.Machine.DiskSize != "" {
		_ = confSet(r.confPath, map[string]string{"disk_size": r.p.Machine.DiskSize})
	}
	// machine.ram/cpu_cores must reach the conf or the launch ignores
	// them entirely — a profile that says ram="2G" still spawned 4G
	// guests and died on RAM-starved hosts (seen on the obsd/nbsd/
	// gento batch: every launch-install failed "ram=4G exceeds
	// available memory" with the profile's 2G never consulted).
	if r.p.Machine.RAM != "" {
		_ = confSet(r.confPath, map[string]string{"ram": r.p.Machine.RAM})
	}
	if r.p.Machine.CPUs > 0 {
		_ = confSet(r.confPath, map[string]string{
			"cpu_cores": fmt.Sprintf("%d", tcgFloorCPUs(r))})
	}
	return nil
}

// acquireMacPayload fills the full-installer payload into an existing
// VM dir on the conf-reuse path: `quickget --no-conf` reruns the
// download pipeline, skips pieces already on disk (RecoveryImage.img
// included) and leaves the conf the caller handed us untouched.
func (r *runCtx) acquireMacPayload(ctx context.Context) error {
	r.e.progress("acquire-image",
		"macOS: checking full-installer payload pieces")
	// quickget-vm directly: the CLI's get passthrough has no --dir
	// flag, and on conf-reuse the payload must land in the VM dir the
	// conf actually points at, not the default macos-<release> name.
	return toolRunEnv(ctx, r.workdir, "quickget-vm",
		[]string{"QE_MACOS_PAYLOAD=1"}, func(line string) {
			if strings.Contains(line, "Downloading") || strings.Contains(line, "payload") {
				r.e.progress("acquire-image", line)
			}
		}, "get", "macos", r.p.System.Release,
		"--no-conf", "--dir", r.vmDir)
}

// launch starts the VM headless — quickemu spawns qemu detached and
// exits, the .pid/qmp/serial sockets are the observable handles.
func (r *runCtx) launch(ctx context.Context) error {
	// QP-OBS-003: record the EFFECTIVE boot wiring — what the conf
	// actually hands the kernel after every prepare/reconfigure edit,
	// not what the profile requested. Empty on the second launch is
	// itself evidence the installer keys were dropped.
	r.e.progress("launch", fmt.Sprintf(
		"boot wiring: kernel=%q initrd=%q args=%q",
		confGet(r.confPath, "kernel"), confGet(r.confPath, "initrd"),
		confGet(r.confPath, "boot_args")))
	var stdout, stderr string
	err := error(nil)
	// The RAM guard is transient by nature — host memory pressure
	// comes and goes with whatever else runs — yet a single refusal
	// used to kill hours-long pipelines: ubuntustudio completed a
	// 71-minute install and then died at launch-installed because a
	// parallel workload dipped available memory below ram= for one
	// moment. Retry the guard signature with backoff for a bounded
	// window; every other launch failure stays fatal on first sight.
	const memGuardRetryWindow = 15 * time.Minute
	memDeadline := time.Now().Add(memGuardRetryWindow)
	backoff := 20 * time.Second
	// QP_MEMRETRY_BACKOFF_SEC overrides the initial backoff — the
	// pipeline tests cannot afford real 20s+ waits (same escape
	// hatch as QP_BOOT_PROBE_SEC).
	if v := os.Getenv("QP_MEMRETRY_BACKOFF_SEC"); v != "" {
		if n, perr := strconv.Atoi(v); perr == nil && n >= 0 {
			backoff = time.Duration(n) * time.Second
		}
	}
	vncRetries := 0
	for attempt := 1; ; attempt++ {
		stdout, stderr, err = toolOutStreams(ctx, "quickemu", "--vm", r.confPath)
		// Persist the FULL launcher output — stdout carries the boot
		// banner, stderr the real qemu diagnostics. Append mode keeps
		// every launch of a multi-boot run (install + installed) in one
		// chronological log; the 8-line error tail alone left "qemu died
		// on start" undiagnosable.
		if lerr := appendFile(filepath.Join(r.artDir, "launch.log"),
			fmt.Sprintf("=== quickemu --vm %s @ %s ===\n--- stdout ---\n%s\n--- stderr ---\n%s\n",
				r.confPath, time.Now().UTC().Format(time.RFC3339),
				stdout, stderr)); lerr != nil {
			r.e.progress("launch", fmt.Sprintf("launch.log write: %v", lerr))
		}
		if err == nil {
			break
		}
		detail := stderr
		if strings.TrimSpace(detail) == "" {
			detail = stdout
		}
		// VNC display collision — vnc_listen was scanned when the conf
		// was written and stays frozen across reuses, and even a fresh
		// scan races another VM's bind (TOCTOU): deepin's reused conf
		// pinned :0 while an e2e-test qemu took 5900, so every launch
		// died in seconds. Rescan against the live port table and
		// retry with the fresh display — each attempt rescans, so the
		// retry converges as long as any display is free.
		if strings.Contains(detail, "Failed to find an available port") &&
			vncRetries < 4 && confGet(r.confPath, "vnc_listen") != "" {
			vncRetries++
			fresh := freeVNCDisplay()
			r.e.progress("launch", fmt.Sprintf(
				"VNC display collision — rescanning, trying %s (attempt %d)",
				fresh, vncRetries))
			_ = confSet(r.confPath, map[string]string{"vnc_listen": fresh})
			continue
		}
		if !strings.Contains(detail, "exceeds available memory") ||
			time.Now().After(memDeadline) {
			// The launcher's failure envelope holds the real reason
			// (qemu stderr, missing firmware, RAM guard) — an exit
			// status alone leaves triage blind. stderr carries it;
			// fall back to stdout when stderr is empty.
			return fmt.Errorf("quickemu --vm: %w: %s", err, tailLines(detail, 8))
		}
		r.e.progress("launch", fmt.Sprintf(
			"RAM guard — host memory tight, retrying in %s (attempt %d, window %s)",
			backoff, attempt, memGuardRetryWindow))
		select {
		case <-ctx.Done():
			return fmt.Errorf("quickemu --vm: %w: %s", err, tailLines(detail, 8))
		case <-time.After(backoff):
		}
		if backoff < 2*time.Minute {
			backoff *= 2
		}
	}
	// wait for the pidfile/sockets to materialise — and remember the
	// pid WE spawned: a stale quickprovision sharing the VM must never
	// signal a qemu a newer run just launched under the same pidfile.
	deadline := time.Now().Add(launchWait)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(r.vmDir, r.vmName+".pid")); err == nil {
			r.qemuPID.Store(int64(readPidFile(r.vmDir, r.vmName)))
			if r.ser == nil {
				r.ser = &serialTap{}
			}
			// The log file is opened HERE, synchronously — inside the
			// goroutine its creation races the end of a short-circuiting
			// run (or a test's TempDir cleanup): an OpenFile landing
			// between RemoveAll's scan and the final rmdir leaves the
			// directory non-empty.
			logPath := filepath.Join(r.artDir, "serial.log")
			if fh, err := os.OpenFile(logPath,
				os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err != nil {
				r.e.progress("serial", "serial log open: "+err.Error())
			} else {
				go tailSerial(ctx, qelib.SockPath(r.vmDir, r.vmName, qelib.SockSerial),
					fh, r.e, r.ser)
			}
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("VM did not start (no pidfile after 60s)")
}

// bootProbeWait is the settle window launch-ended runs observe before
// recording boot evidence — QP_BOOT_PROBE_SEC overrides it (0 records
// the evidence snapshot immediately).
const bootProbeWait = 60 * time.Second

// bootProbe upgrades launch-ended runs (visual, appliance-image) from
// "the spawn returned" to real boot evidence: after a settle window
// it records whether qemu is still alive, what QMP query-status says,
// and how many bytes the serial capture produced — written to
// boot-evidence.json in the artifact dir. A qemu that already exited
// means the media never booted: that IS a failure, not a pass.
// Graphical boots often emit no serial bytes — serialBytes=0 is
// recorded honestly, not treated as failure.
func (r *runCtx) bootProbe(ctx context.Context) error {
	// QP_BOOT_PROBE=0 opts out entirely — hermetic pipeline tests stub
	// the pidfile with a reaped pid and have no real VM to observe.
	if os.Getenv("QP_BOOT_PROBE") == "0" {
		return nil
	}
	wait := bootProbeWait
	if s := os.Getenv("QP_BOOT_PROBE_SEC"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 0 {
			wait = time.Duration(n) * time.Second
		}
	}
	r.e.progress("launch", fmt.Sprintf("boot probe: settling %v", wait))
	// Poll during the settle window — a qemu that dies early fails
	// fast instead of burning the whole budget on dead media.
	pid := int(r.qemuPID.Load())
	deadline := time.Now().Add(wait)
	for {
		if pid > 0 && !pidAlive(pid) {
			break
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	alive := pid > 0 && pidAlive(pid)
	ev := map[string]any{
		"waitedSec": int(wait.Seconds()), "qemuPid": pid, "qemuAlive": alive,
		"qmpStatus": qmpStatus(ctx,
			qelib.SockPath(r.vmDir, r.vmName, qelib.SockQMP)),
	}
	serialPath := filepath.Join(r.artDir, "serial.log")
	if b, err := os.ReadFile(serialPath); err == nil {
		ev["serialBytes"] = len(b)
		tail := string(b)
		if len(tail) > 2048 {
			tail = tail[len(tail)-2048:]
		}
		ev["serialTail"] = tail
	} else {
		ev["serialBytes"] = 0
	}
	// Framebuffer evidence: a launched installer/desktop that drew on
	// screen is stronger proof than a live pid — blank/dead display is
	// recorded honestly (drawn=false), never fatal to the probe.
	if st := r.screenEvidence("boot"); st != nil {
		ev["screen"] = st
	}
	if js, err := json.MarshalIndent(ev, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(r.artDir, "boot-evidence.json"),
			append(js, '\n'), 0o644)
	}
	if pid > 0 && !alive {
		return fmt.Errorf("boot probe: qemu pid %d exited within %v — "+
			"media did not boot (see %s)", pid, wait,
			filepath.Join(r.artDir, "boot-evidence.json"))
	}
	r.e.progress("launch", fmt.Sprintf(
		"boot probe: qemu alive=%v qmp=%v serial=%dB",
		alive, ev["qmpStatus"], ev["serialBytes"]))
	return nil
}

// qmpStatus runs the minimal QMP handshake against the VM's monitor
// socket and returns query-status ("running"/"paused"/"shutdown"…),
// or "" when the socket or handshake fails — absence is evidence of
// its own, never fatal to the probe.
func qmpStatus(ctx context.Context, path string) string {
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return ""
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 8192)
	if _, err := conn.Read(buf); err != nil { // greeting
		return ""
	}
	if _, err := fmt.Fprintf(conn, `{"execute":"qmp_capabilities"}`+"\n"); err != nil {
		return ""
	}
	if _, err := conn.Read(buf); err != nil {
		return ""
	}
	if _, err := fmt.Fprintf(conn, `{"execute":"query-status"}`+"\n"); err != nil {
		return ""
	}
	n, err := conn.Read(buf)
	if err != nil {
		return ""
	}
	var resp struct {
		Return struct {
			Status string `json:"status"`
		} `json:"return"`
	}
	if json.Unmarshal(buf[:n], &resp) != nil {
		return ""
	}
	return resp.Return.Status
}

// launchEnded reports whether the provider's run terminates at the
// launch step (visual hand-over, self-completing appliance) — the
// only shape where a post-launch boot probe belongs.
func launchEnded(prov provider) bool {
	if prov.interactive() {
		return true
	}
	if s, ok := prov.(selfCompleter); ok {
		return s.selfCompletes()
	}
	return false
}

// awaitInstall: most answer files end the install by powering the
// guest off, making completion a plain qemu exit — no OCR, no serial
// scraping needed for the control flow (serial is still captured for
// diagnostics). Providers whose installer reboots instead declare a
// "serial:<regex>" completion mode: the run watches the captured
// serial log for the finished marker, then kills the guest itself —
// a guest reboot at that point would re-enter the installer kernel
// and wipe the disk it just wrote.
func (r *runCtx) awaitInstall(ctx context.Context) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	// Providers that type into the guest over the serial console
	// (archlinux pacstrap) drive the install themselves.
	var err error
	if d, ok := r.prov.(serialDriver); ok {
		err = d.driveInstall(ctx, r)
	} else {
		switch c := r.prov.completion(); c.kind {
		case completeSerial:
			err = r.awaitSerialMarker(ctx, c.serialRegex, timeout)
		case completeWebhook:
			err = r.awaitWebhook(ctx, timeout)
		default:
			err = r.awaitPoweroff(ctx, timeout)
		}
	}
	// Some installers power off on failure exactly like on success
	// (anaconda's non-interactive abort). The provider's failRegex
	// rescans serial.log so that false completion becomes a real
	// error while the serial tail is still fresh evidence.
	if err == nil {
		if c := r.prov.completion(); c.failRegex != "" {
			if line := serialFailLine(r.artDir, c.failRegex); line != "" {
				err = fmt.Errorf("installer aborted — serial reports: %s",
					line)
			}
		}
	}
	// QP-OBS-007: a bare "timed out" is undebuggable — attach the last
	// guest-visible activity (serial tail + seed requests) so the
	// failure report shows where the install actually stalled.
	if err != nil && ctx.Err() == nil {
		diag := r.installDiagnostics()
		// AUT-DIA-001: structured diagnostics precede run.failed so
		// consumers render sections instead of parsing prose. The
		// human-readable blob stays in the error for legacy readers.
		r.e.emit("run.diagnostics", diag.data)
		r.diagDone = true
		return fmt.Errorf("%w\n%s", err, diag.text)
	}
	return err
}

// installDiag bundles the structured event payload with the legacy
// prose rendering of the same evidence.
type installDiag struct {
	data map[string]any
	text string
}

// installDiagnostics summarizes the last guest-visible activity for
// failure reports: a screendump, the tail of the serial console and
// the last seed HTTP requests the guest made.
func (r *runCtx) installDiagnostics() installDiag {
	screenshot := r.captureScreen()
	var b strings.Builder
	data := map[string]any{
		"reason": "install-failed",
		"phase":  "await-install",
		"serial": map[string]any{
			"path": "serial.log",
		},
		"seed": map[string]any{
			"path": "http.log",
		},
		"screenshots": []any{},
		"errors":      []any{},
	}
	if screenshot != "" {
		data["screenshots"] = []any{map[string]any{
			"path":       screenshot,
			"capturedAt": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		}}
	}
	if raw, err := os.ReadFile(filepath.Join(r.artDir, "serial.log")); err == nil {
		lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
		truncated := len(lines) > 6
		if truncated {
			lines = lines[len(lines)-6:]
		}
		data["serial"].(map[string]any)["tail"] = r.redact(tailLines(strings.Join(lines, "\n"), 6))
		data["serial"].(map[string]any)["truncated"] = truncated
		b.WriteString("last serial output:\n")
		for _, l := range lines {
			if l = r.redact(strings.TrimSpace(l)); l != "" {
				b.WriteString("  " + l + "\n")
			}
		}
	} else {
		data["errors"] = append(data["errors"].([]any), "serial.log: "+err.Error())
	}
	if raw, err := os.ReadFile(filepath.Join(r.artDir, "http.log")); err == nil {
		lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
		truncated := len(lines) > 4
		if truncated {
			lines = lines[len(lines)-4:]
		}
		if len(lines) > 0 {
			data["seed"].(map[string]any)["tail"] = r.redact(tailLines(strings.Join(lines, "\n"), 4))
			data["seed"].(map[string]any)["truncated"] = truncated
			b.WriteString("last seed requests:\n")
			for _, l := range lines {
				b.WriteString("  " + r.redact(l) + "\n")
			}
		}
	} else {
		data["errors"] = append(data["errors"].([]any), "http.log: "+err.Error())
	}
	return installDiag{data: data, text: strings.TrimRight(b.String(), "\n")}
}

// captureScreen grabs a QMP screendump (PPM) of the guest display
// into artDir — visual evidence for interactive installs (QP-INF-008)
// and a last-resort diagnostic when the serial console goes silent.
// Best-effort: every failure is ignored because the VM may already
// be gone or the display headless. Returns the artifact-relative
// filename on success, "" otherwise.
func (r *runCtx) captureScreen() string {
	if r.vmDir == "" || r.vmName == "" {
		return ""
	}
	conn, err := net.DialTimeout("unix",
		qelib.SockPath(r.vmDir, r.vmName, qelib.SockQMP), 2*time.Second)
	if err != nil {
		return ""
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	rd := bufio.NewReader(conn)
	if _, err := rd.ReadBytes('\n'); err != nil { // QMP greeting
		return ""
	}
	send := func(cmd string) bool {
		if _, err := conn.Write([]byte(cmd + "\n")); err != nil {
			return false
		}
		_, err := rd.ReadBytes('\n')
		return err == nil
	}
	if !send(`{"execute":"qmp_capabilities"}`) {
		return ""
	}
	name := "screen-" + time.Now().UTC().Format("20060102-150405") + ".ppm"
	out := filepath.Join(r.artDir, name)
	if send(`{"execute":"screendump","arguments":{"filename":` +
		strconv.Quote(out) + `}}`) {
		// AUT-EVI-007: the screenshot path rides the progress event so
		// consumers get a direct action, not just log text.
		r.e.emit("step.progress", map[string]any{
			"step": "await-install", "message": "screenshot saved",
			"screenshot": name})
		return name
	}
	return ""
}

// serialAbortScan builds the fatal-output scan hook for the poweroff
// wait: kernel panics (same signature fatalSerialRe catches on the
// serial-marker path) plus the provider's abortRegex — installer-crash
// markers that leave the guest sitting at an interactive prompt
// neither powering off nor finishing. Incremental: each poll scans
// only the bytes appended since the previous one.
func (r *runCtx) serialAbortScan() func() string {
	log := filepath.Join(r.artDir, "serial.log")
	var abort *regexp.Regexp
	if r.prov != nil {
		if pat := r.prov.completion().abortRegex; pat != "" {
			if re, err := regexp.Compile(pat); err == nil {
				abort = re
			}
		}
	}
	var off int64
	lineOf := func(b []byte, abs int64) string {
		start := abs
		for start > 0 && b[start-1] != '\n' {
			start--
		}
		end := abs
		for end < int64(len(b)) && b[end] != '\n' {
			end++
		}
		return r.redact(strings.TrimSpace(string(b[start:end])))
	}
	return func() string {
		b, err := os.ReadFile(log)
		if err != nil || int64(len(b)) <= off {
			return ""
		}
		chunk := b[off:]
		base := off
		off = int64(len(b))
		if abort != nil {
			if loc := abort.FindIndex(chunk); loc != nil {
				return "installer crashed — serial reports: " +
					lineOf(b, base+int64(loc[0]))
			}
		}
		if loc := fatalSerialRe.FindIndex(chunk); loc != nil {
			return "guest fatal on serial: " +
				lineOf(b, base+int64(loc[0]))
		}
		return ""
	}
}

// awaitPoweroff is the completePoweroff wait plus the dwell floor —
// split out so awaitInstall can attach diagnostics uniformly.
func (r *runCtx) awaitPoweroff(ctx context.Context, timeout time.Duration) error {
	// completePoweroff trusts the guest's own shutdown as the
	// completion signal — but a guest that dies seconds after
	// boot (bad kernel args, kernel panic, killed qemu) produces
	// the same nil. Nothing installs in under half a minute, so
	// floor the dwell: an early exit is a boot/install failure,
	// not a completed install (QP-COMP-003).
	//
	// Two guards, because "qemu pid gone" cannot tell a guest
	// poweroff (install done) from an external kill/crash:
	//  1. qemuAbnormalExit reads the QEMU log — a host-side signal
	//     kill leaves "terminating on signal N"; a guest poweroff
	//     exits the main loop and leaves no such line. This catches
	//     kills at ANY age, not just sub-30s ones.
	//  2. The dwell floor measures from installLaunchedAt (persisted
	//     in state.json), not from this call — a resumed run re-enters
	//     here long after launch-install, so entry-time would read ~0
	//     and false-fail "too early" on a legitimately completed
	//     install.
	if err := waitPIDGoneScan(ctx, r.e, r.vmDir, r.vmName, timeout,
		r.serialAbortScan()); err != nil {
		return err
	}
	if why := qemuAbnormalExit(r.vmDir, r.vmName); why != "" {
		return fmt.Errorf("install VM exited abnormally (%s) — "+
			"not a guest poweroff; install completion unconfirmed", why)
	}
	dwell := r.prov.completion().minDwell
	if dwell <= 0 {
		dwell = minPoweroffDwell
	}
	if d := r.installElapsed(); d < dwell {
		return fmt.Errorf("guest powered off %.0fs into the install — "+
			"too early to be a completed install (boot failure or crash?)",
			d.Seconds())
	}
	return nil
}

// installElapsed is the wall-clock window the install QEMU was alive,
// measured from the persisted launch-install timestamp. Falls back to
// run creation for state files written before the field existed —
// createdAt always precedes the install, so it can only over-state
// the window (the safe direction for a minimum floor).
func (r *runCtx) installElapsed() time.Duration {
	base := r.installLaunchedAt
	if base.IsZero() {
		base = r.createdAt
	}
	if base.IsZero() {
		return minPoweroffDwell
	}
	return time.Since(base)
}

// qemuAbnormalExit reports how the install QEMU died abnormally by
// scanning its own log — "terminating on signal N" is QEMU's stderr
// line when the HOST kills it (SIGTERM/SIGKILL/SIGSEGV…). A guest
// poweroff ends QEMU's main loop instead and leaves no such line.
// The .log is not in the reaper's cleanup set, so it survives the
// process exit and resume. Returns "" for a clean poweroff or a
// missing/unreadable log.
func qemuAbnormalExit(vmDir, vm string) string {
	b, err := os.ReadFile(filepath.Join(vmDir, vm+".log"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, "terminating on signal") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// minPoweroffDwell is the shortest plausible install→poweroff window.
// Real installs take minutes; sub-30s exits are boot failures, not
// completions. Generous on purpose — the floor exists to catch
// instant crashes, not to race legitimate fast installs. A var (not
// const) so tests can shrink it.
var minPoweroffDwell = 30 * time.Second

// launchWait bounds the pidfile poll after quickemu returns — a var
// so tests don't sit out the real minute.
var launchWait = 60 * time.Second

// serialFailLine returns the first serial.log line matching pattern
// (provider-declared installer-abort markers), or "" when the log is
// absent, unreadable, or clean.
func serialFailLine(artDir, pattern string) string {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(artDir, "serial.log"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if re.MatchString(line) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// serialExpect pairs a serial-output pattern with the keystrokes that
// answer it — one row of the expect table an interactive installer
// needs while the completion watch runs.
type serialExpect struct {
	pattern string
	keys    string
	settle  time.Duration
}

// awaitWebhook watches for the .install-done marker an installer
// webhook POSTs to the seed server, or a guest poweroff — whichever
// lands first. On the marker the run kills the guest itself (the
// installer would otherwise reboot and re-enter, wiping its work).
func (r *runCtx) awaitWebhook(ctx context.Context, timeout time.Duration) error {
	return r.awaitWebhookPrompts(ctx, timeout, nil)
}

// awaitWebhookPrompts is awaitWebhook plus an expect loop: while the
// completion watch polls, new serial output is scanned for known
// interactive prompts and answered with their keystrokes. Providers
// whose installer still gates on a dialog (the proxmox EULA) drive
// those replies here instead of a blind serial wait — a prompt that
// never appears simply never fires, so auto-accepting versions are
// unaffected.
func (r *runCtx) awaitWebhookPrompts(ctx context.Context, timeout time.Duration, prompts []serialExpect) error {
	marker := filepath.Join(r.artDir, ".install-done")
	pidFile := filepath.Join(r.vmDir, r.vmName+".pid")
	log := filepath.Join(r.artDir, "serial.log")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			r.e.progress("await-install", "installer finished (webhook)")
			r.shutdownVM()
			return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
		}
		if pid := readPidFile(r.vmDir, r.vmName); pid > 0 && !pidAlive(pid) {
			return nil // powered off on its own
		}
		if _, err := os.Stat(pidFile); os.IsNotExist(err) {
			return nil
		}
		r.answerSerialPrompts(log, prompts)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return fmt.Errorf("no install-done webhook within %v", timeout)
}

// answerSerialPrompts scans serial output past serMark for the
// earliest pending prompt and replies with its keystrokes. Matching
// consumes through the end of the matched line — the same ordering
// rule as waitSerialMatch — so a dialog can never fire on stale
// scrollback. Best-effort: a write failure is reported but does not
// abort the install wait.
func (r *runCtx) answerSerialPrompts(log string, prompts []serialExpect) {
	if len(prompts) == 0 || r.ser == nil {
		return
	}
	b, err := os.ReadFile(log)
	if err != nil || int64(len(b)) <= r.serMark {
		return
	}
	chunk := b[r.serMark:]
	best := -1
	var bestLoc []int
	for i, p := range prompts {
		re, err := regexp.Compile(p.pattern)
		if err != nil {
			continue
		}
		if loc := re.FindIndex(chunk); loc != nil &&
			(bestLoc == nil || loc[0] < bestLoc[0]) {
			best, bestLoc = i, loc
		}
	}
	if best < 0 {
		return
	}
	// Consume through the end of the matched line so the same prompt
	// cannot fire twice on redraws of the same frame.
	lineEnd := bestLoc[1]
	for lineEnd < len(chunk) && chunk[lineEnd] != '\n' {
		lineEnd++
	}
	r.serMark += int64(lineEnd)
	p := prompts[best]
	if p.settle > 0 {
		time.Sleep(p.settle)
	}
	if err := r.ser.write(p.keys); err != nil {
		r.e.progress("await-install",
			"serial prompt reply failed: "+err.Error())
		return
	}
	r.e.progress("await-install",
		"answered installer prompt: "+p.pattern)
}

// waitSerialPattern polls the serial capture until the pattern
// appears or the deadline hits — the shared primitive for both the
// serial completion marker and the interactive prompt waits.
//
// Matching is strictly ordered: only bytes past serMark are scanned
// and a successful match consumes through the end of its line, so a
// dialog step can never fire on a stale banner printed before the
// step it answers — without this, `edit`-style patterns matched
// scrollback and replies were sent at the wrong prompt.
func (r *runCtx) waitSerialPattern(ctx context.Context, pattern string, timeout time.Duration) error {
	_, err := r.waitSerialMatch(ctx, pattern, timeout)
	return err
}

// fatalSerialRe matches guest-fatal serial output — a kernel panic
// means no prompt or marker can ever arrive, so polling out the full
// timeout just burns minutes (makulu's corrupt squashfs idled
// await-install 15min with the panic already on screen).
var fatalSerialRe = regexp.MustCompile(`(?im)kernel panic - not syncing|^panic: `)

// waitSerialMatch is waitSerialPattern plus the matched text — a
// multi-alternative wait can then branch on which prompt actually
// fired (the alternatives may arrive in any order across releases).
func (r *runCtx) waitSerialMatch(ctx context.Context, pattern string, timeout time.Duration) (string, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", fmt.Errorf("serial pattern: %w", err)
	}
	log := filepath.Join(r.artDir, "serial.log")
	deadline := time.Now().Add(timeout)
	// The provider's abortRegex rides the same scan as the kernel-panic
	// catch: an installer crashed into its interactive error shell
	// never prints the finish marker either, so the wait must fail on
	// the crash line instead of timing out over a dead install.
	var abort *regexp.Regexp
	if r.prov != nil {
		if pat := r.prov.completion().abortRegex; pat != "" {
			if are, err := regexp.Compile(pat); err == nil {
				abort = are
			}
		}
	}
	// lineOf extracts the whole line containing loc[0] from b for
	// reporting — same trim/redact the marker path applies.
	lineOf := func(b []byte, abs int64) string {
		start := abs
		for start > 0 && b[start-1] != '\n' {
			start--
		}
		end := abs
		for end < int64(len(b)) && b[end] != '\n' {
			end++
		}
		return r.redact(strings.TrimSpace(string(b[start:end])))
	}
	scan := func() (string, bool, string) {
		if b, err := os.ReadFile(log); err == nil && int64(len(b)) > r.serMark {
			chunk := b[r.serMark:]
			if loc := re.FindIndex(chunk); loc != nil {
				// report the matching line — a premature marker is
				// otherwise indistinguishable from a real finish.
				abs := r.serMark + int64(loc[0])
				line := lineOf(b, abs)
				r.e.progress("await-install",
					"serial marker matched: "+line)
				// consume through the end of the matched line so a
				// dialog step cannot fire on stale scrollback.
				lineEnd := r.serMark + int64(loc[1])
				for lineEnd < int64(len(b)) && b[lineEnd] != '\n' {
					lineEnd++
				}
				r.serMark = lineEnd
				return line, true, ""
			}
			if loc := fatalSerialRe.FindIndex(chunk); loc != nil {
				return "", false, "guest fatal on serial: " +
					lineOf(b, r.serMark+int64(loc[0]))
			}
			if abort != nil {
				if loc := abort.FindIndex(chunk); loc != nil {
					return "", false, "installer crashed — serial reports: " +
						lineOf(b, r.serMark+int64(loc[0]))
				}
			}
		}
		return "", false, ""
	}
	for time.Now().Before(deadline) {
		// Scan before the liveness check: a marker printed in the
		// same instant as poweroff still counts — observed on the
		// Solus clone path, where `poweroff -f` killed qemu within
		// the same poll tick that delivered QP-SOLUS-DONE.
		if line, ok, fatal := scan(); fatal != "" {
			return "", fmt.Errorf("%s", fatal)
		} else if ok {
			return line, nil
		}
		// A guest that already exited can never print the marker —
		// but the tailer may still be flushing the last socket
		// bytes into the log, so give it a short grace and rescan
		// before declaring the marker missing.
		if pid := int(r.qemuPID.Load()); pid > 0 && !pidAlive(pid) {
			for i := 0; i < 30; i++ {
				if line, ok, fatal := scan(); fatal != "" {
					return "", fmt.Errorf("%s", fatal)
				} else if ok {
					return line, nil
				}
				time.Sleep(100 * time.Millisecond)
			}
			return "", fmt.Errorf("guest exited before serial marker %q", pattern)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return "", fmt.Errorf("pattern %q not seen on serial within %v", pattern, timeout)
}

// awaitSerialMarker polls the serial capture for the provider's
// install-finished pattern, then stops the guest (ACPI → TERM → KILL,
// the same escalation as shutdownVM) and waits for the pid to exit.
func (r *runCtx) awaitSerialMarker(ctx context.Context, pattern string, timeout time.Duration) error {
	if err := r.waitSerialPattern(ctx, pattern, timeout); err != nil {
		return err
	}
	r.e.progress("await-install", "installer finished (serial marker)")
	r.shutdownVM()
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
}

// reconfigure undoes the install-boot wiring: drop the conf keys that
// would re-trigger the installer, delete auto-attached media files,
// and stop the preseed HTTP server if one ran.
