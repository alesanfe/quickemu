// vms_query.go: normalized rows behind the opt-in filtered/paginated
// /v1/vms view. The legacy no-query response stays the raw registry map.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// readVMRegistry loads vms.json exactly as the legacy endpoint serves
// it, applying the read-only stale-state degradation in memory.
func readVMRegistry() any {
	b, err := os.ReadFile(filepath.Join(dataDir, "vms.json"))
	if err != nil {
		return map[string]any{}
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return map[string]any{}
	}
	if m, ok := v.(map[string]any); ok {
		for k, e := range m {
			if row, ok := e.(map[string]any); ok {
				if st, bad := qelib.InventoryStale(k, row); bad {
					row["state"] = st
				}
			}
		}
	}
	return v
}

func normalizeVMRow(key string, row map[string]any) map[string]any {
	out := make(map[string]any, len(row)+4)
	for k, v := range row {
		out[k] = v
	}
	name, _ := out["vm"].(string)
	if name == "" {
		name = key
	}
	out["key"] = key
	out["name"] = name
	return out
}

func canonicalVMDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return filepath.Clean(dir)
}

// decorateVMRow copies registry metadata and then replaces advisory
// state with the API's live evidence probe. key is the registry instance
// key (or the directory name for disk-only rows); unlike /v1/vm/{name}
// mutations, the inventory rows need not collapse duplicate VM names —
// the same basename can legitimately exist in several storage pools and
// location filtering is how clients tell those instances apart.
func decorateVMRow(key, name, dir, recorded string, row map[string]any) map[string]any {
	out := normalizeVMRow(key, row)
	out["key"] = key
	out["name"] = name
	out["vm"] = name
	if dir != "" {
		out["dir"] = dir
		out["location"] = dir
	}
	ev := probeVM(dir, name, recorded)
	out["state"] = ev.State
	if ev.Pid > 0 {
		out["pid"] = ev.Pid
		out["alive"] = ev.Alive
	}
	if gos := guestOSForVM(dir, name); gos != "" {
		out["guest_os"] = gos
	}
	return out
}

// vmRowsCollected is the structured view's complete inventory. Unlike
// the legacy endpoint — which historically mirrors vms.json verbatim —
// filtered queries must see every VM the API can discover. Every registry
// instance is kept (including duplicate VM names in different locations);
// disk-layout directories are merged when no registry row already points
// at that same directory. Rows sort by name/location/key so offset
// pagination is stable across repeated requests; the instance key is only
// the final tie-break because it can be a pid/UUID that changes on restart.
func vmRowsCollected(registry any) []map[string]any {
	rows := []map[string]any{}
	representedDirs := map[string]bool{}
	if m, ok := registry.(map[string]any); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, key := range keys {
			row, ok := m[key].(map[string]any)
			if !ok {
				continue
			}
			name, _ := row["vm"].(string)
			if name == "" {
				name = key
			}
			dir, _ := row["dir"].(string)
			if dir == "" {
				// Historical rows without a dir are associated with the
				// conventional API-managed layout, matching collectVMs.
				dir = filepath.Join(dataDir, "vms", name)
			}
			recorded, _ := row["state"].(string)
			rows = append(rows, decorateVMRow(key, name, dir, recorded, row))
			representedDirs[canonicalVMDir(dir)] = true
		}
	}
	if ents, err := os.ReadDir(filepath.Join(dataDir, "vms")); err == nil {
		for _, ent := range ents {
			if !ent.IsDir() {
				continue
			}
			name := ent.Name()
			dir := filepath.Join(dataDir, "vms", name)
			if representedDirs[canonicalVMDir(dir)] {
				continue
			}
			rows = append(rows, decorateVMRow(name, name, dir, "", map[string]any{}))
			representedDirs[canonicalVMDir(dir)] = true
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i]["name"] != rows[j]["name"] {
			return rows[i]["name"].(string) < rows[j]["name"].(string)
		}
		li, _ := rows[i]["location"].(string)
		lj, _ := rows[j]["location"].(string)
		if li != lj {
			return li < lj
		}
		return rows[i]["key"].(string) < rows[j]["key"].(string)
	})
	return rows
}

// guestOSForVM reads only the guest_os key. Inventory dirs follow the
// quickget layout (<parent>/<vm> + sibling <vm>.conf), while the API's
// own layout may keep the conf inside the VM dir.
func guestOSForVM(dir, name string) string {
	candidates := []string{}
	if dir != "" {
		if c := vmConfFor(dir, name); c != "" {
			candidates = append(candidates, c)
		}
		candidates = append(candidates, filepath.Join(filepath.Dir(dir), name+".conf"))
	}
	candidates = append(candidates, filepath.Join(dataDir, "vms", name+".conf"))
	seen := map[string]bool{}
	for _, conf := range candidates {
		if conf == "" || seen[conf] {
			continue
		}
		seen[conf] = true
		b, err := os.ReadFile(conf)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(b), "\n") {
			l = strings.TrimSpace(l)
			if l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			kv := strings.SplitN(l, "=", 2)
			if len(kv) == 2 && strings.TrimSpace(kv[0]) == "guest_os" {
				return strings.Trim(strings.TrimSpace(kv[1]), `"'`)
			}
		}
	}
	return ""
}

// filterVMRows applies QE-019's state/os/location filters. State and
// os are exact case-insensitive matches with OR semantics across repeated
// or comma-separated values; location is a case-insensitive path fragment.
func filterVMRows(rows []map[string]any, states, oses []string, location string) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		state, _ := row["state"].(string)
		gos, _ := row["guest_os"].(string)
		loc, _ := row["location"].(string)
		if loc == "" {
			loc, _ = row["dir"].(string)
		}
		if !matchAnyFold(state, states) || !matchAnyFold(gos, oses) || !locationMatches(loc, location) {
			continue
		}
		out = append(out, row)
	}
	return out
}
