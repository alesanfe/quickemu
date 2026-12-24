// args_parse.go: the argv flag scan (options.sh parity), split into
// per-family helpers. parseArgs is a thin router; every flag lives in
// exactly one helper, so dispatch order is irrelevant.
package main

import (
	"fmt"
	"os"
	"strings"
)

// argParser: cursor state for one parseArgs pass. val() shifts the
// NEXT token as the current flag's value (Bash option-argument
// consumption — normalizeArgs already split --flag=value into two
// tokens, so values are always a separate argv element).
type argParser struct {
	args []string
	i    int
}

// val consumes and returns the next token ("" at end of argv).
func (p *argParser) val() string {
	if p.i+1 < len(p.args) {
		p.i++
		return p.args[p.i]
	}
	return ""
}

// peek returns the next token without consuming it ("" at end).
func (p *argParser) peek() string {
	if p.i+1 < len(p.args) {
		return p.args[p.i+1]
	}
	return ""
}

// optVal consumes an optional positional value only when the next token
// is not another flag. This keeps trailing global modifiers such as
// --dry-run from being swallowed as a filename/verb by optional-argument
// actions — a parsing bug with destructive consequences.
func (p *argParser) optVal() string {
	if p.i+1 < len(p.args) && !strings.HasPrefix(p.args[p.i+1], "-") {
		return p.val()
	}
	return ""
}

// hasDryRunToken reports the transversal no-write modifiers. It is used
// only for immediate-exit actions whose tail cannot be parsed as normal
// global flags before dispatch.
func hasDryRunToken(args []string) bool {
	for _, a := range args {
		if a == "--dry-run" || a == "--echo" {
			return true
		}
	}
	return false
}

// scOpt accumulates the flag verbatim into the shortcut Exec line
// (SHORTCUT_OPTIONS parity).
func (p *argParser) scOpt() { cli.shortcutOpts = append(cli.shortcutOpts, p.args[p.i]) }

// scOptVal is scOpt plus the flag's consumed value.
func (p *argParser) scOptVal() {
	cli.shortcutOpts = append(cli.shortcutOpts, p.args[p.i], p.val())
}

// parseArgs: options.sh parity — one pass over argv filling the
// cli.actions list, cli.confOpts overrides, cli.extra action args and the flag
// globals. Unknown "-" tokens error to stdout with usage, exit 1.
func parseArgs(args []string) {
	// `quickemu guest <verb> ...` / `quickemu ip ...` — the QGA
	// subcommand parses in guest_parse.go before the flag scan.
	if guestIntercept(args) {
		return
	}
	// `quickemu ssh|scp|sftp|ssh-config|ssh-forget ...` — QE-030–033;
	// ssh_parse.go owns the verb table.
	if sshIntercept(args) {
		return
	}
	// `quickemu config <verb> ...` — QE-111/112: config-file
	// operations (migrate/set/get/validate) delegate to the
	// quickemu-toml sibling; see config_migrate.go.
	if args[0] == "config" {
		os.Exit(actConfig(args[1:]))
	}
	// Subcommand alias: `quickemu <action> ...` -> `quickemu --<action>`.
	if !strings.HasPrefix(args[0], "-") && subcommandAliases[args[0]] {
		args[0] = "--" + args[0]
	}
	args = normalizeArgs(args)
	cli.dryRunFlag = false
	p := &argParser{args: args}
	for ; p.i < len(p.args); p.i++ {
		a := p.args[p.i]
		switch {
		case parseMetaFlags(p, a):
		case parseInfoFlags(p, a):
		case parseBackupFlags(p, a):
		case parseSnapshotFlags(p, a):
		case parseVMOpFlags(p, a):
		case parseOpsFlags(p, a):
		case parseLifecycleFlags(p, a):
		case parseMonitorFlags(p, a):
		case parseConfFlags(p, a):
		default:
			if strings.HasPrefix(a, "-") {
				// options.sh parity: the message and usage go to
				// stdout (echo), exit 1 — structured callers rely on
				// an empty-stderr+nonzero-exit shape to classify the
				// failure as a missing envelope.
				fmt.Printf("ERROR! \"%s\" is not a supported parameter.\n", a)
				usage()
				os.Exit(1)
			}
		}
	}
}

