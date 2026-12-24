// quickemu-vm: filesystem/state VM operations migrated from vm.sh.
// Covers backup, clone, rename, delete (trash), snapshot metadata, and
// move — the operations that don't need a running QEMU.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

func main() { os.Exit(run()) }

func run() int {
	args := os.Args[1:]
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: quickemu-vm <op> <vmdir> [args]")
		return 2
	}
	// Bash reads OUTPUT_FORMAT from the environment; --format=json is
	// the CLI-flag equivalent. Env wins only when the flag is absent.
	if os.Getenv("OUTPUT_FORMAT") == "json" {
		outputJSON = true
	}
	for i := 0; i < len(args); i++ {
		if args[i] == "--format" && i+1 < len(args) && args[i+1] == "json" {
			outputJSON = true
			args = append(args[:i], args[i+2:]...)
			i--
		} else if args[i] == "--format=json" {
			outputJSON = true
			args = append(args[:i], args[i+1:]...)
			i--
		} else if args[i] == "--dry-run" {
			dryRun = true
			args = append(args[:i], args[i+1:]...)
			i--
		}
	}
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: quickemu-vm <op> <vmdir> [args]")
		return 2
	}
	op, dir := args[0], args[1]
	// v1 envelope command name per op (qe_emit's command arg parity).
	opCmd = map[string]string{
		"delete-plan": "vm.delete-plan", "backup-list": "vm.backup.list",
		"trash-list": "vm.trash.list", "snapshot-list": "vm.snapshot.list",
		"snapshot-list-json": "vm.snapshot.list", "resize": "vm.disk-resize",
		"snapshot-tree": "vm.snapshot.tree", "vfio-scan": "vm.vfio.scan",
		"usb-list":        "vm.usb.list",
		"snapshot-rename": "vm.snapshot.rename", "snapshot-fork": "vm.snapshot.fork",
		"snapshot-export": "vm.snapshot.export",
		"stats":           "vm.stats", "doctor": "vm.doctor", "plan": "vm.plan",
		"compact": "vm.disk-compact", "resize-commit": "vm.disk-resize-commit",
		"disk-check": "vm.disk-check", "convert": "vm.disk-convert",
	}[op]
	if opCmd == "" {
		opCmd = "vm." + op
	}
	if dryRun && dryRunUnsupported(op, args) {
		die("DRY_RUN_UNSUPPORTED", op+" does not support dry-run")
	}
	if f, ok := vmOps[op]; ok {
		return f(dir, args)
	}
	fmt.Fprintf(os.Stderr, "unknown op %q\n", op)
	return 2
}

