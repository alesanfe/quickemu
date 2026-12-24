// guest.go: the guest-* verb family — QEMU Guest Agent operations
// over the universal agent channel (<vmdir>/<vm>-agent.sock, emitted
// for every display mode by quickemu-launch). The verbs are thin
// orchestration over tools/quickemu-qga: dial, classify the typed
// errors for the user, and shape the envelope/text output.
//
// Error text in this file is the user-facing contract: normal errors
// go to stdout (echo parity); only trust/warning lines hit stderr.
package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"github.com/alesanfe/quickemu/tools/quickemu-qga"
	"time"
)

// qgaSock: the agent channel endpoint — the same socket the launcher
// binds and runtimeCleanup reaps (legacy -agent.sock still resolves).
func qgaSock() string {
	return qelib.SockPath(vmdir(), vmname(), qelib.SockAgent)
}

// cli.guest carries the parse output for one queued guest
// action (parse fills it, dispatchGuest's act functions consume it).
// guestState: parsed options of the guest-* verb family (cli.guest).
type guestState struct {
	exec   guestExecOpts
	xfer   guestXferOpts
	power  guestPowerOpts
	freeze guestFreezeOpts
	ip     guestIPOpts
}

type guestExecOpts struct {
	argv      []string
	shell     bool
	env       []string
	timeout   time.Duration
	maxOutput int
}

type guestXferOpts struct {
	src, dst   string
	verify     bool
	restricted bool
	force      bool
	maxSize    int64
}

type guestPowerOpts struct {
	timeout time.Duration
	force   bool
	noWait  bool
}

type guestFreezeOpts struct {
	sub  string // status|freeze|thaw
	hold time.Duration
}

type guestIPOpts struct {
	iface string
	v4    bool
	v6    bool
}

// dispatchGuest: the guest-* action family — one slot in the
// dispatch table (registered beside the other families).
func dispatchGuest(act string) func() int {
	switch act {
	case "guest_ping":
		return actGuestPing
	case "guest_info":
		return actGuestInfo
	case "guest_exec":
		return actGuestExec
	case "guest_push":
		return func() int { return actGuestXfer(true) }
	case "guest_pull":
		return func() int { return actGuestXfer(false) }
	case "guest_shutdown":
		return func() int { return actGuestPower(qga.ShutdownPowerdown) }
	case "guest_reboot":
		return func() int { return actGuestPower(qga.ShutdownReboot) }
	case "guest_halt":
		return func() int { return actGuestPower(qga.ShutdownHalt) }
	case "guest_fsfreeze":
		return actGuestFSFreeze
	case "guest_ip":
		return actGuestIP
	}
	return nil
}

// guestFail maps the client's typed errors onto user-facing lines —
// the socket-missing / agent-absent / not-ready / timeout / bad-reply
// distinction is the actionable part of the error contract.
func guestFail(verb string, err error) int {
	var ae *qga.AgentError
	switch {
	case errors.Is(err, qga.ErrSocketMissing):
		// QE-361/362: never conflate guest-off with agent-absent —
		// the remediation is opposite (boot vs install the agent).
		if st, _ := state(); st != "running" && st != "paused" {
			fmt.Printf(" - %s: the VM is %s — the guest agent only answers while running.\n", verb, st)
		} else {
			fmt.Printf(" - %s: no guest-agent channel — the VM was launched without one (qga=off); relaunch with the channel enabled.\n", verb)
		}
	case errors.Is(err, qga.ErrAgentUnreachable):
		fmt.Printf(" - %s: guest-agent channel unreachable: %v\n", verb, err)
	case errors.Is(err, qga.ErrAgentNotReady):
		fmt.Printf(" - %s: guest-agent not responding — is qemu-guest-agent installed and running in the guest?\n", verb)
	case errors.Is(err, qga.ErrTimeout):
		fmt.Printf(" - %s: timed out waiting for the guest.\n", verb)
	case errors.Is(err, qga.ErrAgentGone):
		fmt.Printf(" - %s: guest-agent connection dropped mid-command.\n", verb)
	case errors.As(err, &ae):
		fmt.Printf(" - %s: guest refused the command (%s: %s) — install/enable the feature in qemu-guest-agent.\n", verb, ae.Class, ae.Desc)
	case errors.Is(err, qga.ErrBadResponse), errors.Is(err, qga.ErrMessageTooBig):
		fmt.Printf(" - %s: invalid guest-agent reply.\n", verb)
	default:
		fmt.Printf(" - %s: %v\n", verb, err)
	}
	return 1
}

