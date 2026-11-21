package main

// reconfigure.go: AUT-MID-002/003 — re-apply a profile's provisioning
// (packages/services/files/commands + verify checks) to an
// already-installed guest over SSH. This is NOT the pipeline's
// "reconfigure" step (second-boot conf rewrite) and NOT a profile
// edit: the guest keeps its disks, users and installed OS; only the
// provisioning layer runs again.
//
// Auth model: seal() deletes the ephemeral run key by design
// (QP-SEC-003), so reconfigure authenticates with the profile's own
// credentials — identity.ssh_key_file (private key) and/or the
// resolved password (password/password_env). A run that never sealed
// keeps its key under the original artifacts dir, but reconfigure
// deliberately does not reuse it: the profile is the credential
// contract.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// reconfigureSteps is the pipeline a reconfigure run executes when the
// guest is already up — the VM, disk and OS already exist, so
// resolve/acquire/prepare/await/reconfigure(boot)/shutdown/seal do
// not apply. When SSH is unreachable the guest gets booted first —
// reconfigureStepsFor prepends launch/wait-ssh (AUT-MID-002): a
// completed run powers its VM off, so "re-apply provisioning" must
// boot the installed system before it can reach it.
var reconfigureSteps = []string{"provision", "verify"}

// reconfigureStepsFor picks the step list for the guest's actual
// power state: reachable → provision+verify only; powered off →
// boot via the conf (its port_forwards still map sshPort→22) then
// wait for sshd; alive but not yet listening → just wait.
func reconfigureStepsFor(sshUp, vmAlive bool) []string {
	switch {
	case sshUp:
		return reconfigureSteps
	case vmAlive:
		return append([]string{"wait-ssh"}, reconfigureSteps...)
	default:
		// "launch" (not "launch-installed") so r.launch's progress
		// records carry the declared step id.
		return append([]string{"launch", "wait-ssh"}, reconfigureSteps...)
	}
}

// vmProcessAlive reports whether the VM's pidfile names a live qemu —
// distinguishes "off, needs boot" from "booting, just wait for sshd".
func vmProcessAlive(vmDir, vmName string) bool {
	pid := readPidFile(vmDir, vmName)
	return pid > 0 && pidAlive(pid)
}

// cmdReconfigure parses flags and delegates — kept thin like the
// other subcommands so dispatch stays a switch.
func cmdReconfigure(args []string) int {
	pf := flag(args, "--profile", "")
	vmdir := flag(args, "--vmdir", "")
	if pf == "" || vmdir == "" {
		emitErr("BAD_ARGS", "--profile and --vmdir required")
		return 1
	}
	abs, err := filepath.Abs(pf)
	if err != nil {
		emitErr("BAD_ARGS", "--profile: "+err.Error())
		return 1
	}
	p, err := loadProfile(abs)
	if err != nil {
		emitErr("BAD_PROFILE", err.Error())
		return 1
	}
	if err := mergeRepairApprove(p, flag(args, "--repair-approve", "")); err != nil {
		emitErr("BAD_ARGS", err.Error())
		return 1
	}
	prov, err := pickProvider(p)
	if err != nil {
		emitErr("NO_PROVIDER", err.Error())
		return 1
	}
	vd, err := filepath.Abs(vmdir)
	if err != nil {
		emitErr("BAD_ARGS", "--vmdir: "+err.Error())
		return 1
	}
	return reconfigureRun(p, prov, filepath.Dir(abs), vd,
		flag(args, "--run", ""))
}

