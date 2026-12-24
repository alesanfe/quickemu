// snapmem.go: QE-021 — memory snapshots (disk+vmstate inside qcow2)
// and QE-022 policy routing. Disk-only snapshots stay in
// quickemu-vm (qemu-img); memory snapshots need the live monitor,
// which only exists in this process.
//
//	create --memory [--quiesce] → monitor savevm
//	apply  (vmstate snapshot)   → monitor loadvm / -loadvm cold boot
//	delete (vmstate snapshot)   → monitor delvm / qemu-img -d
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

var memSnapTagRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// hmpOut sends one human-monitor-command line and returns its text
// output ("" when the command produced none — HMP savevm answers
// silence on success).
func hmpOut(line string) (string, error) {
	out, err := qmpRaw(qmpCmd("human-monitor-command",
		map[string]any{"command-line": line}))
	if err != nil {
		return "", err
	}
	// The envelope's data field is the QMP `return` payload verbatim:
	// a bare string for human-monitor-command, an object on some
	// quickemu-qmp builds. Accept both.
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal([]byte(out), &env) != nil {
		return "", fmt.Errorf("bad monitor reply: %s", strings.TrimSpace(out))
	}
	var s string
	if json.Unmarshal(env.Data, &s) == nil {
		return s, nil
	}
	var obj struct {
		Return string `json:"return"`
	}
	if json.Unmarshal(env.Data, &obj) == nil {
		return obj.Return, nil
	}
	return "", fmt.Errorf("bad monitor reply: %s", strings.TrimSpace(out))
}

