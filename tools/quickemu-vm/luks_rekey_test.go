// luks_rekey_test.go: opLuksRekey — the convert+swap choreography with
// execCommand stubbed; die() paths (no disk, no .key, running VM) go
// through the helper subprocess.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// luksFixture lays out <vmdir>/<vm>.conf + <vm>/disk.qcow2{,.key}.
func luksFixture(t *testing.T) (dir, disk, key string) {
	t.Helper()
	root := t.TempDir()
	dir = filepath.Join(root, "vm1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(root, "vm1.conf")
	if err := os.WriteFile(conf,
		[]byte("guest_os=\"linux\"\ndisk_img=\"vm1/disk.qcow2\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	disk = filepath.Join(dir, "disk.qcow2")
	key = disk + ".key"
	os.WriteFile(disk, []byte("old-image"), 0o644)
	os.WriteFile(key, []byte("oldpass\n"), 0o600)
	t.Setenv("QE_VMCONF", conf)
	return dir, disk, key
}

func TestLuksRekeySwapsImageAndKey(t *testing.T) {
	dir, disk, key := luksFixture(t)

	old := execCommand
	execCommand = func(name string, args ...string) *exec.Cmd {
		// Simulate qemu-img convert: the last arg is the output file.
		out := args[len(args)-1]
		return exec.Command("sh", "-c",
			"cp '"+filepath.Join(dir, "disk.qcow2")+"' '"+out+"'")
	}
	defer func() { execCommand = old }()

	if got := opLuksRekey(dir, nil); got != 0 {
		t.Fatalf("opLuksRekey = %d", got)
	}
	// New key written (random 64-hex), old image replaced by the
	// "converted" output, no rekey/backup remnants left behind.
	kb, err := os.ReadFile(key)
	if err != nil || len(kb) != 65 {
		t.Fatalf("new .key: %q err=%v", kb, err)
	}
	if string(kb) == "oldpass\n" {
		t.Fatal("key was not rotated")
	}
	for _, leftover := range []string{
		disk + ".rekey", disk + ".old", key + ".old", key + ".new",
	} {
		if _, err := os.Stat(leftover); err == nil {
			t.Fatalf("leftover %s after successful rekey", leftover)
		}
	}
}

func TestLuksRekeyFailedConvertKeepsOld(t *testing.T) {
	dir, disk, key := luksFixture(t)
	old := execCommand
	execCommand = func(name string, args ...string) *exec.Cmd {
		return exec.Command("false")
	}
	defer func() { execCommand = old }()

	// die() exits — run through the helper subprocess.
	code, _ := runHelper(t, "rekey", dir)
	if code == 0 {
		t.Fatal("expected die on failed convert")
	}
	kb, _ := os.ReadFile(key)
	if string(kb) != "oldpass\n" {
		t.Fatal("key changed despite failed convert")
	}
	db, _ := os.ReadFile(disk)
	if string(db) != "old-image" {
		t.Fatal("disk changed despite failed convert")
	}
}

// runHelper re-executes the test binary so die() paths can run.
func runHelper(t *testing.T, op, dir string) (int, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestRekeyHelper")
	cmd.Env = append(os.Environ(), "REKEY_HELPER=1",
		"REKEY_OP="+op, "REKEY_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	}
	if err != nil {
		t.Fatalf("helper spawn: %v", err)
	}
	return 0, string(out)
}

func TestRekeyHelper(t *testing.T) {
	if os.Getenv("REKEY_HELPER") != "1" {
		return
	}
	os.Exit(opLuksRekey(os.Getenv("REKEY_DIR"), nil))
}
