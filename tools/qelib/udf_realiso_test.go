package qelib

import (
	"os"
	"testing"
)

// Manual verification against a real Windows install ISO — gated on
// QE_UDF_ISO so CI never depends on a local file.
func TestProbeUDFRealISO(t *testing.T) {
	path := os.Getenv("QE_UDF_ISO")
	if path == "" {
		t.Skip("QE_UDF_ISO unset")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	read := func(off, n int64) ([]byte, error) {
		b := make([]byte, n)
		_, err := f.ReadAt(b, off)
		return b, err
	}
	info, err := ProbeUDF(read)
	if err != nil {
		t.Fatalf("real ISO rejected: %v", err)
	}
	t.Logf("tags=%v extent=%d@%d", info.Tags, info.MainExtentBytes, info.MainExtentLoc)
}
