package qespec

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// QE-09 disk-convert end-to-end through the unified CLI: the real
// binary must thread the operation through dispatch → quickemu-vm →
// qemu-img and repoint the conf only after a successful conversion.

func convertFixture(t *testing.T) (root, conf, vm string) {
	t.Helper()
	root = t.TempDir()
	vm = filepath.Join(root, "vm")
	if err := os.MkdirAll(vm, 0o755); err != nil {
		t.Fatal(err)
	}
	conf = Write(t, root, "vm.conf",
		"guest_os=\"linux\"\ndisk_img=\"vm/disk.qcow2\"\nram=\"256M\"\ndisplay=\"none\"\nboot=\"legacy\"\n")
	// A real qcow2 image — conversion behavior is qemu-img behavior.
	img, err := exec.LookPath("qemu-img")
	if err != nil {
		t.Skip("qemu-img not on PATH")
	}
	if out, err := exec.Command(img, "create", "-q", "-f", "qcow2",
		filepath.Join(vm, "disk.qcow2"), "16M").CombinedOutput(); err != nil {
		t.Fatalf("qemu-img create: %v\n%s", err, out)
	}
	return root, conf, vm
}

func TestDiskConvertEndToEnd(t *testing.T) {
	root, conf, vm := convertFixture(t)
	opts := dryRunIsolatedOpts(t, root)
	r := Run(t, "quickemu", opts, "--vm", conf, "--disk-convert", "raw", "--format", "json")
	if r.Failed() {
		t.Fatalf("rc=%d\n%s", r.Code, r.Combined())
	}
	target := filepath.Join(vm, "disk.raw")
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("converted image missing: %v", err)
	}
	// The source stays — rollback is the user's call, never ours.
	if _, err := os.Stat(filepath.Join(vm, "disk.qcow2")); err != nil {
		t.Fatal("source image removed")
	}
	b, _ := os.ReadFile(conf)
	if !strings.Contains(string(b), `disk_img="vm/disk.raw"`) ||
		!strings.Contains(string(b), `disk_format="raw"`) {
		t.Fatalf("conf not repointed:\n%s", b)
	}
}

func TestDiskConvertDryRunNoWrite(t *testing.T) {
	root, conf, vm := convertFixture(t)
	opts := dryRunIsolatedOpts(t, root)
	r := Run(t, "quickemu", opts, "--vm", conf, "--disk-convert", "raw", "--dry-run", "--format", "json")
	if r.Failed() {
		t.Fatalf("dry rc=%d\n%s", r.Code, r.Combined())
	}
	if _, err := os.Stat(filepath.Join(vm, "disk.raw")); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote the target image")
	}
	b, _ := os.ReadFile(conf)
	if strings.Contains(string(b), "disk_format") {
		t.Fatal("dry-run rewrote the conf")
	}
	// The QE-021 invariant list: no machine state, locks, logs or
	// events materialize for a validation pass.
	for _, name := range []string{"vm.state.json", "vm.lock", "vm.lock.shared", "vm.log.jsonl"} {
		if _, err := os.Stat(filepath.Join(vm, name)); !os.IsNotExist(err) {
			t.Fatalf("dry-run created execution artifact %s", name)
		}
	}
	if m, _ := filepath.Glob(filepath.Join(vm, "*.events.jsonl")); len(m) > 0 {
		t.Fatalf("dry-run wrote %v", m)
	}
}

func TestDiskConvertValidationSurfaced(t *testing.T) {
	root, conf, _ := convertFixture(t)
	opts := dryRunIsolatedOpts(t, root)
	// Same-format conversion is a usage error that must reach the user
	// through the CLI boundary, not a silent success.
	r := Run(t, "quickemu", opts, "--vm", conf, "--disk-convert", "qcow2", "--format", "json")
	if r.Code != 1 {
		t.Fatalf("same-format rc=%d\n%s", r.Code, r.Combined())
	}
	if !strings.Contains(r.Combined(), "already qcow2") {
		t.Fatalf("reason lost:\n%s", r.Combined())
	}
}
