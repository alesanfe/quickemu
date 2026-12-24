// ops.go: the remaining vm.sh surface — export_vm, import_vm,
// autostart_create, shortcut_create/delete_shortcut, backup_*,
// trash_*, vfio_scan, snapshot_info, delete_disk.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// runtimeExts: artifacts excluded from exports/delete-plans.
var runtimeExts = []string{".pid", ".sock", ".socket", ".ports", ".spice", ".monitor", ".lock", ".runtime.json"}

func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case json.Number:
		f, _ := n.Float64()
		return f
	}
	return 0
}

// vmRunningDir: vm_running parity — the VM's pidfile exists, the pid
// is alive AND the process belongs to the VM (comm matches the name,
// its 15-char truncation or qemu*; comm-unreadable hosts fall back to
// plain liveness, same as the Bash legacy path).
func vmRunningDir(dir, name string) bool {
	b, err := os.ReadFile(filepath.Join(dir, name+".pid"))
	if err != nil {
		return false
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid); err != nil || pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil || proc.Signal(syscall.Signal(0)) != nil {
		return false
	}
	// Same ownership semantics as quickemu-cli's vmProcOwned: a
	// cmdline pointing into the VM dir — or QEMU's -name process=<vm>
	// token — proves the process is ours before the comm heuristic.
	if cl, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil && len(cl) > 0 {
		s := strings.ReplaceAll(string(cl), "\x00", " ")
		if strings.Contains(s, dir+string(filepath.Separator)) ||
			strings.Contains(s, "process="+name+",") ||
			strings.HasSuffix(strings.TrimSpace(s), "process="+name) {
			return true
		}
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return true // cannot verify identity — liveness decides
	}
	c := strings.TrimSpace(string(comm))
	short := name
	if len(short) > 15 {
		short = short[:15]
	}
	return c == name || c == short || strings.HasPrefix(c, "qemu")
}

// opNew/opSet/opDone: the Bash op journal integration — best-effort and
// silent when the quickemu-ops sibling is absent (every call site is
// 2>/dev/null). opNew runs the lazy op_recover like Bash's op_new;
// on process abort the op stays "running" for recover to reap — the
// identical outcome to a shell exit under a RETURN trap.
func opNew(vmdir, typ, vm string) string {
	qelib.Tool("quickemu-ops", nil, "recover", "--vmdir", vmdir) // lazy reap, op_new parity
	out, err := qelib.Tool("quickemu-ops", nil, "new",
		"--vmdir", vmdir, "--type", typ, "--vm", vm)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func opSet(vmdir, id, state string, progress int) {
	if id == "" {
		return
	}
	// --worker-pid on every set: the journal only SIGTERMs what it can
	// prove is ours, and a worker that never registers its pid makes
	// `operation cancel` a journal-only no-op — the process would run
	// to completion behind the user's back. Cheap and idempotent.
	qelib.Tool("quickemu-ops", nil, "set", "--vmdir", vmdir,
		"--id", id, "--state", state, "--progress", fmt.Sprint(progress),
		"--worker-pid", fmt.Sprint(os.Getpid()))
}

func opDone(vmdir, id string) {
	if id == "" {
		return
	}
	qelib.Tool("quickemu-ops", nil, "done", "--vmdir", vmdir, "--id", id)
}

// opTag: the "(operation <id>)" suffix on the final echo — n/a when no
// journal was available.
func opTag(id string) string {
	if id == "" {
		return "n/a"
	}
	return id
}

// vmEvent: qe_event parity for the vm ops — append a record to the
// VM's <dir>/<name>.events.jsonl through the shared qelib appender.
// The pid comes from the pidfile (absent → null, Bash's empty
// VM_PID); events emitted after a dir move target the NEW location —
// Bash's own post-mv emits are dead code (the -d VMDIR guard drops
// them), so landing them is a deliberate fix-forward.
func vmEvent(dir, name, typ string, data map[string]any) {
	pid := 0
	if b, err := os.ReadFile(filepath.Join(dir, name+".pid")); err == nil {
		fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid)
	}
	raw := ""
	if data != nil {
		if b, err := json.Marshal(data); err == nil {
			raw = string(b)
		}
	}
	qelib.AppendEvent(dir, name, pid, typ, raw)
}

