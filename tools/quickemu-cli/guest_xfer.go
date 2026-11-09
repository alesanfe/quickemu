// guest_xfer.go: guest push/pull + the power verbs — orchestration
// over the qga client's file transfer and guest-shutdown, plus the
// host-side fallbacks (ACPI via the monitor channel) and force
// escalation.
package main

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/alesanfe/quickemu/tools/quickemu-qga"
)

// ---------- guest push / pull ----------

// actGuestXfer runs one file transfer. push=true reads local→guest,
// false guest→local. The guest path is policy-checked (restricted
// mode), and a pull destination refuses to clobber without --force
// (the write itself is atomic inside the client: temp + rename).
func actGuestXfer(push bool) int {
	x := cli.guest.xfer
	verb, cmd := "guest pull", "guest.pull"
	if push {
		verb, cmd = "guest push", "guest.push"
	}
	// The guest-side path — push writes it, pull reads it.
	guestPath := x.dst
	if !push {
		guestPath = x.src
	}
	fail := func(code, msg string) int {
		if cli.outFmt == "json" {
			emitFail("vm."+cmd, code, msg)
		} else {
			fmt.Printf(" - %s: %s\n", verb, msg)
		}
		return 1
	}
	if x.restricted && !qga.SafeGuestPath(guestPath) {
		return fail("restricted_path", fmt.Sprintf("%q is a restricted guest path (system/traversal/device); rerun with --unsafe if intended.", guestPath))
	}
	local := x.src
	if !push {
		local = x.dst
	}
	if code, msg := checkLocalForXfer(local, push, x); code != "" {
		return fail(code, msg)
	}
	cl, err := guestDial(8 * time.Second)
	if err != nil {
		return guestEmitErr(cmd, verb, err)
	}
	defer cl.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	o := qga.TransferOpts{MaxBytes: x.maxSize, Restricted: x.restricted}
	var res *qga.TransferResult
	if push {
		res, err = cl.Push(ctx, local, guestPath, o)
	} else {
		res, err = cl.Pull(ctx, guestPath, local, o)
	}
	if err != nil {
		return guestEmitErr(cmd, verb, err)
	}
	// Optional hash verification: re-read the remote copy so a
	// silent corruption/short-write surfaces as a mismatch.
	verify := ""
	if x.verify {
		got, verr := cl.VerifyPull(ctx, guestPath, o)
		if verr != nil {
			return guestEmitErr(cmd, verb, verr)
		}
		if got != res.SHA256 {
			fmt.Fprintf(os.Stderr, "WARNING: %s verify mismatch (sent %s, remote %s) — retransferring is advised.\n",
				verb, res.SHA256[:12], got[:12])
			if cli.outFmt == "json" {
				emitFail(cmd, "verify_mismatch", "remote copy hash differs")
			}
			return 1
		}
		verify = res.SHA256
	}
	emitXferResult(cmd, verb, push, res, guestPath, local, verify)
	return 0
}

// checkLocalForXfer: local-side guards — push needs an existing
// regular file within --max-size; pull refuses to overwrite a real
// file without --force. code=="" means the guard passed.
func checkLocalForXfer(local string, push bool, x guestXferOpts) (code, msg string) {
	if push {
		st, err := os.Stat(local)
		if err != nil {
			return "not_found", "local file " + local + " not found."
		}
		if st.IsDir() {
			return "is_directory", local + " is a directory — single-file transfers only."
		}
		if st.Size() > x.maxSize {
			return "too_large", fmt.Sprintf("%s exceeds --max-size (%d > %d bytes).",
				local, st.Size(), x.maxSize)
		}
		return "", ""
	}
	if _, err := os.Stat(local); err == nil && !x.force {
		return "exists", local + " exists — use --force to overwrite."
	}
	return "", ""
}

// emitXferResult: the transfer event + JSON/human outcome line.
func emitXferResult(cmd, verb string, push bool, res *qga.TransferResult,
	guestPath, local, verify string) {
	qeEvent("vm.guest-transfer", fmt.Sprintf(`{"dir":%q,"bytes":%d}`,
		map[bool]string{true: "push", false: "pull"}[push], res.Bytes))
	if cli.outFmt == "json" {
		emitOK(cmd, map[string]any{"vm": vmname(), "bytes": res.Bytes,
			"sha256": res.SHA256, "verified": verify != "",
			"guestPath": guestPath, "localPath": local,
			"truncated": res.Trunc})
		return
	}
	fmt.Printf(" - %s: %d bytes -> %s", verb, res.Bytes, guestPath)
	if !push {
		fmt.Printf(" (saved %s)", local)
	}
	if verify != "" {
		fmt.Printf(" [sha256 %s verified]", verify[:12])
	}
	if res.Trunc {
		fmt.Printf(" [truncated at --max-size]")
	}
	fmt.Println()
}

// ---------- guest shutdown / reboot / halt ----------

