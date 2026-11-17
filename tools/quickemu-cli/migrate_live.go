// Live migration (QE-live-migrate): `--migrate <uri>` streams a
// running guest to a destination QEMU already listening with
// `-incoming <uri>` (see conf opt incoming= / --incoming). The disk
// image must be reachable from both sides (shared storage or a
// pre-copied image at the same path) unless --migrate-blk requests
// a full block copy; CPU models/machine types must match, same as
// libvirt's live-migration contract.
package main

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// migrateURIRe: scheme allowlist + a conservative charset. The URI
// travels inside a QMP JSON command, not a shell — but `exec:` URIs
// DO run through /bin/sh, so whitespace, quotes and shell
// metacharacters are refused outright.
var migrateURIRe = regexp.MustCompile(`^(tcp|unix|rdma|exec|fd):[A-Za-z0-9._~:,/=@%+\[\]\-]+$`)

// migrateTimeout: live copies (especially --migrate-blk over WAN)
// dwarf suspend's local timeout — QE_MIGRATE_TIMEOUT_SEC overrides
// the 30-minute default.
func migrateTimeout() time.Duration {
	if v := os.Getenv("QE_MIGRATE_TIMEOUT_SEC"); v != "" {
		var d float64
		if _, err := fmt.Sscan(v, &d); err == nil && d > 0 {
			return time.Duration(d * float64(time.Second))
		}
	}
	return 30 * time.Minute
}

// migrateTarget: the destination URI from --migrate (extra) — scheme-
// and charset-gated.
func migrateTarget() (string, string) {
	uri := strings.TrimSpace(cli.extra["migrate"])
	if uri == "" {
		return "", "needs a destination URI, e.g. --migrate tcp:host:4444"
	}
	if !migrateURIRe.MatchString(uri) {
		return "", "unsupported or unsafe migration URI " + strconv.Quote(uri) +
			" — allowed schemes: tcp: unix: rdma: exec: fd:"
	}
	return uri, ""
}

// actMigrate: migrate_vm — hand the running guest to a peer QEMU.
// Source stays the authoritative copy until query-migrate reports
// "completed"; on failure the guest is still here, unharmed.
func actMigrate() int {
	fail := func(code, msg string) int {
		if cli.outFmt == "json" {
			emitFail("vm.migrate", code, msg)
		} else {
			fmt.Printf(" - migrate: %s\n", msg)
		}
		return 1
	}
	uri, why := migrateTarget()
	if uri == "" {
		return fail("bad_uri", why)
	}
	st, _ := state()
	if st != "running" && st != "paused" {
		return fail("bad_state", "cannot migrate from the current state ("+st+").")
	}
	args := map[string]any{"uri": uri}
	if cli.confOpts["migrate_blk"] == "true" {
		args["blk"] = true
	}
	if out, err := qmpRaw(qmpCmd("migrate", args)); err != nil ||
		strings.Contains(out, `"error"`) {
		return fail("migrate_refused", "migrate request refused — "+strings.TrimSpace(out))
	}
	qeEvent("vm.migrating", `{"uri":`+strconv.Quote(uri)+`}`)
	if cli.outFmt != "json" {
		fmt.Printf(" - migrating to %s ...\n", uri)
	}
	if code, msg, ok := awaitLiveMigrate(); !ok {
		return fail(code, msg)
	}
	// Post-migrate the source sits paused; quit it — the destination
	// already owns the guest. Same orderly-quit pattern as suspend.
	pid := readPID()
	qmpRaw(qmpCmd("quit", nil))
	for i := 0; i < 100 && alive(pid); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	qeEvent("vm.migrated", `{"uri":`+strconv.Quote(uri)+`}`)
	emitOK("vm.migrated", map[string]any{"vm": vmname(), "uri": uri})
	return 0
}

// awaitLiveMigrate polls query-migrate until a terminal state —
// completed/failed/cancelled — with progress on the tty like
// awaitMigrate.
func awaitLiveMigrate() (code, msg string, ok bool) {
	deadline := time.Now().Add(migrateTimeout())
	lastPct := -1
	for {
		st, pct := migrateStatus()
		switch st {
		case "completed":
			if cli.outFmt != "json" && lastPct >= 0 {
				fmt.Println()
			}
			return "", "", true
		case "failed", "cancelled":
			return "migration_" + st, "migration " + st, false
		case "postmigrate":
			// destination took over between polls — treat as done.
			return "", "", true
		}
		if int(pct) > lastPct && pct > 0 && cli.outFmt != "json" {
			fmt.Printf("\r - migrate: %d%%", int(pct))
			lastPct = int(pct)
		}
		if time.Now().After(deadline) {
			qmpRaw(qmpCmd("migrate_cancel", nil))
			return "timeout", "timed out — migrate_cancel sent", false
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// actMigrateStatus: migrate_status — the live query-migrate snapshot
// (status, progress, ram/disk counters) for scripting against a run.
func actMigrateStatus() int {
	fail := func(code, msg string) int {
		if cli.outFmt == "json" {
			emitFail("vm.migrate_status", code, msg)
		} else {
			fmt.Printf(" - migrate-status: %s\n", msg)
		}
		return 1
	}
	out, err := qmp("query-migrate")
	if err != nil {
		return fail("qmp_error", "query-migrate failed: "+err.Error())
	}
	if cli.outFmt == "json" {
		emitOK("vm.migrate_status", map[string]any{"vm": vmname(), "raw": out})
		return 0
	}
	st, pct := migrateStatus()
	if st == "" {
		st = "unknown"
	}
	fmt.Printf("vm: %s  status: %s  progress: %.0f%%\n", vmname(), st, pct)
	return 0
}

// incomingURIOK gates conf opt incoming= / --incoming the same way
// (shared regex lives here; the plan emit is in quickemu-launch).
func incomingURIOK(u string) bool { return migrateURIRe.MatchString(u) }
