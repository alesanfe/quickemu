package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// unameArch maps Go runtime.GOARCH to uname -m spellings.
func unameArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	default:
		return runtime.GOARCH
	}
}

// unameFields: `uname -s -r -m` without spawning uname — same kernel
// info via the uname(2) syscall (x/sys/unix).
func unameFields(flags string) string { return qelib.UnameFields(flags) }

// actCapabilities: contract envelope. QE-25: dryRunOperations derives
// from the actual dry-run registry — the hand-maintained list had
// already drifted behind it (port-forward verbs, the secondary-disk
// lifecycle and profile-restore were missing), which is exactly the
// divergence a central registry exists to prevent.
func actCapabilities() int {
	dryOps := make([]string, 0, len(dryRunSupportedActions)+1)
	dryOps = append(dryOps, "start") // always supported, not in the map
	// Operation identifiers, not literal flag spellings — the legacy
	// list already mixed forms ("snapshot", "trash" are not flags),
	// so consumers probe feature support here rather than construct
	// argv. The derivation stays mechanical so it cannot drift.
	for act := range dryRunSupportedActions {
		dryOps = append(dryOps, strings.ReplaceAll(act, "_", "-"))
	}
	sort.Strings(dryOps)
	emitOK("capabilities", map[string]any{
		"applicationVersion": qeVersion,
		"dryRunOperations":   dryOps,
		"capabilities": map[string]bool{
			"structuredCatalog": true, "structuredStatus": true, "listVms": true,
			"snapshots": true, "structuredSnapshots": true, "monitorCommands": true,
			"sendKeys": true, "screenshot": true, "clone": true, "rename": true,
			"exportImport": true, "diskOps": true, "downloadProgress": true,
			"safeDeletePlan": true, "verifiableDeletePlan": true, "qmpChannel": true,
			"instanceIdentity": true, "sharedExclusiveLocks": true,
			"portRegistry": true, "verifiedArchives": true, "structuredEvents": true,
			"asyncOperations": true, "tomlConfig": true, "hostInventory": true,
			"batchOperations": true,
		},
	})
	return 0
}

// actHostInfo: host_info parity — machine-readable host inventory
// (acceleration, deps, machine facts) for QuickGUI.
func actHostInfo() int {
	kvm := qelib.FileExists("/dev/kvm")
	iommu := false
	if ents, err := os.ReadDir("/sys/kernel/iommu_groups"); err == nil {
		for _, e := range ents {
			if sub, err := os.ReadDir(filepath.Join("/sys/kernel/iommu_groups", e.Name())); err == nil && len(sub) > 0 {
				iommu = true
			}
		}
	}
	var gpus []string
	for i, l := range pciGPUs() {
		if i == 8 {
			break
		}
		f := strings.Fields(l)
		if len(f) > 1 {
			gpus = append(gpus, strings.Join(f[1:], " "))
		}
	}
	qemuVer := ""
	if q, err := exec.LookPath("qemu-system-x86_64"); err == nil {
		if out, err := execCommand(q, "--version").Output(); err == nil {
			qemuVer = strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
		}
	}
	has := func(name string) bool { _, e := exec.LookPath(name); return e == nil }
	globAny := func(pats ...string) bool {
		for _, p := range pats {
			if m, _ := filepath.Glob(p); len(m) > 0 {
				return true
			}
		}
		return false
	}
	var memTotal, hugePages int
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "MemTotal:") {
				fmt.Sscanf(l, "MemTotal: %d kB", &memTotal)
			}
			if strings.HasPrefix(l, "HugePages_Total:") {
				fmt.Sscanf(l, "HugePages_Total: %d", &hugePages)
			}
		}
	}
	freeKb := hostFreeKB(qelib.XDGData())
	kernel := unameFields("-s -r")
	// Host Capability Report (QE-02): the legacy flat keys above stay
	// for compatibility; the probe/eval sections add the reasoned
	// feature matrix — every unavailable capability explains WHY, so
	// the GUI can guide instead of just greying out a button.
	facts := probeHost()
	feats := evalFeatures(facts)
	accel := "tcg"
	if hw, ok := feats["hardwareAccel"]; ok && hw.Available {
		accel = hw.Detail
	}
	emitOK("host-info", map[string]any{
		"kernel": kernel, "arch": unameArch(), "cpuCores": runtime.NumCPU(),
		"memTotalKb": memTotal, "kvm": kvm, "iommu": iommu, "qemu": qemuVer,
		"qemuAarch64": has("qemu-system-aarch64"), "qemuImg": has("qemu-img"),
		"swtpm": has("swtpm"),
		"ovmf":  globAny("/usr/share/OVMF*/OVMF_CODE.fd", "/usr/share/edk2/ovmf/OVMF_CODE.fd"),
		"aavmf": globAny("/usr/share/AAVMF*", "/usr/share/edk2/aarch64/QEMU_EFI.fd"),
		"passt": has("passt"), "virtiofsd": has("virtiofsd"), "spicy": has("spicy"),
		"remoteViewer": has("remote-viewer"), "freeKb": freeKb,
		"hugePages": hugePages, "gpus": gpus,
		// --- QE-02 additive surface ---
		"cpu": map[string]any{
			"vendor": facts.cpuVendor, "model": facts.cpuModel,
			"cores": facts.cpuCores, "threads": facts.cpuThreads,
			"virtualization": facts.cpuVirt,
		},
		"memory": map[string]any{
			"totalKb": facts.memTotalKb, "availableKb": facts.memAvailKb,
		},
		"hypervisor": facts.hypervisor,
		"wsl":        facts.wsl,
		// QE-012: per-binary QEMU versions — the legacy flat "qemu"
		// key above is x86_64-only; this object carries every probed
		// binary including qemu-img ("" when absent or unparseable).
		"qemuVersions": map[string]any{
			"system-x86_64":  facts.qemuX86Ver,
			"system-aarch64": facts.qemuArmVer,
			"img":            facts.qemuImgVer,
		},
		"accel":        accel,
		"iommuGroups":  facts.iommuGroups,
		"usbDevices":   facts.usbDevices,
		"samba":        facts.smbd,
		"audioBackend": audioDetail(feats),
		"session":      sessionDetail(feats),
		"features":     feats,
	})
	return 0
}

