package qespec

import (
	"os"
	"testing"
)

// TestMain builds every product binary into a fresh per-run dir —
// never the repo bin/ — so tests can never pass against a stale
// artifact, and two concurrent runs cannot contaminate each other.
func TestMain(m *testing.M) {
	dir, err := prepareTestBinDir()
	if err != nil {
		os.Stderr.WriteString("qespec: " + err.Error() + "\n")
		os.Exit(1)
	}
	testBinDir = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