// parseMetaFlags: process-wide flags — immediate exits (-h/--version),
// the --vm target, --format/--dry-run parse modifiers and global
// option state (--external/--full/--fix/--profile/--plan-id/--persist).
func parseMetaFlags(p *argParser, a string) bool {
	switch a {
	case "-h", "--help":
		usage()
		os.Exit(0)
	case "--version":
		// QE-011/012: deferred to the post-parse early action so
		// `--format json` applies in either argument order — an
		// immediate exit here would freeze the output shape at
		// parse position.
		cli.versionFlag = true
	case "--vm":
		cli.vmConf = p.val()
	case "--format":
		// Bash parity: --format must be human|json ("text" tolerated
		// as the Go spelling of human).
		f := p.val()
		if f != "json" && f != "human" && f != "text" {
			fmt.Fprintln(os.Stderr, "ERROR! '--format' must be 'human' or 'json'.")
			os.Exit(1)
		}
		if f == "human" {
			f = "text"
		}
		cli.outFmt = f
	case "--dry-run", "--echo":
		cli.dryRunFlag = true
	case "--external":
		cli.externalFlag = true
	case "--full":
		cli.extra["full"] = "1"
	case "--plugin":
		// --plugin executes immediately and passes its tail through to the
		// plugin, so a later --dry-run never reaches the normal global
		// parser. Treat the ambiguous token as a global safety modifier:
		// executing a plugin mutation because the user put the flag last
		// would violate fail-closed dry-run semantics.
		if cli.dryRunFlag || hasDryRunToken(p.args[p.i+1:]) {
			msg := "plugin does not support --dry-run; no changes were executed"
			if jsonRequested() {
				emitFail("vm.plugin", "DRY_RUN_UNSUPPORTED", msg)
			} else {
				fmt.Println("ERROR! " + msg)
			}
			os.Exit(1)
		}
		os.Exit(actPlugin(p.val(), p.args[p.i+1:]))
	case "--fix":
		cli.doctorFix = true
	case "--profile":
		cli.confOpts["profile"] = p.val()
	case "--plan-id":
		cli.extra["plan-id"] = p.val()
	case "--persist":
		cli.persistFlag = true
	default:
		return false
	}
	return true
}

// parseInfoFlags: read-only/host-scope action flags.
func parseInfoFlags(p *argParser, a string) bool {
	switch a {
	case "--status":
		cli.actions = append(cli.actions, "status_vm")
	case "--capabilities":
		cli.actions = append(cli.actions, "capabilities")
	case "--host-info":
		cli.actions = append(cli.actions, "host_info")
	case "--inventory":
		cli.actions = append(cli.actions, "inventory_show")
	case "--stats":
		cli.actions = append(cli.actions, "vm_stats")
	case "--events":
		cur := "0"
		if p.i+1 < len(p.args) && isNum(p.args[p.i+1]) {
			cur = p.val()
		}
		cli.extra["events"] = cur
		cli.actions = append(cli.actions, "events_read")
	case "--vfio-scan":
		cli.actions = append(cli.actions, "vfio_scan")
	case "--usb-list":
		cli.actions = append(cli.actions, "usb_list")
	case "--migrate-conf":
		cli.actions = append(cli.actions, "migrate_conf")
	case "--inspect-conf":
		cli.actions = append(cli.actions, "inspect_conf")
	case "--check-host":
		cli.actions = append(cli.actions, "check_host")
	case "--plugins":
		cli.actions = append(cli.actions, "plugin_list")
	case "--profile-list":
		cli.actions = append(cli.actions, "profile_list")
	case "--profile-save":
		cli.extra["profile-save"] = p.val()
		cli.actions = append(cli.actions, "profile_save")
	case "--profile-export":
		cli.actions = append(cli.actions, "profile_export")
		cli.extra["profile-export"] = p.val()
	case "--profile-import":
		cli.actions = append(cli.actions, "profile_import")
		cli.extra["profile-import"] = p.val()
	case "--disk-audit":
		cli.actions = append(cli.actions, "disk_audit")
	case "--port-forward-list":
		cli.actions = append(cli.actions, "port_forward_list")
	case "--check-ports":
		cli.actions = append(cli.actions, "check_ports")
	case "--create-disk":
		cli.extra["create-disk"] = p.val()
		cli.actions = append(cli.actions, "create_disk")
	case "--attach-disk":
		cli.extra["attach-disk"] = p.val()
		cli.actions = append(cli.actions, "attach_disk")
	case "--detach-disk":
		cli.extra["detach-disk"] = p.val()
		cli.actions = append(cli.actions, "detach_disk")
	case "--port-forward-add":
		cli.extra["port-forward-add"] = p.val()
		cli.actions = append(cli.actions, "port_forward_add")
	case "--port-forward-remove":
		cli.extra["port-forward-remove"] = p.val()
		cli.actions = append(cli.actions, "port_forward_remove")
	case "--profile-diff":
		cli.actions = append(cli.actions, "profile_diff")
	case "--profile-restore":
		cli.actions = append(cli.actions, "profile_restore")
	case "--profile-delete":
		cli.extra["profile-delete"] = p.val()
		cli.actions = append(cli.actions, "profile_delete")
	case "--list-vms", "--list":
		cli.actions = append(cli.actions, "list_vms")
	case "--doctor", "--check":
		cli.actions = append(cli.actions, "doctor_vm")
	case "--ignore-msrs-always":
		cli.actions = append(cli.actions, "ignore_msrs_always")
	default:
		return false
	}
	return true
}

