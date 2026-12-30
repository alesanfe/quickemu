//go:build !linux

package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func captureNonLinuxRun(argv []string) (int, string, string) {
	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	os.Stdout, os.Stderr = outW, errW
	rc := runNonLinux(argv)
	outW.Close()
	errW.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	out, _ := io.ReadAll(outR)
	errOut, _ := io.ReadAll(errR)
	outR.Close()
	errR.Close()
	return rc, string(out), string(errOut)
}

func TestNonLinuxCLIContractRemainsPortable(t *testing.T) {
	for _, argv := range [][]string{
		{"quickemu-net"},
		{"quickemu-net", "--help"},
		{"quickemu-net", "--qe-bogus-flag-xyz"},
	} {
		rc, stdout, stderr := captureNonLinuxRun(argv)
		if rc != 64 {
			t.Fatalf("%v rc=%d, want 64", argv, rc)
		}
		if !strings.Contains(stderr, "usage:") || stdout != "" {
			t.Fatalf("%v stdout=%q stderr=%q", argv, stdout, stderr)
		}
	}
}

func TestNonLinuxValidVerbStillReportsPlatform(t *testing.T) {
	rc, stdout, stderr := captureNonLinuxRun([]string{"quickemu-net", "ls"})
	if rc != 2 {
		t.Fatalf("ls rc=%d, want 2", rc)
	}
	if !strings.Contains(stdout, "requires a Linux host") || stderr != "" {
		t.Fatalf("ls stdout=%q stderr=%q", stdout, stderr)
	}
}
