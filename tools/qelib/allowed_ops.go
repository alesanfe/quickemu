package qelib

import "strings"

// AllowedOps: the ops a UI may offer per VM state — single source of
// truth shared by quickemu-cli (--status allowedOps) and quickemu-api
// (/v1/vm/<n>/state). The two copies drifted: the API table published
// ~13 ops for "running" where the CLI published ~60, advertised
// monitor-cmd/screenshot on suspended guests, and listed "delete"
// (the delete-disk alias) for archived VMs. FSM-only states the CLI
// never derives (defined/starting/stopping/recovering/saving) map to
// the closest lifecycle bucket.
func AllowedOps(state string) []string {
	var ops string
	switch state {
	case "running":
		ops = "pause resume shutdown powerdown stop kill reset suspend restart " +
			"monitor-cmd send-keys type screenshot " +
			"viewer vnc spice-console serial-console monitor-console fullscreen " +
			"ssh sftp scp ssh-config " +
			"guest-ping guest-info guest-exec guest-push guest-pull guest-ip " +
			"guest-shutdown guest-reboot guest-halt guest-fsfreeze " +
			"hotplug-usb hotplug-disk hotunplug " +
			"snapshot-create snapshot-apply snapshot-delete snapshot-list " +
			"snapshot-tree snapshot-verify snapshot-info snapshot-policy snapshot-consolidate snapshot-fork " +
			"backup backup-incr backup-incr-list backup-restore backup-verify backup-prune " +
			"status status-quo publicdir stats events " +
			"op-list op-status op-cancel op-watch " +
			"ignore-msrs-always migrate-conf"
	case "paused", "saving":
		ops = "resume shutdown stop kill reset monitor-cmd screenshot " +
			"status publicdir stats events op-list op-status op-cancel op-watch"
	case "suspended":
		ops = "resume status inspect-conf delete-vm trash"
	case "stopped", "stale", "defined":
		ops = "start clone linked-clone rename move export import " +
			"delete-vm delete-disk trash trash-list trash-restore trash-empty delete-plan " +
			"autostart shortcut delete-shortcut create-disk disk-resize disk-resize-commit disk-compact disk-check disk-repair wol " +
			"snapshot-create snapshot-apply snapshot-delete snapshot-list " +
			"snapshot-tree snapshot-verify snapshot-info snapshot-policy snapshot-consolidate snapshot-fork " +
			"backup backup-incr-list backup-restore backup-verify backup-prune " +
			"inspect-conf migrate-conf doctor profile status status-quo publicdir " +
			"ssh-config ignore-msrs ignore-msrs-always stats events " +
			"op-list op-status op-cancel op-watch"
	case "crashed", "error":
		ops = "stop kill start status inspect-conf delete-vm trash"
	case "archived":
		ops = "restore trash-list status inspect-conf delete-vm"
	case "starting", "stopping", "recovering":
		// mid-transition: observe only, plus kill for a stuck boot.
		ops = "status kill"
	case "unknown":
		ops = "status inspect-conf"
	default:
		ops = "status"
	}
	return strings.Fields(ops)
}