// parseBackupFlags: export/import, backup, trash and shortcut cli.actions.
func parseBackupFlags(p *argParser, a string) bool {
	switch a {
	case "--export":
		cli.extra["export"] = p.optVal()
		cli.actions = append(cli.actions, "export_vm")
	case "--ova-export":
		cli.extra["ova-export"] = p.val()
		cli.actions = append(cli.actions, "ova_export_vm")
	case "--ova-import":
		cli.extra["ova-import"] = p.val()
		cli.actions = append(cli.actions, "ova_import_vm")
	case "--import":
		cli.extra["import"] = p.val()
		cli.actions = append(cli.actions, "import_vm")
	case "--backup-verify":
		cli.extra["backup-verify"] = p.val()
		cli.actions = append(cli.actions, "backup_verify")
	case "--backup-restore":
		cli.extra["backup-restore"] = p.val()
		cli.actions = append(cli.actions, "backup_restore")
	case "--backup-prune":
		k := p.optVal()
		if k == "" {
			k = "5"
		}
		cli.extra["backup-prune"] = k
		cli.actions = append(cli.actions, "backup_prune")
	case "--trash-empty":
		cli.actions = append(cli.actions, "trash_empty")
	case "--trash":
		cli.trashFlag = true
	case "--trash-restore":
		cli.extra["trash-restore"] = p.val()
		cli.actions = append(cli.actions, "trash_restore")
	case "--autostart":
		cli.actions = append(cli.actions, "autostart_vm")
	case "--shortcut":
		cli.actions = append(cli.actions, "shortcut_create")
	case "--delete-shortcut":
		cli.actions = append(cli.actions, "delete_shortcut")
	case "--backup":
		cli.actions = append(cli.actions, "backup_vm")
	case "--backup-list":
		cli.actions = append(cli.actions, "backup_list")
	case "--trash-list":
		cli.actions = append(cli.actions, "trash_list")
	default:
		return false
	}
	return true
}

