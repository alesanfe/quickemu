package main

import (
	"context"
	"fmt"
	"github.com/alesanfe/quickemu/tools/quickemu-qga"
	"os"
	"strconv"
	"strings"
	"time"
)

// guest_exec.go: guest-exec + guest-fsfreeze verbs.

// ---------- guest-exec ----------

// defaultGuestEnv: controlled environment for guest-exec — a fixed
// PATH baseline rather than inheriting anything from the host (the
// agent substitutes its own defaults, which would silently vary the
// command's environment across guests).
func defaultGuestEnv() []string {
	return []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
}

func actGuestExec() int {
	e := cli.guest.exec
	if len(e.argv) == 0 {
		fmt.Println(" - guest exec: nothing to run (append the command after --).")
		return 1
	}
	var spec qga.ExecSpec
	if e.shell {
		// --shell is the explicit opt-in to sh -c interpretation.
		spec = qga.ShellSpec(strings.Join(e.argv, " "), append(defaultGuestEnv(), e.env...))
	} else {
		spec = qga.ExecSpec{Path: e.argv[0], Arg: e.argv[1:],
			Env: append(defaultGuestEnv(), e.env...), CaptureOutput: true}
	}
	cl, err := guestDial(8 * time.Second)
	if err != nil {
		return guestEmitErr("guest.exec", "guest exec", err)
	}
	defer cl.Close()
	ctx, cancel := guestCtx(e.timeout)
	defer cancel()
	res, err := cl.Exec(ctx, spec, e.maxOutput)
	if err != nil && res == nil {
		return guestEmitErr("guest.exec", "guest exec", err)
	}
	if cli.outFmt == "json" {
		d := map[string]any{
			"pid": res.PID, "exited": res.Exited, "exitCode": res.ExitCode,
			"stdout": string(res.Out), "stderr": string(res.Err),
			"truncated": res.Truncated || res.OutTrunc || res.ErrTrunc,
		}
		if err != nil {
			d["error"] = err.Error()
		}
		if res.Exited && err == nil {
			emitOK("guest.exec", d)
		} else {
			emitEnvelope("guest.exec", false, d, []any{map[string]any{
				"code": "exec_failed", "message": fmt.Sprint(err),
				"severity": "error", "retryable": true}})
		}
	} else {
		os.Stdout.Write(res.Out)
		os.Stderr.Write(res.Err)
		if err != nil {
			return guestFail("guest exec", err)
		}
	}
	if err != nil {
		return 1
	}
	if !res.Exited {
		return 1
	}
	if res.Signal != 0 {
		return 128 + res.Signal
	}
	if res.ExitCode < 0 {
		return 1
	}
	return res.ExitCode
}

// ---------- guest fsfreeze ----------

func actGuestFSFreeze() int {
	f := cli.guest.freeze
	cl, err := guestDial(8 * time.Second)
	if err != nil {
		return guestEmitErr("guest.fsfreeze", "guest fsfreeze", err)
	}
	defer cl.Close()
	ctx, cancel := guestCtx(30 * time.Second)
	defer cancel()
	switch f.sub {
	case "status":
		st, err := cl.FSFreezeStatus(ctx)
		if err != nil {
			return guestEmitErr("guest.fsfreeze", "guest fsfreeze", err)
		}
		if cli.outFmt == "json" {
			emitOK("guest.fsfreeze", map[string]any{"vm": vmname(), "state": string(st)})
		} else {
			fmt.Println(st)
		}
		return 0
	case "freeze":
		if f.hold > 0 {
			// --hold uses the watchdog-protected freeze: the guest is
			// guaranteed a thaw even if this process dies mid-wait.
			fmt.Printf(" - %s: freezing guest filesystems for %s.\n", vmname(), f.hold)
			ferr := cl.WithFreeze(ctx, f.hold+10*time.Second,
				func(context.Context) error {
					time.Sleep(f.hold)
					return nil
				})
			if ferr != nil {
				return guestEmitErr("guest.fsfreeze", "guest fsfreeze", ferr)
			}
			qeEvent("vm.fsfreeze", `{"hold":"`+f.hold.String()+`"}`)
			if cli.outFmt == "json" {
				emitOK("guest.fsfreeze", map[string]any{"vm": vmname(),
					"state": "thawed", "hold": f.hold.String()})
			} else {
				fmt.Printf(" - %s: filesystems frozen and thawed (%s hold).\n", vmname(), f.hold)
			}
			return 0
		}
		n, err := cl.FSFreeze(ctx)
		if err != nil {
			return guestEmitErr("guest.fsfreeze", "guest fsfreeze", err)
		}
		qeEvent("vm.fsfreeze", `{"filesystems":`+strconv.Itoa(n)+`}`)
		if cli.outFmt == "json" {
			emitOK("guest.fsfreeze", map[string]any{"vm": vmname(),
				"state": "frozen", "filesystems": n})
		} else {
			fmt.Printf(" - %s: %d filesystem(s) frozen — run 'guest fsfreeze thaw' to release.\n", vmname(), n)
		}
		return 0
	case "thaw":
		n, err := cl.FSThaw(ctx)
		if err != nil {
			return guestEmitErr("guest.fsfreeze", "guest fsfreeze", err)
		}
		qeEvent("vm.fsthaw", `{"filesystems":`+strconv.Itoa(n)+`}`)
		if cli.outFmt == "json" {
			emitOK("guest.fsfreeze", map[string]any{"vm": vmname(),
				"state": "thawed", "filesystems": n})
		} else {
			fmt.Printf(" - %s: %d filesystem(s) thawed.\n", vmname(), n)
		}
		return 0
	}
	fmt.Println(" - guest fsfreeze: sub-command must be status|freeze|thaw.")
	return 1
}
