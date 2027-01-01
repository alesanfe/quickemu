package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// runtimeCleanup: vm_runtime_cleanup parity — when a pidfile exists but
// its process is dead the VM died uncleanly; drop every runtime
// artefact a boot can leave behind plus stale op locks, and record a
// vm.stopped event. Runs before cli.actions and before boot, like Bash's
// main flow.
// requireRunningEmit: the shared " - <vm> is not running." guard — the
// v1 contract needs a typed failure envelope, not a bare text line
// (stdout text would read as EMPTY_RESPONSE → legacy double-run).
func requireRunningEmit(cmd string) bool {
	if !vmRunning() {
		if cli.outFmt == "json" {
			emitFail(cmd, "not_running", vmname()+" is not running.")
		} else {
			fmt.Println(" - " + vmname() + " is not running.")
		}
		return false
	}
	return true
}

func runtimeCleanup() {
	// Boot reconcile (QE-003): sync the persisted machine record
	// against pidfile/fingerprint/socket/QMP truth BEFORE anything
	// acts on it — crash vs requested-stop is decided here.
	machineReconcile()
	// Op-journal reconnect (QE-004): ops whose worker died — or whose
	// bootId predates this boot — are marked failed; output stays in
	// the journal, not on the CLI's stdout contract.
	if qelib.FileExists(filepath.Join(vmdir(), "ops")) {
		tool("quickemu-ops", "recover", "--vmdir", vmdir())
	}
	if !(readPID() > 0 && !vmPidAlive()) {
		return
	}
	dir, name := vmdir(), vmname()
	for _, ext := range []string{
		".pid", ".paused", ".spice", ".sock", ".ports", ".runtime.json",
		"-qmp.socket", "-monitor.socket", "-serial.socket", "-agent.sock",
	} {
		os.Remove(filepath.Join(dir, name+ext))
	}
	// .s stays: removing it races a relaunch that already recreated
	// the dir and is binding its chardev sockets (same ENOENT-on-
	// bind failure the launch reaper hit). Stale channel files are
	// unlinked by the next bind per the SockBind contract.
	// <vm>.state.json is NOT reaped — the machine record survives
	// cleanup so the next boot can tell crashed from stopped.
	os.RemoveAll(filepath.Join(dir, name+".lock"))
	os.RemoveAll(filepath.Join(dir, name+".lock.shared"))
	inventoryTouch("stopped")
	qeEvent("vm.stopped", "")
}

// monitorReady: a live monitor channel exists (QMP or HMP socket) —
// the vm_qmp_socket_ready || vm_monitor_socket_ready disjunction.
func monitorReady() bool {
	if st, err := os.Stat(qmpSock()); err == nil && st.Mode()&os.ModeSocket != 0 {
		return true
	}
	return monitorSockReady()
}

// monitorControl: vm_control parity for a bare HMP verb (stop/cont) —
// QMP execute first, human monitor as the fallback path.
func monitorControl(cmd string) bool {
	return vmControl(cmd, qmpCmd(cmd, nil)) == 0
}

func actPause() int {
	if !requireRunningEmit("vm.paused") {
		return 1
	}
	conf := confKV()
	if conf["monitor"] != "none" && monitorReady() {
		if !monitorControl("stop") {
			if cli.outFmt == "json" {
				emitFail("vm.paused", "monitor_send_failed", "pause request was not accepted")
			}
			return 1
		}
	} else if err := qelib.ProcessSignal(readPID(), sigStop); err != nil {
		if cli.outFmt == "json" {
			emitFail("vm.paused", "signal_failed", err.Error())
		}
		return 1
	}
	if werr := os.WriteFile(filepath.Join(vmdir(), vmname()+".paused"), nil, 0644); werr != nil {
		fmt.Fprintf(os.Stderr, "WARNING: paused but marker write failed: %v\n", werr)
	}
	machineTransition(stPaused, "pause", "quickemu-cli")
	qeEvent("vm.paused", "")
	if cli.outFmt == "json" {
		emitOK("vm.paused", map[string]any{"vm": vmname(), "pid": readPID()})
	} else {
		fmt.Printf(" - %s (%d) paused.\n", vmname(), readPID())
	}
	return 0
}

