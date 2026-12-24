// dispatch.go: action-name -> runnable resolution, split into
// per-family tables. dispatch is a thin router; every action name
// lives in exactly one family, so probe order is irrelevant.
package main

import (
	"encoding/json"
	"strings"
)

// dispatch resolves an action name to its runnable; nil when the
// action is unknown (e.g. "start" — handled by the runActions loop).
func dispatch(act string) func() int {
	for _, sub := range []func(string) func() int{
		dispatchLifecycle,
		dispatchMonitor,
		dispatchGuest,
		dispatchSSH,
		dispatchAdmin,
		dispatchBackup,
		dispatchSnapshotDisk,
		dispatchInfo,
		dispatchOps,
		dispatchViewers,
	} {
		if fn := sub(act); fn != nil {
			return fn
		}
	}
	return nil
}

// dispatchLifecycle: power-state and status cli.actions.
func dispatchLifecycle(act string) func() int {
	switch act {
	case "status_vm":
		return actStatus
	case "list_vms":
		return actListVMs
	case "pause_vm":
		return actPause
	case "resume_vm":
		return actResume
	case "vm_suspend":
		return actSuspend
	case "migrate_vm":
		return actMigrate
	case "migrate_status":
		return actMigrateStatus
	case "shutdown_vm":
		return actShutdown
	case "powerdown_vm":
		return actPowerdown
	case "reset_vm":
		return actReset
	case "kill_vm":
		return func() int { return actStop(true) }
	case "stop_vm":
		return func() int { return actStop(false) }
	}
	return nil
}

// dispatchMonitor: guest-interaction cli.actions (QMP/HMP driven).
func dispatchMonitor(act string) func() int {
	switch act {
	case "monitor_cmd":
		return actMonitorCmd
	case "reconnect_disks":
		return actReconnectDisks
	case "send_keys":
		return actSendKeys
	case "type_text":
		return actType
	case "screenshot_vm":
		return actScreenshot
	}
	return nil
}

// dispatchAdmin: VM admin ops delegated to quickemu-vm (delete,
// clone, rename, move, autostart, shortcuts, vfio, plans) plus the
// host-side kvm ignore_msrs persist.
func dispatchAdmin(act string) func() int {
	switch act {
	case "delete_vm":
		return func() int {
			// QE-003: deleting is a machine state — a delete that
			// dies mid-way reconciles back instead of lying "stopped".
			if !cli.dryRunFlag {
				machineTransition(stDeleting, "delete", "quickemu-cli")
			}
			a := []string{"delete", vmdir()}
			if cli.trashFlag {
				a = append(a, "--trash")
			}
			if cli.extra["plan-id"] != "" {
				a = append(a, "--plan-id="+cli.extra["plan-id"])
			}
			r := vmOp(a[0], a[1:]...)()
			if !cli.dryRunFlag {
				if r != 0 {
					machineTransition(stError, "delete-failed", "quickemu-cli")
				} else {
					machineTransitionF(stStopped, "deleted", "quickemu-cli", true)
				}
			}
			return r
		}
	case "clone_vm":
		return func() int {
			a := []string{"clone", vmdir(), cli.extra["clone"]}
			if cli.extra["full"] != "" {
				a = append(a, "--full")
			}
			if cli.extra["into"] != "" {
				a = append(a, "--into", cli.extra["into"])
			}
			return vmOp(a[0], a[1:]...)()
		}
	case "linked_clone_vm":
		return vmOp("linked-clone", vmdir(), cli.extra["linked-clone"])
	case "rename_vm":
		return vmOp("rename", vmdir(), cli.extra["rename"])
	case "move_vm":
		return vmOp("move", vmdir(), cli.extra["move"])
	case "vfio_scan":
		return vmOp("vfio-scan", vmdir())
	case "usb_list":
		return vmOp("usb-list", vmdir())
	case "autostart_vm":
		return vmOp("autostart", vmdir())
	case "shortcut_create":
		return func() int {
			a := []string{"shortcut", vmdir()}
			return vmOp(a[0], append(a[1:], cli.shortcutOpts...)...)()
		}
	case "delete_shortcut":
		return vmOp("shortcut-delete", vmdir())
	case "delete_plan":
		return vmOp("delete-plan", vmdir(), "--format", cli.outFmt)
	case "ignore_msrs_always":
		return actIgnoreMSRsAlways
	}
	return nil
}

