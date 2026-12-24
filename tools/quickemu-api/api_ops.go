package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// api_ops.go: op journal — records, scan/find helpers, id
// generation and the enqueue path (tool-first, direct-write fallback).

// ---------- op journal ----------

// opRec mirrors tools/quickemu-ops' Op schema (<vmdir>/ops/<id>.json).
type opRec struct {
	OperationID string          `json:"operationId"`
	Type        string          `json:"type"`
	VM          string          `json:"vm"`
	State       string          `json:"state"`
	Progress    int             `json:"progress"`
	Phase       string          `json:"phase"`
	Message     string          `json:"message"`
	StartedAt   string          `json:"startedAt"`
	WorkerPid   int             `json:"workerPid"`
	Result      json.RawMessage `json:"result"`
	Error       json.RawMessage `json:"error"`
	File        string          `json:"-"`
}

// opActive: states that still hold an admission slot.
func opActive(st string) bool {
	switch st {
	case "queued", "running", "cancelRequested":
		return true
	}
	return false
}

// exclusiveOpType mirrors the ops tool's exclusive table — an op of
// one of these types serializes against EVERY other active op on the
// same VM.
func exclusiveOpType(t string) bool {
	switch t {
	case "delete", "import", "export", "clone", "linked-clone",
		"rename", "move", "start", "stop", "kill",
		"snapshot-apply", "snapshot-create", "snapshot-delete",
		"backup", "backup-restore", "compact", "resize":
		return true
	}
	return false
}

// opsDirs lists every journal dir the API watches — one per known VM
// (the on-disk vms/ layout plus inventory-recorded dirs).
func opsDirs() map[string]string {
	out := map[string]string{}
	for _, row := range vmRowsCollected(readVMRegistry()) {
		name, _ := row["name"].(string)
		dir, _ := row["location"].(string)
		if dir == "" {
			dir, _ = row["dir"].(string)
		}
		if dir != "" {
			out[dir] = name
		}
	}
	return out
}

// scanOps reads one journal dir; corrupt entries are skipped, never
// trusted (same posture as the ops tool's list).
func scanOps(dir string) []*opRec {
	ents, _ := filepath.Glob(filepath.Join(dir, "ops", "*.json"))
	sort.Strings(ents)
	out := []*opRec{}
	for _, e := range ents {
		b, err := os.ReadFile(e)
		if err != nil {
			continue
		}
		var o opRec
		if json.Unmarshal(b, &o) != nil || badOpID(o.OperationID) {
			continue
		}
		if o.VM == "" {
			o.VM = filepath.Base(dir)
		}
		o.File = e
		out = append(out, &o)
	}
	return out
}

// allOps aggregates the journal of every known VM dir.
func allOps() []*opRec {
	out := []*opRec{}
	for dir := range opsDirs() {
		out = append(out, scanOps(dir)...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt < out[j].StartedAt
		}
		if out[i].OperationID != out[j].OperationID {
			return out[i].OperationID < out[j].OperationID
		}
		// Journal ids are normally unique, but the API also reads copied or
		// hand-written journals. The file path is the final tie-break so the
		// ordering contract behind offset pagination stays total and stable.
		return out[i].File < out[j].File
	})
	return out
}

func findOp(id string) *opRec {
	for _, o := range allOps() {
		if o.OperationID == id {
			return o
		}
	}
	return nil
}

// procBootID: boot identity for direct journal writes (same source
// the ops tool uses) — orphaned ops from a previous boot get reaped.
var procBootID = "/proc/sys/kernel/random/boot_id"

func bootID() string {
	if b, err := os.ReadFile(procBootID); err == nil {
		return strings.TrimSpace(string(b))
	}
	return ""
}

// genOpID: stable, filesystem-safe id for journal entries written by
// the API fallback path ("op-<utc>-<rand>").
func genOpID() string {
	rb := make([]byte, 4)
	if _, err := rand.Read(rb); err != nil {
		copy(rb, []byte("qe00"))
	}
	return "op-" + time.Now().UTC().Format("20060102T150405Z") +
		"-" + hex.EncodeToString(rb)
}