func actResume() int {
	// QE-020: a suspended VM resumes by cold-booting from the saved
	// state image — the same verb, the state machine picks the path.
	if suspendedState() {
		return actResumeSuspended()
	}
	if !requireRunningEmit("vm.resumed") {
		return 1
	}
	conf := confKV()
	if conf["monitor"] != "none" && monitorReady() {
		if !monitorControl("cont") {
			if cli.outFmt == "json" {
				emitFail("vm.resumed", "monitor_send_failed", "resume request was not accepted")
			}
			return 1
		}
		qeEvent("vm.resumed", "")
	} else if err := qelib.ProcessSignal(readPID(), sigCont); err != nil {
		if cli.outFmt == "json" {
			emitFail("vm.resumed", "signal_failed", err.Error())
		}
		return 1
	}
	machineTransition(stRunning, "resume", "quickemu-cli")
	os.Remove(filepath.Join(vmdir(), vmname()+".paused"))
	if cli.outFmt == "json" {
		emitOK("vm.resumed", map[string]any{"vm": vmname(), "pid": readPID()})
	} else {
		fmt.Printf(" - %s (%d) resumed.\n", vmname(), readPID())
	}
	return 0
}

// actShutdown: shutdown_vm — graceful ACPI system_powerdown over the
// monitor; errors when the VM has no monitor channel (--kill forces).
// A successful request records running→stopping (guest-shutdown) so a
// later dead pid reconciles as a completed stop, never a crash.
func actShutdown() int {
	firePreStopHook()
	rc := monitorAction("system_powerdown", "vm.shutdown-requested", "shutdown", "vm.shutdown")
	if rc == 0 {
		machineTransition(stStopping, "guest-shutdown", "quickemu-cli")
	}
	return rc
}

// actPowerdown: --powerdown — same ACPI system_powerdown request as
// --shutdown (the GUI's batch stop sends this spelling); the envelope
// reports `vm.powerdown` so the caller's command-match resolves.
func actPowerdown() int {
	firePreStopHook()
	rc := monitorAction("system_powerdown", "vm.powerdown-requested", "powerdown", "vm.powerdown")
	if rc == 0 {
		machineTransition(stStopping, "guest-powerdown", "quickemu-cli")
	}
	return rc
}

// actReset: reset_vm — immediate system_reset over the monitor.
func actReset() int {
	return monitorAction("system_reset", "vm.reset-requested", "reset", "vm.reset")
}

// monitorAction: Bash monitor_send_cmd && { event + echo } — a failed
// send surfaces only the monitor warning, no success line. emit is
// the v1 command name the envelope reports in --format json mode.
func monitorAction(cmd, event, verb, emit string) int {
	if !requireRunningEmit(emit) {
		return 1
	}
	conf := confKV()
	if conf["monitor"] == "none" || !monitorSockReady() {
		if cli.outFmt == "json" {
			emitFail(emit, "no_monitor", vmname()+": no monitor channel; use --kill to force stop.")
		} else {
			fmt.Printf(" - %s: no monitor channel; use --kill to force stop.\n", vmname())
		}
		return 1
	}
	if monitorSendCmdQuiet(cmd) != 0 {
		if cli.outFmt == "json" {
			emitFail(emit, "monitor_send_failed", "monitor command was not accepted")
		}
		return 1
	}
	qeEvent(event, "")
	if cli.outFmt == "json" {
		emitOK(emit, map[string]any{"vm": vmname(), "pid": readPID(), "request": cmd})
	} else {
		fmt.Printf(" - %s (%d) %s requested.\n", vmname(), readPID(), verb)
	}
	return 0
}

// vmOp runs `quickemu-vm <sub> <rest...>`; args are produced lazily at
// dispatch time so vmdir()/vmname() see the parsed --vm flag.
// vmLockedOps: the mutating ops run under the EXCLUSIVE VM lock —
// delete/clone/rename/export like Bash's vm_lock_acquire set, plus
// the QE-002 exclusive set: import, disk ops, snapshot apply and
// every other state-changing vm op.
var vmLockedOps = map[string]bool{
	"delete": true, "delete-disk": true, "delete-plan": true,
	"clone": true, "linked-clone": true, "rename": true, "move": true,
	"export": true, "ova-export": true, "import": true, "autostart": true,
	"shortcut": true, "shortcut-delete": true,
	"backup": true, "backup-restore": true, "backup-prune": true,
	"trash-empty": true, "trash-restore": true,
	"compact": true, "convert": true, "resize": true, "resize-commit": true, "rekey": true,
	"snapshot-create": true, "snapshot-apply": true,
	"snapshot-delete": true, "snapshot-consolidate": true,
	"snapshot-register": true, "snapshot-unregister": true,
	"snapshot-policy": true,
}

