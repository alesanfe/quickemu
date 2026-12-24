package qespec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// QE-021 public-contract coverage: the unified CLI must propagate
// --dry-run to destructive VM operations without creating execution
// artifacts, and unsupported mutations must fail before dispatch.

func dryRunVMLayout(t *testing.T) (root, conf, vm string) {
	t.Helper()
	root = t.TempDir()
	vm = filepath.Join(root, "vm")
	if err := os.MkdirAll(vm, 0o755); err != nil {
		t.Fatal(err)
	}
	conf = Write(t, root, "vm.conf",
		"guest_os=\"linux\"\ndisk_img=\"vm/disk.qcow2\"\nram=\"256M\"\ndisplay=\"none\"\nboot=\"legacy\"\n")
	Write(t, vm, "disk.qcow2", "x")
	return root, conf, vm
}

func dryRunIsolatedOpts(t *testing.T, dir string) []RunOpt {
	t.Helper()
	xdg := t.TempDir()
	return []RunOpt{
		InDir(dir),
		Env(
			"XDG_DATA_HOME="+filepath.Join(xdg, "data"),
			"XDG_STATE_HOME="+filepath.Join(xdg, "state"),
			"XDG_CONFIG_HOME="+filepath.Join(xdg, "config"),
			"XDG_CACHE_HOME="+filepath.Join(xdg, "cache"),
		),
	}
}

func assertDryRunLeftFiles(t *testing.T, files ...string) {
	t.Helper()
	for _, p := range files {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("dry-run removed or failed to preserve %s: %v", p, err)
		}
	}
}

func assertNoDryRunArtifacts(t *testing.T, vm string) {
	t.Helper()
	for _, name := range []string{
		"vm.state.json", "vm.lock", "vm.lock.shared", "vm.log.jsonl",
	} {
		p := filepath.Join(vm, name)
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("dry-run created execution artifact %s", p)
		}
	}
}

