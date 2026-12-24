package main

// batch.go — QE-020 batch operations. One invocation applies a
// lifecycle operation to several VMs, so the GUI's multi-select
// (GUI-057/058) stops emulating batch client-side with N terminal
// spawns it cannot correlate.
//
// Model: driver-per-VM. The batch mode re-invokes this same binary
// once per VM with the operation's single-VM spelling and parses the
// v1 envelope back. That is deliberate, not lazy: every per-VM
// invariant (locks, machine transitions, journal entries, dry-run
// plans, fail-closed validation) is exactly the single-VM behavior the
// contracts already define — a parallel in-process re-dispatch would
// have to re-prove all of it against the shared cli globals. Batch is
// orchestration, not a second engine.
//
// Contract:
//
//	quickemu --batch <op> [--dry-run] <conf...>
//
// op ∈ start/shutdown/stop/kill/pause/resume/reset/restart/status.
// Execution is sequential (deterministic journal ordering, no resource
// thundering herd) and always continue-on-error: a batch means "apply
// to all", and the envelope reports per-VM success so nothing is
// silently skipped. Exit 0 when every VM succeeded, 1 otherwise, 2 on
// batch-level usage errors. --dry-run forwards to each child, so the
// whole batch validates without writing.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// batchOps maps the batch verb to the single-VM flag spelling.
var batchOps = map[string]string{
	"start":    "--start",
	"shutdown": "--shutdown",
	"stop":     "--stop",
	"kill":     "--kill",
	"pause":    "--pause",
	"resume":   "--resume",
	"reset":    "--reset",
	"restart":  "--restart",
	"status":   "--status",
}

// batchArgs is the parsed meta-mode invocation.
type batchArgs struct {
	op    string
	dry   bool
	confs []string
}

// parseBatch detects the meta-mode: `--batch <op>` anywhere in argv
// plus positional confs. (nil, false) when not a batch invocation.
func parseBatch(args []string) (batchArgs, bool) {
	var b batchArgs
	seen := false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--batch":
			seen = true
			if i+1 < len(args) {
				b.op = args[i+1]
				i++
			}
		case args[i] == "--dry-run" || args[i] == "--echo":
			b.dry = true
		case args[i] == "--format" && i+1 < len(args):
			i++ // consumed by the caller's jsonRequested probe instead
		case args[i] == "--vm" && i+1 < len(args):
			// --vm is single-VM grammar: swallow its value so it does
			// not leak into the positional batch list — batch confs are
			// positional only.
			i++
		case strings.HasPrefix(args[i], "-"):
			// unknown flags are not batch grammar — leave them out so
			// the child does not inherit a different operation
		default:
			b.confs = append(b.confs, args[i])
		}
	}
	return b, seen
}

// batchResult is one row of the aggregate.
type batchResult struct {
	VM      string `json:"vm"`
	Success bool   `json:"success"`
	Code    string `json:"code,omitempty"`
	Error   string `json:"error,omitempty"`
}

// runBatchChild executes one VM operation through this same binary and
// parses the envelope back. Never fatal: every failure mode becomes a
// batchResult row — a batch envelope must enumerate every requested VM.
func runBatchChild(self, opFlag, conf string, dry bool) batchResult {
	args := []string{"--vm", conf, opFlag, "--format", "json"}
	if dry {
		args = append(args, "--dry-run")
	}
	cmd := exec.Command(self, args...)
	// Batch children never inherit the parent's stdout: the aggregate
	// envelope is the only output contract.
	out, err := cmd.CombinedOutput()
	res := batchResult{VM: conf}
	// Parse the last envelope line — human noise, when present, prints
	// before it.
	var env struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	parsed := false
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if json.Unmarshal([]byte(l), &env) == nil && strings.Contains(l, "success") {
			parsed = true
		}
	}
	switch {
	case parsed:
		res.Success = env.Success
		if len(env.Errors) > 0 {
			res.Code = env.Errors[0].Code
			res.Error = env.Errors[0].Message
		}
	case err != nil:
		res.Error = fmt.Sprintf("%v: %s", err, firstLine(string(out)))
	default:
		res.Error = "no parseable envelope: " + firstLine(string(out))
	}
	return res
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

// runBatch executes the meta-mode. Returns the process exit code.
func runBatch(b batchArgs) int {
	if _, ok := batchOps[b.op]; !ok {
		valid := make([]string, 0, len(batchOps))
		for k := range batchOps {
			valid = append(valid, k)
		}
		msg := "unsupported batch operation '" + b.op + "' — valid: " + strings.Join(valid, ", ")
		if jsonRequested() {
			emitFail("batch", "INVALID_OPERATION", msg)
		} else {
			fmt.Println("ERROR! " + msg)
		}
		return 2
	}
	if len(b.confs) == 0 {
		msg := "--batch needs at least one VM conf"
		if jsonRequested() {
			emitFail("batch", "INVALID_ARGUMENT", msg)
		} else {
			fmt.Println("ERROR! " + msg)
		}
		return 2
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR! cannot resolve own binary: "+err.Error())
		return 2
	}
	results := make([]batchResult, 0, len(b.confs))
	succeeded := 0
	for _, conf := range b.confs {
		res := runBatchChild(self, batchOps[b.op], conf, b.dry)
		if res.Success {
			succeeded++
		}
		results = append(results, res)
		if !jsonRequested() {
			mark := "OK"
			if !res.Success {
				mark = "FAIL"
			}
			line := fmt.Sprintf(" - %-4s %-30s", mark, conf)
			if res.Error != "" {
				line += " — " + res.Error
			}
			fmt.Println(line)
		}
	}
	failed := len(results) - succeeded
	if jsonRequested() {
		emitOK("batch", map[string]any{
			"operation": b.op, "dryRun": b.dry,
			"total": len(results), "succeeded": succeeded, "failed": failed,
			"results": results,
		})
	} else {
		fmt.Printf("Batch %s: %d/%d succeeded\n", b.op, succeeded, len(results))
	}
	if failed > 0 {
		return 1
	}
	return 0
}
