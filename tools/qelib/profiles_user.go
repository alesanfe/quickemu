package qelib

// profiles_user.go — QE-05 user-defined reusable hardware profiles.
// Built-in profiles (sys.go profileDefaults) ship with the binary; a
// user profile is a plain key=value conf fragment in
// $XDG_CONFIG_HOME/quickemu/profiles/<name>.conf capturing the
// hardware shape of a tuned VM so it can stamp new ones. User
// profiles shadow built-ins of the same name — the user's own tuning
// always wins, and deleting the file restores the built-in.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ProfileDir: $XDG_CONFIG_HOME/quickemu/profiles.
func ProfileDir() string {
	return filepath.Join(XDGConfig(), "quickemu", "profiles")
}

// ProfileNameValid: filename-safe lowercase id — the name joins a
// path, so separators, traversal and leading dashes are refused
// outright (same contract as plugin names).
func ProfileNameValid(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case r == '-' && i > 0:
		default:
			return false
		}
	}
	return true
}

// profilePath: the user-profile file for name, or "" when the name
// can never be one (invalid names must not touch the filesystem).
func profilePath(name string) string {
	if !ProfileNameValid(name) {
		return ""
	}
	return filepath.Join(ProfileDir(), name+".conf")
}

// parseProfileConf: lenient key=value parse — malformed lines are
// skipped rather than fatal (a hand-edited profile must not break
// every launch), matching the conf parser's own tolerance.
func parseProfileConf(body string) map[string]string {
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
		k := strings.TrimSpace(kv[0])
		v := strings.Trim(strings.TrimSpace(kv[1]), `"'`)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	return out
}

