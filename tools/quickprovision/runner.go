// runner.go: the run pipeline — the OBTAIN→PREPARE→INSTALL→PROVISION→
// VERIFY→SEAL cycle as discrete journal steps. Every step boundary is
// a cancellation checkpoint and every event is a JSONL record, so a
// watching UI always knows where a run is and a failed run leaves a
// diagnosable trail.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
)

const version = "0.1.0"

// runCtx is everything a step needs — resolved conf, artifacts dir,
// the ephemeral key and the chosen SSH forward.
type runCtx struct {
	p          *Profile
	prov       provider
	workdir    string // where quickget places the VM dir
	profileDir string // profile-relative file sources resolve here
	confPath   string
	vmDir      string
	vmName     string
	artDir     string
	runID      string
	opID       string
	sshPort    int
	// qemuPID is spawned by this run's launch — 0 until then. Serial
	// provider pollers read it from their own goroutines, so access
	// is atomic.
	qemuPID atomic.Int64
	kp      *keypair
	// auth overrides the default key-only dial — `reconfigure` runs
	// authenticate with the profile's own credentials (ssh_key_file
	// private key and/or password) because seal() deletes the
	// ephemeral run key (AUT-MID-002). Empty on normal runs.
	auth      []ssh.AuthMethod
	e         *emitter
	seedSrv   *http.Server // preseed answer-file server, if any
	artPort   int          // seedSrv's guest-reachable port (slirp)
	ser       *serialTap   // live serial conn for guest input
	serMark   int64        // serial.log offset consumed by pattern waits
	startedAt time.Time    // run start — duration lands in manifest/summary
	createdAt time.Time    // original run start — survives resume (AUT-RUN-003)
	// installLaunchedAt is when the install-media QEMU launched —
	// persisted so awaitPoweroff's dwell floor measures the real
	// install window even when a resumed run re-enters after the
	// guest already powered off (AUT-COMP resume path).
	installLaunchedAt time.Time
	curStep           string // step currently dispatching — lands in run.failed.phase
	lastErr           string // last step failure — persisted for `list` (AUT-STA-003)
	diagDone          bool   // run.diagnostics already emitted this failure
	// plan/completedIdx feed run-summary.json (N-001): the summary
	// needs the step list and how far the run reached.
	plan         []string
	completedIdx int
	// resolved* are the concrete cell the request materialised into
	// (B-002) — persisted to state.json so resume keeps the pin.
	resolvedRelease string
	resolvedEdition string
	resolvedArch    string
	// verifyAll accumulates verifyRuns rows across phases (install +
	// post-reboot) — verify-results.json exports the merged set.
	// lastVerifyStatus is the install pass's final name→status map,
	// pre-seeding the post-reboot pass's dependency resolution.
	verifyAll        []verifyRuns
	lastVerifyStatus map[string]string
	origin           string // QUICKPROVISION_ORIGIN — gui|cli|batch|…
	profileHash      string // sha256 of the loaded profile file
	profileChanged   bool   // resume detected a drifted profile (AUT-MID-001)
	// deleteVM (--delete-vm) drops the VM dir+conf when the run ends —
	// disposable CI/matrix runs must not accumulate guests on disk.
	// ownsVM is only set when the run created the VM itself (no conf
	// existed at start): an attached or pre-existing VM is never
	// deleted. Both persist in state.json so resume honours intent.
	deleteVM bool
	ownsVM   bool
	// vmPID/vmStart pin the qemu generation this run launched — the
	// pid alone cannot discriminate overlapping runs sharing the same
	// vmDir (a retry rewrites the same pidfile), so kill paths must
	// verify both before signalling: a newer run's qemu is never this
	// run's to kill (deepin v4/v5 — the dying v4 runner SIGTERMed the
	// v5 install seconds in).
	vmPID       int
	vmStart     uint64
	srcHash     map[string]string // AUT-FILE-004: dest → "size:sha256" at run start
	privPrefix  string            // cached "sudo "|"doas " probed on first priv() call
	pkgMgrName  string            // cached detectPkgMgr result ("" = none found)
	svcMgrName  string            // cached detectSvcMgr result
	capsProbed  bool              // pkgMgrName/svcMgrName already resolved
	escProbed   bool              // privPrefix resolved (may be "" for root)
	dnfRepinned bool              // EL mirrorlist→baseurl repin already attempted this run
	dialect     string            // guest shell dialect: "" unprobed, posix|windows|routeros
	detectMu    sync.Mutex        // serializes the lazy caps/esc/dialect probes — verify runs 4-way concurrent
	skipsMu     sync.Mutex        // guards provSkips — provision paths append from several sections
	provSkips   []provisionSkip   // ignored provision items → provision-results.json
	vs          *verifyShared     // live scheduler state — set for the duration of verify()
}

