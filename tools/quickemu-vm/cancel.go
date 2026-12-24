// cancel.go: worker-side cancellation for journaled ops — the missing
// half of QE-009. `operation cancel` SIGTERMs the worker pid recorded
// in the journal; without a trap the worker simply died mid-write:
// the journal stuck in cancelRequested forever (or worse, flipped to
// completed when nothing signalled at all), in-flight qemu-img children
// were orphaned and kept writing, and partial artifacts stayed behind.
//
// The protocol implemented here is cooperative and prompt:
//
//   - the SIGTERM handler only sets a flag and kills the in-flight
//     subprocess (qemu-img convert is the long pole of the OVA ops);
//   - streaming loops write through a cancelWriter that fails fast
//     once cancellation fires, so multi-GB member copies abort within
//     a chunk instead of running to completion;
//   - at every error/abort surface opCheckCancel runs first: it removes
//     the registered partial artifacts, confirms the cancelled state in
//     the journal and dies with OPERATION_CANCELLED — defers do not run
//     on os.Exit, so the cleanup is explicit rather than deferred.
//
// Cancellation is best-effort before completion: an op that finished
// its commit point before the signal arrived reports completion (the
// terminal-state guard in quickemu-ops keeps the journal consistent
// either way). Once cancellation is confirmed the artifact is either
// fully absent or fully installed — never half-written.
package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
)

var opCancelState struct {
	sync.Mutex
	armed   bool
	fired   bool
	vmdir   string
	opID    string
	cctx    context.Context
	ccancel context.CancelFunc
	cleanup []string
}

// armOpCancel installs the SIGTERM trap once per process. A no-op when
// the journal is unavailable (opID == "") — nothing can address a
// cancel at us then, and the trap would only mask the default death
// that op_recover relies on to reap a crashed op.
func armOpCancel(vmdir, opID string) {
	if opID == "" {
		return
	}
	opCancelState.Lock()
	if opCancelState.armed {
		opCancelState.Unlock()
		return
	}
	opCancelState.armed = true
	opCancelState.vmdir = vmdir
	opCancelState.opID = opID
	opCancelState.cctx, opCancelState.ccancel = context.WithCancel(context.Background())
	opCancelState.Unlock()

	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM)
	go func() {
		<-ch
		opCancelState.Lock()
		opCancelState.fired = true
		ccancel := opCancelState.ccancel
		opCancelState.Unlock()
		// Cancelling the context SIGKILLs every in-flight subprocess
		// started through opCommand — race-free by construction: a
		// converter spawned after the fire fails in Start instead of
		// ever writing a byte. qemu-img has no partial-output cleanup
		// of its own, so there is nothing to be graceful for — the
		// worker's own rollback removes the partial artifact.
		if ccancel != nil {
			ccancel()
		}
	}()
}

// opCancelFired reports whether cancellation was requested.
func opCancelFired() bool {
	opCancelState.Lock()
	defer opCancelState.Unlock()
	return opCancelState.fired
}

// opCancelCleanup registers partial-artifact paths to remove if the op
// is cancelled. Paths are only ever removed by opCheckCancel after the
// signal fired — a completed op never touches them.
func opCancelCleanup(paths ...string) {
	opCancelState.Lock()
	opCancelState.cleanup = append(opCancelState.cleanup, paths...)
	opCancelState.Unlock()
}

// opCommand builds a subprocess bound to the cancellation context —
// the only way journaled ops may spawn long-running children. When no
// op is armed the context is plain background and the constructor is
// exactly exec.Command.
func opCommand(name string, args ...string) *exec.Cmd {
	opCancelState.Lock()
	ctx := opCancelState.cctx
	opCancelState.Unlock()
	if ctx == nil {
		return exec.Command(name, args...)
	}
	return exec.CommandContext(ctx, name, args...)
}

// cancelWriter fails fast once cancellation fires — streaming loops
// (tar/gzip in either direction) abort within one buffer instead of
// writing the remaining gigabytes of a doomed artifact.
type cancelWriter struct{ w io.Writer }

func (c cancelWriter) Write(p []byte) (int, error) {
	if opCancelFired() {
		return 0, errOpCancelled
	}
	return c.w.Write(p)
}

// cancelReader is the read-side mirror — verification passes over
// multi-GB members abort within one buffer instead of hashing the
// remainder of an artifact about to be deleted.
type cancelReader struct{ r io.Reader }

func (c cancelReader) Read(p []byte) (int, error) {
	if opCancelFired() {
		return 0, errOpCancelled
	}
	return c.r.Read(p)
}

type opCancelledError struct{}

func (opCancelledError) Error() string { return "operation cancelled" }

var errOpCancelled error = opCancelledError{}

// opCheckCancel is the uniform abort surface: when cancellation fired
// it removes the registered partial artifacts, confirms the cancelled
// state in the journal (the transition opCancel waits for) and dies
// with OPERATION_CANCELLED. A no-op otherwise, so every error path of
// a cancellable op can call it first without ordering concerns.
func opCheckCancel() {
	if !opCancelFired() {
		return
	}
	opCancelState.Lock()
	paths := append([]string(nil), opCancelState.cleanup...)
	vmdir, opID := opCancelState.vmdir, opCancelState.opID
	opCancelState.Unlock()
	for _, p := range paths {
		if p != "" {
			os.RemoveAll(p)
		}
	}
	// Best-effort confirmation: the journal going missing must not
	// mask the cancellation itself — the op is cancelled regardless.
	confirmOpCancelled(vmdir, opID)
	die("OPERATION_CANCELLED", "operation "+opID+" cancelled — partial output removed")
}

// confirmOpCancelled is split out for testability. When the signal
// arrived through `operation cancel` the journal already sits in
// cancelRequested and one set lands the final state. A SIGTERM from
// anywhere else leaves it running, and opSet's transition rules map
// the first cancelled request to cancelRequested — so re-read the
// journal and only then confirm a second time (a blind double-set
// would die OP_FINISHED and leak noise onto the user's stderr).
func confirmOpCancelled(vmdir, opID string) {
	opSet(vmdir, opID, "cancelled", 0)
	b, err := os.ReadFile(filepath.Join(vmdir, "ops", opID+".json"))
	if err != nil {
		return
	}
	var o struct {
		State string `json:"state"`
	}
	if json.Unmarshal(b, &o) == nil && o.State == "cancelRequested" {
		opSet(vmdir, opID, "cancelled", 0)
	}
}