// vmSharedOps: read-only vm ops — concurrent with other readers, never
// concurrent with an exclusive writer (QE-002 shared lock).
var vmSharedOps = map[string]bool{
	"snapshot-list": true, "snapshot-list-json": true,
	"snapshot-tree": true, "snapshot-info": true, "snapshot-verify": true,
	"backup-list": true, "backup-verify": true, "trash-list": true,
}

// firePreStopHook — QE-438: user-initiated stops (quit, kill, ACPI
// powerdown) run hook_pre_stop before the request goes out. Warn-only
// by design: a broken hook must never brick the user's ability to stop
// their own VM — the opposite of fail-closed pre_start, where not
// starting is the safe outcome. post_stop needs no wiring here: the
// launcher's reaper fires it when the process is confirmed gone,
// however the VM died.
func firePreStopHook() {
	if cli.dryRunFlag {
		return
	}
	// A stopped VM has no stop to precede — without this gate the
	// ACPI paths (shutdown/powerdown), which only discover the dead
	// VM inside monitorAction, would fire the hook spuriously.
	if !vmPidAlive() {
		return
	}
	conf := confKV()
	if herr := qelib.RunHook(qelib.HookPreStop, conf["hook_pre_stop"],
		vmname(), vmdir(), cli.vmConf, qelib.HookTimeout(conf["hook_timeout"])); herr != nil {
		// stderr in both output modes — a stray stdout line would
		// corrupt the envelope stream JSON consumers parse.
		fmt.Fprintln(os.Stderr, "WARNING! "+herr.Error())
	}
}

func actStop(force bool) int {
	// kill_vm gates on the pidfile alone, but going through the
	// instance verify keeps a foreign or recycled pid safe from a
	// blind SIGKILL — same refusal, minus the hazard.
	if force && cli.outFmt != "json" {
		fmt.Println("Killing " + vmname())
	}
	pid := readPID()
	if !vmPidAlive() {
		if cli.outFmt == "json" {
			emitOK("vm.stopped", map[string]any{"vm": vmname(), "alreadyStopped": true})
		} else {
			fmt.Println(" - " + vmname() + " is not running.")
		}
		runtimeCleanup()
		return 0
	}
	firePreStopHook()
	if force {
		machineTransition(stStopping, "quickemu-kill", "quickemu-cli")
		killed := false
		if p, err := os.FindProcess(pid); err == nil {
			killed = p.Signal(syscall.SIGKILL) == nil
		}
		if !killed {
			if cli.outFmt == "json" {
				emitFail("vm.stopped", "kill_failed", fmt.Sprintf("%s (%d) was not killed.", vmname(), pid))
			} else {
				fmt.Printf(" - %s (%d) was not killed.\n", vmname(), pid)
			}
			return 0
		}
		for i := 0; i < 40 && alive(pid); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if cli.outFmt == "json" {
			emitOK("vm.stopped", map[string]any{"vm": vmname(), "pid": pid, "forced": true})
		} else {
			fmt.Printf(" - %s (%d) killed.\n", vmname(), pid)
		}
		machineTransition(stStopped, "killed", "quickemu-cli")
		runtimeCleanup()
		return 0
	}
	// stop_vm is a Go-only action (Bash maps --kill/--shutdown): "quit"
	// is a privileged monitor write — the human monitor first, QMP
	// human-monitor-command when the VM runs monitor=none with only
	// the control socket up.
	machineTransition(stStopping, "quickemu-stop", "quickemu-cli")
	if monitorSendCmdQuiet("quit") != 0 {
		hmp("quit")
	}
	for i := 0; i < 40 && alive(pid); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if alive(pid) {
		// quit never landed (or QEMU ignored it) — reporting
		// "stopped" and wiping runtime state would orphan a live VM.
		if cli.outFmt == "json" {
			emitFail("vm.stopped", "stop_failed", fmt.Sprintf("%s (%d) did not stop.", vmname(), pid))
		} else {
			fmt.Printf(" - %s (%d) did not stop.\n", vmname(), pid)
		}
		return 1
	}
	machineTransition(stStopped, "stopped", "quickemu-cli")
	runtimeCleanup()
	if cli.outFmt == "json" {
		emitOK("vm.stopped", map[string]any{"vm": vmname(), "pid": pid})
	} else {
		fmt.Println(" - " + vmname() + " stopped.")
	}
	return 0
}

