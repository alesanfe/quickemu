// helpers.go — shared plumbing for the v1 API handlers: the v1
// envelope writers ({"ok":true,"data":...} /
// {"ok":false,"error":{code,message}}; the legacy "errors" array rides
// along for pre-QE-080 clients), VM identity/dir resolution against
// the on-disk layout (<datadir>/vms.json inventory + <vmdir> state
// files), conf/.ports parsing, the FSM-state readers, allowedOps and
// the bounded subprocess helper every tool() call goes through.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ---------- v1 envelope ----------

// okData: the success envelope {"ok":true,"data":...}. HTTP code is
// always 200 unless the caller says otherwise (POST enqueue → 202).
func okData(w http.ResponseWriter, data any) { okDataCode(w, 200, data) }

func okDataCode(w http.ResponseWriter, code int, data any) {
	write(w, code, map[string]any{"ok": true, "data": data})
}

// errData: the error envelope {"ok":false,"error":{code,message}} —
// "errors" is kept as a one-element array so clients written against
// the pre-QE-080 shape keep working.
func errData(w http.ResponseWriter, code int, ecode, msg string) {
	e := map[string]any{"code": ecode, "message": msg}
	write(w, code, map[string]any{
		"ok": false, "error": e, "errors": []any{e}})
}

// ---------- identity ----------

// badVMName rejects names that would traverse out of the VM tree or
// re-shape filepath.Glob patterns — same rule the /v1/vm/ router used.
func badVMName(n string) bool {
	return n == "" || strings.Contains(n, "..") ||
		strings.ContainsAny(n, `/\?*[]`)
}

// badOpID: operation ids join into <vmdir>/ops/<id>.json — the ops
// tool's safeID rule (no separators, no "..").
func badOpID(id string) bool {
	return id == "" || strings.Contains(id, "..") ||
		strings.ContainsAny(id, `/\`)
}

// ---------- inventory / dir resolution ----------

// vmsJSON reads <dataDir>/vms.json — a map keyed by instance id whose
// values carry {vm, state, dir, lastSeen}. Missing/corrupt → nil (the
// registry is advisory; disk state is authoritative).
func vmsJSON() map[string]map[string]any {
	b, err := os.ReadFile(filepath.Join(dataDir, "vms.json"))
	if err != nil {
		return nil
	}
	var m map[string]map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

// vmDirFor resolves a VM name to its state directory:
//  1. <dataDir>/vms/<name> when it exists (API-managed layout),
//  2. the inventory's dir for an entry naming this VM,
//  3. <dataDir>/vms/<name> again as the conventional guess when the
//     inventory has no entry (it need not exist — callers 404 when
//     nothing inside the dir resolves either).
func vmDirFor(name string) string {
	d := filepath.Join(dataDir, "vms", name)
	if st, err := os.Stat(d); err == nil && st.IsDir() {
		return d
	}
	for _, e := range vmsJSON() {
		if v, _ := e["vm"].(string); v != name {
			continue
		}
		if dir, _ := e["dir"].(string); dir != "" {
			if st, err := os.Stat(dir); err == nil && st.IsDir() {
				return dir
			}
		}
	}
	if st, err := os.Stat(d); err == nil && st.IsDir() {
		return d
	}
	// A loose <name>.conf in the vms root follows the quickget
	// convention <confdir>/<vmname>.
	if _, err := os.Stat(filepath.Join(dataDir, "vms", name+".conf")); err == nil {
		return d
	}
	return ""
}

// vmConfFor: <dir>/<name>.conf preferred, else the first *.conf in the
// dir (clones can carry several; QE_VMCONF is a CLI concern).
func vmConfFor(dir, name string) string {
	if _, err := os.Stat(filepath.Join(dir, name+".conf")); err == nil {
		return filepath.Join(dir, name+".conf")
	}
	ents, _ := filepath.Glob(filepath.Join(dir, "*.conf"))
	if len(ents) > 0 {
		sort.Strings(ents)
		return ents[0]
	}
	return ""
}

// vmEnt is one row of the merged VM inventory.
type vmEnt struct {
	Key      string // inventory key (instance id or dir basename)
	Name     string
	Dir      string
	Recorded string // inventory-recorded state (advisory)
	LastSeen string
}

// collectVMs merges <dataDir>/vms/*/ (on-disk layout) with the
// vms.json registry, deduped by VM name; disk wins for the dir.
func collectVMs() []vmEnt {
	out := []vmEnt{}
	seen := map[string]int{}
	if ents, err := os.ReadDir(filepath.Join(dataDir, "vms")); err == nil {
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			seen[name] = len(out)
			out = append(out, vmEnt{Key: name, Name: name,
				Dir: filepath.Join(dataDir, "vms", name)})
		}
	}
	for k, e := range vmsJSON() {
		name, _ := e["vm"].(string)
		if name == "" {
			name = k
		}
		dir, _ := e["dir"].(string)
		rec, _ := e["state"].(string)
		if degraded, stale := qelib.InventoryStale(k, e); stale {
			rec = degraded
		}
		ls, _ := e["lastSeen"].(string)
		if i, ok := seen[name]; ok {
			out[i].Recorded, out[i].LastSeen = rec, ls
			if out[i].Dir == "" {
				out[i].Dir = dir
			}
			continue
		}
		if dir == "" {
			dir = filepath.Join(dataDir, "vms", name)
		}
		seen[name] = len(out)
		out = append(out, vmEnt{Key: k, Name: name, Dir: dir,
			Recorded: rec, LastSeen: ls})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ---------- tool calls ----------

// toolTimeout bounds every subprocess the API spawns — the daemon
// must never hang a request on a stuck sibling tool.
var toolTimeout = 15 * time.Second

// toolT runs a sibling tool with a hard wall-clock bound. Resolution
// is qelib.FindTool (sibling-first, PATH last); execution goes through
// the execCommand seam so tests substitute stubs.
var toolT = qelib.ToolT

// cliTool resolves the unified CLI entry — the packaged bin/quickemu
// entrypoint first, then the dev-tree quickemu-cli binary.
func cliTool() (string, error) {
	for _, n := range []string{"quickemu", "quickemu-cli"} {
		if b, err := qelib.FindTool(n); err == nil {
			return b, nil
		}
	}
	return "", fmt.Errorf("quickemu CLI: not found")
}

// toolTCLI runs quickemu <args...> through the resolved entrypoint.
// The ctx-owned kill avoids racing on cmd.Process: Start() publishes
// it inside the goroutine that ran CombinedOutput, so a parallel
// timeout branch could never read it safely.
func toolTCLI(d time.Duration, args ...string) (string, error) {
	bin, err := cliTool()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	out, err := execCommandCtx(ctx, bin, args...).CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("quickemu timed out after %s", d)
	}
	return string(out), err
}

// xdgEnv makes sibling tools that resolve XDG paths (trash root,
// inventory) see the same data-dir this daemon serves when --data-dir
// overrode the default.
func xdgEnv() []string {
	return []string{"XDG_DATA_HOME=" + filepath.Dir(dataDir)}
}
