// dryrun_test.go: QE-021 CLI propagation and fail-closed action policy.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func withDryRunMode(t *testing.T) {
	t.Helper()
	old := cli.dryRunFlag
	cli.dryRunFlag = true
	t.Cleanup(func() { cli.dryRunFlag = old })
}

func TestDryRunActionPolicyMatrix(t *testing.T) {
	for _, act := range []string{
		"start", "delete_vm", "delete_disk", "disk_resize", "export_vm",
		"clone_vm", "snapshot_policy", "migrate_conf", "status_vm",
		"delete_plan", "snapshot_list", "capabilities", "backup_incr_list", "guest_ping",
		"guest_info", "guest_ip", "vm_ssh_config",
		// Mutations with explicit no-write plans — the supported set
		// covers the whole vm-op surface except live-guest operations.
		"rename_vm", "move_vm", "backup_vm", "import_vm", "linked_clone_vm",
		"snapshot_create", "snapshot_apply", "snapshot_delete", "disk_compact",
		"disk_resize_commit", "luks_rekey", "wol", "trash_empty",
	} {
		if !dryRunActionAllowed(act) {
			t.Fatalf("%s must be allowed", act)
		}
	}
	for _, act := range []string{
		"operation_cancel", "vm_hotplug_usb", "spice_console",
	} {
		if dryRunActionAllowed(act) {
			t.Fatalf("%s must fail closed", act)
		}
	}

	oldExtra := cli.extra
	cli.extra = map[string]string{}
	t.Cleanup(func() { cli.extra = oldExtra })
	if !dryRunActionAllowed("disk_check") {
		t.Fatal("plain disk-check is read-only and must be allowed")
	}
	cli.extra["disk-check"] = "--repair"
	if dryRunActionAllowed("disk_check") {
		t.Fatal("disk repair is mutating and must fail closed")
	}

	oldSnap := cli.snapshotAct
	t.Cleanup(func() { cli.snapshotAct = oldSnap })
	cli.snapshotAct = "verify"
	if !dryRunActionAllowed("snapshot_cmd") {
		t.Fatal("snapshot verify is read-only and must be allowed")
	}
	for _, verb := range []string{"create", "apply", "delete", "rename", "fork",
		"export", "desc", "consolidate"} {
		cli.snapshotAct = verb
		if !dryRunActionAllowed("snapshot_cmd") {
			t.Fatalf("snapshot %s has a no-write plan and must be allowed", verb)
		}
	}

	oldFix := cli.doctorFix
	cli.doctorFix = false
	t.Cleanup(func() { cli.doctorFix = oldFix })
	if !dryRunActionAllowed("doctor_vm") {
		t.Fatal("plain doctor is read-only and must be allowed")
	}
	cli.doctorFix = true
	if dryRunActionAllowed("doctor_vm") {
		t.Fatal("doctor --fix is mutating and must fail closed")
	}

	oldFreeze := cli.guest.freeze
	t.Cleanup(func() { cli.guest.freeze = oldFreeze })
	cli.guest.freeze.sub = "status"
	if !dryRunActionAllowed("guest_fsfreeze") {
		t.Fatal("guest fsfreeze status is read-only and must be allowed")
	}
	cli.guest.freeze.sub = "freeze"
	if dryRunActionAllowed("guest_fsfreeze") {
		t.Fatal("guest fsfreeze freeze is mutating and must fail closed")
	}
}

func TestSubcommandParsersAcceptDryRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		act  string
	}{
		{"guest-ping", []string{"guest", "ping", "--vm", "x.conf", "--dry-run"}, "guest_ping"},
		{"guest-ip", []string{"ip", "--vm", "x.conf", "--dry-run"}, "guest_ip"},
		{"ssh-config", []string{"ssh-config", "--vm", "x.conf", "--dry-run"}, "vm_ssh_config"},
		{"guest-exec", []string{"guest", "exec", "--vm", "x.conf", "--dry-run", "--", "uname"}, "guest_exec"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetCLI(t)
			parseArgs(tc.args)
			if !cli.dryRunFlag {
				t.Fatalf("%s did not parse --dry-run", tc.name)
			}
			if len(cli.actions) != 1 || cli.actions[0] != tc.act {
				t.Fatalf("%s actions: %v", tc.name, cli.actions)
			}
		})
	}

	resetCLI(t)
	parseArgs([]string{"guest", "exec", "--vm", "x.conf", "--", "uname", "--dry-run"})
	if cli.dryRunFlag {
		t.Fatal("--dry-run after the guest command separator is guest argv, not a CLI flag")
	}
}