// vmStoppedOrDie: shared VM_MUST_BE_STOPPED guard for every op that
// hands the VM disk to qemu-img — resize/compact/consolidate corrupt
// a live image exactly the way snapshot -c does (write races and, in
// compact's case, an atomic rename under the running guest).
func vmStoppedOrDie(dir, verb string) {
	name := filepath.Base(dir)
	if c := vmConfPath(dir); c != "" {
		name = strings.TrimSuffix(filepath.Base(c), ".conf")
	}
	if vmRunningDir(dir, name) {
		die("VM_MUST_BE_STOPPED", "Stop "+name+" before "+verb+".")
	}
}

// deleteDisk: remove the VM disk + EFI vars + shortcut when the VM is
// stopped (delete_disk parity).
func deleteDisk(dir, pidFile string) int {
	name := filepath.Base(dir)
	if c := vmConfPath(dir); c != "" {
		name = strings.TrimSuffix(filepath.Base(c), ".conf")
	}
	if !dryRun {
		info("Deleting " + name + " virtual hard disk")
	}
	// vm_running VMDIR VMNAME — the pidfile lives inside the VM dir.
	running := vmRunningDir(dir, name)
	if !running && pidFile != "" {
		if b, err := os.ReadFile(pidFile); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			running = true
		}
	}
	if running {
		die("VM_MUST_BE_STOPPED", "Stop "+name+" before deleting its disk.")
	}
	disk := confDisk(dir)
	// [ -e "${disk_img}" ] — unset or missing takes the NOTE path.
	if disk == "" {
		if dryRun {
			return dryOK(map[string]any{"vm": name, "noop": true, "delete": []string{}},
				" - no disk image configured. No filesystem entries would be removed.")
		}
		info(" - " + disk + " not found. Doing nothing.")
		return 0
	}
	if _, err := os.Stat(disk); err != nil {
		if dryRun {
			return dryOK(map[string]any{"vm": name, "noop": true, "delete": []string{}},
				" - "+disk+" not found. No filesystem entries would be removed.")
		}
		info(" - " + disk + " not found. Doing nothing.")
		return 0
	}
	if dryRun {
		targets := []string{disk}
		for _, f := range glob(dir, "OVMF_VARS*.fd") {
			targets = append(targets, f)
		}
		if vars := filepath.Join(dir, name+"-vars.fd"); fileExists(vars) {
			targets = append(targets, vars)
		}
		if validVMName(name) {
			if shortcut := filepath.Join(qelib.XDGData(), "applications", name+".desktop"); fileExists(shortcut) {
				targets = append(targets, shortcut)
			}
		}
		lines := []string{"Deleting " + name + " virtual hard disk (dry run)"}
		for _, target := range targets {
			lines = append(lines, " - would remove "+target)
		}
		return dryOK(map[string]any{"vm": name, "delete": targets}, lines...)
	}
	os.Remove(disk)
	// Remove any EFI vars, but not for macOS (Bash removes them
	// unconditionally — macos uses OVMF_VARS-1920x1080.fd which the
	// glob also catches, same as Bash). The VM's own vars file is a
	// LITERAL name — putting the conf basename inside a glob pattern
	// lets "a[bc]" match (and delete) other VMs' ab-vars.fd.
	for _, f := range glob(dir, "OVMF_VARS*.fd") {
		os.Remove(f)
	}
	os.Remove(filepath.Join(dir, name+"-vars.fd"))
	info(" - Deleted " + disk)
	shortcutDelete(name)
	okMap(map[string]any{"deleted": disk})
	return 0
}

func glob(dir, pat string) []string {
	m, _ := filepath.Glob(filepath.Join(dir, pat))
	return m
}

// ---- external snapshots (snapshots.sh + snapshots_consolidate.sh) ----

// snapshotCreateExternal: qcow2 overlay backed by the current disk,
// repoint conf disk_img at the overlay, register metadata.
// snapTagRe allowlists snapshot tags — they land in overlay
// filenames, inside the conf's disk_img="..." string, and in the
// option position of `qemu-img snapshot <flag> <tag>` — a leading
// dash makes it another option, so it is excluded by snapTagOk.
var snapTagRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func snapTagOk(tag string) bool {
	return snapTagRe.MatchString(tag) && !strings.HasPrefix(tag, "-")
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	return 1
}