// dispatchBackup: export/import, backup and trash ops.
func dispatchBackup(act string) func() int {
	switch act {
	case "backup_vm":
		return vmOp("backup", vmdir())
	case "backup_list":
		return vmOp("backup-list", vmdir())
	case "trash_list":
		return vmOp("trash-list", vmdir())
	case "export_vm":
		return func() int { return machineOpWrap(stExporting, "export", vmOp("export", vmdir(), cli.extra["export"])) }
	case "ova_export_vm":
		return func() int {
			return machineOpWrap(stExporting, "export", vmOp("ova-export", vmdir(), cli.extra["ova-export"]))
		}
	case "import_vm":
		return func() int { return machineOpWrap(stImporting, "import", vmOp("import", vmdir(), cli.extra["import"])) }
	case "ova_import_vm":
		return func() int {
			a := []string{"ova-import", vmdir(), cli.extra["ova-import"]}
			if cli.extra["into"] != "" {
				a = append(a, cli.extra["into"])
			}
			return machineOpWrap(stImporting, "import", vmOp(a[0], a[1:]...))
		}
	case "backup_verify":
		return func() int { return vmOp("backup-verify", vmdir(), cli.extra["backup-verify"])() }
	case "backup_restore":
		return func() int { return vmOp("backup-restore", vmdir(), cli.extra["backup-restore"], ".")() }
	case "backup_prune":
		return func() int { return vmOp("backup-prune", vmdir(), cli.extra["backup-prune"])() }
	case "trash_empty":
		return vmOp("trash-empty", vmdir())
	case "trash_restore":
		return func() int { return vmOp("trash-restore", vmdir(), cli.extra["trash-restore"])() }
	}
	return nil
}

// dispatchSnapshotDisk: snapshot and disk ops.
func dispatchSnapshotDisk(act string) func() int {
	switch act {
	case "snapshot_create":
		return func() int {
			// QE-003: snapshotting a live guest passes through
			// "saving" — the arc only exists from running/paused, so
			// a stopped-VM snapshot skips the state silently; on
			// success the machine returns to where it was.
			prev := ""
			if r := machineState(); r != nil {
				prev = r.State
			}
			saved := machineTransition(stSaving, "snapshot-create", "quickemu-cli")
			var r int
			switch {
			case cli.memFlag:
				// actSnapshotMem* read cli.snapshotTag — the flag
				// form parks it under extra; same for apply/delete.
				cli.snapshotTag = cli.extra["snapshot-create"]
				r = actSnapshotMemCreate()
			default:
				args := []string{"snapshot-create", vmdir(), cli.extra["snapshot-create"]}
				if cli.externalFlag {
					args = append(args, "--external")
					if cli.snapshotDesc != "" {
						args = append(args, cli.snapshotDesc)
					}
				}
				r = vmOp(args[0], args[1:]...)()
			}
			if saved && prev != "" {
				machineTransitionF(prev, "snapshot-done", "quickemu-cli", true)
			}
			return r
		}
	case "snapshot_apply":
		return func() int {
			tag := cli.extra["snapshot-apply"]
			if snapshotIsMem(tag) {
				cli.snapshotTag = tag
				return actSnapshotMemApply()
			}
			return vmOp("snapshot-apply", vmdir(), tag)()
		}
	case "snapshot_delete":
		return func() int {
			tag := cli.extra["snapshot-delete"]
			if snapshotIsMem(tag) && vmRunning() {
				cli.snapshotTag = tag
				return actSnapshotMemDelete()
			}
			return vmOp("snapshot-delete", vmdir(), tag)()
		}
	case "snapshot_list":
		return vmOp("snapshot-list", vmdir())
	case "disk_compact":
		return vmOp("compact", vmdir())
	case "disk_convert":
		return vmOp("convert", vmdir(), cli.extra["disk-convert"])
	case "disk_resize":
		return vmOp("resize", vmdir(), cli.extra["disk-resize"])
	case "disk_resize_commit":
		return vmOp("resize-commit", vmdir())
	case "disk_check":
		return vmOp("disk-check", vmdir(), cli.extra["disk-check"])
	case "luks_rekey":
		return vmOp("rekey", vmdir())
	case "wol":
		return vmOp("wol", vmdir())
	case "delete_disk":
		return vmOp("delete-disk", vmdir(), pidPath())
	case "snapshot_tree":
		return vmOp("snapshot-tree", vmdir())
	case "snapshot_verify":
		return vmOp("snapshot-verify", vmdir())
	case "snapshot_cmd":
		return actSnapshotCmd
	case "snapshot_policy":
		return actSnapshotPolicy
	case "backup_incr":
		return actBackupIncr
	case "backup_incr_list":
		return actBackupIncrList
	}
	return nil
}

