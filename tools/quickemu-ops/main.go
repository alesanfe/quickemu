// quickemu-ops: ADR-0001 phase 3 — the async-operation registry moved
// to Go. Same on-disk schema as lib/quickemu/runtime/ops.sh
// (<vmdir>/ops/<operationId>.json) so files stay inter-operable.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/alesanfe/quickemu/tools/qelib"
)

const version = "0.1.0"

type Op struct {
	SchemaVersion int             `json:"schemaVersion"`
	OperationID   string          `json:"operationId"`
	Type          string          `json:"type"`
	VM            string          `json:"vm"`
	State         string          `json:"state"`
	Progress      int             `json:"progress"`
	Phase         string          `json:"phase,omitempty"`
	Message       string          `json:"message,omitempty"`
	StartedAt     string          `json:"startedAt"`
	WorkerPid     int             `json:"workerPid,omitempty"`
	BootID        string          `json:"bootId,omitempty"`
	Result        json.RawMessage `json:"result"`
	Error         json.RawMessage `json:"error"`
}

// procBootID is the kernel boot-id source — a seam so tests can point
// it at a fixture file and simulate a host restart.
var procBootID = "/proc/sys/kernel/random/boot_id"

// bootID: the host's boot identity — an op whose recorded bootId
// differs from the current one was orphaned by a host restart
// (workerPid alone can't tell: pids recycle across boots).
func main() { exitFn(run()) }

func run() int {
	os.Args = qelib.NormArgs(os.Args)
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: quickemu-ops <new|set|done|fail|status|list|cancel|prune> --vmdir <dir> [args]")
		return 2
	}
	sub := os.Args[1]
	if os.Getenv("OPS_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "args=%q\n", os.Args)
	}
	var vmdir string
	args := os.Args[2:]
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--vmdir" {
			vmdir = args[i+1]
		}
	}
	if vmdir == "" {
		die("BAD_ARGS", "--vmdir required")
	}
	dir := opsDir(vmdir)
	os.MkdirAll(dir, 0o755)

	switch sub {
	case "new":
		return opNew(dir, args)
	case "set":
		return opSet(dir, args)
	case "done":
		return opDone(dir, args)
	case "fail":
		return opFail(dir, args)
	case "status":
		return opStatus(dir, args)
	case "watch":
		return opWatch(dir, args)
	case "list":
		return opList(dir, args)
	case "cancel":
		return opCancel(dir, args)
	case "prune":
		return opPrune(dir, args)
	case "recover":
		return opRecover(dir, args)
	case "rollback":
		return opRollback(dir, args)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", sub)
		return 2
	}
}

func must(p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		die("OPERATION_NOT_FOUND", p)
	}
	return b
}