// parseSnapshotFlags: snapshot action flags (the bare --snapshot
// sub-action keeps the Bash action/tag requirement checks).
func parseSnapshotFlags(p *argParser, a string) bool {
	switch a {
	case "--snapshot-tree":
		cli.actions = append(cli.actions, "snapshot_tree")
	case "--snapshot-verify":
		cli.actions = append(cli.actions, "snapshot_verify")
	case "--snapshot":
		cli.snapshotAct = p.val()
		// Bash options.sh parity: the flag requires an action, and
		// every action except info|list|tree|verify requires a tag.
		if cli.snapshotAct == "" {
			fmt.Fprintln(os.Stderr, "ERROR! '--snapshot' needs an action to perform.")
			os.Exit(1)
		}
		switch cli.snapshotAct {
		case "info", "list", "tree", "verify":
		case "rename":
			cli.snapshotTag = p.val()
			cli.snapshotNewTag = p.val()
			if cli.snapshotTag == "" || cli.snapshotNewTag == "" {
				fmt.Fprintln(os.Stderr, "ERROR! '--snapshot rename' needs old and new tags.")
				os.Exit(1)
			}
		case "fork":
			// SNAP-04: branch off an external snapshot — parent then
			// new tag, same positional shape as rename.
			cli.snapshotTag = p.val()
			cli.snapshotNewTag = p.val()
			if cli.snapshotTag == "" || cli.snapshotNewTag == "" {
				fmt.Fprintln(os.Stderr, "ERROR! '--snapshot fork' needs parent and new tags.")
				os.Exit(1)
			}
		case "export":
			// SNAP-07: materialise a snapshot as a standalone VM dir.
			cli.snapshotTag = p.val()
			cli.snapshotDest = p.val()
			if p.peek() == "--linked" {
				p.val()
				cli.snapshotLinked = true
			}
			if cli.snapshotTag == "" || cli.snapshotDest == "" {
				fmt.Fprintln(os.Stderr, "ERROR! '--snapshot export' needs a tag and a target directory.")
				os.Exit(1)
			}
		case "desc":
			// SNAP-02: edit the registry description; empty text clears.
			cli.snapshotTag = p.val()
			cli.snapshotDesc = p.val()
			if cli.snapshotTag == "" {
				fmt.Fprintln(os.Stderr, "ERROR! '--snapshot desc' needs a tag.")
				os.Exit(1)
			}
		default:
			cli.snapshotTag = p.val()
			if cli.snapshotTag == "" {
				fmt.Fprintf(os.Stderr, "ERROR! '--snapshot %s' needs a tag.\n", cli.snapshotAct)
				os.Exit(1)
			}
		}
		cli.actions = append(cli.actions, "snapshot_cmd")
	case "--snapshot-create":
		cli.extra["snapshot-create"] = p.val()
		cli.actions = append(cli.actions, "snapshot_create")
	case "--snapshot-apply":
		cli.extra["snapshot-apply"] = p.val()
		cli.actions = append(cli.actions, "snapshot_apply")
	case "--snapshot-delete":
		cli.extra["snapshot-delete"] = p.val()
		cli.actions = append(cli.actions, "snapshot_delete")
	case "--snapshot-list":
		cli.actions = append(cli.actions, "snapshot_list")
	case "--memory":
		cli.memFlag = true
	case "--quiesce":
		cli.quiesceFlag = true
	case "--snapshot-desc":
		cli.snapshotDesc = p.val()
	case "--snapshot-policy":
		cli.policyVerb = p.optVal()
		if cli.policyVerb == "" {
			cli.policyVerb = "run"
		}
		cli.actions = append(cli.actions, "snapshot_policy")
	case "--backup-incr":
		cli.actions = append(cli.actions, "backup_incr")
	case "--backup-incr-list":
		cli.actions = append(cli.actions, "backup_incr_list")
	default:
		return false
	}
	return true
}