// enqueueOp registers a queued op in the journal — preferring the
// canonical quickemu-ops writer (admission control + retention live
// there); when the sibling is missing the API writes the identical
// record itself after a lightweight conflict check, so an ops-less
// install still queues work instead of refusing it.
func enqueueOp(dir, vm, typ, phase, msg, wantID string) (string, error) {
	args := []string{"new", "--vmdir", dir, "--type", typ, "--vm", vm}
	if phase != "" {
		args = append(args, "--phase", phase)
	}
	if msg != "" {
		args = append(args, "--message", msg)
	}
	if wantID != "" {
		args = append(args, "--id", wantID)
	}
	out, err := toolT("quickemu-ops", toolTimeout, nil, args...)
	if err == nil {
		if id := strings.TrimSpace(out); id != "" && !badOpID(id) {
			return id, nil
		}
	}
	// Fallback path: write the journal record directly (identical
	// schema to the ops tool's Op).
	return enqueueOpDirect(dir, vm, typ, phase, msg, wantID, out, err)
}

// enqueueOpDirect: journal-write fallback used when the ops tool is
// missing or failed — the exclusive-op conflict check and the
// atomic tmp+rename record write mirror quickemu-ops "new".
func enqueueOpDirect(dir, vm, typ, phase, msg, wantID, toolOut string, toolErr error) (string, error) {
	act := 0
	for _, o := range scanOps(dir) {
		if !opActive(o.State) {
			continue
		}
		act++
		if exclusiveOpType(o.Type) || exclusiveOpType(typ) {
			return "", fmt.Errorf("OP_CONFLICT: op %s (%s) already active on %s",
				o.OperationID, o.Type, vm)
		}
	}
	_ = act
	id := wantID
	if id == "" {
		id = genOpID()
	}
	if badOpID(id) {
		return "", fmt.Errorf("INVALID_ARGS: bad operation id")
	}
	opsDir := filepath.Join(dir, "ops")
	if err := os.MkdirAll(opsDir, 0o755); err != nil {
		return "", err
	}
	f := filepath.Join(opsDir, id+".json")
	if _, err := os.Stat(f); err == nil {
		return "", fmt.Errorf("OP_EXISTS: operation %s already exists", id)
	}
	rec := map[string]any{
		"schemaVersion": 1, "operationId": id, "type": typ, "vm": vm,
		"state": "queued", "progress": 0, "startedAt": time.Now().UTC().Format(time.RFC3339),
		"bootId": bootID(), "result": nil, "error": nil,
	}
	if phase != "" {
		rec["phase"] = phase
	}
	if msg != "" {
		rec["message"] = msg
	}
	b, _ := json.Marshal(rec)
	tmp := f + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, f); err != nil {
		os.Remove(tmp)
		return "", err
	}
	// Surface the tool error when the direct write was a fallback for
	// a reason other than "tool missing" — the conflict the tool
	// refused still needs reporting. Distinguish by FindTool: a
	// resolved tool that failed had something real to say.
	if _, ferr := qelib.FindTool("quickemu-ops"); ferr == nil && toolErr != nil {
		if code := envelopeErrCode(toolOut); code != "" {
			return "", fmt.Errorf("%s", code)
		}
	}
	return id, nil
}

// envelopeErrCode extracts errors[0].code from a v1 envelope the
// sibling printed on stdout before exiting non-zero.
func envelopeErrCode(out string) string {
	for _, l := range strings.Split(out, "\n") {
		var env struct {
			Errors []struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"errors"`
		}
		if json.Unmarshal([]byte(l), &env) == nil && len(env.Errors) > 0 {
			if env.Errors[0].Message != "" {
				return env.Errors[0].Code + ": " + env.Errors[0].Message
			}
			return env.Errors[0].Code
		}
	}
	return ""
}