func TestDeleteDryRunLeavesFilesystemUntouched(t *testing.T) {
	root, conf, vm := dryRunVMLayout(t)
	r := Run(t, "quickemu", dryRunIsolatedOpts(t, root),
		"--vm", conf, "--delete-vm", "--dry-run", "--format", "json")
	if r.Failed() {
		t.Fatalf("delete dry-run rc=%d\n%s", r.Code, r.Combined())
	}
	env := r.Envelope(t)
	if env["command"] != "vm.delete" || env["success"] != true {
		t.Fatalf("delete dry-run envelope: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["dry"] != true || data["planId"] == "" {
		t.Fatalf("delete dry-run data: %v", data)
	}
	assertDryRunLeftFiles(t, conf, vm, filepath.Join(vm, "disk.qcow2"))
	assertNoDryRunArtifacts(t, vm)
}

func TestBareTrashDryRunLeavesFilesystemUntouched(t *testing.T) {
	root, conf, vm := dryRunVMLayout(t)
	r := Run(t, "quickemu", dryRunIsolatedOpts(t, root),
		"--vm", conf, "--trash", "--dry-run", "--format", "json")
	if r.Failed() {
		t.Fatalf("bare trash dry-run rc=%d\n%s", r.Code, r.Combined())
	}
	env := r.Envelope(t)
	if env["command"] != "vm.trash" || env["success"] != true {
		t.Fatalf("bare trash dry-run envelope: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["dry"] != true || data["trash"] != true {
		t.Fatalf("bare trash dry-run data: %v", data)
	}
	if _, executed := data["trashed"]; executed {
		t.Fatalf("dry-run must not claim the VM was trashed: %v", data)
	}
	assertDryRunLeftFiles(t, conf, vm, filepath.Join(vm, "disk.qcow2"))
	assertNoDryRunArtifacts(t, vm)
}

func TestExportDryRunOptionalValueLeavesFilesystemUntouched(t *testing.T) {
	root, conf, vm := dryRunVMLayout(t)
	archive := filepath.Join(root, "vm.quickvm.tar.gz")
	// `--export --dry-run` is the parser regression vector: the optional
	// output filename must not swallow the trailing global dry-run flag.
	r := Run(t, "quickemu", dryRunIsolatedOpts(t, root),
		"--vm", conf, "--export", "--dry-run", "--format", "json")
	if r.Failed() {
		t.Fatalf("export dry-run rc=%d\n%s", r.Code, r.Combined())
	}
	env := r.Envelope(t)
	if env["command"] != "vm.export" || env["success"] != true {
		t.Fatalf("export dry-run envelope: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["dry"] != true || data["export"] != "vm.quickvm.tar.gz" {
		t.Fatalf("export dry-run data: %v", data)
	}
	if n, _ := data["memberCount"].(float64); n == 0 {
		t.Fatalf("export dry-run must enumerate archive members: %v", data)
	}
	if _, err := os.Stat(archive); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote archive %s", archive)
	}
	if _, err := os.Stat(filepath.Join(vm, "ops")); !os.IsNotExist(err) {
		t.Fatalf("dry-run created the operation journal")
	}
	assertDryRunLeftFiles(t, conf, vm, filepath.Join(vm, "disk.qcow2"))
	assertNoDryRunArtifacts(t, vm)
}

func TestUnsupportedMutationDryRunFailsBeforeDispatch(t *testing.T) {
	// Device hotplug is the permanent fail-closed fixture: the mutation
	// IS the live monitor command, so it can never grow a no-write plan.
	root, conf, vm := dryRunVMLayout(t)
	r := Run(t, "quickemu", dryRunIsolatedOpts(t, root),
		"--vm", conf, "--hotplug-usb", "1234:5678", "--dry-run", "--format", "json")
	if r.OK() {
		t.Fatalf("unsupported mutation dry-run succeeded:\n%s", r.Combined())
	}
	env := r.Envelope(t)
	if env["command"] != "vm.hotplug" || env["success"] != false {
		t.Fatalf("hotplug rejection envelope: %v", env)
	}
	errs := env["errors"].([]any)
	if len(errs) == 0 || errs[0].(map[string]any)["code"] != "DRY_RUN_UNSUPPORTED" {
		t.Fatalf("expected DRY_RUN_UNSUPPORTED: %v", env)
	}
	assertDryRunLeftFiles(t, conf, vm, filepath.Join(vm, "disk.qcow2"))
	assertNoDryRunArtifacts(t, vm)
}

func TestSnapshotDryRunLeavesFilesystemUntouched(t *testing.T) {
	root, conf, vm := dryRunVMLayout(t)
	r := Run(t, "quickemu", dryRunIsolatedOpts(t, root),
		"--vm", conf, "--snapshot", "create", "snap1", "--dry-run", "--format", "json")
	if r.Failed() {
		t.Fatalf("snapshot create dry-run rc=%d\n%s", r.Code, r.Combined())
	}
	env := r.Envelope(t)
	if env["success"] != true {
		t.Fatalf("snapshot create dry-run envelope: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["dry"] != true {
		t.Fatalf("snapshot create dry-run data: %v", data)
	}
	assertDryRunLeftFiles(t, conf, vm, filepath.Join(vm, "disk.qcow2"))
	assertNoDryRunArtifacts(t, vm)
}

func TestLaunchDryRunLeavesNoPersistentState(t *testing.T) {
	root := t.TempDir()
	conf := filepath.Join(root, "vm.conf")
	body := "guest_os=\"linux\"\n" +
		"disk_img=\"vm/disk.qcow2\"\n" +
		"iso=\"vm/stub.iso\"\n" +
		"ram=\"256M\"\n" +
		"display=\"none\"\n" +
		"boot=\"efi\"\n" +
		"secureboot=\"true\"\n" +
		"vsock=\"auto\"\n"
	if err := os.WriteFile(conf, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// EFI must stay fatal when firmware is absent, even in plan mode; provide
	// a minimal SecureBoot pair so this test exercises the seeding decision
	// rather than the missing-firmware rejection.
	fw := t.TempDir()
	for _, name := range []string{"OVMF_CODE_4M.secboot.fd", "OVMF_VARS_4M.ms.fd"} {
		if err := os.WriteFile(filepath.Join(fw, name), []byte{1}, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg := filepath.Join(t.TempDir(), "ports")
	opts := append(dryRunIsolatedOpts(t, root),
		Env("QE_PORT_REGISTRY="+reg, "QE_FIRMWARE_DIR="+fw))
	// --ssh-port exercises the CLI override transport: overrides must reach
	// the launch plan without materializing the historical .<vm>.cli.conf.
	r := Run(t, "quickemu", opts,
		"--vm", conf, "--ssh-port", "22999", "--dry-run", "--format", "json")
	if r.Failed() {
		t.Fatalf("launch dry-run rc=%d\n%s", r.Code, r.Combined())
	}
	env := r.Envelope(t)
	if env["command"] != "vm.plan" || env["success"] != true {
		t.Fatalf("launch dry-run envelope: %v", env)
	}
	plan, _ := env["data"].(map[string]any)["command"].(string)
	if strings.Contains(plan, "\n") || !strings.HasPrefix(plan, "qemu-system-") {
		t.Fatalf("vm.plan command must be only the QEMU invocation: %q", plan)
	}
	if !strings.Contains(plan, "22999") {
		t.Fatalf("CLI ssh-port override did not reach the launch plan: %q", plan)
	}
	for _, p := range []string{
		filepath.Join(root, "vm"),
		filepath.Join(root, ".vm.cli.conf"),
		reg,
		filepath.Join(filepath.Dir(reg), "vsock-cids"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("launch dry-run left persistent state %s", p)
		}
	}
}

func TestPlanFailureEnvelopeCarriesTheReason(t *testing.T) {
	// A disk-only VM with no boot media fails the plan. The envelope
	// error must be the launcher's ERROR! line from stderr — never
	// the stdout progress echo, which is noise a contract caller
	// cannot act on ("Looks unused, booting from " with no label).
	root, conf, _ := dryRunVMLayout(t)
	opts := dryRunIsolatedOpts(t, root)
	r := Run(t, "quickemu", opts, "--vm", conf, "--dry-run", "--format", "json")
	if r.OK() {
		t.Fatalf("a media-less VM must not plan\n%s", r.Combined())
	}
	env := r.JSON(t)
	errs, _ := env["errors"].([]any)
	if len(errs) == 0 {
		t.Fatalf("no errors in envelope: %v", env)
	}
	e0, _ := errs[0].(map[string]any)
	msg, _ := e0["message"].(string)
	if !strings.Contains(msg, "ERROR!") || !strings.Contains(msg, "boot from") {
		t.Fatalf("plan_failed message lost the reason: %q", msg)
	}
	if strings.Contains(msg, "Looks unused") {
		t.Fatalf("stdout progress echo leaked into the error message: %q", msg)
	}
}
