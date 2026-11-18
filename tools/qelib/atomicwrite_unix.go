//go:build unix

package qelib

import (
	"os"

	"github.com/google/renameio/v2"
)

// AtomicWriteFile writes data to path atomically (temp + rename,
// existing-file permissions preserved via renameio).
func AtomicWriteFile(path string, data []byte, perm os.FileMode) error {
	return renameio.WriteFile(path, data, perm,
		renameio.WithExistingPermissions())
}