// audioDetail/sessionDetail flatten the feature row detail for quick
// dashboards that don't want to walk the matrix.
func audioDetail(feats map[string]featureReport) string {
	if f, ok := feats["audio"]; ok && f.Available {
		return f.Detail
	}
	return ""
}

func sessionDetail(feats map[string]featureReport) string {
	if f, ok := feats["graphicalSession"]; ok && f.Available {
		return f.Detail
	}
	return ""
}

// actInventory: --inventory — the global VM registry at
// $XDG_DATA_HOME/quickemu/vms.json.
func actInventory() int {
	db := filepath.Join(qelib.XDGData(), "quickemu", "vms.json")
	b, err := os.ReadFile(db)
	if err != nil {
		if cli.outFmt == "json" {
			emitOK("vm.inventory", map[string]any{})
		} else {
			fmt.Println("No VMs registered yet.")
		}
		return 0
	}
	var raw map[string]any
	if json.Unmarshal(b, &raw) != nil {
		if cli.outFmt == "json" {
			emitFail("vm.inventory", "INVENTORY_CORRUPT",
				db+" is not parseable")
			return 1
		}
		return 0
	}
	// Live-claimed rows under a dead pid are terminal garbage —
	// degrade to the honest word; inventoryTouch prunes on write.
	for k, e := range raw {
		if row, ok := e.(map[string]any); ok {
			if st, bad := qelib.InventoryStale(k, row); bad {
				row["state"] = st
			}
		}
	}
	if cli.outFmt == "json" {
		emitOK("vm.inventory", raw)
		return 0
	}
	for _, e := range raw {
		row, _ := e.(map[string]any)
		fmt.Printf(" - %s [%s] %s (seen %s)\n", row["vm"], row["state"],
			row["dir"], row["lastSeen"])
	}
	return 0
}

// inventoryTouch: inventory_touch parity — upserts this instance into
// the global vms.json keyed by QE_INSTANCE_ID (pid when unset).
// Best-effort like the Bash guard (`command -v jq` made it optional):
// any failure is silent.
func inventoryTouch(state string) {
	db := filepath.Join(qelib.XDGData(), "quickemu", "vms.json")
	if err := os.MkdirAll(filepath.Dir(db), 0755); err != nil {
		return
	}
	id := os.Getenv("QE_INSTANCE_ID")
	if id == "" {
		id = fmt.Sprint(os.Getpid())
	}
	m := map[string]any{}
	if b, err := os.ReadFile(db); err == nil {
		json.Unmarshal(b, &m)
	}
	for k, e := range m {
		if row, ok := e.(map[string]any); ok {
			if _, bad := qelib.InventoryStale(k, row); bad {
				delete(m, k)
			}
		}
	}
	m[id] = map[string]any{"vm": vmname(), "state": state,
		"dir": vmdir(), "lastSeen": time.Now().UTC().Format(time.RFC3339)}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	tmp := db + ".tmp"
	if os.WriteFile(tmp, b, 0644) == nil {
		os.Rename(tmp, db)
	} else {
		os.Remove(tmp)
	}
}

// actStats: vm_stats parity — QMP cpus/block/balloon in one envelope.
func actStats() int {
	if _, err := os.Stat(qmpSock()); err != nil {
		if cli.outFmt == "json" {
			emitFail("vm.stats", "VM_MUST_BE_RUNNING", "no running QMP")
		} else {
			fmt.Fprintln(os.Stderr, "ERROR! VM is not running (no QMP socket).")
		}
		return 1
	}
	get := func(cmd string) json.RawMessage {
		out, err := qmp(cmd)
		if err != nil {
			return json.RawMessage("null")
		}
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal([]byte(out), &env) == nil && env.Data != nil {
			return env.Data
		}
		return json.RawMessage("null")
	}
	out := map[string]json.RawMessage{
		"cpus": get("query-cpus-fast"), "block": get("query-blockstats"), "memory": get("query-balloon"),
		// MET-05: query-stats carries per-provider counters — the
		// "netdev" provider holds guest-visible rx/tx byte counters.
		"net": get("query-stats"),
		// STO-10: query-block carries per-device io-status — the only
		// pollable signal that a remote disk (iscsi/nbd/rbd…) has hit
		// a transport error ("failed"/"nospace" vs "ok").
		"blockio": get("query-block"),
	}
	b, _ := json.Marshal(out)
	if cli.outFmt == "json" {
		emitOK("vm.stats", json.RawMessage(b))
		return 0
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	var ncpu int
	if c, ok := m["cpus"].(map[string]any); ok {
		if r, ok := c["return"].([]any); ok {
			ncpu = len(r)
		}
	}
	bal := "n/a"
	if c, ok := m["memory"].(map[string]any); ok {
		if r, ok := c["return"].(map[string]any); ok {
			if a, ok := r["actual"]; ok {
				bal = fmt.Sprintf("%v", a)
			}
		}
	}
	fmt.Printf("CPUs: %d  Balloon: %s\n", ncpu, bal)
	return 0
}
