//go:build windows

package main

import (
	"encoding/json"
	"path/filepath"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// save — AtomicWriteFile keeps the temp+rename+Sync durability
// contract on Windows (see qelib shim for the remove-rename caveat).
func (o *Op) save(dir string) {
	if !safeID(o.OperationID) {
		die("OP_CORRUPT", "unsafe embedded operation id "+o.OperationID)
	}
	b, _ := json.Marshal(o)
	if err := qelib.AtomicWriteFile(filepath.Join(dir, o.OperationID+".json"), append(b, '\n'), 0o644); err != nil {
		die("OP_PERSIST", err.Error())
	}
}