// vmOps: op dispatch — each handler gets the VM dir (args[1]) and the
// full arg vector; op-specific flags live at args[2:]. Handlers share
// the naming op<Camel> for the multi-line cases; one-liners stay
// inline closures so this table reads as the full op surface.
var vmOps = map[string]func(dir string, args []string) int{
	"delete-plan": opDeletePlan,
	"backup": func(dir string, _ []string) int {
		// backup_vm: export into <vmdir>/backups/<utc>-<vm>.quickvm.tar.gz
		return backupVm(dir)
	},
	"backup-list": func(dir string, _ []string) int {
		return backupList(dir)
	},
	"backup-verify": func(_ string, args []string) int {
		if len(args) < 3 {
			die("INVALID_ARGS", "backup-verify needs a file")
		}
		return backupVerify(args[2])
	},
	"backup-restore": opBackupRestore,
	"backup-prune":   opBackupPrune,
	"export": func(dir string, args []string) int {
		out := ""
		if len(args) > 2 {
			out = args[2]
		}
		return exportVm(dir, out)
	},
	"ova-export": opOvaExport,
	"ova-import": opOvaImport,
	"import": func(dir string, args []string) int {
		if len(args) < 3 {
			die("INVALID_ARGS", "import needs a .quickvm.tar.gz file")
		}
		return importVm(args[2], ".", dir)
	},
	"autostart":       opAutostart,
	"shortcut":        opShortcut,
	"shortcut-delete": opShortcutDelete,
	"trash-list": func(string, []string) int {
		return trashList()
	},
	"trash-empty": func(string, []string) int {
		return trashEmpty()
	},
	"trash-restore": opTrashRestore,
	"vfio-scan": func(string, []string) int {
		return vfioScan("")
	},
	"usb-list": func(string, []string) int {
		return usbList()
	},
	"wol": opWol,
	"snapshot-info": func(dir string, _ []string) int {
		return snapshotInfo(dir)
	},
	"snapshot-list-json": func(dir string, _ []string) int {
		return snapshotListJSON(dir, filepath.Base(dir))
	},
	"delete-disk":   opDeleteDisk,
	"resize":        opResize,
	"rekey":         opLuksRekey,
	"resize-commit": opResizeCommit,
	"compact":       opCompact,
	"convert":       opConvert,
	"disk-check":    opDiskCheck,
	"clone":         opClone,
	"delete": func(dir string, args []string) int {
		runDelete(dir, args[2:])
		return 0
	},
	"rename": func(dir string, args []string) int {
		runRename(dir, args[2:])
		return 0
	},
	"move": func(dir string, args []string) int {
		runMove(dir, args[2:])
		return 0
	},
	"profile":        opProfile,
	"network-preset": opNetworkPreset,
	"linked-clone":   opLinkedClone,
	"snapshot-create": func(dir string, args []string) int {
		return runSnapshotOp("snapshot-create", dir, args)
	},
	"snapshot-apply": func(dir string, args []string) int {
		return runSnapshotOp("snapshot-apply", dir, args)
	},
	"snapshot-delete": func(dir string, args []string) int {
		return runSnapshotOp("snapshot-delete", dir, args)
	},
	"snapshot-rename": func(dir string, args []string) int {
		if len(args) < 4 {
			die("INVALID_ARGS", "snapshot-rename needs a tag and a new tag")
		}
		return snapshotRename(dir, args[2], args[3])
	},
	"snapshot-export": func(dir string, args []string) int {
		if len(args) < 4 {
			die("INVALID_ARGS", "snapshot-export needs a tag and a target directory")
		}
		return snapshotExport(dir, args[2], args[3],
			len(args) > 4 && args[4] == "--linked")
	},
	"snapshot-desc": func(dir string, args []string) int {
		if len(args) < 4 {
			die("INVALID_ARGS", "snapshot-desc needs a tag and a description")
		}
		return snapshotSetDesc(dir, args[2], args[3])
	},
	"snapshot-register": opSnapshotRegister,
	"snapshot-unregister": func(dir string, args []string) int {
		if len(args) < 3 {
			die("INVALID_ARGS", "snapshot-unregister needs a tag")
		}
		return snapshotUnregister(dir, args[2])
	},
	"snapshot-policy": opSnapshotPolicy,
	"snapshot-tree": func(dir string, _ []string) int {
		return snapshotTree(dir)
	},
	"snapshot-verify": func(dir string, _ []string) int {
		return snapshotVerify(dir)
	},
	"snapshot-consolidate": func(dir string, args []string) int {
		if len(args) < 3 {
			die("INVALID_ARGS", "snapshot-consolidate needs a tag")
		}
		return snapshotConsolidate(dir, args[2])
	},
	"snapshot-fork": func(dir string, args []string) int {
		if len(args) < 4 {
			die("INVALID_ARGS", "snapshot-fork needs <parent-tag> <new-tag>")
		}
		return snapshotFork(dir, args[2], args[3], vmConfPath(dir))
	},
	"snapshot-list": opSnapshotList,
}