// snapshotHasVMState reports whether <tag> carries guest RAM inside
// the disk — qemu-img info's vm-state-size is authoritative.
func snapshotHasVMState(tag string) (bool, error) {
	out, err := tool("quickemu-vm", "snapshot-list-json", vmdir())
	if err != nil {
		return false, err
	}
	var env struct {
		Data struct {
			Snapshots []struct {
				Name      string  `json:"name"`
				VMStateSz float64 `json:"vm-state-size"`
			} `json:"snapshots"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(out), &env) != nil {
		return false, fmt.Errorf("bad snapshot list")
	}
	for _, s := range env.Data.Snapshots {
		if s.Name == tag {
			return s.VMStateSz > 0, nil
		}
	}
	return false, fmt.Errorf("snapshot %q not found", tag)
}

// snapshotDiskFree: bytes free on the filesystem holding the disk —
// savevm appends ~RAM-size state; refuse when clearly short.
func snapshotDiskFree() int64 {
	if kb := hostFreeKB(vmdir()); kb > 0 {
		return kb * 1024
	}
	return -1
}

// actSnapshotMemCreate: `savevm <tag>` on a running VM. --quiesce
// freezes the guest filesystems first (thaw is guaranteed by the
// client's watchdog even when savevm fails).
func actSnapshotMemCreate() int {
	tag := cli.snapshotTag
	fail := func(code, msg string) int {
		if cli.outFmt == "json" {
			emitFail("vm.snapshot.create", code, msg)
		} else {
			fmt.Println(" - snapshot: " + msg)
		}
		return 1
	}
	// The monitor savevm + sidecar register is one mutating flow —
	// hold the exclusive lock across it; the disk path gets the same
	// guarantee inside vmOp (QE-002). Dry-run takes no lock: the
	// plan must not mutate the host at all.
	if cli.dryRunFlag {
		if !memSnapTagRe.MatchString(tag) {
			return fail("invalid_tag", "tag must match [A-Za-z0-9._-]+")
		}
		if !requireRunningEmit("vm.snapshot.create") {
			return 1
		}
		if fmt_ := confKV()["disk_format"]; fmt_ != "" && fmt_ != "qcow2" {
			return fail("unsupported_disk", fmt.Sprintf("--memory needs qcow2 disks (disk_format=%q)", fmt_))
		}
		if free := snapshotDiskFree(); free >= 0 {
			var ramMB int64
			fmt.Sscan(confKV()["memory"], &ramMB)
			if ramMB > 0 && free < ramMB*(1<<20) {
				return fail("insufficient_space", fmt.Sprintf(
					"%d MiB free, guest RAM is %d MiB — not enough space for vmstate.",
					free/(1<<20), ramMB))
			}
		}
		data := map[string]any{"vm": vmname(), "tag": tag, "memory": true,
			"quiesce": cli.quiesceFlag, "dry": true}
		if cli.outFmt == "json" {
			emitOK("vm.snapshot.create", data)
		} else {
			fmt.Printf(" - Would save memory snapshot '%s' of the running %s (savevm)\n", tag, vmname())
			if cli.quiesceFlag {
				fmt.Println(" - guest filesystems would be frozen/thawed around the write (--quiesce)")
			}
			fmt.Println(" - would register it as type vmstate in the sidecar registry; nothing was written")
		}
		return 0
	}
	if !vmLockAcquireOp("snapshot-create") {
		return 1
	}
	defer vmLockRelease()
	if !memSnapTagRe.MatchString(tag) {
		return fail("invalid_tag", "tag must match [A-Za-z0-9._-]+")
	}
	if !requireRunningEmit("vm.snapshot.create") {
		return 1
	}
	if fmt_ := confKV()["disk_format"]; fmt_ != "" && fmt_ != "qcow2" {
		return fail("unsupported_disk", fmt.Sprintf("--memory needs qcow2 disks (disk_format=%q)", fmt_))
	}
	// Space gate: vmstate is roughly the guest RAM; warn-and-refuse
	// when the filesystem cannot possibly hold it.
	if free := snapshotDiskFree(); free >= 0 {
		var ramMB int64
		fmt.Sscan(confKV()["memory"], &ramMB)
		if ramMB > 0 && free < ramMB*(1<<20) {
			return fail("insufficient_space", fmt.Sprintf(
				"%d MiB free, guest RAM is %d MiB — not enough space for vmstate.",
				free/(1<<20), ramMB))
		}
	}
	do := func(ctx context.Context) error {
		out, err := hmpOut("savevm " + tag)
		if err != nil {
			return err
		}
		if strings.Contains(out, "Error") || strings.Contains(out, "error") {
			return fmt.Errorf("savevm: %s", strings.TrimSpace(out))
		}
		return nil
	}
	ctx, cancel := guestCtx(2 * time.Minute)
	defer cancel()
	var err error
	if cli.quiesceFlag {
		cl, derr := guestDial(8 * time.Second)
		if derr != nil {
			return fail("agent_unavailable", "--quiesce needs the guest agent: "+derr.Error())
		}
		err = cl.WithFreeze(ctx, 2*time.Minute, do)
		cl.Close()
	} else {
		err = do(ctx)
	}
	if err != nil {
		return fail("snapshot_failed", err.Error())
	}
	// Record in the sidecar registry so tree/policy see the type —
	// silent: its envelope must not leak into this command's stdout.
	vmOpSilent("snapshot-register", vmdir(), tag, "vmstate", cli.snapshotDesc)()
	qeEvent("vm.snapshot.create", fmt.Sprintf(`{"tag":%q,"memory":true}`, tag))
	if cli.outFmt == "json" {
		emitOK("vm.snapshot.create", map[string]any{"vm": vmname(), "tag": tag, "memory": true})
	} else {
		fmt.Printf(" - Created memory snapshot '%s' for %s.\n", tag, vmname())
	}
	return 0
}

// actSnapshotMemApply: revert to a vmstate snapshot. Running VM →
// monitor loadvm (instant revert). Stopped VM → cold boot with
// -loadvm <tag> via the conf override channel.
func actSnapshotMemApply() int {
	// loadvm/-loadvm need the qcow2 table tag — resolve the
	// user-visible alias first (SNAP-01).
	tag := qelib.SnapAliasResolve(vmdir(), cli.snapshotTag)
	fail := func(code, msg string) int {
		if cli.outFmt == "json" {
			emitFail("vm.snapshot.apply", code, msg)
		} else {
			fmt.Println(" - snapshot apply: " + msg)
		}
		return 1
	}
	// loadvm on a live guest or a cold boot with -loadvm both mutate
	// machine state — exclusive hold for the whole flow (QE-002).
	// Dry-run reports the plan without touching monitor or state.
	if cli.dryRunFlag {
		data := map[string]any{"vm": vmname(), "tag": tag, "dry": true}
		if vmRunning() {
			data["mode"] = "loadvm"
			if cli.outFmt == "json" {
				emitOK("vm.snapshot.apply", data)
			} else {
				fmt.Printf(" - Would revert the running %s to snapshot '%s' via monitor loadvm\n", vmname(), tag)
				fmt.Println(" - no monitor command was issued; machine state unchanged")
			}
		} else {
			data["mode"] = "boot"
			data["booted"] = true
			if cli.outFmt == "json" {
				emitOK("vm.snapshot.apply", data)
			} else {
				fmt.Printf(" - Would cold-boot %s straight into snapshot '%s' (-loadvm)\n", vmname(), tag)
				fmt.Println(" - the VM was not started; no state transition recorded")
			}
		}
		return 0
	}
	if !vmLockAcquireOp("snapshot-apply") {
		return 1
	}
	defer vmLockRelease()
	if vmRunning() {
		out, err := hmpOut("loadvm " + tag)
		if err != nil || strings.Contains(out, "Error") || strings.Contains(out, "error") {
			msg := strings.TrimSpace(out)
			if err != nil {
				msg = err.Error()
			}
			return fail("apply_failed", msg)
		}
		if cli.outFmt == "json" {
			emitOK("vm.snapshot.apply", map[string]any{"vm": vmname(), "tag": tag})
		} else {
			fmt.Printf(" - %s reverted to snapshot '%s'.\n", vmname(), tag)
		}
		return 0
	}
	// Stopped: boot straight into the snapshot. The launcher emits
	// -loadvm and the FSM walks the normal boot arc (preparing →
	// starting → running) — stStopped→stStarting is not a legal arc.
	if !machineTransition(stPreparing, "snapshot-apply", "quickemu-cli") ||
		!machineTransition(stStarting, "snapshot-apply", "quickemu-cli") {
		return fail("bad_state", "cannot boot from the current state.")
	}
	cli.confOpts["loadvm"] = tag
	out, err := toolEnv("quickemu-launch", overrideEnv(), cli.vmConf, "--run")
	if cli.outFmt != "json" {
		fmt.Print(out)
	}
	if err != nil {
		machineTransition(stStopped, "snapshot-apply-failed", "quickemu-cli")
		return fail("launch_failed", strings.TrimSpace(out))
	}
	machineTransition(stRunning, "snapshot-applied", "quickemu-cli")
	qeEvent("vm.snapshot.apply", fmt.Sprintf(`{"tag":%q}`, tag))
	if cli.outFmt == "json" {
		emitOK("vm.snapshot.apply", map[string]any{"vm": vmname(), "tag": tag, "booted": true})
	} else {
		fmt.Printf(" - %s booted into snapshot '%s'.\n", vmname(), tag)
	}
	return 0
}

// actSnapshotMemDelete: delvm on a running VM (qemu-img -d refuses
// on a live image); stopped VMs keep the qemu-img path.
func actSnapshotMemDelete() int {
	// SNAP-01: delvm needs the qcow2 table tag — resolve the
	// user-visible alias first (no-op when it is already a tag).
	tag := qelib.SnapAliasResolve(vmdir(), cli.snapshotTag)
	// delvm on a live image + sidecar unregister — the stopped path
	// delegates to the already-locked qemu-img sub (re-entrant).
	// Dry-run: the stopped path carries --dry-run inside vmOp; the
	// live path is pure validation + plan here.
	if cli.dryRunFlag {
		if !vmRunning() {
			return vmOp("snapshot-delete", vmdir(), tag)()
		}
		data := map[string]any{"vm": vmname(), "tag": tag, "dry": true}
		if cli.outFmt == "json" {
			emitOK("vm.snapshot.delete", data)
		} else {
			fmt.Printf(" - Would delete live snapshot '%s' from the running %s (delvm)\n", tag, vmname())
			fmt.Println(" - would drop it from the sidecar registry; no monitor command was issued")
		}
		return 0
	}
	if !vmLockAcquireOp("snapshot-delete") {
		return 1
	}
	defer vmLockRelease()
	if !vmRunning() {
		return vmOp("snapshot-delete", vmdir(), tag)()
	}
	out, err := hmpOut("delvm " + tag)
	if err != nil || strings.Contains(out, "Error") || strings.Contains(out, "error") {
		msg := strings.TrimSpace(out)
		if err != nil {
			msg = err.Error()
		}
		if cli.outFmt == "json" {
			emitFail("vm.snapshot.delete", "delete_failed", msg)
		} else {
			fmt.Printf(" - snapshot delete: %s\n", msg)
		}
		return 1
	}
	vmOpSilent("snapshot-unregister", vmdir(), tag)()
	if cli.outFmt == "json" {
		emitOK("vm.snapshot.delete", map[string]any{"vm": vmname(), "tag": tag})
	} else {
		fmt.Printf(" - Deleted snapshot '%s' from %s.\n", tag, vmname())
	}
	return 0
}

// snapshotIsMem: branch helper — a vmstate tag diverts apply/delete
// from the qemu-img path. Errors answer false (unknown = disk-only;
// qemu-img emits its own diagnostics).
func snapshotIsMem(tag string) bool {
	mem, err := snapshotHasVMState(tag)
	return err == nil && mem
}

// actSnapshotPolicy: QE-022 — the policy engine lives in
// quickemu-vm (qemu-img internals); the CLI only routes.
func actSnapshotPolicy() int {
	verb := cli.policyVerb
	if verb == "" {
		verb = "run"
	}
	args := []string{"snapshot-policy", vmdir(), verb}
	if cli.dryRunFlag {
		args = append(args, "--dry")
	}
	return vmOp(args[0], args[1:]...)()
}