// actGuestPower: QGA first (guest-shutdown is the cleanest path —
// the agent orchestrates the OS shutdown), monitor ACPI as the
// fallback, and --force as the only escalation to hard power off.
// Confirmation is state-driven: the VM must actually leave/keep the
// running state, not just ACK the request.
func actGuestPower(mode qga.ShutdownMode) int {
	pw := cli.guest.power
	name := map[qga.ShutdownMode]string{
		qga.ShutdownPowerdown: "shutdown", qga.ShutdownHalt: "halt",
		qga.ShutdownReboot: "reboot"}[mode]
	cmd := "guest." + name
	if !vmRunning() {
		return guestEmitErr(cmd, "guest "+name,
			fmt.Errorf("%w (VM is not running)", qga.ErrSocketMissing))
	}
	// Try the agent first — a missing channel/agent falls straight
	// to the monitor path instead of erroring.
	cl, derr := guestDial(5 * time.Second)
	graceful := false
	if derr == nil {
		ctx, cancel := guestCtx(15 * time.Second)
		err := cl.Shutdown(ctx, mode)
		cancel()
		cl.Close()
		if err == nil {
			graceful = true
		} else {
			fmt.Fprintf(os.Stderr, "WARNING: guest-agent %s failed (%v) — falling back to monitor.\n", name, err)
		}
	}
	if !graceful {
		if rc, handled := guestMonitorFallback(mode, cmd, name, pw); handled {
			return rc
		}
		qeEvent("vm."+name+"-requested", `{"via":"monitor"}`)
	} else {
		qeEvent("vm."+name+"-requested", `{"via":"qga"}`)
	}
	// --no-wait reports the request; a reboot stays running by
	// definition, so waiting would only burn the timeout.
	if pw.noWait || mode == qga.ShutdownReboot {
		if cli.outFmt == "json" {
			emitOK(cmd, map[string]any{"vm": vmname(), "state": "requested",
				"via": map[bool]string{true: "qga", false: "monitor"}[graceful]})
		} else {
			fmt.Printf(" - %s (%d) %s requested.\n", vmname(), readPID(), name)
		}
		return 0
	}
	return awaitGuestStop(cmd, name, pw, graceful)
}

// guestMonitorFallback: ACPI path when the agent is absent — system_
// powerdown for shutdown/halt (the OS still gets a clean request),
// system_reset for reboot. handled=true when the path already
// resolved the outcome (force-stop or an emit error).
func guestMonitorFallback(mode qga.ShutdownMode, cmd, name string, pw guestPowerOpts) (int, bool) {
	var rc int
	if mode == qga.ShutdownReboot {
		rc = vmControl("system_reset", qmpCmd("system_reset", nil))
	} else {
		rc = vmControl("system_powerdown", qmpCmd("system_powerdown", nil))
	}
	if rc == 0 {
		return 0, false
	}
	if pw.force {
		return guestForceStop(name, pw.timeout), true
	}
	msg := "agent unavailable and no monitor channel"
	if mode == qga.ShutdownReboot {
		msg = "no monitor channel and no agent"
	}
	return guestEmitErr(cmd, "guest "+name, fmt.Errorf("%s", msg)), true
}

// awaitGuestStop waits for the state to actually leave "running" —
// the request being ACK'd is not the contract, the VM stopping is.
func awaitGuestStop(cmd, name string, pw guestPowerOpts, graceful bool) int {
	deadline := time.Now().Add(pw.timeout)
	for time.Now().Before(deadline) {
		st, _ := state()
		if st == "stopped" || st == "stale" || st == "stopping" || !vmPidAlive() {
			if cli.outFmt == "json" {
				emitOK(cmd, map[string]any{"vm": vmname(), "state": "stopped",
					"via": map[bool]string{true: "qga", false: "monitor"}[graceful]})
			} else {
				fmt.Printf(" - %s %s complete.\n", vmname(), name)
			}
			return 0
		}
		time.Sleep(500 * time.Millisecond)
	}
	// Timeout: the request went out but the guest never left running.
	if pw.force {
		return guestForceStop(name, pw.timeout)
	}
	if cli.outFmt == "json" {
		emitFail(cmd, "timeout", fmt.Sprintf(
			"%s requested but guest still running after %s (use --force to hard-stop).",
			name, pw.timeout))
	} else {
		fmt.Printf(" - %s: %s requested but guest still running after %s (use --force to hard-stop).\n",
			vmname(), name, pw.timeout)
	}
	return 1
}

// guestForceStop: the explicit-flag escalation — monitor "quit"
// first (still orderly for QEMU), SIGKILL only as the last resort.
// Only reachable under --force: never a default path.
func guestForceStop(name string, timeout time.Duration) int {
	pid := readPID()
	machineTransition(stStopping, "quickemu-guest-force-"+name, "quickemu-cli")
	if monitorSendCmdQuiet("quit") != 0 {
		hmp("quit")
	}
	deadline := time.Now().Add(timeout)
	for alive(pid) && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	if alive(pid) {
		if p, err := os.FindProcess(pid); err == nil {
			p.Signal(syscall.SIGKILL)
		}
		for i := 0; i < 40 && alive(pid); i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if alive(pid) {
		if cli.outFmt == "json" {
			emitFail("guest."+name, "stop_failed",
				fmt.Sprintf("%s (%d) did not stop.", vmname(), pid))
		} else {
			fmt.Printf(" - %s (%d) did not stop.\n", vmname(), pid)
		}
		return 1
	}
	machineTransition(stStopped, "force-"+name, "quickemu-cli")
	runtimeCleanup()
	if cli.outFmt == "json" {
		emitOK("guest."+name, map[string]any{"vm": vmname(), "state": "stopped", "forced": true})
	} else {
		fmt.Printf(" - %s (%d) stopped (forced).\n", vmname(), pid)
	}
	return 0
}