func TestOptionalActionValuesDoNotSwallowDryRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
		got  func() string
	}{
		{"export", []string{"--vm", "x.conf", "--export", "--dry-run"}, "", func() string { return cli.extra["export"] }},
		{"snapshot-policy", []string{"--vm", "x.conf", "--snapshot-policy", "--dry-run"}, "run", func() string { return cli.policyVerb }},
		{"backup-prune", []string{"--vm", "x.conf", "--backup-prune", "--dry-run"}, "5", func() string { return cli.extra["backup-prune"] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetCLI(t)
			parseArgs(tc.args)
			if !cli.dryRunFlag {
				t.Fatalf("%s swallowed --dry-run", tc.name)
			}
			if got := tc.got(); got != tc.want {
				t.Fatalf("%s value: got %q want %q", tc.name, got, tc.want)
			}
		})
	}
}

func TestConfigSetDryRunFailsBeforeDispatch(t *testing.T) {
	for _, flag := range []string{"--dry-run", "--echo"} {
		resetCLI(t)
		rc := actConfig([]string{"set", "--vm", "x.conf", "guest_os", "linux", flag})
		if rc == 0 {
			t.Fatalf("config set %s succeeded", flag)
		}
	}
}

func TestDryRunEnvelopeCommandsUseContractNames(t *testing.T) {
	for _, tc := range []struct {
		act  string
		want string
	}{
		{"rename_vm", "vm.rename"},
		{"backup_vm", "vm.backup"},
		{"backup_prune", "vm.backup-prune"},
		{"snapshot_create", "vm.snapshot.create"},
		{"operation_cancel", "ops.op-cancel"},
		{"guest_exec", "guest.exec"},
		{"guest_shutdown", "guest.shutdown"},
		{"vm_ssh", "vm.ssh"},
		{"vm_ssh_config", "vm.ssh_config"},
		{"vm_ssh_forget", "vm.ssh-forget"},
	} {
		if got := envelopeCommandForAction(tc.act); got != tc.want {
			t.Fatalf("%s command: got %q want %q", tc.act, got, tc.want)
		}
	}

	oldSnap := cli.snapshotAct
	t.Cleanup(func() { cli.snapshotAct = oldSnap })
	cli.snapshotAct = "delete"
	if got := envelopeCommandForAction("snapshot_cmd"); got != "vm.snapshot.delete" {
		t.Fatalf("snapshot_cmd command: %q", got)
	}
}

func TestPluginDryRunRejectedEvenWhenFlagFollowsPlugin(t *testing.T) {
	stubTools(t)
	dir := t.TempDir()
	conf := filepath.Join(dir, "plugvm.conf")
	if err := os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"before", []string{"--vm", conf, "--format", "json", "--dry-run", "--plugin", "p1"}},
		{"after", []string{"--vm", conf, "--format", "json", "--plugin", "p1", "--dry-run"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, rc := runMain(t, tc.args...)
			if rc == 0 {
				t.Fatalf("plugin dry-run succeeded: rc=0 out=%s", out)
			}
			var env map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
				t.Fatalf("rejection is not one JSON envelope: %v out=%s", err, out)
			}
			errs := env["errors"].([]any)
			if env["command"] != "vm.plugin" || len(errs) == 0 ||
				errs[0].(map[string]any)["code"] != "DRY_RUN_UNSUPPORTED" {
				t.Fatalf("plugin rejection envelope: %v", env)
			}
		})
	}
}