// verifyShared is the scheduler state verify() exposes to
// runVerifyCheck so a successful repair can re-verify checks that
// failed on the same root cause (post_repair_checks) — status,
// results and the claim set are mutated under mu.
type verifyShared struct {
	mu      sync.Mutex
	status  map[string]string // name → latest terminal verdict
	results *[]verifyRuns     // rows exported to verify-results.json
	index   map[string]int    // name → position in p.Verify
	claimed map[string]bool   // post-repair re-verify in flight
}

// planSteps is the step list a run will execute — surfaced by `plan`
// so the UI can review before anything destructive happens. Visual
// providers end at launch: the user drives the installer by hand.
func planSteps(prov provider, p *Profile) []string {
	// Attach mode binds to an already-installed VM: no image, no
	// installer, no seal — just reachability, provision and verify.
	if prov.id() == "attach" {
		steps := []string{"attach", "wait-ssh", "provision", "verify"}
		if hasPostRebootChecks(p) {
			steps = append(steps, "guest-reboot", "await-reboot", "verify-post")
		}
		return steps
	}
	steps := []string{"resolve", "acquire-image", "prepare"}
	if prov.interactive() {
		return append(steps, "launch")
	}
	// A self-completing provider ends at launch by design — the
	// pre-imaged guest needs no installer and takes no SSH session.
	if s, ok := prov.(selfCompleter); ok && s.selfCompletes() {
		return append(steps, "launch")
	}
	if prov.needsSecondBoot() {
		steps = append(steps, "launch-install", "await-install", "reconfigure", "launch-installed")
	} else {
		steps = append(steps, "launch")
	}
	// Golden/pre-imaged guests that ship a fixed bootstrap account get a
	// credential bridge before the key-auth wait — the run key is not in
	// authorized_keys until bootstrapSSH installs it.
	if _, ok := prov.(sshBootstrapper); ok {
		steps = append(steps, "bootstrap-ssh")
	}
	steps = append(steps, "wait-ssh", "provision", "verify")
	// phase="post-reboot" checks prove persistence — the runner
	// reboots the guest and re-verifies only those checks before
	// scrub/shutdown, so the sealed image is certified stable across
	// a real restart, not just freshly provisioned.
	if hasPostRebootChecks(p) {
		steps = append(steps, "guest-reboot", "await-reboot", "verify-post")
	}
	// finalize.scrub inserts a guest-side wipe between verify and
	// shutdown — checks still see the machine as installed, the sealed
	// image gets unique identity (virt-sysprep intent).
	if p.Finalize.Scrub {
		steps = append(steps, "scrub")
	}
	return append(steps, "shutdown", "seal")
}

// hasPostRebootChecks reports whether the profile declares any
// phase="post-reboot" verify checks — the trigger for the
// guest-reboot → await-reboot → verify-post step triple.
func hasPostRebootChecks(p *Profile) bool {
	for _, chk := range p.Verify {
		if verifyPhaseLabel(chk.Phase) == "post-reboot" {
			return true
		}
	}
	return false
}

// run executes the pipeline. Errors are reported via run.failed +
// opFail; cancel is checked at every step boundary.
func run(p *Profile, profileDir, workdir string, keepVM, deleteVM bool, pinConf string) int {
	return runSteps(p, profileDir, workdir, keepVM, deleteVM, nil, nil, pinConf)
}

