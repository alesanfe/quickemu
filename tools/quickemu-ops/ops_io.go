package main

import (
	"encoding/json"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"github.com/google/renameio/v2"
	"os"
	"path/filepath"
	"strings"
)

// ops_io.go: Op journal record — load/save/write, ids, env helpers.

func bootID() string {
	if b, err := os.ReadFile(procBootID); err == nil {
		return strings.TrimSpace(string(b))
	}
	return ""
}

func die(code, msg string) { qelib.Fail(opsCmd(), "quickemu-ops/"+version, code, msg) }

// opsCmd: the v1 command name for this invocation — the user-facing
// query subs name the CLI flag they back (--op-status → ops.op-status),
// internal journal verbs keep ops.<verb>.
func opsCmd() string {
	sub := ""
	if len(os.Args) > 1 {
		sub = os.Args[1]
	}
	switch sub {
	case "status", "list", "cancel", "watch":
		return "ops.op-" + sub
	}
	return "ops." + sub
}

// jsonMode: --format json propagates as OUTPUT_FORMAT=json through the
// spawning CLI — query subs emit envelopes, journal verbs stay raw.
func jsonMode() bool { return os.Getenv("OUTPUT_FORMAT") == "json" }

func emitOK(cmd string, data any) {
	qelib.EmitOK(cmd, "quickemu-ops/"+version, data)
}

func opsDir(vmdir string) string { return filepath.Join(vmdir, "ops") }

// safeID reports whether an operation id can be joined into an
// ops-dir path without escaping it — separators and .. are the
// traversal set.
func safeID(id string) bool {
	return id != "" && !strings.Contains(id, "..") &&
		!strings.ContainsAny(id, `/\`)
}

// checkID rejects operation ids that could escape the ops dir —
// --id is joined into a filesystem path, so separators and .. must
// never reach filepath.Join.
// verbosityRank/qeVerbose: QUICKEMU_VERBOSITY/VERBOSITY env gate —
// Bash verbosity.sh parity (quiet<normal<verbose<debug; the verbose
// line fires only at level >= verbose, on stderr).
func verbosityRank(s string) int {
	switch s {
	case "quiet":
		return 0
	case "verbose":
		return 2
	case "debug":
		return 3
	}
	return 1
}

func qeVerbose(msg string) {
	v := os.Getenv("QUICKEMU_VERBOSITY")
	if v == "" {
		v = os.Getenv("VERBOSITY")
	}
	if verbosityRank(v) >= 2 {
		fmt.Fprintln(os.Stderr, msg)
	}
}

func checkID(id string) {
	if !safeID(id) {
		die("INVALID_ARGS", "bad operation id")
	}
}

func load(dir, id string) *Op {
	checkID(id)
	b, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		die("OPERATION_NOT_FOUND", "unknown operation "+id)
	}
	var o Op
	if json.Unmarshal(b, &o) != nil {
		die("OP_CORRUPT", id+" is not parseable")
	}
	// The embedded id feeds o.save()'s filepath.Join — file content is
	// untrusted, so it gets the same traversal check as the --id flag.
	if !safeID(o.OperationID) {
		die("OP_CORRUPT", id+" has unsafe embedded operation id")
	}
	return &o
}

// AtomicStore: durability requires fsync on the file AND its dir —
// renameio handles staging on the same filesystem, atomic replace and
// cleanup; Sync() gives the file-level durability guarantee.
func (o *Op) save(dir string) {
	// The embedded id is joined into the destination path — validate
	// at the sink so EVERY caller (set/done/recover/rollback/…) is
	// covered, not just paths that go through load().
	if !safeID(o.OperationID) {
		die("OP_CORRUPT", "unsafe embedded operation id "+o.OperationID)
	}
	b, _ := json.Marshal(o)
	f, err := renameio.TempFile(dir, filepath.Join(dir, o.OperationID+".json"))
	if err != nil {
		die("OP_PERSIST", err.Error())
	}
	defer f.Cleanup()
	// die() calls os.Exit — deferred cleanup would never run, so the
	// temp file is removed explicitly on every failure path.
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Cleanup()
		die("OP_PERSIST", err.Error())
	}
	if err := f.Sync(); err != nil {
		f.Cleanup()
		die("OP_PERSIST", err.Error())
	}
	if err := f.CloseAtomicallyReplace(); err != nil {
		f.Cleanup()
		die("OP_PERSIST", err.Error())
	}
}

func writeOp(dir string, o *Op) {
	b, _ := json.Marshal(o)
	fmt.Println(string(b))
	o.save(dir)
}

var exitFn = os.Exit