// reconfigureRun executes the provisioning+verify pipeline against the
// guest described by vmdir's newest completed run state.
func reconfigureRun(p *Profile, prov provider, profileDir,
	vmdir, wantRun string) int {
	st, err := pickReconfigureRun(vmdir, wantRun)
	if err != nil {
		emitErr("RECONFIGURE", err.Error())
		return 1
	}
	if live, why := liveRunUnder(vmdir, st.RunID); live {
		emitErr("RECONFIGURE_LIVE",
			"another run ("+why+") is live under "+vmdir+
				" — cancel it before reconfiguring")
		return 1
	}
	confPath, vmName, err := findReconfigureConf(vmdir)
	if err != nil {
		emitErr("RECONFIGURE", err.Error())
		return 1
	}
	auth, err := reconfigureAuth(p, profileDir)
	if err != nil {
		emitErr("RECONFIGURE", err.Error())
		return 1
	}
	if len(auth) == 0 {
		emitErr("NO_CREDENTIALS",
			"reconfigure needs identity.ssh_key_file or a password "+
				"(password/password_env) — the run's ephemeral key "+
				"is deleted at seal by design")
		return 1
	}
	if st.SSHPort <= 0 {
		emitErr("RECONFIGURE",
			"run "+st.RunID+" state carries no sshPort — cannot reach the guest")
		return 1
	}
	runID := newRunID()
	artDir := filepath.Join(vmdir, ".quickprovision", "reconf-"+runID)
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		emitErr("RECONFIGURE", "artifacts: "+err.Error())
		return 1
	}
	r := &runCtx{
		p: p, prov: prov, workdir: filepath.Dir(vmdir),
		profileDir: profileDir, runID: runID,
		startedAt: time.Now(), createdAt: time.Now(),
		origin:      os.Getenv("QUICKPROVISION_ORIGIN"),
		profileHash: profileHashOf(p.sourcePath),
		vmDir:       vmdir, vmName: vmName, confPath: confPath,
		artDir: artDir, sshPort: st.SSHPort, auth: auth,
	}
	// Probe once up front: a completed run powered its VM off, so the
	// common case prepends launch+wait-ssh. A single 5s dial decides —
	// cheaper than discovering it inside the provision step.
	sshUp := false
	if c, err := sshDialAuth(r.sshPort, prov.sshUser(p), auth...); err == nil {
		c.Close()
		sshUp = true
	}
	steps := reconfigureStepsFor(sshUp, vmProcessAlive(vmdir, vmName))
	// No state.json, no ops-journal entry: a reconfigure is an action
	// on an existing run, not a resumable pipeline — `list`/`resume`
	// must never pick it up. Evidence lives in events.jsonl +
	// SHA256SUMS under the reconf-* dir.
	r.e = newEmitter(runID, vmName, vmdir, artDir, false)
	defer r.e.close()
	r.snapshotProvisionSources()
	r.e.emit("run.started", map[string]any{
		"profile": p.Profile.Name, "os": p.System.OS,
		"release": p.System.Release, "provider": prov.id(),
		"steps": steps, "mode": "reconfigure",
		"targetRun": st.RunID, "vm": vmName, "dir": vmdir,
		"recheckIntervalMin": p.Automation.RecheckIntervalMin,
		"profileHash":        r.profileHash, "origin": r.origin})
	r.e.emit("plan.resolved", map[string]any{
		"conf": confPath, "sshPort": r.sshPort, "vmDir": vmdir,
		"opId": "", "steps": steps})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for i, id := range steps {
		err := r.e.step(id, i+1, len(steps), func() error {
			return r.dispatch(ctx, id)
		})
		if err != nil {
			r.lastErr = err.Error()
			return r.failRun("STEP_FAILED",
				fmt.Errorf("%s: %w", id, err))
		}
	}
	// Same integrity tail a sealed run gets — minus the snapshot and
	// manifest (there is no install to snapshot).
	writeSHA256SUMS(artDir)
	if err := r.signArtifacts(); err != nil {
		return r.failRun("STEP_FAILED", err)
	}
	r.emitArtifactsManifest(true)
	r.e.emit("run.completed", map[string]any{
		"vm": vmName, "dir": vmdir, "artifacts": artDir})
	return 0
}