func actLaunch() int {
	// actLaunch runs without runActions (the no-cli.actions default path)
	// — the boot reconcile has to happen here too.
	machineReconcile()
	conf := confKV()
	get := func(k string) string {
		if v := cli.confOpts[k]; v != "" {
			return v
		}
		return conf[k]
	}
	// First-boot zero-config (DP-06.3): a <confbase>.provision.toml
	// next to the conf means quickget left an unattended-install
	// profile and the VM has never been provisioned — drive the
	// pipeline instead of booting the installer interactively. On
	// success the flow falls through to the normal launch below:
	// one command, download to desktop, nothing to answer.
	if rc, driven := driveFirstBootProvision(); driven {
		if rc != 0 {
			return rc
		}
	}
	// Already-running parity: a second `quickemu --vm x.conf` never
	// spawns a second QEMU — Bash attaches the viewer to the live
	// instance instead. Without this the two QEMU processes race over
	// the pidfile/sockets in the VM dir.
	if vmRunning() {
		return reportAlreadyRunning(get)
	}
	// vm_runtime_cleanup parity: a stale pidfile means an unclean
	// shutdown — remove leftover state before booting (Bash does this
	// in its main flow before any launch).
	runtimeCleanup()
	// viewer_param_check (launch path only — skipped on --dry-run):
	// viewer must be none|spicy|remote-viewer — and the binary must be
	// installed when the boot would actually launch it. startViewer's
	// own guard attaches the viewer only for display=spice, so a
	// display=none headless boot must not demand a GUI viewer binary
	// it will never invoke (CI containers and headless servers carry
	// no spice-gtk at all — the unconditional check made those guests
	// unbootable for no reason).
	if !checkViewer(get("viewer"), get("display")) {
		return 1
	}
	machineTransition(stPreparing, "launch", "quickemu-cli")
	// vm_lock_acquire parity: the boot runs under the exclusive VM
	// lock so a concurrent launch fails LOCK_BUSY instead of racing
	// the pidfile/sockets window (release right after spawn, like
	// Bash's vm_lock_release post-qemu_spawn).
	if !vmLockAcquireOp("start") {
		machineTransition(stStopped, "lock-busy", "quickemu-cli")
		if cli.outFmt == "json" {
			emitFail("vm.started", "lock_busy", "another quickemu operation holds the VM lock")
		}
		return 1
	}
	machineTransition(stStarting, "spawn", "quickemu-cli")
	// stderr tees through either way (human parity); capturing it lets
	// the JSON failure envelope carry the launcher's ERROR! line
	// instead of a stdout progress echo.
	out, serr, err := toolBoth("quickemu-launch", overrideEnv(), cli.vmConf, "--run")
	if cli.outFmt != "json" {
		fmt.Print(out)
	}
	vmLockRelease()
	if err != nil {
		machineTransition(stStopped, "launch-failed", "quickemu-cli")
		if cli.outFmt == "json" {
			emitFail("vm.started", "launch_failed", toolErrMsg(serr, out, err))
		}
		return 1
	}
	machineTransition(stRunning, "spawned", "quickemu-cli")
	inventoryTouch("running")
	// qemu_spawn emits vm.started once the QEMU pid is published.
	if p := readPID(); p > 0 {
		// Strong fingerprint (QE-001): record the real exe path and
		// the full-args hash into runtime.json while the freshly
		// spawned pid is provably ours.
		fingerprintAugment(p)
		qeEvent("vm.started", fmt.Sprintf(`{"pid":%d}`, p))
	}
	startViewer(get)
	// Auto-skip the press-any-key prompt on uninstalled Windows guests.
	if get("iso") != "" && strings.HasPrefix(get("guest_os"), "windows") {
		for i := 0; i < 5; i++ {
			time.Sleep(1 * time.Second)
			monitorSendCmd("sendkey ret")
		}
	}
	// monitor_cmd conf key: Bash sends it after every boot.
	if mc := get("monitor_cmd"); mc != "" && cli.extra["monitor-cmd"] == "" {
		monitorSendCmd(mc)
	}
	if cli.outFmt == "json" {
		emitOK("vm.started", map[string]any{"vm": vmname(), "pid": readPID()})
	}
	return 0
}

