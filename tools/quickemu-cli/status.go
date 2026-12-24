package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// allowedOps: vm_allowed_ops parity — the ops the UI may offer per
// state. Single source of truth lives in qelib.AllowedOps so the API
// daemon cannot drift again.
func allowedOps(state string) []string {
	return qelib.AllowedOps(state)
}

func actStatus() int {
	st, pid := state()
	if cli.outFmt == "json" {
		var p any
		if pid > 0 {
			p = pid
		}
		d := map[string]any{"name": vmname(), "state": st,
			"pid": p, "allowedOps": allowedOps(st),
			// QE-084: unified health rollup — the closed vocabulary
			// consumers switch on without tracking lifecycle states.
			"health": qelib.HealthForState(st)}
		// QE-016: guest-agent addresses ride along in the JSON
		// status when the agent is reachable (best-effort, never
		// stalls a stopped/agentless VM).
		if g := guestStatusInfo(); g != nil {
			d["guest"] = g
		}
		emitOK("vm.status", d)
		return 0
	}
	if pid > 0 {
		fmt.Printf("%s %d\n", st, pid)
	} else {
		fmt.Println(st)
	}
	return 0
}

func actListVMs() int {
	type ent struct {
		Name  string `json:"name"`
		OS    string `json:"guest_os"`
		State string `json:"state"`
		PID   any    `json:"pid"`
	}
	vms := []ent{}
	// state() reads the global cli.vmConf — a listing must not leak its
	// scratch path into later cli.actions on the same command line.
	savedConf := cli.vmConf
	defer func() { cli.vmConf = savedConf }()
	// A VM may appear twice — once as ./name.conf and once as
	// name/name.conf (quickget layout). Identity is the basename, so
	// dedupe by it; top-level confs list first.
	seen := map[string]bool{}
	for _, pat := range []string{"*.conf", "*/*.conf"} {
		for _, f := range glob(pat) {
			name := strings.TrimSuffix(filepath.Base(f), ".conf")
			if seen[name] {
				continue
			}
			seen[name] = true
			gos := "linux"
			if b, err := os.ReadFile(f); err == nil {
				for _, l := range strings.Split(string(b), "\n") {
					if kv := strings.SplitN(l, "=", 2); len(kv) == 2 &&
						strings.TrimSpace(kv[0]) == "guest_os" {
						gos = strings.Trim(strings.TrimSpace(kv[1]), `"' `)
					}
				}
			}
			cli.vmConf = f
			// list_vms uses the light pidfile model (alive + .paused →
			// running/paused, dead pidfile → stale), not the heavier
			// vm_state resolution --status performs.
			st, pid := "stopped", 0
			if _, err := os.Stat(pidPath()); err == nil {
				if vmPidAlive() {
					pid = readPID()
					if paused() {
						st = "paused"
					} else {
						st = "running"
					}
				} else {
					st = "stale"
				}
			}
			var p any
			if pid > 0 {
				p = pid
			}
			vms = append(vms, ent{name, gos, st, p})
		}
	}
	if cli.outFmt == "json" {
		emitOK("vm.list", map[string]any{"vms": vms})
		return 0
	}
	fmt.Printf("%-28s %-16s %-9s %s\n", "VM", "GUEST OS", "STATE", "PID")
	for _, v := range vms {
		fmt.Printf("%-28s %-16s %-9s %v\n", v.Name, v.OS, v.State, v.PID)
	}
	return 0
}