// parseVMOpFlags: destructive/admin VM ops (delete, clone, rename,
// move, disk compact/resize).
func parseVMOpFlags(p *argParser, a string) bool {
	switch a {
	case "--delete", "--delete-disk":
		cli.actions = append(cli.actions, "delete_disk")
	case "--delete-vm":
		cli.actions = append(cli.actions, "delete_vm")
	case "--delete-plan":
		cli.actions = append(cli.actions, "delete_plan")
	case "--clone":
		cli.extra["clone"] = p.val()
		cli.actions = append(cli.actions, "clone_vm")
	case "--into":
		cli.extra["into"] = p.val()
	case "--linked-clone":
		cli.extra["linked-clone"] = p.val()
		cli.actions = append(cli.actions, "linked_clone_vm")
	case "--rename":
		cli.extra["rename"] = p.val()
		cli.actions = append(cli.actions, "rename_vm")
	case "--move":
		cli.extra["move"] = p.val()
		cli.actions = append(cli.actions, "move_vm")
	case "--disk-compact":
		cli.actions = append(cli.actions, "disk_compact")
	case "--disk-convert":
		cli.extra["disk-convert"] = p.val()
		cli.actions = append(cli.actions, "disk_convert")
	case "--disk-resize":
		cli.extra["disk-resize"] = p.val()
		cli.actions = append(cli.actions, "disk_resize")
	case "--resize-commit", "--disk-resize-commit":
		cli.actions = append(cli.actions, "disk_resize_commit")
	case "--disk-check":
		cli.extra["disk-check"] = ""
		cli.actions = append(cli.actions, "disk_check")
	case "--disk-repair":
		cli.extra["disk-check"] = "--repair"
		cli.actions = append(cli.actions, "disk_check")
	case "--disk":
		// Unified disk subcommand (QE-09 follow-up): the grammar
		// --snapshot established — one flag, the operation as its
		// value. Pure alias layer: every op maps onto the canonical
		// action the individual flags already dispatch, so both
		// spellings share locks, dry-run plans and error codes.
		op := p.val()
		diskOpArg := func() string {
			v := p.val()
			if v == "" || strings.HasPrefix(v, "--") {
				fmt.Fprintf(os.Stderr, "ERROR! '--disk %s' needs a value.\n", op)
				os.Exit(1)
			}
			return v
		}
		switch op {
		case "compact":
			cli.actions = append(cli.actions, "disk_compact")
		case "convert":
			cli.extra["disk-convert"] = diskOpArg()
			cli.actions = append(cli.actions, "disk_convert")
		case "resize":
			cli.extra["disk-resize"] = diskOpArg()
			cli.actions = append(cli.actions, "disk_resize")
		case "resize-commit":
			cli.actions = append(cli.actions, "disk_resize_commit")
		case "check":
			cli.extra["disk-check"] = ""
			cli.actions = append(cli.actions, "disk_check")
		case "repair":
			cli.extra["disk-check"] = "--repair"
			cli.actions = append(cli.actions, "disk_check")
		default:
			fmt.Fprintf(os.Stderr, "ERROR! unknown '--disk' operation %q (valid: compact convert resize resize-commit check repair).\n", op)
			os.Exit(1)
		}
	case "--luks-rekey":
		cli.actions = append(cli.actions, "luks_rekey")
	case "--wol":
		cli.actions = append(cli.actions, "wol")
	default:
		return false
	}
	return true
}

// parseOpsFlags: op-journal queries and device hotplug.
func parseOpsFlags(p *argParser, a string) bool {
	switch a {
	case "--hotplug-usb":
		cli.extra["hotplug-usb"] = p.val()
		cli.actions = append(cli.actions, "vm_hotplug_usb")
	case "--hotplug-disk":
		cli.extra["hotplug-disk"] = p.val()
		cli.actions = append(cli.actions, "vm_hotplug_disk")
	case "--hotunplug":
		cli.extra["hotunplug"] = p.val()
		cli.actions = append(cli.actions, "vm_hotunplug")
	case "--op-status", "--operation-status":
		cli.extra["op-status"] = p.val()
		cli.actions = append(cli.actions, "operation_status")
	case "--op-list", "--operation-list":
		cli.actions = append(cli.actions, "operation_list")
	case "--op-cancel", "--operation-cancel":
		cli.extra["op-cancel"] = p.val()
		cli.actions = append(cli.actions, "operation_cancel")
	case "--op-watch", "--operation-watch":
		// Flag — no value. The previous positional arg was never used
		// (the ops journal watches the whole directory); consuming the
		// next token ate a following --format flag.
		cli.actions = append(cli.actions, "operation_watch")
	default:
		return false
	}
	return true
}

// parseLifecycleFlags: power-state cli.actions (--restart queues
// stop_vm + start like Bash; bare --start queues "start").
func parseLifecycleFlags(p *argParser, a string) bool {
	switch a {
	case "--pause":
		cli.actions = append(cli.actions, "pause_vm")
	case "--resume":
		cli.actions = append(cli.actions, "resume_vm")
	case "--suspend":
		cli.actions = append(cli.actions, "vm_suspend")
	case "--shutdown":
		cli.actions = append(cli.actions, "shutdown_vm")
	case "--powerdown":
		cli.actions = append(cli.actions, "powerdown_vm")
	case "--reset":
		cli.actions = append(cli.actions, "reset_vm")
	case "--stop":
		cli.actions = append(cli.actions, "stop_vm")
	case "--kill":
		cli.actions = append(cli.actions, "kill_vm")
	case "--restart":
		cli.actions = append(cli.actions, "stop_vm", "start")
	case "--migrate":
		cli.extra["migrate"] = p.val()
		cli.actions = append(cli.actions, "migrate_vm")
	case "--migrate-status":
		cli.actions = append(cli.actions, "migrate_status")
	case "--migrate-blk":
		cli.confOpts["migrate_blk"] = "true"
	case "--start":
		cli.actions = append(cli.actions, "start")
	default:
		return false
	}
	return true
}

