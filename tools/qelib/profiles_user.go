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