// dispatchInfo: host/report cli.actions plus the doctor check.
func dispatchInfo(act string) func() int {
	switch act {
	case "host_info":
		return actHostInfo
	case "profile_list":
		return actProfileList
	case "profile_save":
		return actProfileSave
	case "disk_audit":
		return actDiskAudit
	case "profile_diff":
		return actProfileDiff
	case "profile_restore":
		return actProfileRestore
	case "port_forward_list":
		return actPortForwardList
	case "check_ports":
		return actCheckPorts
	case "create_disk":
		return actCreateDisk
	case "attach_disk":
		return actAttachDisk
	case "detach_disk":
		return actDetachDisk
	case "port_forward_add":
		return actPortForwardAdd
	case "port_forward_remove":
		return actPortForwardRemove
	case "profile_export":
		return actProfileExport
	case "profile_import":
		return actProfileImport
	case "profile_delete":
		return actProfileDelete
	case "capabilities":
		return actCapabilities
	case "inventory_show":
		return actInventory
	case "vm_stats":
		return actStats
	case "inspect_conf":
		return actInspectConf
	case "check_host":
		return actCheckHost
	case "migrate_conf":
		return actMigrateConf
	case "events_read":
		return actEvents
	case "plugin_list":
		return actPlugins
	case "doctor_vm":
		return actDoctor
	}
	return nil
}

// dispatchOps: device hotplug and op-journal cli.actions.
func dispatchOps(act string) func() int {
	switch act {
	case "vm_hotplug_usb":
		return actHotplugUSB
	case "vm_hotplug_disk":
		return actHotplugDisk
	case "vm_hotunplug":
		return actHotunplug
	case "operation_status":
		return opsOp("status", "--id", cli.extra["op-status"])
	case "operation_list":
		return opsOp("list")
	case "operation_cancel":
		return opsOp("cancel", "--id", cli.extra["op-cancel"])
	case "operation_watch":
		return opsOp("watch")
	}
	return nil
}

// dispatchViewers: console/viewer launchers.
func dispatchViewers(act string) func() int {
	switch act {
	case "spice_console":
		return actSpiceConsole
	case "vnc_viewer":
		return actVNC
	case "publicdir_open":
		return actPublicDir
	case "serial_console":
		return func() int { return actTelnet("serial") }
	case "monitor_console":
		return func() int { return actTelnet("monitor") }
	}
	return nil
}

// actTrashVm: `--trash` with no other action — "move the VM to trash".
// Reuses the delete path but emits `vm.trash` (the GUI's command name)
// instead of `vm.delete`.
func actTrashVm() int {
	if !cli.dryRunFlag {
		machineTransition(stDeleting, "delete", "quickemu-cli")
	}
	a := []string{"delete", vmdir(), "--trash"}
	if cli.extra["plan-id"] != "" {
		a = append(a, "--plan-id="+cli.extra["plan-id"])
	}
	if cli.outFmt != "json" {
		r := vmOp(a[0], a[1:]...)()
		if !cli.dryRunFlag {
			if r != 0 {
				machineTransition(stError, "delete-failed", "quickemu-cli")
			} else {
				machineTransitionF(stStopped, "deleted", "quickemu-cli", true)
			}
		}
		return r
	}
	out, r := captureStdout(vmOp(a[0], a[1:]...))
	if r != 0 {
		if !cli.dryRunFlag {
			machineTransition(stError, "delete-failed", "quickemu-cli")
		}
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = "delete failed"
		}
		emitFail("vm.trash", "delete_failed", msg)
		return r
	}
	if !cli.dryRunFlag {
		machineTransitionF(stStopped, "deleted", "quickemu-cli", true)
	}
	data := map[string]any{"vm": vmname()}
	if !cli.dryRunFlag {
		data["trashed"] = true
	}
	var env map[string]any
	if json.Unmarshal([]byte(out), &env) == nil {
		if d, ok := env["data"].(map[string]any); ok {
			for k, v := range d {
				data[k] = v
			}
		}
	}
	emitOK("vm.trash", data)
	return 0
}
