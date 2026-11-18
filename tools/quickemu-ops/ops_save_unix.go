//go:build unix

package main

import (
	"encoding/json"
	"path/filepath"

	"github.com/google/renameio/v2"
)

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

