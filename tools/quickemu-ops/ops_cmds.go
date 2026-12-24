package main

import (
	"encoding/json"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"github.com/google/uuid"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// ops_cmds.go: the verb handlers — new/set/done/fail/status/watch/list/cancel/prune/recover/rollback.

func opNew(dir string, args []string) int {
	var typ, vm, id, phase, msg string
	var maxOps int
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--type":
			typ = args[i+1]
		case "--vm":
			vm = args[i+1]
		case "--id":
			id = args[i+1]
		case "--phase":
			phase = args[i+1]
		case "--message":
			msg = args[i+1]
		case "--max":
			fmt.Sscanf(args[i+1], "%d", &maxOps)
		}
	}
	if id == "" {
		id = uuid.NewString()
	} else {
		// Caller-chosen stable ids get the same traversal check as
		// --id flags and must not collide with a live journal entry.
		checkID(id)
		if _, err := os.Stat(filepath.Join(dir, id+".json")); err == nil {
			die("OP_EXISTS", "operation "+id+" already exists")
		}
	}
	// Admission control (QE-004): per-VM concurrency cap and
	// incompatible-type serialization refuse before the journal
	// entry exists, so a rejected op leaves no residue.
	admitNewOp(dir, vm, typ, maxOps)
	o := &Op{SchemaVersion: 1, OperationID: id, Type: typ, VM: vm,
		State: "queued", Progress: 0, Phase: phase, Message: msg,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		BootID:    bootID(),
		Result:    json.RawMessage("null"), Error: json.RawMessage("null")}
	o.save(dir)
	fmt.Println(id)
	// Retention policy (QE-004): env-driven sweep keeps the
	// journal bounded across runs.
	retentionSweep(dir)
	return 0
}

func opSet(dir string, args []string) int {
	var id, state, phase, msg string
	var progress, wpid int
	haveProgress, havePhase, haveMsg := false, false, false
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--id":
			id = args[i+1]
		case "--state":
			state = args[i+1]
		case "--progress":
			fmt.Sscanf(args[i+1], "%d", &progress)
			haveProgress = true
		case "--phase":
			phase = args[i+1]
			havePhase = true
		case "--message":
			msg = args[i+1]
			haveMsg = true
		case "--worker-pid":
			fmt.Sscanf(args[i+1], "%d", &wpid)
		}
	}
	o := load(dir, id)
	// terminal states are one-way: a finished op never re-arms.
	switch o.State {
	case "completed", "failed", "cancelled", "interrupted":
		die("OP_FINISHED", "operation "+id+" is terminal ("+o.State+")")
	}
	// requested->confirmed cancellation is an explicit transition,
	// not a silent flag flip.
	if state == "cancelled" && o.State != "cancelRequested" {
		o.State = "cancelRequested"
		writeOp(dir, o)
		return 0
	}
	o.State = state
	if haveProgress {
		o.Progress = progress
	}
	if havePhase {
		o.Phase = phase
	}
	if haveMsg {
		o.Message = msg
	}
	if wpid > 0 {
		o.WorkerPid = wpid
	}
	writeOp(dir, o)
	return 0
}

func opDone(dir string, args []string) int {
	id := flag(args, "--id")
	o := load(dir, id)
	// Terminal states are one-way — the same invariant opSet enforces.
	// Without it a worker that finished after being cancelled (or whose
	// SIGTERM raced completion) would silently flip the journal back to
	// completed and contradict the cancellation the user confirmed.
	if o.State == "completed" || o.State == "failed" ||
		o.State == "cancelled" || o.State == "interrupted" {
		die("OP_FINISHED", "operation "+id+" is terminal ("+o.State+")")
	}
	o.State, o.Progress = "completed", 100
	b, _ := json.Marshal(map[string]any{
		"finishedAt": time.Now().UTC().Format(time.RFC3339)})
	o.Result = json.RawMessage(b)
	writeOp(dir, o)
	return 0
}

func opFail(dir string, args []string) int {
	id, code, msg := flag(args, "--id"), flag(args, "--code"), flag(args, "--message")
	o := load(dir, id)
	if o.State == "completed" || o.State == "failed" ||
		o.State == "cancelled" || o.State == "interrupted" {
		die("OP_FINISHED", "operation "+id+" is terminal ("+o.State+")")
	}
	o.State = "failed"
	b, _ := json.Marshal(map[string]any{"code": code, "message": msg})
	o.Error = json.RawMessage(b)
	writeOp(dir, o)
	return 0
}

func opStatus(dir string, args []string) int {
	id := flag(args, "--id")
	checkID(id)
	b := must(filepath.Join(dir, id+".json"))
	if jsonMode() {
		emitOK("ops.op-status", json.RawMessage(b))
	} else {
		fmt.Println(string(b))
	}
	return 0
}

func opWatch(dir string, args []string) int {
	return runWatch(dir, os.Stdout)
}

func opList(dir string, args []string) int {
	ents, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	slices.Sort(ents)
	ops := make([]json.RawMessage, 0, len(ents))
	for _, e := range ents {
		// TOCTOU: an op file may be pruned between glob and read —
		// skip it instead of killing the whole list.
		if b, err := os.ReadFile(e); err == nil {
			ops = append(ops, json.RawMessage(b))
		}
	}
	b, _ := json.Marshal(map[string]any{"operations": ops})
	if jsonMode() {
		emitOK("ops.op-list", json.RawMessage(b))
	} else {
		fmt.Println(string(b))
	}
	return 0
}