// UserProfile loads the user-defined profile name — nil,false when it
// does not exist. Invalid names never exist by construction.
func UserProfile(name string) (map[string]string, bool) {
	p := profilePath(name)
	if p == "" {
		return nil, false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	m := parseProfileConf(string(b))
	if len(m) == 0 {
		return nil, false
	}
	return m, true
}

// ProfileResolve: user profile first, built-in fallback — the single
// resolution entry point both launch (applyPresets) and the CLI
// (profile verbs) share so the shadowing contract holds everywhere.
func ProfileResolve(name string) (m map[string]string, userDefined bool, ok bool) {
	if m, yes := UserProfile(name); yes {
		return m, true, true
	}
	if m, yes := ProfileDefaults(name); yes {
		return m, false, true
	}
	return nil, false, false
}

// ProfileEntry: one row of the --profile-list inventory.
type ProfileEntry struct {
	Name        string
	UserDefined bool
	Keys        map[string]string
}

// ProfileList: every resolvable profile, user shadows built-in in the
// listing exactly like resolution does.
func ProfileList() []ProfileEntry {
	seen := map[string]bool{}
	var out []ProfileEntry
	dir := ProfileDir()
	if ents, err := os.ReadDir(dir); err == nil {
		names := []string{}
		for _, e := range ents {
			if n := strings.TrimSuffix(e.Name(), ".conf"); n != e.Name() && ProfileNameValid(n) {
				names = append(names, n)
			}
		}
		sort.Strings(names)
		for _, n := range names {
			if m, ok := UserProfile(n); ok {
				out = append(out, ProfileEntry{Name: n, UserDefined: true, Keys: m})
				seen[n] = true
			}
		}
	}
	builtins := make([]string, 0, len(profileDefaults))
	for n := range profileDefaults {
		builtins = append(builtins, n)
	}
	sort.Strings(builtins)
	for _, n := range builtins {
		if seen[n] {
			continue
		}
		cp := map[string]string{}
		for k, v := range profileDefaults[n] {
			cp[k] = v
		}
		out = append(out, ProfileEntry{Name: n, UserDefined: false, Keys: cp})
	}
	return out
}

// SaveProfile writes the user profile atomically (tmp+rename in the
// same dir) with the directory auto-created. Keys are emitted sorted
// for stable diffs.
func SaveProfile(name string, keys map[string]string) error {
	p := profilePath(name)
	if p == "" {
		return fmt.Errorf("invalid profile name %q", name)
	}
	if len(keys) == 0 {
		return fmt.Errorf("profile %q would be empty", name)
	}
	// QE-108 fail-closed at write time: an invalid profile must never
	// reach disk, because apply time is the worst moment to discover
	// it — the VM half-creates and the user blames the wrong layer.
	if issues := ProfileValidate(keys); len(issues) > 0 {
		return fmt.Errorf("profile %q is invalid: %s", name, strings.Join(issues, "; "))
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	ks := make([]string, 0, len(keys))
	for k := range keys {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	var sb strings.Builder
	for _, k := range ks {
		fmt.Fprintf(&sb, "%s=\"%s\"\n", k, keys[k])
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(sb.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// DeleteProfile removes a user profile — exists=false means there was
// nothing to remove (idempotent-success semantics live at the CLI
// layer, not here).
func DeleteProfile(name string) (exists bool, err error) {
	p := profilePath(name)
	if p == "" {
		return false, fmt.Errorf("invalid profile name %q", name)
	}
	err = os.Remove(p)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// ProfileHardwareKeys: the canonical whitelist of hardware-shape keys
// a profile may carry (QE-108) — the single source both quickemu-cli
// (--profile-save capture) and validation consume, so a key can never
// be capturable-but-invalid or valid-but-uncapturable. Data keys
// (disk/iso/paths) and runtime knobs (ports/monitor) are deliberately
// absent: a profile stamps hardware, never a machine identity.
var ProfileHardwareKeys = []string{
	"guest_os", "ram", "cpu_cores", "cpu_model", "video", "display",
	"network", "tpm", "secureboot", "balloon", "sound_card",
	"usb_redir", "cpu-pinning", "machine",
}

// ProfileValidate checks a profile keyset for sanity (QE-108). The
// returned issues are human-readable strings; empty means valid.
// Strictly-typed keys (sizes, integers, booleans) are validated
// against their real parsers — the same ones the launcher will use —
// so a profile that validates here cannot explode at apply time.
// Free-string keys are bounded in length and stripped of control
// characters: profiles land inside .conf files and a malicious or
// corrupt value must not smuggle conf syntax.
func ProfileValidate(keys map[string]string) []string {
	known := map[string]bool{}
	for _, k := range ProfileHardwareKeys {
		known[k] = true
	}
	var issues []string
	ks := make([]string, 0, len(keys))
	for k := range keys {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	for _, k := range ks {
		v := keys[k]
		if !known[k] {
			issues = append(issues, fmt.Sprintf("%s: not a hardware-profile key — profiles carry only %v", k, ProfileHardwareKeys))
			continue
		}
		for _, r := range v {
			if r < 0x20 || r == 0x7f {
				issues = append(issues, k+": control characters are not allowed in profile values")
				break
			}
		}
		if len(v) > 256 {
			issues = append(issues, k+": value exceeds 256 characters")
		}
		switch k {
		case "ram":
			if MemMB(v) <= 0 {
				issues = append(issues, "ram: must be a memory size like 4G or 2048M, got "+strconv.Quote(v))
			}
		case "cpu_cores":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 512 {
				issues = append(issues, "cpu_cores: must be an integer 1-512, got "+strconv.Quote(v))
			}
		case "tpm", "secureboot", "balloon":
			if v != "true" && v != "false" {
				issues = append(issues, k+": must be true or false, got "+strconv.Quote(v))
			}
		case "cpu-pinning":
			for _, r := range v {
				if !(r >= '0' && r <= '9') && r != ',' && r != '-' && r != ' ' {
					issues = append(issues, "cpu-pinning: only digits, commas and dashes (e.g. 0-3,8), got "+strconv.Quote(v))
					break
				}
			}
		}
	}
	return issues
}

// ProfileExport renders a profile as a conf-format body (QE-105).
// User profiles export their file verbatim re-serialized; built-ins
// export their effective keyset so they double as starting templates.
// The bool reports whether the profile resolves at all.
func ProfileExport(name string) (body string, ok bool) {
	keys, _, resolves := ProfileResolve(name)
	if !resolves {
		return "", false
	}
	ks := make([]string, 0, len(keys))
	for k := range keys {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	var sb strings.Builder
	for _, k := range ks {
		fmt.Fprintf(&sb, "%s=\"%s\"\n", k, keys[k])
	}
	return sb.String(), true
}

// ProfileImport parses and validates a conf-format body and saves it
// as a user profile (QE-105). Validation is the same fail-closed gate
// as SaveProfile — an imported file is untrusted input by definition.
func ProfileImport(name string, body []byte) error {
	if !ProfileNameValid(name) {
		return fmt.Errorf("invalid profile name %q", name)
	}
	keys := parseProfileConf(string(body))
	if len(keys) == 0 {
		return fmt.Errorf("no key=value pairs found in the import")
	}
	return SaveProfile(name, keys)
}