// opDeletePlan — delete_plan: enumerate what --delete-vm would remove
// (runtime artifacts excluded), sha256 planId over canonical entries,
// backing-chain dependents. Never deletes anything.
func opDeletePlan(dir string, _ []string) int {
	name := filepath.Base(dir)
	conf := vmConfPath(dir)
	if conf != "" {
		name = strings.TrimSuffix(filepath.Base(conf), ".conf")
	}
	items := deletePlanItems(dir)
	planID := deletePlanID(name, items)
	dependents := deletePlanDependents(dir)
	if outputJSON {
		arr, _ := json.Marshal(items)
		d := map[string]any{"vm": name, "planId": planID,
			"delete": json.RawMessage(arr)}
		if len(dependents) > 0 {
			dep, _ := json.Marshal(dependents)
			d["dependents"] = json.RawMessage(dep)
		}
		okMap(d)
		return 0
	}
	fmt.Println("Delete plan for " + name + ":")
	if len(items) == 0 {
		fmt.Println(" - nothing to delete")
	}
	for _, it := range items {
		fmt.Println(" - " + it)
	}
	for _, d := range dependents {
		fmt.Println(" - dependent: " + d)
	}
	fmt.Printf("Plan id: %s (required by --delete-vm --plan-id)\n", planID)
	return 0
}

func opBackupRestore(dir string, args []string) int {
	// DEST="${2:-${RESTORE_DIR:-.}}" — env supplies the default
	// when no positional dest is given.
	f, dest := "", "."
	if v := os.Getenv("RESTORE_DIR"); v != "" {
		dest = v
	}
	if len(args) > 2 {
		f = args[2]
	}
	if len(args) > 3 {
		dest = args[3]
	}
	if f == "" {
		die("INVALID_ARGS", "backup-restore needs a file")
	}
	return backupRestore(f, dest, dir)
}

func opBackupPrune(dir string, args []string) int {
	keep := 5
	if len(args) > 2 {
		fmt.Sscanf(args[2], "%d", &keep)
	}
	if k := os.Getenv("BACKUP_KEEP"); k != "" {
		fmt.Sscanf(k, "%d", &keep)
	}
	return backupPrune(dir, keep)
}

func opAutostart(dir string, _ []string) int {
	name := filepath.Base(dir)
	conf := vmConfPath(dir)
	if conf != "" {
		name = strings.TrimSuffix(filepath.Base(conf), ".conf")
	}
	return autostartCreate(name, conf)
}

func opShortcut(dir string, args []string) int {
	name := filepath.Base(dir)
	if conf := vmConfPath(dir); conf != "" {
		name = strings.TrimSuffix(filepath.Base(conf), ".conf")
	}
	opts := ""
	if len(args) > 2 {
		opts = strings.Join(args[2:], " ")
	}
	return shortcutCreate(name, vmConfPath(dir), opts)
}

func opShortcutDelete(dir string, _ []string) int {
	name := filepath.Base(dir)
	if conf := vmConfPath(dir); conf != "" {
		name = strings.TrimSuffix(filepath.Base(conf), ".conf")
	}
	if dryRun {
		file := filepath.Join(qelib.XDGData(), "applications", name+".desktop")
		exists := validVMName(name) && fileExists(file)
		data := map[string]any{"vm": name, "shortcut": file, "exists": exists}
		lines := []string{}
		if exists {
			lines = append(lines, " - Would remove desktop shortcut "+file)
		} else {
			lines = append(lines, " - No desktop shortcut for "+name+"; nothing would be removed")
			data["noop"] = true
		}
		lines = append(lines, " - nothing was removed")
		return dryOK(data, lines...)
	}
	shortcutDelete(name)
	info(" - Shortcut removed for " + name)
	okMap(map[string]any{"shortcutDeleted": name})
	return 0
}

func opTrashRestore(dir string, args []string) int {
	// NAME="${RESTORE_VM:-${1}}" — env wins over the positional.
	name := filepath.Base(dir)
	if len(args) > 2 {
		name = args[2]
	}
	if v := os.Getenv("RESTORE_VM"); v != "" {
		name = v
	}
	// The name lands in filepath.Join for BOTH the slot source
	// and the restore destination — "../x" moves a crafted
	// slot's files outside the conf dir.
	if !validVMName(name) {
		die("INVALID_ARGS", "trash-restore needs a valid VM name")
	}
	return trashRestore(name)
}

func opDeleteDisk(dir string, args []string) int {
	pidFile := ""
	if len(args) > 2 {
		pidFile = args[2]
	}
	return deleteDisk(dir, pidFile)
}

