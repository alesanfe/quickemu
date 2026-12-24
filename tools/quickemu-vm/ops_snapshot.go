// ops_snapshot.go — internal qemu-img snapshot ops extracted from
// run()'s op switch (snapshot-create/-apply/-delete share one body).
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func runSnapshotOp(op, dir string, args []string) int {
	// qemu-img snapshot -c/-a/-d <tag> <disk> — same as vm.sh,
	// including the headline echo printed before the tag check.
	// info() keeps it out of stdout in json mode, where the envelope
	// must be the sole output.
	disk0 := confDisk(dir)
	info(map[string]string{
		"snapshot-create": "Snapshotting", "snapshot-apply": "Snapshot apply to",
		"snapshot-delete": "Snapshot removal"}[op] + " " + disk0)
	if len(args) < 3 {
		die("INVALID_ARGS", "snapshot op needs a tag")
	}
	tag := args[2]
	// The tag lands in `qemu-img snapshot <flag> <tag>` option
	// position — same allowlist as the external path.
	if !snapTagOk(tag) {
		die("INVALID_ARGS", "snapshot tag must match [A-Za-z0-9._-]+ and not start with '-'")
	}
	// vm_running guard: qemu-img snapshot on a live disk corrupts
	// it — liveness+identity, not a bare pidfile read.
	sname := filepath.Base(dir)
	if c := vmConfPath(dir); c != "" {
		sname = strings.TrimSuffix(filepath.Base(c), ".conf")
	}
	if vmRunningDir(dir, sname) {
		fmt.Fprintln(os.Stderr, " - ERROR! Stop "+sname+" before managing snapshots.")
		return 1
	}
	// --external/-external [desc]: qcow2 overlay chain instead of
	// an internal qemu-img snapshot (snapshot_create_external).
	if rc, handled := tryExternalSnapshot(op, dir, tag, args[3:]); handled {
		return rc
	}
	disk := confDisk(dir)
	// SNAP-01: accept the visible alias anywhere the technical tag is
	// expected — qemu-img still receives the real table name.
	tag = snapAliasResolve(dir, tag)
	checkSnapTagGate(op, disk, tag)
	if _, err := os.Stat(disk); err != nil || disk == "" {
		if dryRun {
			return dryOK(map[string]any{"disk": disk, "tag": tag, "op": op, "noop": true},
				" - "+disk+" not found. No snapshot operation would happen.")
		}
		fmt.Println(" - NOTE! " + disk + " not found. Doing nothing.")
		return 0
	}
	// SNAP-04: apply on an external (registry) snapshot is a branch
	// switch — repoint disk_img at the overlay instead of the
	// internal-table -a op that would fail "not found".
	if op == "snapshot-apply" && !snapTagExists(disk, tag) {
		return snapshotApplyExternal(dir, tag, vmConfPath(dir))
	}
	if dryRun {
		data := map[string]any{"disk": disk, "tag": tag, "op": op, "internal": true}
		var lines []string
		switch op {
		case "snapshot-create":
			lines = []string{" - Would create internal snapshot '" + tag + "' in " + disk,
				" - no snapshot was written to the qcow2 table"}
		case "snapshot-apply":
			lines = []string{" - Would roll " + disk + " back to internal snapshot '" + tag + "'",
				" - writes since the snapshot would be lost; the disk was not modified"}
		default:
			lines = []string{" - Would delete internal snapshot '" + tag + "' from " + disk,
				" - the qcow2 table was not modified"}
		}
		return dryOK(data, lines...)
	}
	flag := map[string]string{"snapshot-create": "-c", "snapshot-apply": "-a", "snapshot-delete": "-d"}[op]
	cmd := execCommand("qemu-img", "snapshot", "-q", flag, tag, disk)
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, " - ERROR! Failed to %s snapshot '%s' %s %s\n",
			map[string]string{"snapshot-create": "create", "snapshot-apply": "apply",
				"snapshot-delete": "delete"}[op],
			tag, map[string]string{"snapshot-create": "for", "snapshot-apply": "to",
				"snapshot-delete": "from"}[op], disk)
		return 1
	}
	// Post-operation verification: qemu-img exiting zero is not proof
	// the disk is consistent — re-parse the image instead of letting
	// the user discover corruption at next boot.
	verified := false
	if _, verr := execCommand("qemu-img", "info", "-U", disk).Output(); verr == nil {
		verified = true
	} else {
		fmt.Fprintf(os.Stderr, " - ERROR! post-operation verification failed: qemu-img cannot parse %s — run 'qemu-img check %s' and consider restoring a backup.\n", disk, disk)
		return 1
	}
	fmt.Printf(" - %s snapshot '%s' %s %s\n",
		map[string]string{"snapshot-create": "Created", "snapshot-apply": "Applied",
			"snapshot-delete": "Deleted"}[op],
		tag, map[string]string{"snapshot-create": "for", "snapshot-apply": "to",
			"snapshot-delete": "from"}[op], disk)
	okMap(map[string]any{"snapshot": tag, "op": op, "verified": verified})
	return 0
}

// tryExternalSnapshot handles the --external/-external flag:
// qcow2 overlay chain instead of an internal qemu-img snapshot
// (snapshot_create_external). handled=false means the flag was
// absent and the internal path should continue.
func tryExternalSnapshot(op, dir, tag string, rest []string) (rc int, handled bool) {
	for _, a := range rest {
		if a != "--external" && a != "-external" {
			continue
		}
		if op != "snapshot-create" {
			die("INVALID_ARGS", "--external only applies to snapshot-create")
		}
		desc := ""
		for j, b := range rest {
			if b != "--external" && b != "-external" && (j == 0 || rest[j-1] == "--external" || rest[j-1] == "-external") {
				desc = b
				break
			}
		}
		return snapshotCreateExternal(dir, tag, desc, vmConfPath(dir)), true
	}
	return 0, false
}

// checkSnapTagGate: snapshot_tag_exists gates — create refuses a
// used tag, delete refuses a missing one (qe_die SNAPSHOT_CONFLICT /
// NOT_FOUND parity).
func checkSnapTagGate(op, disk, tag string) {
	switch op {
	case "snapshot-create":
		if snapTagExists(disk, tag) {
			die("SNAPSHOT_CONFLICT", "snapshot tag '"+tag+"' already exists in "+disk)
		}
	case "snapshot-delete":
		if !snapTagExists(disk, tag) {
			die("NOT_FOUND", "snapshot '"+tag+"' not found in "+disk)
		}
	}
}
