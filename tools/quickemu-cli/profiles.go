package main

// profiles.go — QE-05 user-defined reusable hardware profiles.
// Built-ins ship in qelib; users capture the hardware shape of a tuned
// VM with --profile-save and stamp future VMs with --profile <name>.
// Storage: $XDG_CONFIG_HOME/quickemu/profiles/<name>.conf — plain
// key=value conf fragments, user shadows built-in at resolution time.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// profileHardwareKeys aliases the canonical qelib list — the
// hardware shape of the VM, not its data (no disk/iso/paths) nor its
// runtime knobs (no ports/monitor). guest_os rides along because the
// built-in profiles set it and hardware choices (video, machine type
// implications) are meaningless without it.
var profileHardwareKeys = qelib.ProfileHardwareKeys

// actProfileList: inventory of every resolvable profile with its
// origin — user shadows built-in exactly like launch resolution does.
func actProfileList() int {
	entries := qelib.ProfileList()
	if cli.outFmt == "json" {
		rows := make([]map[string]any, 0, len(entries))
		for _, e := range entries {
			rows = append(rows, map[string]any{
				"name": e.Name, "userDefined": e.UserDefined, "keys": e.Keys,
			})
		}
		emitOK("host.profiles", map[string]any{"profiles": rows, "dir": qelib.ProfileDir()})
		return 0
	}
	fmt.Println("Hardware profiles:")
	for _, e := range entries {
		origin := "built-in"
		if e.UserDefined {
			origin = "user"
		}
		ks := make([]string, 0, len(e.Keys))
		for k := range e.Keys {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		pairs := make([]string, 0, len(ks))
		for _, k := range ks {
			pairs = append(pairs, k+"="+e.Keys[k])
		}
		fmt.Printf(" - %-16s (%s) %s\n", e.Name, origin, strings.Join(pairs, " "))
	}
	fmt.Println("User profiles live in " + qelib.ProfileDir())
	return 0
}

// actProfileSave: capture the current VM's hardware keys as a named
// user profile. VM-scope action — needs cli.vmConf.
func actProfileSave() int {
	name := cli.extra["profile-save"]
	if !qelib.ProfileNameValid(name) {
		return profileFail("host.profile-save", "INVALID_ARGS",
			"invalid profile name "+fmt.Sprintf("%q", name)+" — lowercase letters, digits and dashes only")
	}
	b, err := os.ReadFile(cli.vmConf)
	if err != nil {
		return profileFail("host.profile-save", "CONF_NOT_FOUND", cli.vmConf+": "+err.Error())
	}
	conf := parseConfLines(string(b))
	captured := map[string]string{}
	for _, k := range profileHardwareKeys {
		if v := conf[k]; v != "" {
			captured[k] = v
		}
	}
	if len(captured) == 0 {
		return profileFail("host.profile-save", "EMPTY_PROFILE",
			"no hardware keys found in "+cli.vmConf+" — a profile needs at least one")
	}
	if err := qelib.SaveProfile(name, captured); err != nil {
		return profileFail("host.profile-save", "PROFILE_SAVE_FAILED", err.Error())
	}
	if cli.outFmt == "json" {
		emitOK("host.profile-save", map[string]any{
			"profile": name, "keys": captured,
			"file": qelib.ProfileDir() + string(os.PathSeparator) + name + ".conf",
		})
	} else {
		fmt.Printf(" - Saved profile %q (%d keys) — apply with --profile %s on a new VM.\n", name, len(captured), name)
	}
	return 0
}

// actProfileDelete: remove a user profile. Built-ins are immutable —
// deleting one is a usage error that names the shadowing escape hatch.
func actProfileDelete() int {
	name := cli.extra["profile-delete"]
	if !qelib.ProfileNameValid(name) {
		return profileFail("host.profile-delete", "INVALID_ARGS",
			"invalid profile name "+fmt.Sprintf("%q", name))
	}
	exists, err := qelib.DeleteProfile(name)
	if err != nil {
		return profileFail("host.profile-delete", "PROFILE_DELETE_FAILED", err.Error())
	}
	if !exists {
		if _, userDefined, ok := qelib.ProfileResolve(name); ok && !userDefined {
			return profileFail("host.profile-delete", "PROFILE_BUILTIN",
				name+" is a built-in profile — shadow it by saving a user profile of the same name instead")
		}
		return profileFail("host.profile-delete", "PROFILE_NOT_FOUND", "no user profile named "+name)
	}
	if cli.outFmt == "json" {
		emitOK("host.profile-delete", map[string]any{"profile": name, "deleted": true})
	} else {
		fmt.Printf(" - Deleted user profile %q.\n", name)
	}
	return 0
}

// parseConfLines: the conf key=value shape the CLI needs here — same
// lenient tolerance as the launch parser (comments/skips).
func parseConfLines(body string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		kv := strings.SplitN(l, "=", 2)
		if len(kv) != 2 {
			continue
		}
		out[strings.TrimSpace(kv[0])] = strings.Trim(strings.TrimSpace(kv[1]), `"'`)
	}
	return out
}

func profileFail(cmd, code, msg string) int {
	if cli.outFmt == "json" {
		emitFail(cmd, code, msg)
	} else {
		fmt.Println("ERROR! " + msg)
	}
	return 1
}

// actProfileExport: serialize a profile (user or built-in) to stdout
// (QE-105) — conf format, re-importable verbatim or redirectable to a
// file. Built-ins export their effective keyset so they double as
// starting templates for customization.
func actProfileExport() int {
	name := cli.extra["profile-export"]
	body, ok := qelib.ProfileExport(name)
	if !ok {
		return profileFail("host.profile-export", "PROFILE_NOT_FOUND", "no profile named "+name)
	}
	fmt.Print(body)
	return 0
}

// actProfileImport: validate and install a conf-format profile file
// (QE-105). The profile name comes from the file's base name — it
// must satisfy the same lowercase-id contract as --profile-save, so
// a file called "Gaming Rig.conf" is refused rather than mangled.
// Validation is fail-closed inside qelib.SaveProfile: an invalid
// import never touches the profile directory.
func actProfileImport() int {
	src := cli.extra["profile-import"]
	b, err := os.ReadFile(src)
	if err != nil {
		return profileFail("host.profile-import", "READ_FAILED", src+": "+err.Error())
	}
	base := filepath.Base(src)
	base = strings.TrimSuffix(base, filepath.Ext(base))
	if !qelib.ProfileNameValid(base) {
		return profileFail("host.profile-import", "INVALID_ARGS",
			"profile name derived from filename "+fmt.Sprintf("%q", base)+" is invalid — rename the file to lowercase letters, digits and dashes")
	}
	if err := qelib.ProfileImport(base, b); err != nil {
		return profileFail("host.profile-import", "PROFILE_INVALID", err.Error())
	}
	if cli.outFmt == "json" {
		emitOK("host.profile-import", map[string]any{"profile": base, "imported": true})
	} else {
		fmt.Printf(" - Imported profile %q — apply with --profile %s on a new VM.\n", base, base)
	}
	return 0
}