// opResize — disk_resize: qemu-img resize, VM stopped, size required.
func opResize(dir string, args []string) int {
	if len(args) < 3 || args[2] == "" {
		fmt.Fprintln(os.Stderr, "ERROR! '--disk-resize' needs a size (e.g. 32G).")
		return 1
	}
	vmStoppedOrDie(dir, "resizing")
	disk := confDisk(dir)
	if _, err := os.Stat(disk); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s not found.\n", disk)
		return 1
	}
	argv := []string{"resize"}
	luks := false
	var imgArgs []string
	if s := luksImgArgs(disk); s != nil {
		luks = true
		imgArgs = s
		argv = append(argv, s...)
	} else {
		argv = append(argv, disk)
	}
	if dryRun {
		if _, err := exec.LookPath("qemu-img"); err != nil {
			die("NO_QEMU_IMG", "qemu-img not found on PATH")
		}
		current, format, err := qemuDiskVirtualSize(disk, imgArgs)
		if err != nil {
			die("VERIFY_FAILED", "cannot inspect "+disk+" before resize: "+err.Error())
		}
		target, err := parseQemuResizeSizeForHost(args[2], current)
		if err != nil {
			die("INVALID_ARGS", err.Error())
		}
		if format == "qcow2" && target%512 != 0 {
			die("INVALID_ARGS", "qcow2 resize sizes must be a multiple of 512 bytes")
		}
		return dryOK(map[string]any{
			"disk": disk, "size": args[2], "luks": luks,
			"currentBytes": current, "targetBytes": target,
		},
			" - Would resize "+disk+" to "+args[2]+".",
			"             No disk bytes or metadata were changed.")
	}
	if err := execCommand("qemu-img", append(argv, args[2])...).Run(); err != nil {
		fmt.Fprintln(os.Stderr, "ERROR! Failed to resize "+disk+".")
		return 1
	}
	info(" - Resized " + disk + " to " + args[2] + ".")
	info("             Remember to grow the partition and filesystem inside the guest.")
	okMap(map[string]any{"resized": disk, "size": args[2]})
	return 0
}

// opDiskCheck — STO-13: qemu-img check on the VM disk. --repair adds
// "-r all" (fix leaks+errors). VM must be stopped — qemu-img check is
// safe read-only but repair writes, and a live image races either way.
// Report is emitted as parsed JSON (qemu-img --output=json).
func opDiskCheck(dir string, args []string) int {
	vmStoppedOrDie(dir, "checking its disk")
	disk := confDisk(dir)
	if disk == "" {
		die("NO_DISK", "No disk_img configured.")
	}
	argv := []string{"check", "--output=json"}
	var repair bool
	for _, a := range args[2:] {
		if a == "--repair" {
			repair = true
		}
	}
	if repair {
		argv = append(argv, "-r", "all")
	}
	if s := luksImgArgs(disk); s != nil {
		argv = append(argv, s...)
	} else {
		argv = append(argv, disk)
	}
	out, err := execCommand("qemu-img", argv...).CombinedOutput()
	var report map[string]any
	_ = json.Unmarshal(bytes.TrimSpace(out), &report)
	res := map[string]any{
		"disk": disk, "repair": repair,
		"healthy": err == nil, "report": report,
	}
	if len(report) == 0 {
		res["report_raw"] = strings.TrimSpace(string(out))
	}
	if err != nil {
		// qemu-img check exits non-zero when it finds errors — that's a
		// finding, not a transport failure, so emit ok with healthy=false.
		res["check_errors"] = report["check-errors"]
	}
	okMap(res)
	return 0
}

