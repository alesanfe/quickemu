package main

import (
	"encoding/json"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"os"
	"path/filepath"
	"strings"
)

// api_state.go: derived VM state — FSM record, runtime record,
// liveness evidence probing and the allowed-ops surface.

// ---------- state ----------

// fsmRec reads <vmdir>/<vm>.state.json — the QE-003 machine record
// {state,pid,lastFrom,lastTo,cause,actor,transitionedAt,updatedAt}.
// nil when absent/corrupt (a corrupt record is no record).
func fsmRec(dir, name string) map[string]any {
	b, err := os.ReadFile(filepath.Join(dir, name+".state.json"))
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	if s, _ := m["state"].(string); s == "" {
		return nil
	}
	return m
}

// runtimeRec reads <vmdir>/<vm>.runtime.json (the launcher's identity
// record — pid + fingerprints).
func runtimeRec(dir, name string) map[string]any {
	b, err := os.ReadFile(filepath.Join(dir, name+".runtime.json"))
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

func recPID(m map[string]any) int {
	if m == nil {
		return 0
	}
	switch v := m["pid"].(type) {
	case float64:
		return int(v)
	case string:
		var n int
		fmt.Sscanf(v, "%d", &n)
		return n
	}
	return 0
}

// pidFilePID: <vmdir>/<vm>.pid — the cheap liveness handle the CLI
// uses; 0 on any problem.
func pidFilePID(dir, name string) int {
	b, err := os.ReadFile(filepath.Join(dir, name+".pid"))
	if err != nil {
		return 0
	}
	pid := 0
	fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid)
	return pid
}

// liveishFSM: machine states that imply a QEMU process should exist.
func liveishFSM(st string) bool {
	switch st {
	case "running", "paused", "starting", "saving", "stopping", "suspended":
		return true
	}
	return false
}

// vmEvidence is the resolved truth for one VM: the FSM record when it
// exists plus process liveness — the API never writes, so a recorded
// live-state with a dead pid degrades to a derived word, not a
// reconcile write.
type vmEvidence struct {
	State   string
	Pid     int
	Alive   bool
	FSM     map[string]any
	Runtime map[string]any
}

func probeVM(dir, name, recorded string) vmEvidence {
	fsm := fsmRec(dir, name)
	rt := runtimeRec(dir, name)
	paused := qelib.FileExists(filepath.Join(dir, name+".paused"))
	pid := recPID(rt)
	if pid <= 0 && fsm != nil {
		pid = recPID(fsm)
	}
	if pid <= 0 {
		pid = pidFilePID(dir, name)
	}
	alive := pid > 0 && qelib.Alive(pid)
	st := ""
	if fsm != nil {
		st, _ = fsm["state"].(string)
	}
	switch {
	case fsm != nil && !liveishFSM(st):
		// non-live machine word is the truth (stopped/crashed/error/…)
	case alive:
		if paused && st != "paused" {
			st = "paused"
		}
		if st == "" {
			st = "paused"
			if !paused {
				st = "running"
			}
		}
	case fsm != nil:
		// Recorded live-ish but no live process — degrade honestly.
		if st == "stopping" {
			st = "stopped"
		} else {
			st = "crashed"
		}
	case rt != nil || pid > 0:
		// No machine memory: pidfile/runtime evidence only.
		st = "stale"
	case recorded != "":
		st = recorded
	default:
		st = "stopped"
	}
	return vmEvidence{State: st, Pid: pid, Alive: alive, FSM: fsm, Runtime: rt}
}

// allowedOpsFor maps the FSM/derived state onto the allowed-ops list —
// same tables the CLI publishes (quickemu-cli allowedOps parity) plus
// the FSM-only words the CLI never derived.
func allowedOpsFor(state string) []string {
	var ops string
	switch state {
	case "running":
		ops = "pause resume shutdown reset kill status monitor-cmd screenshot send-keys type snapshot-clone export"
	case "paused", "suspended", "saving":
		ops = "resume shutdown kill status monitor-cmd screenshot"
	case "stopped", "stale", "defined", "crashed", "error":
		ops = "start delete clone rename export import snapshot apply create delete info list inspect-conf delete-plan"
	case "archived":
		ops = "restore trash-list status inspect-conf delete"
	case "starting", "stopping", "recovering":
		// mid-transition: observe only, plus kill for a stuck boot.
		ops = "status kill"
	default:
		// unknown, preparing, importing, exporting, deleting, …
		ops = "status"
	}
	return strings.Fields(ops)
}