// parseMonitorFlags: guest-interaction cli.actions (monitor/keys/type/
// screenshot) and console/viewer launchers.
func parseMonitorFlags(p *argParser, a string) bool {
	switch a {
	case "--monitor-cmd":
		p.scOptVal()
		cli.extra["monitor-cmd"] = p.args[p.i]
		cli.actions = append(cli.actions, "monitor_cmd")
	case "--reconnect-disks":
		cli.actions = append(cli.actions, "reconnect_disks")
	case "--send-keys":
		cli.extra["send-keys"] = p.val()
		cli.actions = append(cli.actions, "send_keys")
	case "--type":
		cli.extra["type"] = p.val()
		cli.actions = append(cli.actions, "type_text")
	case "--screenshot":
		cli.extra["screenshot"] = p.optVal()
		cli.actions = append(cli.actions, "screenshot_vm")
	case "--spice-console":
		cli.actions = append(cli.actions, "spice_console")
	case "--vnc":
		cli.actions = append(cli.actions, "vnc_viewer")
	case "--publicdir":
		cli.actions = append(cli.actions, "publicdir_open")
	case "--serial-console":
		cli.actions = append(cli.actions, "serial_console")
	case "--monitor-console":
		cli.actions = append(cli.actions, "monitor_console")
	default:
		return false
	}
	return true
}

// parseConfFlags: flags that merge into the conf as CLI overrides
// (conf overrides consumed by quickemu-launch); scOpt/scOptVal keep
// the SHORTCUT_OPTIONS accumulation verbatim.
func parseConfFlags(p *argParser, a string) bool {
	switch a {
	case "--status-quo":
		p.scOpt()
		cli.statusQuoFlag = true
		cli.confOpts["snapshot"] = "on"
	case "--offline":
		p.scOpt()
		cli.confOpts["network"] = "none"
	case "--width", "--height", "--ssh-access", "--ssh-port", "--spice-port",
		"--monitor-telnet-host", "--monitor-telnet-port",
		"--serial-telnet-host", "--serial-telnet-port",
		"--keyboard", "--mouse", "--usb-controller", "--usb-passthrough",
		"--sound-card", "--sound-duplex":
		p.scOptVal()
		setConfOpt(strings.TrimPrefix(a, "--"), p.args[p.i])
	case "--display":
		p.scOptVal()
		cli.confOpts["display"] = p.args[p.i]
	case "--access":
		p.scOptVal()
		cli.confOpts["access"] = p.args[p.i]
	case "--public-dir":
		p.scOptVal()
		cli.confOpts["public_dir"] = p.args[p.i]
	case "--monitor":
		p.scOptVal()
		cli.confOpts["monitor"] = p.args[p.i]
	case "--incoming":
		p.scOptVal()
		cli.confOpts["incoming"] = p.args[p.i]
	case "--serial":
		p.scOptVal()
		cli.confOpts["serial"] = p.args[p.i]
	case "--viewer":
		p.scOptVal()
		cli.confOpts["viewer"] = p.args[p.i]
	case "--fullscreen", "--full-screen":
		p.scOpt()
		cli.confOpts["fullscreen"] = "true"
	case "--braille":
		p.scOpt()
		cli.confOpts["braille"] = "true"
	case "--keyboard_layout", "--keyboard-layout":
		p.scOptVal()
		cli.confOpts["keyboard_layout"] = p.args[p.i]
	case "--cpu-pinning":
		p.scOptVal()
		cli.confOpts["cpu_pinning"] = p.args[p.i]
	case "--extra_args", "--cli.extra-args":
		p.scOptVal()
		// extra_args ACCUMULATES in Bash (extra_args+=), repeated
		// flags are joined with a space rather than last-wins.
		if prev := cli.confOpts["extra_args"]; prev != "" {
			cli.confOpts["extra_args"] = prev + " " + p.args[p.i]
		} else {
			cli.confOpts["extra_args"] = p.args[p.i]
		}
	case "--ignore-tsc-warning":
		cli.confOpts["ignore_tsc_warning"] = "on"
	case "--ignore-msrs":
		cli.confOpts["ignore_msrs"] = "on"
	default:
		return false
	}
	return true
}