// opResizeCommit — qemu-img commit: merge the disk's changes back into
// its backing file (external-snapshot commit). VM must be stopped.
func opResizeCommit(dir string, _ []string) int {
	vmStoppedOrDie(dir, "committing its disk")
	disk := confDisk(dir)
	if _, err := os.Stat(disk); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s not found.\n", disk)
		return 1
	}
	if dryRun {
		if _, err := exec.LookPath("qemu-img"); err != nil {
			die("NO_QEMU_IMG", "qemu-img not found on PATH")
		}
		// The real path tolerates a failed probe and lets qemu-img
		// commit fail with its own error; the planner instead requires
		// the inspection because the backing file is part of the plan.
		out, err := execCommand("qemu-img", "info", "--output=json", disk).Output()
		if err != nil {
			die("VERIFY_FAILED", "cannot inspect "+disk+" before commit: "+err.Error())
		}
		backing := ""
		var qi struct {
			BackingFilename string `json:"backing-filename"`
		}
		if err := json.Unmarshal(out, &qi); err == nil {
			backing = qi.BackingFilename
		}
		if backing == "" {
			die("NO_BACKING", disk+" has no backing file to commit.")
		}
		return dryOK(map[string]any{
			"disk": disk, "backingFile": backing,
		},
			" - Would commit "+disk+" into its backing file "+backing+".",
			"             No disk bytes or metadata were changed.")
	}
	if out, err := execCommand("qemu-img", "info", "--output=json", disk).Output(); err == nil {
		var qi struct {
			BackingFilename string `json:"backing-filename"`
		}
		if json.Unmarshal(out, &qi) == nil && qi.BackingFilename == "" {
			die("NO_BACKING", disk+" has no backing file to commit.")
		}
	}
	if err := execCommand("qemu-img", "commit", disk).Run(); err != nil {
		die("COMMIT_FAILED", "qemu-img commit failed for "+disk+".")
	}
	info(" - Committed " + disk + " into its backing file.")
	okMap(map[string]any{"committed": disk})
	return 0
}

// opCompact — disk_compact: qemu-img convert to .compact then atomic swap.
func opCompact(dir string, _ []string) int {
	vmStoppedOrDie(dir, "compacting its disk")
	disk := confDisk(dir)
	// ${disk_img:-disk_img} — an unset key reports the literal name.
	shown := disk
	if shown == "" {
		shown = "disk_img"
	}
	if _, err := os.Stat(disk); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s not found.\n", shown)
		return 1
	}
	fmt_ := confGet(dir, "disk_format")
	if fmt_ == "" {
		fmt_ = "qcow2"
	}
	out := disk + ".compact"
	if dryRun {
		if _, err := exec.LookPath("qemu-img"); err != nil {
			die("NO_QEMU_IMG", "qemu-img not found on PATH")
		}
		var sz int64
		if st, err := os.Stat(disk); err == nil {
			sz = st.Size()
		}
		return dryOK(map[string]any{
			"disk": disk, "format": fmt_, "currentBytes": sz, "tempFile": out,
		},
			" - Would compact "+disk+" via qemu-img convert ("+fmt_+") and atomically replace the original.",
			"             No disk bytes or metadata were changed.")
	}
	if err := execCommand("qemu-img", "convert", "-O", fmt_, disk, out).Run(); err != nil {
		os.Remove(out)
		fmt.Fprintln(os.Stderr, "ERROR! Failed to compact "+disk+".")
		return 1
	}
	if err := os.Rename(out, disk); err != nil {
		os.Remove(out)
		fmt.Fprintln(os.Stderr, "ERROR! Failed to replace "+disk+".")
		return 1
	}
	info(" - Compacted " + disk)
	cname := filepath.Base(dir)
	if c := vmConfPath(dir); c != "" {
		cname = strings.TrimSuffix(filepath.Base(c), ".conf")
	}
	vmEvent(dir, cname, "vm.disk-compacted", nil)
	okMap(map[string]any{"compacted": disk})
	return 0
}

// opClone — clone_vm parity: sibling conf rewrite + linked backing
// disk (default) or full disk copy (--full). Runtime artifacts,
// snapshots metadata, ops and backups are not copied.
func opClone(dir string, args []string) int {
	name := ""
	full := false
	into := ""
	for i := 2; i < len(args); i++ {
		switch {
		case args[i] == "--full":
			full = true
		case args[i] == "--into" && i+1 < len(args):
			i++
			into = args[i]
		default:
			name = args[i]
		}
	}
	if !validVMName(name) {
		die("INVALID_ARGS", "clone needs a valid new name")
	}
	if into != "" {
		if st, err := os.Stat(into); err != nil || !st.IsDir() {
			die("INVALID_ARGS", "--into needs an existing directory")
		}
	}
	return cloneVm(dir, name, full, into)
}

