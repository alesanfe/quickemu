package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// runner_seal.go: shutdown, seal, artifacts manifest, run
// summary and failure recording.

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
		cand := readPidFile(r.vmDir, r.vmName)
		// Generation gate on the pidfile fallback: the pidfile is
		// shared per-vmDir, so a pid read now can name a qemu a newer
		// overlapping run just launched (deepin v4/v5 — the dying v4
		// runner SIGTERMed the v5 install seconds in). Only a pid the
		// run itself recorded — same number, same /proc starttime —
		// is safe to signal. With no recorded generation the run has
		// no evidence it ever launched this qemu: a leak is
		// recoverable, a killed retry is not.
		if r.vmPID <= 0 || cand != r.vmPID || qemuStartTime(cand) != r.vmStart {
			cand = 0
		}
		pid = cand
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

// qemuStartTime reads the process start time (field 22 of
// /proc/pid/stat, clock ticks since boot) — the generation token
// that distinguishes two qemus that reused the same pid number or
// share one pidfile across overlapping runs. 0 when unreadable
// (non-Linux, process gone) — callers treat 0 as "no generation
// information" and never as a match.
func qemuStartTime(pid int) uint64 {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	// Field 2 (comm) is parenthesised and may itself contain spaces
	// or parens — split after its closing paren, then index the
	// remaining fields: starttime is field 22 overall, i.e. index
	// 19 of the post-comm tail.
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return 0
	}
	fields := strings.Fields(s[i+2:])
	if len(fields) < 20 {
		return 0
	}
	v, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0
	}
	return v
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
		_ = os.Remove(filepath.Join(r.artDir, "id_rsa"))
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
	// N-001: terminal run-summary.json even on failure — status is
	// classified by phase+code, never left ambiguous.
	r.writeRunSummary(failStatus(r.curStep, code),
		r.plan, r.completedIdx)
	// AUT-EVI-001: partial evidence manifest on failure — whatever
	// was captured before the abort is still listed for the GUI.
	r.emitArtifactsManifest(false)
	if r.opID != "" {
		opFail(r.vmDir, r.opID, code, err.Error())
	}
	return 1
}
