//go:build windows

package qelib

import (
	"os"
	"path/filepath"
)

// AtomicWriteFile — write-temp + rename. Windows Rename refuses to
// overwrite an existing destination, so we remove first: not
// crash-atomic in the gap, but correct on success. The Windows host
// is gated upstream anyway; this exists so shared libraries compile.
func AtomicWriteFile(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".atomic-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil { // FlushFileBuffers — durability contract
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Remove(path)
	return os.Rename(tmp.Name(), path)
}
