package qelib

import (
	"slices"
	"testing"
)

// TestAllowedOpsMatrix pins the per-state op table — the single
// source of truth shared by quickemu-cli --status and the
// quickemu-api /v1/vm/<n>/state endpoint. Drift between the two
// consumers was the original bug this table exists to prevent.
func TestAllowedOpsMatrix(t *testing.T) {
	cases := []struct {
		state string
		want  []string
	}{
		{"running", []string{
			"pause", "resume", "shutdown", "powerdown", "stop", "kill",
			"reset", "suspend", "restart", "monitor-cmd", "send-keys",
			"type", "screenshot", "viewer", "vnc", "spice-console",
			"serial-console", "monitor-console", "fullscreen", "ssh",
			"sftp", "scp", "ssh-config", "guest-ping", "guest-info",
			"guest-exec", "guest-push", "guest-pull", "guest-ip",
			"guest-shutdown", "guest-reboot", "guest-halt",
			"guest-fsfreeze", "hotplug-usb", "hotplug-disk",
			"hotunplug", "snapshot-create", "snapshot-apply",
			"snapshot-delete", "snapshot-list", "snapshot-tree",
			"snapshot-verify", "snapshot-info", "snapshot-policy",
			"snapshot-consolidate", "snapshot-fork", "backup",
			"backup-incr", "backup-incr-list", "backup-restore",
			"backup-verify", "backup-prune", "status", "status-quo",
			"publicdir", "stats", "events", "op-list", "op-status",
			"op-cancel", "op-watch", "ignore-msrs-always",
			"migrate-conf",
		}},
		{"paused", []string{
			"resume", "shutdown", "stop", "kill", "reset", "monitor-cmd",
			"screenshot", "status", "publicdir", "stats", "events",
			"op-list", "op-status", "op-cancel", "op-watch",
		}},
		{"saving", []string{
			"resume", "shutdown", "stop", "kill", "reset", "monitor-cmd",
			"screenshot", "status", "publicdir", "stats", "events",
			"op-list", "op-status", "op-cancel", "op-watch",
		}},
		{"suspended", []string{
			"resume", "status", "inspect-conf", "delete-vm", "trash",
		}},
		{"stopped", []string{
			"start", "clone", "linked-clone", "rename", "move", "export",
			"import", "delete-vm", "delete-disk", "trash", "trash-list",
			"trash-restore", "trash-empty", "delete-plan", "autostart",
			"shortcut", "delete-shortcut", "create-disk", "disk-resize",
			"disk-resize-commit", "disk-compact", "disk-check",
			"disk-repair", "wol", "snapshot-create", "snapshot-apply",
			"snapshot-delete", "snapshot-list", "snapshot-tree",
			"snapshot-verify", "snapshot-info", "snapshot-policy",
			"snapshot-consolidate", "snapshot-fork", "backup",
			"backup-incr-list", "backup-restore", "backup-verify",
			"backup-prune", "inspect-conf", "migrate-conf", "doctor",
			"profile", "status", "status-quo", "publicdir", "ssh-config",
			"ignore-msrs", "ignore-msrs-always", "stats", "events",
			"op-list", "op-status", "op-cancel", "op-watch",
		}},
		{"stale", []string{
			"start", "clone", "linked-clone", "rename", "move", "export",
			"import", "delete-vm", "delete-disk", "trash", "trash-list",
			"trash-restore", "trash-empty", "delete-plan", "autostart",
			"shortcut", "delete-shortcut", "create-disk", "disk-resize",
			"disk-resize-commit", "disk-compact", "disk-check",
			"disk-repair", "wol", "snapshot-create", "snapshot-apply",
			"snapshot-delete", "snapshot-list", "snapshot-tree",
			"snapshot-verify", "snapshot-info", "snapshot-policy",
			"snapshot-consolidate", "snapshot-fork", "backup",
			"backup-incr-list", "backup-restore", "backup-verify",
			"backup-prune", "inspect-conf", "migrate-conf", "doctor",
			"profile", "status", "status-quo", "publicdir", "ssh-config",
			"ignore-msrs", "ignore-msrs-always", "stats", "events",
			"op-list", "op-status", "op-cancel", "op-watch",
		}},
		{"defined", []string{
			"start", "clone", "linked-clone", "rename", "move", "export",
			"import", "delete-vm", "delete-disk", "trash", "trash-list",
			"trash-restore", "trash-empty", "delete-plan", "autostart",
			"shortcut", "delete-shortcut", "create-disk", "disk-resize",
			"disk-resize-commit", "disk-compact", "disk-check",
			"disk-repair", "wol", "snapshot-create", "snapshot-apply",
			"snapshot-delete", "snapshot-list", "snapshot-tree",
			"snapshot-verify", "snapshot-info", "snapshot-policy",
			"snapshot-consolidate", "snapshot-fork", "backup",
			"backup-incr-list", "backup-restore", "backup-verify",
			"backup-prune", "inspect-conf", "migrate-conf", "doctor",
			"profile", "status", "status-quo", "publicdir", "ssh-config",
			"ignore-msrs", "ignore-msrs-always", "stats", "events",
			"op-list", "op-status", "op-cancel", "op-watch",
		}},
		{"crashed", []string{
			"stop", "kill", "start", "status", "inspect-conf",
			"delete-vm", "trash",
		}},
		{"error", []string{
			"stop", "kill", "start", "status", "inspect-conf",
			"delete-vm", "trash",
		}},
		{"archived", []string{
			"restore", "trash-list", "status", "inspect-conf",
			"delete-vm",
		}},
		{"starting", []string{"status", "kill"}},
		{"stopping", []string{"status", "kill"}},
		{"recovering", []string{"status", "kill"}},
		{"unknown", []string{"status", "inspect-conf"}},
		{"bogus-state", []string{"status"}},
		{"", []string{"status"}},
	}
	for _, c := range cases {
		got := AllowedOps(c.state)
		if !slices.Equal(got, c.want) {
			t.Errorf("AllowedOps(%q)=%v want %v", c.state, got, c.want)
		}
		// No duplicates, no empties.
		seen := map[string]bool{}
		for _, op := range got {
			if op == "" || seen[op] {
				t.Errorf("AllowedOps(%q) has dup/empty %q", c.state, op)
			}
			seen[op] = true
		}
	}
}

// Destructive ops must never be advertised for a running guest:
// delete-vm/delete-disk while QEMU holds the disk is the class of
// bug the shared table was created to kill.
func TestAllowedOpsRunningExcludesDestructive(t *testing.T) {
	for _, op := range AllowedOps("running") {
		switch op {
		case "delete-vm", "delete-disk", "delete-plan", "trash",
			"trash-empty", "import", "restore", "start", "clone",
			"linked-clone", "rename", "move", "export":
			t.Errorf("running offers destructive/offline op %q", op)
		}
	}
}