// planCommand extracts the QEMU invocation from the launcher's human
// plan output. The argv is always the final non-empty stdout line; the
// preceding lines are progress/diagnostic echoes, not part of the
// command contract carried by vm.plan JSON.
func planCommand(out string) string {
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

func actDryRun() int {
	if cli.outFmt == "json" {
		// execution-plan.schema parity: the envelope IS the output —
		// human plan lines would corrupt the single-envelope contract.
		// stderr is captured as well: quickemu-launch reports the
		// failure reason there, and progress echoes alone would be a
		// nonsense plan_failed message.
		out, serr, err := toolBoth("quickemu-launch", overrideEnv(), cli.vmConf)
		if err == nil {
			emitOK("vm.plan", map[string]any{"vm": vmname(),
				"command": planCommand(out)})
		} else {
			emitFail("vm.plan", "plan_failed", toolErrMsg(serr, out, err))
		}
		return rc(err)
	}
	out, err := toolEnv("quickemu-launch", overrideEnv(), cli.vmConf)
	fmt.Print(out)
	return rc(err)
}

// overrideEnv carries CLI conf overrides to quickemu-launch as a JSON
// object. The launcher is an internal sibling binary, so this transport
// replaces the historical .<vm>.cli.conf merge file: even a transient
// derivative config would violate dry-run no-write purity, and removing
// it after the fact left a crash window.
func overrideEnv() []string {
	// Even an empty value must be explicit: quickemu-launch otherwise
	// inherits a stray QE_CONF_OVERRIDES from the caller's environment
	// and applies invisible overrides to a launch that requested none.
	if len(cli.confOpts) == 0 {
		return []string{"QE_CONF_OVERRIDES="}
	}
	over := map[string]string{}
	for k, v := range cli.confOpts {
		if strings.ContainsRune(v, '"') || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			fmt.Fprintf(os.Stderr, "WARNING: --%s value contains quote/control characters - ignored\n", k)
			continue
		}
		over[k] = v
	}
	if len(over) == 0 {
		return []string{"QE_CONF_OVERRIDES="}
	}
	b, err := json.Marshal(over)
	if err != nil {
		return []string{"QE_CONF_OVERRIDES="}
	}
	return []string{"QE_CONF_OVERRIDES=" + string(b)}
}

// reportAlreadyRunning: a second `quickemu --vm x.conf` never spawns a
// second QEMU — Bash attaches the viewer to the live instance
// instead. Without this the two QEMU processes race over the
// pidfile/sockets in the VM dir.
func reportAlreadyRunning(get func(string) string) int {
	if cli.outFmt == "json" {
		emitOK("vm.started", map[string]any{
			"vm": vmname(), "pid": readPID(), "alreadyRunning": true})
	} else {
		fmt.Println(vmname())
		fmt.Printf(" - Process:  Already running %s as %s (%d)\n",
			cli.vmConf, vmname(), readPID())
	}
	startViewer(get)
	if mc := get("monitor_cmd"); mc != "" {
		monitorSendCmd(mc)
	}
	return 0
}

// checkViewer: none|spicy|remote-viewer, installed when not none —
// but the installation requirement binds only when the boot would
// launch the viewer: startViewer attaches it exclusively for
// display=spice, so any other display (none headless above all) never
// invokes the binary and must not be gated on its presence.
func checkViewer(viewer, display string) bool {
	if viewer == "" {
		viewer = "spicy"
	}
	switch viewer {
	case "none", "spicy", "remote-viewer":
	default:
		fmt.Fprintf(os.Stderr, "ERROR! Requested viewer '%s' is not recognised.\n", viewer)
		return false
	}
	if viewer != "none" && display == "spice" {
		if _, err := exec.LookPath(viewer); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR! Requested '%s' as viewer, but '%s' is not installed.\n", viewer, viewer)
			return false
		}
	}
	return true
}