func opCancel(dir string, args []string) int {
	id := flag(args, "--id")
	o := load(dir, id)
	switch o.State {
	case "completed", "failed", "cancelled":
		die("OP_FINISHED", "operation already finished")
	}
	// workerPid comes from file content — a crafted ops/*.json
	// could point SIGTERM at an unrelated process. Same ownership
	// proof the .pid consumers require: the pid's cmdline must
	// carry this ops tree or a quickemu*/quickget* binary; an
	// unreadable cmdline (foreign owner) is not a worker either.
	if o.WorkerPid > 0 && qelib.Alive(o.WorkerPid) && isWorker(o.WorkerPid, dir) {
		qelib.ProcessSignal(o.WorkerPid, syscall.SIGTERM)
		o.State = "cancelRequested" // worker confirms via set/cancelled
		writeOp(dir, o)
		if jsonMode() {
			emitOK("ops.op-cancel", map[string]any{
				"operationId": id, "state": o.State})
		}
		return 0
	}
	o.State = "cancelled" // no live worker: cancel is final now
	writeOp(dir, o)
	if jsonMode() {
		emitOK("ops.op-cancel", map[string]any{
			"operationId": id, "state": o.State})
	}
	return 0
}

func opPrune(dir string, args []string) int {
	// Retention policy: --keep N bounds entries, --days D bounds
	// age; unset flags fall back to QE_OPS_KEEP / QE_OPS_DAYS.
	keep := 10
	fmt.Sscanf(envOr("QE_OPS_KEEP", flag(args, "--keep")), "%d", &keep)
	days := 0
	fmt.Sscanf(envOr("QE_OPS_DAYS", flag(args, "--days")), "%d", &days)
	fmt.Printf("{\"pruned\":%d}\n", pruneOps(dir, keep, days))
	return 0
}

func opRecover(dir string, args []string) int {
	ents, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	reaped := 0
	boot := bootID()
	for _, e := range ents {
		var o Op
		if json.Unmarshal(must(e), &o) != nil {
			continue
		}
		if o.State != "queued" && o.State != "running" && o.State != "cancelRequested" {
			continue
		}
		// Host-restart reconnect (QE-004): an op journaled under a
		// different boot is orphaned regardless of what its pid
		// numbers look like now — they may name a recycled process.
		if o.BootID != "" && boot != "" && o.BootID != boot {
			o.State = "failed"
			o.Error = json.RawMessage(`{"code":"HOST_RESTART","message":"host restart"}`)
			writeOp(dir, &o)
			reaped++
			qeVerbose(fmt.Sprintf("op_recover: marked %s failed (host restart)", o.OperationID))
			continue
		}
		if o.WorkerPid > 0 && qelib.Alive(o.WorkerPid) {
			continue
		}
		o.State = "failed"
		o.Error = json.RawMessage(`{"code":"OPERATION_INTERRUPTED","message":"worker dead"}`)
		writeOp(dir, &o)
		reaped++
		owner := "none"
		if o.WorkerPid > 0 {
			owner = fmt.Sprint(o.WorkerPid)
		}
		qeVerbose(fmt.Sprintf("op_recover: marked %s interrupted (owner=%s)", o.OperationID, owner))
	}
	fmt.Printf("{\"reaped\":%d}\n", reaped)
	return 0
}

func opRollback(dir string, args []string) int {
	id := flag(args, "--id")
	checkID(id)
	var o Op
	if json.Unmarshal(must(filepath.Join(dir, id+".json")), &o) != nil {
		die("OPERATION_NOT_FOUND", id)
	}
	rbCompensate(dir, o.Type)
	o.State = "failed"
	// o.Type is file content — marshal the message so a quote in
	// type cannot inject fields into the rewritten op.
	msg, _ := json.Marshal("rolled back " + o.Type + " effects")
	o.Error = json.RawMessage(`{"code":"OPERATION_ROLLBACK","message":` + string(msg) + `}`)
	writeOp(dir, &o)
	fmt.Printf("{\"rolledBack\":\"%s\"}\n", o.Type)
	return 0
}

// rbCompensate undoes the filesystem effects of an interrupted op by type.
// Mirrors op_rollback in lib/quickemu/runtime/ops.sh exactly.
func rbCompensate(dir, typ string) {
	switch typ {
	case "download":
		for _, pat := range []string{"*.part", "*.zsync*", "*.tmp"} {
			for _, f := range globVM(dir, pat) {
				os.Remove(f)
			}
		}
	case "import", "export":
		for _, pat := range []string{".import-*", ".export-*"} {
			for _, f := range globVM(dir, pat) {
				os.RemoveAll(f)
			}
		}
	case "clone", "rename":
		for _, f := range globVM(dir, ".partial-*") {
			os.RemoveAll(f)
		}
	case "delete":
		trash := filepath.Join(filepath.Dir(dir), ".trash")
		vm := filepath.Join(filepath.Dir(dir), "vm")
		if _, err := os.Stat(trash); err == nil {
			if _, err := os.Stat(vm); os.IsNotExist(err) {
				if err := os.Rename(trash, vm); err != nil {
					fmt.Fprintln(os.Stderr, "rollback: trash restore:", err)
				}
			}
		}
	case "compact", "snapshot":
		for _, pat := range []string{"*.tmp.qcow2", "*.compact-*"} {
			for _, f := range globVM(dir, pat) {
				os.Remove(f)
			}
		}
	}
}

// globVM globs a pattern inside the VM dir (parent of the ops dir).
