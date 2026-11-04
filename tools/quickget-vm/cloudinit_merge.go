package main

import (
	"fmt"
	"gopkg.in/yaml.v3"
	"strings"
)

// cloudinit_merge.go: YAML doc merge/inspect — overlay union,
// user-list merging, redaction and the seed diff preview.

func parseCloudDoc(doc, what string) (map[string]any, error) {
	var v any
	if err := yaml.Unmarshal([]byte(doc), &v); err != nil {
		return nil, fmt.Errorf("%s: not valid YAML: %v", what, err)
	}
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return nil, fmt.Errorf("%s: top level must be a YAML mapping", what)
	}
	return m, nil
}

// toStringList normalises a YAML list node to a string slice for the
// union merge; non-list values pass through unchanged (user wins as a
// plain override).
func toStringList(v any) []string {
	l, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(l))
	for _, e := range l {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// unionKeys joins two ssh_authorized_keys lists, keeping base order and
// dropping duplicates — a key the base template and the user-data both
// carry must not appear twice.
func unionKeys(base, overlay any) any {
	bl, ol := toStringList(base), toStringList(overlay)
	if bl == nil || ol == nil {
		return overlay
	}
	seen := map[string]bool{}
	out := make([]any, 0, len(bl)+len(ol))
	for _, k := range append(append([]string{}, bl...), ol...) {
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

// mergeUsers merges two users[] lists by name: an overlay entry whose
// name matches a base entry wins field-for-field (except
// ssh_authorized_keys, which unions); unmatched overlay users append.
func mergeUsers(base, overlay any) any {
	bl, okB := base.([]any)
	ol, okO := overlay.([]any)
	if !okB || !okO {
		return overlay
	}
	pos := map[string]int{}
	for i, e := range bl {
		if m, ok := e.(map[string]any); ok {
			if n, ok := m["name"].(string); ok {
				pos[n] = i
			}
		}
	}
	for _, e := range ol {
		om, ok := e.(map[string]any)
		if !ok {
			continue
		}
		n, _ := om["name"].(string)
		i, found := pos[n]
		if !found {
			pos[n] = len(bl)
			bl = append(bl, e)
			continue
		}
		bm, ok := bl[i].(map[string]any)
		if !ok {
			bl[i] = e
			continue
		}
		for k, v := range om {
			if k == "ssh_authorized_keys" {
				bm[k] = unionKeys(bm[k], v)
				continue
			}
			bm[k] = v
		}
	}
	return bl
}

// Merge contract (documented for users): the generated base template is
// overlaid with the user's user-data file, top-level key by top-level
// key. The user wins on any scalar/map/list key — the two exceptions
// that MERGE rather than replace are:
//   - users: entries merge by `name` (per-field user wins), and inside a
//     merged user ssh_authorized_keys unions
//   - ssh_authorized_keys at top level: unions
//
// Everything else (packages, runcmd, hostname, timezone, locale,
// write_files, network…) REPLACES the generated value — never merged.
func mergeCloudConfig(base, overlay string) (string, error) {
	b, err := parseCloudDoc(base, "generated user-data")
	if err != nil {
		return "", err
	}
	u, err := parseCloudDoc(overlay, "user-data")
	if err != nil {
		return "", err
	}
	for k, v := range u {
		switch k {
		case "users":
			b[k] = mergeUsers(b[k], v)
		case "ssh_authorized_keys":
			b[k] = unionKeys(b[k], v)
		default:
			b[k] = v
		}
	}
	out, err := yaml.Marshal(b)
	if err != nil {
		return "", fmt.Errorf("user-data: could not re-serialize: %v", err)
	}
	return "#cloud-config\n" + string(out), nil
}

// userDataWithOverlay builds the final user-data: the generated base
// plus the --user-data overlay merge (validation runs on the overlay
// BEFORE it can influence the seed).
func diffSeedDocs(oldDoc, newDoc string) string {
	oldL := strings.Split(strings.TrimRight(oldDoc, "\n"), "\n")
	newL := strings.Split(strings.TrimRight(newDoc, "\n"), "\n")
	set := map[string]int{}
	for _, l := range oldL {
		set[l]++
	}
	var out []string
	for _, l := range newL {
		if set[l] > 0 {
			set[l]--
			continue
		}
		out = append(out, "+"+l)
	}
	set = map[string]int{}
	for _, l := range newL {
		set[l]++
	}
	var removed []string
	for _, l := range oldL {
		if set[l] > 0 {
			set[l]--
			continue
		}
		removed = append(removed, "-"+l)
	}
	if len(out) == 0 && len(removed) == 0 {
		return ""
	}
	body := strings.Join(append(removed, out...), "\n")
	return redactSeedYAML(body)
}

// seedSubcommand implements `quickget-vm seed <vmdir> [seed-flags]
// [--regen-seed]`: write user-data/meta-data (+ optional
// network-config), build seed.iso and record it in the vmdir's .conf.
// Overwriting an existing seed requires --regen-seed and prints the
// redacted diff first.
