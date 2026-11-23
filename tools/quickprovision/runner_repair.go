package main

import (
	"errors"
	"golang.org/x/crypto/ssh"
	"slices"
	"strconv"
	"strings"
	"time"
)

// runner_repair.go: per-check execution — run, probe, the
// repair approval gate, repair actions and post-repair re-verify.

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