// runState is the resume checkpoint — persisted to the artifacts dir
// after every step so a killed or failed run can be picked up at the
// first step that did not complete.
type runState struct {
	RunID       string `json:"runId"`
	Profile     string `json:"profile"`
	Workdir     string `json:"workdir"`
	SSHPort     int    `json:"sshPort"`
	OpID        string `json:"opId,omitempty"`   // ops-journal id for status/cancel
	Origin      string `json:"origin,omitempty"` // gui|cli|batch|… (AUT-LIF-004)
	ProfileHash string `json:"profileHash,omitempty"`
	// Provider records the run's provider id so resume rebuilds the
	// same strategy — attach runs have no inferable provider.
	Provider string `json:"provider,omitempty"`
	// ConfPath pins the conf the run bound to — attach runs need it
	// because their workdir may hold several confs (or none) that
	// findVMConf could mis-resolve on resume.
	ConfPath       string `json:"confPath,omitempty"`
	CompletedIndex int    `json:"completedIndex"` // steps[0:CompletedIndex] done
	Status         string `json:"status"`         // running|failed|completed
	// AUT-STA-003: what the run was doing when state was last saved —
	// the in-flight step id (empty between steps) and the error that
	// failed it, so `list`/inspect can answer "where and why" without
	// replaying events.jsonl.
	CurrentStep string `json:"currentStep,omitempty"`
	LastError   string `json:"lastError,omitempty"`
	// AUT-RUN-003: lifecycle timestamps — CreatedAt survives resume
	// (the run keeps its original start), UpdatedAt tracks the last
	// state save. Both RFC3339; empty on pre-timestamp state files.
	CreatedAt string `json:"createdAt,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
	// InstallLaunchedAt is when the install-media QEMU launched
	// (RFC3339) — the dwell floor in awaitPoweroff measures from here
	// so a resumed run doesn't read ~0 and false-fail "too early".
	InstallLaunchedAt string `json:"installLaunchedAt,omitempty"`
	// Resolved* pin the concrete cell the request materialised into
	// (B-002): a "latest" request resolves once and stays pinned, so
	// resume never re-resolves a moved upstream alias.
	ResolvedRelease string `json:"resolvedRelease,omitempty"`
	ResolvedEdition string `json:"resolvedEdition,omitempty"`
	ResolvedArch    string `json:"resolvedArch,omitempty"`
	// WorkerPID is the runner's own pid — the authoritative liveness
	// signal for runAppearsLive. File mtimes can't heartbeat during
	// quiet waits (state.json only moves at step boundaries,
	// events.jsonl only on emitted progress), but the process is
	// either alive or not regardless of which step it sits in.
	WorkerPID int `json:"workerPid,omitempty"`
	// VMPID/VMStart pin the qemu generation this run launched (pid +
	// /proc starttime) so kill paths never hit a newer overlapping
	// run's qemu when both share the vmDir pidfile.
	VMPID   int    `json:"vmPid,omitempty"`
	VMStart uint64 `json:"vmStart,omitempty"`
	// OwnsVM/DeleteVM ride state so a resumed run keeps the original
	// run's disposal intent — the resume command doesn't re-pass
	// --delete-vm, and ownership must never be re-derived (a conf
	// that exists at resume time would read as "pre-existing" and
	// the cleanup intent would silently die with it).
	OwnsVM   bool `json:"ownsVM,omitempty"`
	DeleteVM bool `json:"deleteVM,omitempty"`
	// ArtPort is the seed HTTP server's port as prepare bound it —
	// the server dies with the runner process, so a resume must
	// re-serve the artifacts or every guest fetch lands on a dead
	// port (or worse: the zero value types literally ":0" into the
	// serial fetch line — nixos-unstable e2e 2026-12-31). Answer-file
	// media carry the port baked into the ISO/volume, which is why
	// the exact value rides state instead of a fresh ephemeral bind.
	ArtPort int `json:"artPort,omitempty"`
}

// profileHashOf returns the sha256 of the profile file — empty when
// unreadable (a hash must never block a run).
func profileHashOf(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// redact masks the resolved profile secret (password_env value) in
// strings bound for the event stream — AUT-CMD-005/AUT-SEC: command
// and check output is guest-controlled text that could echo the
// secret back (e.g. `env`, `set`, a misconfigured app). Only values
// ≥6 chars are masked: shorter secrets would shred ordinary output.
// Raw log artifacts keep the unredacted bytes — they are the
// forensic record; the event stream is what crosses to consumers.
func (r *runCtx) redact(s string) string {
	secrets := []string{r.p.Identity.Password}
	// provision.env values are secrets too — an injected API key can
	// echo back exactly like the password (`env`, `set`, app logs).
	for _, name := range r.p.Provision.Env {
		if v := os.Getenv(name); v != "" {
			secrets = append(secrets, v)
		}
	}
	for _, pw := range secrets {
		if len(pw) >= 6 {
			s = strings.ReplaceAll(s, pw, "«redacted»")
		}
	}
	return s
}

func (r *runCtx) saveState(completed int, status string) {
	// Lazy generation capture: once the launch steps have run, the
	// pidfile names this run's qemu — pin pid+starttime so the kill
	// paths can tell it apart from any overlapping retry's qemu. The
	// capture keys on the atomic qemuPID (the pid THIS run's launch
	// stored) — never the bare pidfile, which pre-launch steps could
	// read while it still names a foreign or stale qemu.
	if r.vmPID == 0 {
		if pid := int(r.qemuPID.Load()); pid > 0 {
			if start := qemuStartTime(pid); start != 0 {
				r.vmPID, r.vmStart = pid, start
			}
		}
	}
	st := runState{
		RunID: r.runID, Profile: r.p.sourcePath,
		Workdir: r.workdir, SSHPort: r.sshPort, OpID: r.opID,
		Provider: r.prov.id(), ConfPath: r.confPath,
		Origin: r.origin, ProfileHash: r.profileHash,
		CompletedIndex: completed, Status: status,
		CurrentStep: r.curStep, LastError: r.lastErr,
		ResolvedRelease: r.resolvedRelease,
		ResolvedEdition: r.resolvedEdition,
		ResolvedArch:    r.resolvedArch,
		CreatedAt:       r.createdAt.Format(time.RFC3339),
		UpdatedAt:       time.Now().Format(time.RFC3339),
		WorkerPID:       os.Getpid(),
		OwnsVM:          r.ownsVM,
		DeleteVM:        r.deleteVM,
		VMPID:           r.vmPID,
		VMStart:         r.vmStart,
		ArtPort:         r.artPort,
	}
	if !r.installLaunchedAt.IsZero() {
		st.InstallLaunchedAt = r.installLaunchedAt.Format(time.RFC3339)
	}
	if b, err := json.MarshalIndent(st, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(r.artDir, "state.json"), b, 0o600)
	}
}

// resumeSeedServer re-serves the run's artifact directory when the
// previous incarnation recorded a seed port. The seed HTTP server is
// process-local — it died with the previous runner even when its port
// survives in state. A resume whose tail retypes the fetch line
// (serial providers) or reboots the installer (answer-file media
// re-request the baked URL) needs the artifacts served again, on the
// recorded port when it is still free so baked media keep resolving.
// Without this every resumed serial run typed ":0" into the guest and
// every answer-file refetch hit a dead port (nixos-unstable e2e
// 2026-12-31: the retry's serial line read literally
// "http://10.0.2.2:0/install.sh").
func (r *runCtx) resumeSeedServer(prior *runState) {
	if prior.ArtPort <= 0 || r.seedSrv != nil {
		return
	}
	port, srv, err := startSeedHTTPServerPref(r.artDir, prior.ArtPort)
	if err != nil {
		return
	}
	r.seedSrv = srv
	r.artPort = port
	if port != prior.ArtPort {
		r.e.emit("warning", map[string]any{
			"code": "RESUME_SEED_PORT",
			"message": fmt.Sprintf(
				"seed port %d from the previous run is taken — "+
					"re-serving on %d; baked-media installs cannot "+
					"follow the move", prior.ArtPort, port)})
	}
}

// runSteps is run() plus an optional resume checkpoint. With prior
// set, the run keeps its id, artifacts, key and SSH port, and the loop
// starts at the first step that never completed. provOverride, when
// set, replaces the profile's inferred provider (attach runs).
func runSteps(p *Profile, profileDir, workdir string, keepVM, deleteVM bool, prior *runState, provOverride provider, pinConf ...string) (rc int) {
	prov, err := pickProvider(p)
	if provOverride != nil {
		prov, err = provOverride, nil
	}
	if err != nil {
		emitErr("NO_PROVIDER", err.Error())
		return 1
	}
	steps := planSteps(prov, p)
	r := &runCtx{p: p, prov: prov, plan: steps, workdir: workdir,
		profileDir: profileDir, runID: newRunID(), startedAt: time.Now(),
		createdAt: time.Now(),
		origin:    os.Getenv("QUICKPROVISION_ORIGIN")}
	r.deleteVM = deleteVM
	if prior != nil && prior.DeleteVM {
		r.deleteVM = true
	}
	// --delete-vm: remove the VM dir+conf once every reporter has
	// written — this defer is registered before the panic net and the
	// emitter close so it runs last on the way out. ownsVM is the
	// guard: a VM the run did not create is borrowed, never deleted.
	defer func() {
		if !r.deleteVM || r.vmDir == "" {
			return
		}
		if !r.ownsVM {
			if r.e != nil {
				r.e.emit("warning", map[string]any{
					"code": "DELETE_SKIPPED",
					"message": "--delete-vm: " + r.vmDir +
						" was not created by this run — kept"})
			}
			return
		}
		r.shutdownVM() // idempotent — terminal paths already stopped it
		if r.e != nil {
			r.e.emit("run.vm_deleted", map[string]any{"dir": r.vmDir})
		}
		os.RemoveAll(r.vmDir)
		if r.confPath != "" &&
			!strings.HasPrefix(r.confPath, r.vmDir+string(os.PathSeparator)) {
			os.Remove(r.confPath)
			// The adjacent first-boot profile quickget generated
			// describes a VM that no longer exists — leak it and a
			// future quickemu launch beside a same-named conf would
			// drive provisioning against stale identity.
			os.Remove(strings.TrimSuffix(r.confPath, ".conf") + ".provision.toml")
		}
	}()
	// AUT-TOML-001: the profile's content hash travels with the run —
	// evidence can prove which exact TOML produced it.
	r.profileHash = profileHashOf(p.sourcePath)
	// Global safety net: every step has its own deadline, but a
	// wedged wait must never hang the run forever — a qemu exit mid-
	// run was observed leaving the runner alive >1h past every step
	// bound. install+ssh are the profile's own ceilings; the slack
	// covers verify/seal/envChecks plus resume bookkeeping.
	ctx, cancel := context.WithTimeout(context.Background(),
		time.Duration(p.Automation.InstallTimeoutMin+p.Automation.SSHTimeoutMin+90)*time.Minute)
	defer cancel()
	// SIGTERM/SIGINT route through ctx so the loop's error path runs
	// shutdownVM + failRun — a graceful signal must not orphan the
	// guest. SIGKILL still can't be caught; the janitor covers it.
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-ctx.Done():
		case s := <-sigCh:
			if r.e != nil {
				r.e.progress("signal", fmt.Sprintf("received %s — aborting run", s))
			}
			cancel()
		}
	}()
	// Panic net: an unrecovered panic otherwise exits silently (clean
	// stdout, stderr only) leaving the guest running and state.json
	// stuck at "running" — the same wound an external kill leaves.
	defer func() {
		if rec := recover(); rec != nil {
			r.lastErr = fmt.Sprintf("panic: %v", rec)
			if r.e == nil {
				fmt.Fprintf(os.Stderr, "panic before emitter setup: %v\n", rec)
				rc = 1
				return
			}
			r.shutdownVM()
			r.saveState(r.completedIdx, "failed")
			rc = r.failRun("PANIC", fmt.Errorf("panic: %v", rec))
		}
	}()
	// Host safety net: a guest disk write can outgrow the free space
	// underneath it (a sparse 250G qcow2 does NOT bound what an
	// installer actually writes). Below the floor, cancelling the run
	// fails the step, shuts the guest down and cleans up — vastly
	// better than an ENOSPC that stalls qemu and hurts the host.
	go r.watchHostDisk(ctx, cancel)

	// Step 1: resolve — find (or plan to create) the VM conf before
	// the journal opens; we need vmDir for the ops store.
	confPath, vmDir, vmName, ferr := findVMConf(workdir)
	if ap, ok := prov.(*attachProvider); ok && ap.confPath != "" {
		// --attach pins the exact VM the flag named — findVMConf
		// would otherwise pick the newest conf in the dir.
		confPath = ap.confPath
		vmName = strings.TrimSuffix(filepath.Base(confPath), ".conf")
		vmDir = deriveVMDir(confPath)
		ferr = nil
	}
	if len(pinConf) > 0 && pinConf[0] != "" && provOverride == nil {
		// --conf pins the install target exactly — the zero-config
		// first-boot drive (quickemu DP-06.3) must provision the VM
		// the user launched, never the newest conf in a workdir that
		// typically holds several unrelated VMs.
		confPath = pinConf[0]
		vmName = strings.TrimSuffix(filepath.Base(confPath), ".conf")
		vmDir = deriveVMDir(confPath)
		ferr = nil
	}
	if prior != nil && prior.ConfPath != "" && provOverride == nil {
		// Resume re-pins whatever conf the original run bound to —
		// state carries it for every run, and findVMConf's newest-conf
		// scan could land on a different VM if the workdir gained a
		// conf between the failure and the resume.
		confPath = prior.ConfPath
		vmName = strings.TrimSuffix(filepath.Base(confPath), ".conf")
		vmDir = deriveVMDir(confPath)
		ferr = nil
	}
	if ferr == nil {
		r.confPath, r.vmDir, r.vmName = confPath, vmDir, vmName
		r.artDir = filepath.Join(vmDir, ".quickprovision", r.runID)
	} else {
		// predicted layout — quickget names the dir <os>-<release>
		guess := filepath.Join(workdir, p.System.OS+"-"+p.System.Release)
		r.artDir = filepath.Join(guess, ".quickprovision", r.runID)
	}
	// Ownership for --delete-vm: only a VM the run creates itself is
	// disposable (no conf at start → acquire will make one). A conf
	// already sitting in the workdir, or an attach target, is a
	// borrowed guest — deleting it would destroy the user's VM.
	if prior == nil {
		r.ownsVM = ferr != nil && prov.id() != "attach"
	} else {
		r.ownsVM = prior.OwnsVM
	}

	start := 0
	if prior != nil {
		if ferr != nil {
			emitErr("RESUME", "no VM conf in "+workdir+" — nothing to resume")
			return 1
		}
		r.runID = prior.RunID
		r.artDir = filepath.Join(vmDir, ".quickprovision", r.runID)
		start = prior.CompletedIndex
		// AUT-RUN-003: keep the ORIGINAL creation time across resume —
		// a resumed run is still the same run, not a new one.
		if t, err := time.Parse(time.RFC3339, prior.CreatedAt); err == nil {
			r.createdAt = t
		}
		// AUT-MID-001: resume re-reads the profile from disk — remember
		// whether it drifted so the warning lands once the emitter
		// exists (the check itself needs no I/O).
		r.profileChanged = prior.ProfileHash != "" &&
			prior.ProfileHash != r.profileHash
		// AUT-STA-005: keep the SAME journal entry — the ops store is
		// the recovery source, a resumed run must not orphan it.
		r.opID = prior.OpID
		// B-002: the resolved pin survives resume — a "latest"
		// request keeps the concrete cell it originally materialised.
		r.resolvedRelease = prior.ResolvedRelease
		r.resolvedEdition = prior.ResolvedEdition
		r.resolvedArch = prior.ResolvedArch
	}
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, false)
	defer r.e.close()
	defer func() {
		if r.seedSrv != nil {
			_ = r.seedSrv.Close()
		}
	}()

	if prior != nil {
		// events.jsonl appends — seq must continue, not restart at 1.
		if b, err := os.ReadFile(filepath.Join(r.artDir, "events.jsonl")); err == nil {
			r.e.seq = strings.Count(string(b), "\n")
		}
		// Volatile side effect: a completed launch step only means its
		// qemu was running back then — failure cleanup kills it before
		// the process exits — see resumeRewindTarget for the policy.
		if li := resumeRewindTarget(steps, start,
			vmProcessAlive(r.vmDir, r.vmName)); li != start {
			r.e.emit("warning", map[string]any{
				"code": "RESUME_RELAUNCH",
				"message": "guest from the previous run is no longer " +
					"running — rewinding resume point to " + steps[li] +
					" so the VM boots before " + steps[start]})
			start = li
		}
		r.resetInstallDiskIfReinstalling(steps, start)
		r.e.emit("run.resumed", map[string]any{
			"profile": p.Profile.Name, "fromStep": start,
			"steps": steps, "profileHash": r.profileHash,
			"origin": r.origin})
		if r.profileChanged {
			r.e.emit("warning", map[string]any{
				"message": "profile TOML changed since the original " +
					"launch — resumed steps run the edited file; " +
					"verify the diff before trusting the result"})
		}
		r.emitIdentity()
		if r.kp, err = loadKeypair(r.artDir); err != nil {
			return r.failRun("KEYPAIR", err)
		}
		r.sshPort = prior.SSHPort
		r.resumeSeedServer(prior)
		if t, perr := time.Parse(time.RFC3339, prior.InstallLaunchedAt); perr == nil {
			r.installLaunchedAt = t
		}
		// Carry the recorded qemu generation forward: a resumed run
		// whose guest still lives from the prior incarnation may need
		// to shut it down, and only the pid+starttime pin tells that
		// qemu apart from an overlapping retry's.
		if prior.VMPID > 0 {
			r.vmPID, r.vmStart = prior.VMPID, prior.VMStart
		}
	} else {
		r.e.emit("run.started", map[string]any{
			"profile": p.Profile.Name, "os": p.System.OS,
			"release": p.System.Release, "provider": prov.id(),
			"requestedRelease": p.System.Release,
			"requestedEdition": p.System.Edition,
			"steps":            steps, "reuse": ferr == nil,
			"recheckIntervalMin": p.Automation.RecheckIntervalMin,
			"profileHash":        r.profileHash, "origin": r.origin})
		if off := purposesInapplicable(p); len(off) > 0 {
			// A role gated to other platforms contributes zero
			// commands and zero checks here — say so up front, or the
			// finished VM looks thinner than the profile promised.
			r.e.emit("warning", map[string]any{
				"code": "PURPOSE_PLATFORM",
				"message": "purposes contribute nothing on " +
					guestPlatform(p.System.OS) + " — all their commands " +
					"and checks will skip: " + strings.Join(off, ", ")})
		}
		if r.kp, err = genKeypair(r.artDir); err != nil {
			return r.failRun("KEYPAIR", err)
		}
		if r.sshPort = p.Machine.SSHPort; r.sshPort <= 0 {
			if r.sshPort, err = freePort(); err != nil {
				return r.failRun("PORTS", err)
			}
		}
	}
	r.saveState(start, "running")
	// Detached watchdog: if this process dies abruptly (SIGKILL, OOM)
	// the janitor kills the run's VMs and closes state.json — an
	// aborted run must never leave a live guest behind.
	spawnJanitor(r.artDir, r.workdir)

	// AUT-FILE-004: fingerprint every provision.files source now —
	// the install can take tens of minutes and the file could be
	// swapped or edited before provisionFiles reads it. A mismatch
	// at transfer time surfaces as a SOURCE_CHANGED warning.
	r.snapshotProvisionSources()

	total := len(steps)
	for i := start; i < total; i++ {
		id := steps[i]
		if opCancelled(r.vmDir, r.opID) {
			r.shutdownVM()
			r.lastErr = "run cancelled"
			r.saveState(i, "failed")
			r.completedIdx = i
			return r.failRun("CANCELLED", fmt.Errorf("run cancelled"))
		}
		opSet(r.vmDir, r.opID, "running", i*100/total)
		r.curStep = id
		err := r.e.step(id, i+1, total, func() error {
			return r.dispatch(ctx, id)
		})
		if err != nil {
			// AUT-FRM-002: allow_visual_install hands a failed
			// unattended install to the interactive installer on the
			// same acquired image instead of aborting the run.
			if fb, ok := r.tryVisualFallback(id, err); ok {
				steps = append(steps[:i], fb...)
				total = len(steps)
				i--
				continue
			}
			// AUT-STA-003: persist where/wby it failed — `list` shows
			// currentStep+lastError without replaying events.jsonl.
			r.lastErr = err.Error()
			r.saveState(i, "failed")
			r.completedIdx = i
			r.shutdownVM()
			return r.failRun("STEP_FAILED", fmt.Errorf("%s: %w", id, err))
		}
		// Step done — curStep must not point at a finished step in the
		// next "running" snapshot.
		r.curStep = ""
		// Universal framebuffer evidence (user requirement: every run
		// proves the guest reached a drawn UI): the last step during
		// which the guest is alive dumps+analyses the screen into
		// final-evidence.json — "booted into the desktop" for
		// desktops, console/greeter/login prompt honestly otherwise.
		// "launch" is skipped: launchEnded runs already probe+screenshot
		// in bootProbe, and install lanes keep going to later steps.
		if guestUpAfterStep[id] && !anyLaterGuestUp(steps[i+1:]) && id != "launch" {
			r.finalScreenEvidence()
			// Same last-live-moment: did the guest load its
			// acceleration stack (QGA + virtio devices + agent
			// processes)? guest-evidence.json records what answered.
			r.guestStackEvidence(ctx)
		}
		r.saveState(i+1, "running")
	}
	opDone(r.vmDir, r.opID)
	r.saveState(total, "completed")
	r.completedIdx = total
	r.writeRunSummary(qelib.StatusPass, steps, total)
	r.e.emit("run.completed", map[string]any{"vm": r.vmName,
		"dir": r.vmDir, "artifacts": r.artDir})
	return 0
}

// tryVisualFallback implements automation.allow_visual_install: when
// the unattended install itself fails (launch-install/await-install),
// the run swaps to the visual provider and ends like a pure visual
// run — prepare+launch, then run.completed; provisioning a
// hand-installed guest is out of scope by design. Returns the
// replacement tail of the step list (["prepare","launch"]) so the
// caller can splice it in place of the failed step and everything
// after it. ok=false keeps the normal failure path.
func (r *runCtx) tryVisualFallback(step string, cause error) ([]string, bool) {
	if !r.p.Automation.AllowVisualInstall || r.prov.interactive() {
		return nil, false
	}
	if step != "launch-install" && step != "await-install" {
		return nil, false
	}
	r.e.emit("warning", map[string]any{
		"code": "VISUAL_FALLBACK",
		"message": fmt.Sprintf(
			"unattended %s failed (%v) — falling back to the visual "+
				"installer; complete the setup in the VM window, the "+
				"run ends after launch (no provision/verify/seal)",
			step, cause)})
	r.shutdownVM()
	// Undo the unattended provider's boot wiring before the visual
	// prepare rewrites the conf — otherwise the installer kernel
	// keeps booting with kickstart-style args. dropConfKeys also
	// lists iso/fixed_iso (post-install detaches the installer
	// media), but here the ISO MUST stay attached — it is what the
	// user installs from.
	var drop []string
	for _, k := range r.prov.dropConfKeys() {
		if k != "iso" && k != "fixed_iso" {
			drop = append(drop, k)
		}
	}
	_ = confDrop(r.confPath, drop...)
	r.prov = providerCtors["visual"]()
	return []string{"prepare", "launch"}, true
}

// lastLaunchBefore returns the index of the most recent launch step
// in steps[:start] — the step whose completion produced the running
// guest — or -1 when the resume point precedes every launch.
func lastLaunchBefore(steps []string, start int) int {
	for i := start - 1; i >= 0; i-- {
		switch steps[i] {
		case "launch", "launch-install", "launch-installed":
			return i
		}
	}
	return -1
}

// resetInstallDiskIfReinstalling blanks the install target when a
// resume is about to re-run launch-install. Rebooting the installer
// over the previous attempt's half-written system is undefined
// behaviour — the initramfs scans dirty LVM/ext4 partitions it then
// has to journal-recover, subiquity's storage probe trips over the
// existing layout, and the ubuntu-server-20.04.6 e2e (2026-12-30)
// showed the reinstall never recovering: two full timeouts, one per
// attempt. The disk is pipeline-created, so the reset loses nothing —
// quickemu recreates the blank image at the relaunch. Rewinds past
// launch-install (launch-installed boots) must keep the disk: its
// content IS the installed system.
func (r *runCtx) resetInstallDiskIfReinstalling(steps []string, start int) {
	reinstall := false
	for _, s := range steps[start:] {
		if s == "launch-install" {
			reinstall = true
			break
		}
	}
	if !reinstall {
		return
	}
	d := confGet(r.confPath, "disk_img")
	if d == "" {
		return
	}
	p := resolveConfPath(r.confPath, d)
	if _, err := os.Stat(p); err != nil {
		return // nothing written yet — the launch creates it blank
	}
	if err := os.Remove(p); err != nil {
		r.e.emit("warning", map[string]any{
			"code": "RESUME_DISK_RESET_FAILED",
			"message": fmt.Sprintf(
				"could not blank %s before the installer relaunch: %v — "+
					"the reinstall runs over the previous attempt's disk",
				p, err)})
		return
	}
	r.e.emit("warning", map[string]any{
		"code": "RESUME_DISK_RESET",
		"message": "blanked " + d + " for the installer relaunch — the " +
			"previous attempt's half-installed system is discarded"})
}

// resumeRewindTarget decides where a resume starting at index start
// really begins: when the remaining steps still need a live guest and
// the previous run's qemu is gone, the resume point rewinds to the
// launch step whose boot the tail depends on — otherwise the resume
// starts exactly at start.
//
// The rewind never fires when the resume point is itself a launch
// step: re-running it IS the relaunch. Rewinding further back would
// re-enter an earlier installer boot whose conf wiring a completed
// reconfigure already scrubbed (kernel/initrd/boot_args/iso all
// dropped) — the visual fallback then re-runs prepare against a conf
// with no iso= and the run dies on a spurious media error instead of
// retrying the installed-system boot (openbsd-8-0 e2e, session-12).
func resumeRewindTarget(steps []string, start int, guestAlive bool) int {
	if start < 0 || start >= len(steps) || guestAlive {
		return start
	}
	switch steps[start] {
	case "launch", "launch-install", "launch-installed":
		return start
	}
	if li := lastLaunchBefore(steps, start); li >= 0 &&
		planNeedsGuest(steps[start:]) {
		return li
	}
	return start
}

// planNeedsGuest reports whether any step in tail expects a guest
// that is already running. The list is deliberately positive — an
// unlisted host-side step means "no guest needed", so a missed entry
// degrades to the old behaviour (wait on a dead port) rather than a
// spurious reinstall.
func planNeedsGuest(tail []string) bool {
	for _, s := range tail {
		switch s {
		case "attach", "await-install", "wait-ssh", "bootstrap-ssh",
			"guest-reboot", "await-reboot", "verify-post", "provision",
			"verify", "scrub":
			return true
		}
	}
	return false
}

// dispatch maps a step id to its implementation — kept as a switch so
// `plan`'s declared list is the single source of truth.
func (r *runCtx) dispatch(ctx context.Context, id string) error {
	switch id {
	case "attach":
		return r.attachVM(ctx)
	case "resolve":
		return r.resolve()
	case "acquire-image":
		return r.acquire(ctx)
	case "prepare":
		if err := r.prov.prepare(r); err != nil {
			return err
		}
		return r.fixupSerialConsole()
	case "launch-install", "launch":
		if err := r.launch(ctx); err != nil {
			return err
		}
		// Stamp the install-media boot — awaitPoweroff's dwell floor
		// measures the real install window from here, and the value
		// rides state.json so a resumed run keeps the original clock.
		r.installLaunchedAt = time.Now()
		// Launch-ended runs get real boot evidence before completing:
		// launch-installed/regular providers continue to wait-ssh and
		// prove themselves later, so the probe would only add latency.
		if id == "launch" && launchEnded(r.prov) {
			return r.bootProbe(ctx)
		}
		return nil
	case "await-install":
		return r.awaitInstall(ctx)
	case "reconfigure":
		return r.reconfigure()
	case "launch-installed":
		if err := r.checkInstalledDisk(); err != nil {
			return err
		}
		if err := r.directBootInstalled(); err != nil {
			return err
		}
		return r.launch(ctx)
	case "bootstrap-ssh":
		if b, ok := r.prov.(sshBootstrapper); ok {
			return b.bootstrapSSH(ctx, r)
		}
		return nil
	case "wait-ssh":
		return r.waitForSSH(ctx)
	case "guest-reboot":
		return r.guestReboot(ctx)
	case "await-reboot":
		return r.awaitReboot(ctx)
	case "verify-post":
		return r.verifyPostReboot(ctx)
	case "provision":
		err := r.provision(ctx)
		r.writeProvisionSkips()
		return err
	case "verify":
		return r.verify(ctx)
	case "scrub":
		return r.scrubGuest(ctx)
	case "shutdown":
		return r.shutdown(ctx)
	case "seal":
		return r.seal()
	}
	return fmt.Errorf("unknown step %s", id)
}

// installedDiskUnusedMax mirrors quickemu-launch's unused-disk
// heuristic: a disk image at or under ~1.5MiB never received writes.
const installedDiskUnusedMax = 197632 * 8

// checkInstalledDisk guards launch-installed: an installer that
// aborted but powered off anyway (anaconda's non-interactive failure
// path) leaves a pristine disk, and quickemu then fails with a
// cryptic "no .iso or .img" rejection. Fail here instead, while the
// run context still knows the install "succeeded".
func (r *runCtx) checkInstalledDisk() error {
	for _, k := range []string{"disk_img", "img"} {
		d := confGet(r.confPath, k)
		if d == "" {
			continue
		}
		p := resolveConfPath(r.confPath, d)
		fi, err := os.Stat(p)
		if err != nil {
			continue // missing media is the launcher's own error
		}
		if fi.Size() <= installedDiskUnusedMax {
			return fmt.Errorf("installed disk %s is only %.1fKiB — "+
				"the installer left it empty (aborted install?)",
				filepath.Base(p), float64(fi.Size())/1024)
		}
		return nil
	}
	return nil
}

// resolve opens the ops journal entry once the VM dir is known (or
// predicted) — nothing here can fail the run, it only annotates.
