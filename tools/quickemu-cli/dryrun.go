// dryrun.go: fail-closed action policy for the transversal --dry-run
// flag. start already has a launch-plan representation; the destructive
// filesystem operations below have explicit no-write plans in quickemu-vm.
package main

import "fmt"

var dryRunSupportedActions = map[string]bool{
	"delete_vm":           true,
	"delete_disk":         true,
	"disk_resize":         true,
	"export_vm":           true,
	"clone_vm":            true,
	"snapshot_policy":     true,
	"migrate_conf":        true,
	"rename_vm":           true,
	"move_vm":             true,
	"linked_clone_vm":     true,
	"disk_compact":        true,
	"disk_convert":        true,
	"profile_restore":     true,
	"port_forward_add":    true,
	"create_disk":         true,
	"attach_disk":         true,
	"detach_disk":         true,
	"port_forward_remove": true,
	"disk_resize_commit":  true,
	"luks_rekey":          true,
	"backup_vm":           true,
	"backup_restore":      true,
	"backup_prune":        true,
	"import_vm":           true,
	"ova_import_vm":       true,
	"ova_export_vm":       true,
	"autostart_vm":        true,
	"shortcut_create":     true,
	"delete_shortcut":     true,
	"trash_empty":         true,
	"trash_restore":       true,
	"wol":                 true,
	"snapshot_create":     true,
	"snapshot_apply":      true,
	"snapshot_delete":     true,
}

// Read-only actions may run under --dry-run: their result is already a
// validation/query and they do not need a synthetic plan. Mutating
// actions absent from both tables are rejected before dispatch.
var dryRunReadOnlyActions = map[string]bool{
	"status_vm": true, "list_vms": true, "migrate_status": true,
	"delete_plan": true, "trash_list": true, "vfio_scan": true,
	"backup_list": true, "backup_verify": true,
	"snapshot_list": true, "snapshot_tree": true, "snapshot_verify": true,
	"backup_incr_list": true,
	"host_info":        true, "capabilities": true, "inventory_show": true,
	"vm_stats": true, "inspect_conf": true, "events_read": true,
	"plugin_list":      true,
	"operation_status": true, "operation_list": true, "operation_watch": true,
	// Pure guest/connection queries. guest-ip's memoization cache is
	// suppressed in dry-run inside actGuestIP; the other guest operations
	// mutate guest or host state and stay fail-closed.
	"guest_ping": true, "guest_info": true, "guest_ip": true,
	"vm_ssh_config": true,
}

func dryRunActionAllowed(act string) bool {
	if act == "start" || dryRunSupportedActions[act] || dryRunReadOnlyActions[act] {
		return true
	}
	switch act {
	case "snapshot_cmd":
		switch cli.snapshotAct {
		case "info", "list", "tree", "verify":
			return true
		case "create", "apply", "delete", "rename", "fork", "export",
			"desc", "consolidate":
			// Mutating verbs with explicit no-write plans in
			// quickemu-vm (disk) or snapmem.go (vmstate paths).
			return true
		}
	case "disk_check":
		// qemu-img check is read-only until --disk-repair asks for `-r all`.
		return cli.extra["disk-check"] != "--repair"
	case "guest_fsfreeze":
		// fsfreeze status only queries the agent; freeze/thaw change the
		// guest filesystem state and stay fail-closed.
		return cli.guest.freeze.sub == "status"
	case "doctor_vm":
		// Plain doctor is a read-only report; --fix performs repairs.
		return !cli.doctorFix
	}
	return false
}