func TestRunActionsDryRunRejectsUnsupportedBeforeDispatch(t *testing.T) {
	stubTools(t)
	withConf(t, `guest_os="linux"`)
	withJSON(t)
	withDryRunMode(t)
	// Device hotplug is the permanent fail-closed fixture: the mutation
	// IS the live monitor command, so it can never grow a no-write plan.
	oldActions := cli.actions
	cli.actions = []string{"vm_hotplug_usb"}
	t.Cleanup(func() { cli.actions = oldActions })

	var rc int
	env := envOut(t, func() { rc = runActions() })
	if rc == 0 || env["success"] != false || env["command"] != "vm.hotplug" {
		t.Fatalf("rc=%d env=%v", rc, env)
	}
	errs := env["errors"].([]any)
	if len(errs) == 0 || errs[0].(map[string]any)["code"] != "DRY_RUN_UNSUPPORTED" {
		t.Fatalf("expected DRY_RUN_UNSUPPORTED: %v", env)
	}
	// The single-envelope decode above also proves the stubbed backend was
	// never invoked: its STUB text would have made stdout malformed JSON.
}

func TestRunActionsDryRunCompositeKeepsTypedRejection(t *testing.T) {
	stubTools(t)
	withConf(t, `guest_os="linux"`)
	withJSON(t)
	withDryRunMode(t)
	oldActions := cli.actions
	cli.actions = []string{"delete_vm", "vm_hotplug_usb"}
	t.Cleanup(func() { cli.actions = oldActions })

	var rc int
	env := envOut(t, func() { rc = runActions() })
	if rc == 0 || env["success"] != false || env["command"] != "vm.hotplug" {
		t.Fatalf("rc=%d env=%v", rc, env)
	}
	errs := env["errors"].([]any)
	if len(errs) == 0 || errs[0].(map[string]any)["code"] != "DRY_RUN_UNSUPPORTED" {
		t.Fatalf("composite must preserve DRY_RUN_UNSUPPORTED: %v", env)
	}
}

func TestVMOpPropagatesDryRunAndSkipsLocks(t *testing.T) {
	stubTools(t)
	vd := withConf(t, `guest_os="linux"`)
	withDryRunMode(t)

	var rc int
	out := captureOut(t, func() { rc = vmOp("delete", vmdir())() })
	if rc != 0 {
		t.Fatalf("vmOp rc=%d out=%q", rc, out)
	}
	if !strings.Contains(out, "--dry-run") {
		t.Fatalf("quickemu-vm invocation missing --dry-run: %q", out)
	}
	for _, lock := range []string{".lock", ".lock.shared"} {
		if _, err := os.Stat(filepath.Join(vd, vmname()+lock)); !os.IsNotExist(err) {
			t.Fatalf("dry-run created %s: %v", lock, err)
		}
	}
}

func TestMigrateConfDryRunExistingEmitsJSONEnvelope(t *testing.T) {
	stubTools(t)
	withConf(t, `guest_os="linux"`)
	withJSON(t)
	withDryRunMode(t)
	existing := strings.TrimSuffix(cli.vmConf, ".conf") + ".toml"
	if err := os.WriteFile(existing, []byte("guest_os = \"linux\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var rc int
	env := envOut(t, func() { rc = actMigrateConf() })
	if rc != 0 || env["success"] != true || env["command"] != "vm.migrate-conf" {
		t.Fatalf("rc=%d env=%v", rc, env)
	}
	data := env["data"].(map[string]any)
	if data["dryRun"] != true || data["dry"] != true || data["existing"] != existing || data["toml"] == "" {
		t.Fatalf("migrate-conf dry data: %v", data)
	}
}

func TestMachineOpWrapDoesNotWriteStateInDryRun(t *testing.T) {
	vd := withConf(t, `guest_os="linux"`)
	withDryRunMode(t)
	if rc := machineOpWrap(stExporting, "export", func() int { return 0 }); rc != 0 {
		t.Fatalf("machineOpWrap rc=%d", rc)
	}
	if _, err := os.Stat(filepath.Join(vd, vmname()+".state.json")); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote machine state: %v", err)
	}
}

func TestMachineTransitionDoesNotWriteStateInDryRun(t *testing.T) {
	vd := withConf(t, `guest_os="linux"`)
	withDryRunMode(t)
	// Direct transitions (the snapshot-create dispatch uses these, not
	// machineOpWrap) must be no-ops that report success: callers keep
	// validating the happy path, nothing is persisted.
	if !machineTransition(stSaving, "snapshot-create", "test") {
		t.Fatal("dry transition must report success so callers keep planning")
	}
	if _, err := os.Stat(filepath.Join(vd, vmname()+".state.json")); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote machine state: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vd, vmname()+".events.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote a transition event: %v", err)
	}
}

