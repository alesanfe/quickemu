package main

import (
	"fmt"
	"os"
)

// actSnapshotCmd: `--snapshot <action> [tag]` — the compound snapshot
// command from options.sh (apply/create/tree/verify/consolidate/
// delete/info|list), with --external for create.
func actSnapshotCmd() int {
	switch cli.snapshotAct {
	case "apply":
		if snapshotIsMem(cli.snapshotTag) {
			return actSnapshotMemApply()
		}
		r := vmOp("snapshot-apply", vmdir(), cli.snapshotTag)()
		// The trailing info print is human context only — in json mode
		// stdout must carry the op's single envelope, nothing else.
		// Dry-run plans stand alone: the info dump would describe the
		// unchanged current state, muddying the "nothing happened" plan.
		if cli.outFmt != "json" && !cli.dryRunFlag {
			vmOp("snapshot-info", vmdir())()
		}
		return r
	case "create":
		if cli.memFlag {
			return actSnapshotMemCreate()
		}
		args := []string{"snapshot-create", vmdir(), cli.snapshotTag}
		if cli.externalFlag {
			args = append(args, "--external")
			// --snapshot-desc feeds the registry desc on external
			// creates just like it does for vmstate snapshots.
			if cli.snapshotDesc != "" {
				args = append(args, cli.snapshotDesc)
			}
		}
		r := vmOp(args[0], args[1:]...)()
		if cli.outFmt != "json" && !cli.dryRunFlag {
			vmOp("snapshot-info", vmdir())()
		}
		return r
	case "rename":
		return vmOp("snapshot-rename", vmdir(), cli.snapshotTag, cli.snapshotNewTag)()
	case "fork":
		return vmOp("snapshot-fork", vmdir(), cli.snapshotTag, cli.snapshotNewTag)()
	case "export":
		args := []string{vmdir(), cli.snapshotTag, cli.snapshotDest}
		if cli.snapshotLinked {
			args = append(args, "--linked")
		}
		return vmOp("snapshot-export", args...)()
	case "desc":
		return vmOp("snapshot-desc", vmdir(), cli.snapshotTag, cli.snapshotDesc)()
	case "tree":
		return vmOp("snapshot-tree", vmdir())()
	case "verify":
		return vmOp("snapshot-verify", vmdir())()
	case "consolidate":
		r := vmOp("snapshot-consolidate", vmdir(), cli.snapshotTag)()
		if cli.outFmt != "json" && !cli.dryRunFlag {
			vmOp("snapshot-tree", vmdir())()
		}
		return r
	case "delete":
		if snapshotIsMem(cli.snapshotTag) && vmRunning() {
			return actSnapshotMemDelete()
		}
		r := vmOp("snapshot-delete", vmdir(), cli.snapshotTag)()
		if cli.outFmt != "json" && !cli.dryRunFlag {
			vmOp("snapshot-info", vmdir())()
		}
		return r
	case "info", "list":
		if cli.outFmt == "json" {
			return vmOp("snapshot-list-json", vmdir())()
		}
		return vmOp("snapshot-info", vmdir())()
	default:
		fmt.Fprintf(os.Stderr, "ERROR! %q is not a supported snapshot action.\n", cli.snapshotAct)
		usage()
		return 1
	}
}