// actionEnvelopeCommands maps internal action ids to the documented
// envelope command names in docs/guides/command-map.md. The generic
// actionReqCmd fallback is only a syntactic approximation (notably for
// guest/ssh families and dotted snapshot/backup operation names), while
// DRY_RUN_UNSUPPORTED is a new contract surface and must use the real
// command spellings from the start.
var actionEnvelopeCommands = map[string]string{
	"status_vm": "vm.status", "list_vms": "vm.list",
	"pause_vm": "vm.paused", "resume_vm": "vm.resumed",
	"vm_suspend": "vm.suspend", "migrate_vm": "vm.migrate",
	"migrate_status": "vm.migrate_status", "shutdown_vm": "vm.shutdown",
	"powerdown_vm": "vm.powerdown", "reset_vm": "vm.reset",
	"kill_vm": "vm.stopped", "stop_vm": "vm.stopped",
	"monitor_cmd": "vm.monitor-cmd", "reconnect_disks": "vm.reconnect-disks",
	"send_keys": "vm.send-keys", "type_text": "vm.type",
	"screenshot_vm": "vm.screenshot", "delete_vm": "vm.delete",
	"clone_vm": "vm.clone", "linked_clone_vm": "vm.linked-clone",
	"rename_vm": "vm.rename", "move_vm": "vm.move",
	"vfio_scan": "vm.vfio.scan", "autostart_vm": "vm.autostart",
	"shortcut_create": "vm.shortcut", "delete_shortcut": "vm.shortcut-delete",
	"delete_plan": "vm.delete-plan", "backup_vm": "vm.backup",
	"backup_list": "vm.backup.list", "trash_list": "vm.trash.list",
	"export_vm": "vm.export", "ova_export_vm": "vm.ova-export",
	"import_vm": "vm.import", "ova_import_vm": "vm.ova-import",
	"backup_verify": "vm.backup-verify", "backup_restore": "vm.backup-restore",
	"backup_prune": "vm.backup-prune", "trash_empty": "vm.trash.empty",
	"trash_restore": "vm.trash.restore", "snapshot_create": "vm.snapshot.create",
	"snapshot_apply": "vm.snapshot.apply", "snapshot_delete": "vm.snapshot.delete",
	"snapshot_list": "vm.snapshot.list", "disk_compact": "vm.disk-compact",
	"disk_resize": "vm.disk-resize", "disk_resize_commit": "vm.disk-resize-commit",
	"disk_check": "vm.disk-check", "luks_rekey": "vm.luks-rekey",
	"wol": "vm.wol", "delete_disk": "vm.delete-disk",
	"snapshot_tree": "vm.snapshot.tree", "snapshot_verify": "vm.snapshot.verify",
	"snapshot_policy": "vm.snapshot.policy", "backup_incr": "vm.backup",
	"backup_incr_list": "vm.backup.list", "host_info": "host-info",
	"capabilities": "capabilities", "inventory_show": "vm.inventory",
	"vm_stats": "vm.stats", "inspect_conf": "vm.config",
	"migrate_conf": "vm.migrate-conf", "events_read": "vm.events",
	"plugin_list": "vm.plugins", "doctor_vm": "vm.doctor",
	"vm_hotplug_usb": "vm.hotplug", "vm_hotplug_disk": "vm.hotplug",
	"vm_hotunplug": "vm.hotunplug", "operation_status": "ops.op-status",
	"operation_list": "ops.op-list", "operation_cancel": "ops.op-cancel",
	"operation_watch": "ops.op-watch", "spice_console": "vm.spice-console",
	"vnc_viewer": "vm.vnc", "publicdir_open": "vm.publicdir",
	"serial_console": "vm.serial-console", "monitor_console": "vm.monitor-console",
	"guest_ping": "guest.ping", "guest_info": "guest.info",
	"guest_exec": "guest.exec", "guest_push": "guest.push",
	"guest_pull": "guest.pull", "guest_shutdown": "guest.shutdown",
	"guest_reboot": "guest.reboot", "guest_halt": "guest.halt",
	"guest_fsfreeze": "guest.fsfreeze", "guest_ip": "vm.ip",
	"vm_ssh": "vm.ssh", "vm_scp": "vm.scp", "vm_sftp": "vm.sftp",
	"vm_ssh_config": "vm.ssh_config", "vm_ssh_forget": "vm.ssh-forget",
}

func envelopeCommandForAction(act string) string {
	if act == "resume_vm" && suspendedState() {
		return "vm.resume"
	}
	if act == "snapshot_cmd" {
		switch cli.snapshotAct {
		case "create", "apply", "delete", "info", "list", "tree", "verify",
			"policy", "consolidate", "export", "rename", "desc", "fork":
			return "vm.snapshot." + cli.snapshotAct
		}
	}
	if cmd, ok := actionEnvelopeCommands[act]; ok {
		return cmd
	}
	return actionReqCmd(act)
}

func rejectDryRunAction(act string) int {
	msg := act + " does not support --dry-run; no changes were executed"
	if jsonRequested() {
		emitFail(envelopeCommandForAction(act), "DRY_RUN_UNSUPPORTED", msg)
	} else {
		fmt.Println("ERROR! " + msg)
	}
	return 1
}
