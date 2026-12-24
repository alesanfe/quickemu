package main

// profiledrift.go — QE-111/QE-112: hardware drift detection and
// restore against the VM's registered profile. The conf-wins merge in
// quickemu-launch (applyPresets) makes the semantics precise: a key
// the conf sets overrides the profile default, so DRIFT is exactly
// the set of keys whose conf value disagrees with the profile — and
// RESTORE is exactly deleting those keys so the profile default
// takes over again. No state snapshots needed: the profile IS the
// baseline.
//
// evalProfileDrift is pure (conf map + profile map in, rows out) —
// the whole matrix is unit-testable without the filesystem.

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// driftRow is one hardware-key comparison. Kind vocabulary is closed:
//   - override: conf disagrees with the profile — THE drift
//   - match: conf restates the profile value (harmless redundancy)
//   - conf-only: user customization the profile never had (not drift —
//     the profile has no opinion on this key)
//   - profile-default: inherited from the profile (the common case)
type driftRow struct {
	Key     string `json:"key"`
	Kind    string `json:"kind"`
	Conf    string `json:"conf,omitempty"`
	Profile string `json:"profile,omitempty"`
}

// evalProfileDrift compares conf hardware keys against the resolved
// profile. Only whitelisted hardware keys participate — data keys
// (disk/iso) are machine identity, never profile business.
func evalProfileDrift(conf, profile map[string]string) []driftRow {
	keys := map[string]bool{}
	for _, k := range qelib.ProfileHardwareKeys {
		if conf[k] != "" || profile[k] != "" {
			keys[k] = true
		}
	}
	ks := make([]string, 0, len(keys))
	for k := range keys {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	var rows []driftRow
	for _, k := range ks {
		cv, pv := conf[k], profile[k]
		switch {
		case cv != "" && pv != "" && cv != pv:
			rows = append(rows, driftRow{Key: k, Kind: "override", Conf: cv, Profile: pv})
		case cv != "" && pv != "":
			rows = append(rows, driftRow{Key: k, Kind: "match", Conf: cv, Profile: pv})
		case cv != "":
			rows = append(rows, driftRow{Key: k, Kind: "conf-only", Conf: cv})
		default:
			rows = append(rows, driftRow{Key: k, Kind: "profile-default", Profile: pv})
		}
	}
	return rows
}

// driftedKeys extracts just the override keys — the restore surface.
func driftedKeys(rows []driftRow) []string {
	var out []string
	for _, r := range rows {
		if r.Kind == "override" {
			out = append(out, r.Key)
		}
	}
	return out
}

// profileForVM resolves the conf's registered profile, reporting why
// resolution failed ("" reason = resolved). Shared by diff/restore.
func profileForVM(conf map[string]string) (keys map[string]string, name string, failReason string) {
	name = conf["profile"]
	if name == "" {
		return nil, "", "no profile registered in this conf — set one with --profile <name> --status-quo"
	}
	keys, _, ok := qelib.ProfileResolve(name)
	if !ok {
		return nil, name, "profile " + fmt.Sprintf("%q", name) + " does not resolve (deleted? renamed?) — cannot compare"
	}
	return keys, name, ""
}

// actProfileDiff: `--vm x --profile-diff` — QE-111 drift detection.
// Read-only query; rc is always 0 when the comparison could run
// (drift is legitimate customization, not an error — the DATA says
// whether it exists).
func actProfileDiff() int {
	conf := confKV()
	prof, name, why := profileForVM(conf)
	if prof == nil {
		if cli.outFmt == "json" {
			emitFail("vm.profile-diff", "NO_PROFILE", why)
		} else {
			fmt.Println("ERROR! " + why)
		}
		return 1
	}
	rows := evalProfileDrift(conf, prof)
	drifted := driftedKeys(rows)
	if cli.outFmt == "json" {
		emitOK("vm.profile-diff", map[string]any{
			"conf": cli.vmConf, "profile": name,
			"drifted": len(drifted), "rows": rows,
		})
		return 0
	}
	fmt.Printf("Profile comparison for %s (profile %q):\n", cli.vmConf, name)
	if len(rows) == 0 {
		fmt.Println("  (no hardware keys in conf or profile)")
	}
	for _, r := range rows {
		switch r.Kind {
		case "override":
			fmt.Printf("  ✗ %-12s conf=%q profile=%q — drifted\n", r.Key, r.Conf, r.Profile)
		case "match":
			fmt.Printf("  ✓ %-12s %q (matches profile)\n", r.Key, r.Conf)
		case "conf-only":
			fmt.Printf("  + %-12s %q (customization — profile has no default)\n", r.Key, r.Conf)
		case "profile-default":
			fmt.Printf("  · %-12s %q (inherited from profile)\n", r.Key, r.Profile)
		}
	}
	if len(drifted) > 0 {
		fmt.Printf("Drift: %d key(s) differ from the profile — restore with --profile-restore\n", len(drifted))
	} else {
		fmt.Println("No drift — conf hardware matches the profile.")
	}
	return 0
}

// actProfileRestore: `--vm x --profile-restore` — QE-112. Removes the
// drifted (override) keys from the conf so the profile defaults take
// over again — the conf-wins merge makes deletion exactly the restore
// semantic. Surgical, style-preserving: only the drifted key lines
// are dropped, comments and every other byte survive. Honors
// --dry-run with the QE-021 plan shape.
func actProfileRestore() int {
	conf := confKV()
	prof, name, why := profileForVM(conf)
	if prof == nil {
		if cli.outFmt == "json" {
			emitFail("vm.profile-restore", "NO_PROFILE", why)
		} else {
			fmt.Println("ERROR! " + why)
		}
		return 1
	}
	rows := evalProfileDrift(conf, prof)
	drifted := driftedKeys(rows)
	if len(drifted) == 0 {
		if cli.outFmt == "json" {
			emitOK("vm.profile-restore", map[string]any{
				"conf": cli.vmConf, "profile": name, "restored": []string{},
				"note": "no drift — nothing to restore",
			})
		} else {
			fmt.Println(" - No drift — conf already matches profile " + fmt.Sprintf("%q", name) + ".")
		}
		return 0
	}
	if cli.dryRunFlag {
		if cli.outFmt == "json" {
			emitOK("vm.profile-restore", map[string]any{
				"conf": cli.vmConf, "profile": name, "dryRun": true,
				"plan":    "remove drifted keys so profile defaults apply",
				"restore": drifted,
			})
		} else {
			fmt.Printf("DRY-RUN — would remove %d drifted key(s) from %s: %s\n",
				len(drifted), cli.vmConf, strings.Join(drifted, ", "))
		}
		return 0
	}
	b, err := os.ReadFile(cli.vmConf)
	if err != nil {
		if cli.outFmt == "json" {
			emitFail("vm.profile-restore", "not_found", cli.vmConf+" not found.")
		} else {
			fmt.Println("ERROR! " + cli.vmConf + " not found.")
		}
		return 1
	}
	remove := map[string]bool{}
	for _, k := range drifted {
		remove[k] = true
	}
	var kept []string
	var removed []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		k := strings.TrimSpace(strings.SplitN(l, "=", 2)[0])
		if remove[k] {
			removed = append(removed, k)
			continue
		}
		kept = append(kept, l)
	}
	if err := os.WriteFile(cli.vmConf, []byte(strings.Join(kept, "\n")+"\n"), 0o644); err != nil {
		if cli.outFmt == "json" {
			emitFail("vm.profile-restore", "write_failed", err.Error())
		} else {
			fmt.Println("ERROR! could not write " + cli.vmConf + ": " + err.Error())
		}
		return 1
	}
	if cli.outFmt == "json" {
		emitOK("vm.profile-restore", map[string]any{
			"conf": cli.vmConf, "profile": name, "restored": removed,
		})
	} else {
		fmt.Printf(" - Restored %d key(s) to profile %q defaults: %s\n",
			len(removed), name, strings.Join(removed, ", "))
	}
	return 0
}