func TestQeEventDoesNotWriteInDryRun(t *testing.T) {
	vd := withConf(t, `guest_os="linux"`)
	withDryRunMode(t)
	qeEvent("vm.snapshot.create", `{"tag":"s1"}`)
	if _, err := os.Stat(filepath.Join(vd, vmname()+".events.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote an event: %v", err)
	}
}

func TestSnapshotMemApplyDryRunStoppedVMDoesNotBoot(t *testing.T) {
	stubTools(t)
	vd := withConf(t, `guest_os="linux"`)
	withJSON(t)
	withDryRunMode(t)
	oldTag := cli.snapshotTag
	cli.snapshotTag = "snap1"
	t.Cleanup(func() { cli.snapshotTag = oldTag })

	var rc int
	env := envOut(t, func() { rc = actSnapshotMemApply() })
	if rc != 0 {
		t.Fatalf("apply dry rc=%d env=%v", rc, env)
	}
	if env["success"] != true || env["command"] != "vm.snapshot.apply" {
		t.Fatalf("apply dry envelope: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["dry"] != true || data["mode"] != "boot" || data["tag"] == "" {
		t.Fatalf("apply dry data: %v", data)
	}
	// No state transition, no lock, no launch: the boot path is the
	// mutation being planned.
	if _, err := os.Stat(filepath.Join(vd, vmname()+".state.json")); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote machine state: %v", err)
	}
	for _, lock := range []string{".lock", ".lock.shared"} {
		if _, err := os.Stat(filepath.Join(vd, vmname()+lock)); !os.IsNotExist(err) {
			t.Fatalf("dry-run created %s: %v", lock, err)
		}
	}
}

func TestSnapshotMemCreateDryRunStoppedVMFailsValidation(t *testing.T) {
	stubTools(t)
	withConf(t, `guest_os="linux"`)
	withDryRunMode(t)
	oldTag := cli.snapshotTag
	cli.snapshotTag = "snap1"
	t.Cleanup(func() { cli.snapshotTag = oldTag })

	// savevm needs a running guest — the dry plan must reproduce that
	// validation failure rather than invent a plan for an impossible op.
	var rc int
	captureOut(t, func() { rc = actSnapshotMemCreate() })
	if rc == 0 {
		t.Fatal("memory snapshot dry-run on a stopped VM must fail validation")
	}
}

func TestSnapshotMemDeleteDryRunStoppedVMDelegatesWithDryRun(t *testing.T) {
	stubTools(t)
	vd := withConf(t, `guest_os="linux"`)
	withDryRunMode(t)
	oldTag := cli.snapshotTag
	cli.snapshotTag = "snap1"
	t.Cleanup(func() { cli.snapshotTag = oldTag })

	var rc int
	out := captureOut(t, func() { rc = actSnapshotMemDelete() })
	// The stopped path delegates to quickemu-vm snapshot-delete; the
	// stub records the invocation — it must carry --dry-run and take
	// no lock itself.
	if !strings.Contains(out, "--dry-run") {
		t.Fatalf("delegated snapshot-delete missing --dry-run: rc=%d out=%q", rc, out)
	}
	for _, lock := range []string{".lock", ".lock.shared"} {
		if _, err := os.Stat(filepath.Join(vd, vmname()+lock)); !os.IsNotExist(err) {
			t.Fatalf("dry-run created %s: %v", lock, err)
		}
	}
}