// guestEmitErr mirrors guestFail through the v1 envelope — JSON
// callers get the machine-readable error, text callers the line.
func guestEmitErr(cmd, verb string, err error) int {
	if cli.outFmt == "json" {
		code := "guest_error"
		var ae *qga.AgentError
		switch {
		case errors.Is(err, qga.ErrSocketMissing):
			code = "channel_missing"
		case errors.Is(err, qga.ErrAgentUnreachable):
			code = "channel_unreachable"
		case errors.Is(err, qga.ErrAgentNotReady):
			code = "agent_not_ready"
		case errors.Is(err, qga.ErrTimeout):
			code = "timeout"
		case errors.Is(err, qga.ErrAgentGone):
			code = "connection_lost"
		case errors.As(err, &ae):
			code = "agent_error:" + ae.Class
		case errors.Is(err, qga.ErrBadResponse), errors.Is(err, qga.ErrMessageTooBig):
			code = "invalid_response"
		}
		emitFail(cmd, code, err.Error())
		return 1
	}
	return guestFail(verb, err)
}

// guestDial opens the agent channel for the current --vm: the guest
// must be alive — probing first keeps "not running" a clearer story
// than a raw dial error.
func guestDial(timeout time.Duration) (*qga.Client, error) {
	if !vmRunning() {
		return nil, fmt.Errorf("%w (VM is not running)", qga.ErrSocketMissing)
	}
	return qga.Dial(qgaSock(), timeout)
}

// guestCtx derives the command context — verb timeouts land here so
// a hung agent cannot park the CLI forever.
func guestCtx(timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return context.WithTimeout(context.Background(), timeout)
}

// ---------- guest ping / info ----------

func actGuestPing() int {
	cl, err := guestDial(5 * time.Second)
	if err != nil {
		return guestEmitErr("guest.ping", "guest ping", err)
	}
	defer cl.Close()
	ctx, cancel := guestCtx(10 * time.Second)
	defer cancel()
	if err := cl.Ping(ctx); err != nil {
		return guestEmitErr("guest.ping", "guest ping", err)
	}
	if cli.outFmt == "json" {
		emitOK("guest.ping", map[string]any{"vm": vmname(), "alive": true})
		return 0
	}
	fmt.Printf(" - %s: guest agent is alive.\n", vmname())
	return 0
}

func actGuestInfo() int {
	cl, err := guestDial(8 * time.Second)
	if err != nil {
		return guestEmitErr("guest.info", "guest info", err)
	}
	defer cl.Close()
	ctx, cancel := guestCtx(20 * time.Second)
	defer cancel()
	out := map[string]any{"vm": vmname()}
	if gi, err := cl.Info(ctx); err == nil {
		out["agentVersion"] = gi.Version
		n := 0
		for _, sc := range gi.SupportedCommands {
			if sc.Enabled {
				n++
			}
		}
		out["supportedCommands"] = n
	}
	host, _ := cl.HostName(ctx)
	out["hostname"] = host
	if osi, err := cl.OSInfo(ctx); err == nil {
		out["os"] = osi
	}
	if t, err := cl.GuestTime(ctx); err == nil {
		out["guestTime"] = t.Format(time.RFC3339)
	}
	if fs, err := cl.FSInfo(ctx); err == nil {
		out["filesystems"] = len(fs)
	}
	if cli.outFmt == "json" {
		emitOK("guest.info", out)
		return 0
	}
	fmt.Printf(" - %s guest agent report\n", vmname())
	if v, ok := out["agentVersion"]; ok {
		fmt.Printf("   Agent:    %v (%v commands enabled)\n", v, out["supportedCommands"])
	}
	fmt.Printf("   Hostname: %s\n", host)
	if osi, ok := out["os"].(*qga.OSInfo); ok && osi != nil {
		fmt.Printf("   OS:       %s\n", osi.PrettyName)
		fmt.Printf("   Kernel:   %s %s\n", osi.KernelRelease, osi.Architecture)
	}
	if t, ok := out["guestTime"]; ok {
		fmt.Printf("   Time:     %v\n", t)
	}
	if n, ok := out["filesystems"]; ok {
		fmt.Printf("   Filesystems: %v\n", n)
	}
	return 0
}