// pickReconfigureRun selects the run state reconfigure borrows its
// SSH port from. wantRun pins a specific runId; otherwise the newest
// COMPLETED run wins — unfinished runs must be resumed, not
// reconfigured on top.
func pickReconfigureRun(vmdir, wantRun string) (*runState, error) {
	matches, _ := filepath.Glob(filepath.Join(vmdir,
		".quickprovision", "*", "state.json"))
	var best *runState
	var bestMod time.Time
	for _, m := range matches {
		fi, err := os.Stat(m)
		if err != nil || fi.Size() > 1<<20 {
			continue
		}
		b, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var st runState
		if json.Unmarshal(b, &st) != nil || st.RunID == "" ||
			!safeJournalID(st.RunID) {
			continue
		}
		if wantRun != "" {
			if st.RunID == wantRun {
				if st.Status != "completed" {
					return nil, fmt.Errorf(
						"run %s is %s — only completed runs can be "+
							"reconfigured (resume unfinished ones)",
						st.RunID, st.Status)
				}
				return &st, nil
			}
			continue
		}
		if st.Status != "completed" {
			continue
		}
		if best == nil || fi.ModTime().After(bestMod) {
			best, bestMod = &st, fi.ModTime()
		}
	}
	if wantRun != "" {
		return nil, fmt.Errorf("no run %q under %s", wantRun, vmdir)
	}
	if best == nil {
		return nil, fmt.Errorf("no completed runs under %s", vmdir)
	}
	return best, nil
}

// liveRunUnder reports whether any OTHER unfinished run under vmdir
// still looks alive — reconfiguring on top of an in-flight resume
// would interleave guest commands.
func liveRunUnder(vmdir, exceptRun string) (bool, string) {
	matches, _ := filepath.Glob(filepath.Join(vmdir,
		".quickprovision", "*", "state.json"))
	for _, m := range matches {
		fi, err := os.Stat(m)
		if err != nil || fi.Size() > 1<<20 {
			continue
		}
		b, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var st runState
		if json.Unmarshal(b, &st) != nil || st.RunID == "" ||
			st.RunID == exceptRun || st.Status == "completed" ||
			!safeJournalID(st.RunID) {
			continue
		}
		if !safeJournalID(st.OpID) {
			st.OpID = ""
		}
		if live, why := runAppearsLive(vmdir, &st); live {
			return true, st.RunID + " (" + why + ")"
		}
	}
	return false, ""
}

// findReconfigureConf locates the VM's .conf for manifest/metadata —
// nested layout (<vmdir>/<name>.conf) first, then the newest parent
// conf whose derived vmDir is this one (flat layout).
func findReconfigureConf(vmdir string) (confPath, vmName string, err error) {
	vmdir = filepath.Clean(vmdir)
	base := filepath.Base(vmdir)
	cand := filepath.Join(vmdir, base+".conf")
	if _, err := os.Stat(cand); err == nil {
		return cand, base, nil
	}
	parent := filepath.Dir(vmdir)
	ents, _ := filepath.Glob(filepath.Join(parent, "*.conf"))
	var newest string
	var mt int64
	for _, c := range ents {
		if filepath.Clean(deriveVMDir(c)) != vmdir {
			continue
		}
		if st, err := os.Stat(c); err == nil &&
			st.ModTime().Unix() >= mt {
			mt, newest = st.ModTime().Unix(), c
		}
	}
	if newest == "" {
		return "", "", fmt.Errorf("no .conf found for %s", vmdir)
	}
	return newest, strings.TrimSuffix(filepath.Base(newest), ".conf"), nil
}

// reconfigureAuth builds the SSH auth list from the profile's own
// credentials: identity.ssh_key_file (private key, resolved against
// the profile dir) first, then the resolved password. Either may be
// absent — both absent yields an empty list and NO_CREDENTIALS.
func reconfigureAuth(p *Profile, profileDir string) ([]ssh.AuthMethod, error) {
	var out []ssh.AuthMethod
	if kf := p.Identity.SSHKeyFile; kf != "" {
		path := kf
		if !filepath.IsAbs(path) {
			path = filepath.Join(profileDir, path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("ssh_key_file: %w", err)
		}
		signer, err := ssh.ParsePrivateKey(b)
		if err != nil {
			return nil, fmt.Errorf("ssh_key_file: %w", err)
		}
		out = append(out, ssh.PublicKeys(signer))
	}
	if p.Identity.Password != "" {
		out = append(out, ssh.Password(p.Identity.Password))
	}
	return out, nil
}