func opProfile(_ string, args []string) int {
	if len(args) < 3 {
		die("INVALID_ARGS", "profile needs a name")
	}
	p, err := ProfileDefaults(args[2])
	if err != nil {
		die("UNKNOWN_PROFILE", err.Error())
	}
	j, _ := json.Marshal(p)
	ok(string(j))
	return 0
}

func opNetworkPreset(_ string, args []string) int {
	if len(args) < 3 {
		die("INVALID_ARGS", "network-preset needs a name")
	}
	v, err := NetworkPreset(args[2])
	if err != nil {
		die("UNKNOWN_PRESET", err.Error())
	}
	okMap(map[string]any{"network": v})
	return 0
}

func opLinkedClone(_ string, args []string) int {
	if len(args) < 4 {
		die("INVALID_ARGS", "linked-clone needs src dst")
	}
	// clone_vm_linked: [ -f SRC ] check, then qemu-img create -b —
	// its output goes to the user (Bash's `2>&1`), failure is a
	// fixed message, not the raw exec error.
	if _, err := os.Stat(args[2]); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! source not found: %s\n", args[2])
		return 1
	}
	if dryRun {
		if _, err := exec.LookPath("qemu-img"); err != nil {
			die("NO_QEMU_IMG", "qemu-img not found on PATH")
		}
		return dryOK(map[string]any{
			"source": args[2], "linkedClone": args[3], "overwrite": fileExists(args[3]),
		},
			" - Would create linked clone "+args[3]+" backed by "+args[2]+" (qcow2).",
			"             No image was created.")
	}
	cmd := execCommand("qemu-img", "create", "-f", "qcow2", "-b", args[2], "-F", "qcow2", args[3])
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Print(string(out))
		fmt.Fprintln(os.Stderr, "ERROR! linked clone failed.")
		return 1
	}
	okMap(map[string]any{"linkedClone": args[3]})
	return 0
}

// opSnapshotRegister — QE-021: record a monitor-created snapshot
// (savevm) — the CLI does the monitor work; the sidecar lives here.
func opSnapshotRegister(dir string, args []string) int {
	if len(args) < 3 {
		die("INVALID_ARGS", "snapshot-register needs a tag")
	}
	typ, desc := "vmstate", ""
	if len(args) > 3 {
		typ = args[3]
	}
	if len(args) > 4 {
		desc = args[4]
	}
	return snapshotRegister(dir, args[2], typ, desc)
}

func opSnapshotPolicy(dir string, args []string) int {
	verb, dry := "run", dryRun
	for _, a := range args[2:] {
		if a == "--dry" {
			dry = true
		} else {
			verb = a
		}
	}
	return snapshotPolicy(dir, verb, dry)
}

func opSnapshotList(dir string, _ []string) int {
	sdir := filepath.Join(dir, ".snapshots")
	ents, _ := filepath.Glob(filepath.Join(sdir, "*.json"))
	var snaps []map[string]any
	for _, e := range ents {
		var s map[string]any
		if b, err := os.ReadFile(e); err == nil && json.Unmarshal(b, &s) == nil {
			snaps = append(snaps, s)
		}
	}
	snaps = append(snaps, internalSnapshots(dir)...)
	j, _ := json.Marshal(snaps)
	ok(string(j))
	if !outputJSON {
		// Text mode mirrors vm.sh: qemu-img's own table for the
		// internal snapshots, one line per external sidecar.
		if disk := confDisk(dir); disk != "" {
			if qi, err := exec.LookPath("qemu-img"); err == nil {
				if out, err := execCommand(qi, "snapshot", "-l", "-U", disk).Output(); err == nil {
					info(strings.TrimRight(string(out), "\n"))
				}
			}
		}
		for _, e := range ents {
			var s map[string]any
			if b, err := os.ReadFile(e); err == nil && json.Unmarshal(b, &s) == nil {
				infof("%v\t%s\n", s["id"], s["tag"])
			}
		}
		for tag, alias := range snapAliasRead(dir) {
			infof(" - alias: %s → %s\n", alias, tag)
		}
	}
	return 0
}
