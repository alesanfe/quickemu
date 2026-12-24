// tools/quickemu-launch/conf_parse.go: VM .conf/.toml parsing + conf key helpers (Conf type)
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

// qemuOptEsc: QEMU option lists split on ',' — a conf path or name
// containing a comma would otherwise inject bogus options
// (file=d,ro=on opens "d"; hostname=x,hostfwd=... adds a forward).
// QEMU's documented escape inside option strings is ',,'.
func qemuOptEsc(v string) string {
	return strings.ReplaceAll(v, ",", ",,")
}

// applyEnvOverrides merges the CLI QE_CONF_OVERRIDES JSON object into
// the parsed conf. This internal transport replaces the historical
// .<vm>.cli.conf merge file: dry-run must not even transiently write a
// derivative config, and real launches do not need one either. Values
// keep the same quote/control rejection as the old file rendering.
func applyEnvOverrides(c Conf) Conf {
	raw := os.Getenv("QE_CONF_OVERRIDES")
	if raw == "" {
		return c
	}
	var over map[string]string
	if err := json.Unmarshal([]byte(raw), &over); err != nil {
		fmt.Fprintln(os.Stderr, "WARNING: invalid QE_CONF_OVERRIDES JSON - ignored:", err)
		return c
	}
	for k, v := range over {
		valid := k != ""
		for i := 0; i < len(k); i++ {
			ch := k[i]
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
				(ch >= '0' && ch <= '9') || ch == '_' {
				continue
			}
			valid = false
			break
		}
		if !valid {
			fmt.Fprintln(os.Stderr, "WARNING: override key is not a valid conf key - ignored")
			continue
		}
		if strings.ContainsRune(v, '"') || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			fmt.Fprintln(os.Stderr, "WARNING: override", k, "contains quote/control characters - ignored")
			continue
		}
		c[k] = v
	}
	return c
}

// consumeEnvOverrides merges the internal transport exactly once and
// scrubs it from the process environment: QEMU and helper daemons must
// not inherit a launcher-internal control channel they never consume.
func consumeEnvOverrides(c Conf) Conf {
	merged := applyEnvOverrides(c)
	os.Unsetenv("QE_CONF_OVERRIDES")
	return merged
}

func parseConf(path string) Conf {
	if strings.HasSuffix(path, ".toml") {
		return parseTomlConf(path)
	}
	c := Conf{}
	b, err := os.ReadFile(path)
	if err != nil {
		return c
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kv := strings.SplitN(line, "=", 2)
		if len(kv) != 2 {
			continue
		}
		v := strings.Trim(strings.TrimSpace(kv[1]), `"'`)
		c[strings.TrimSpace(kv[0])] = v
	}
	return c
}

func (c Conf) get(k, def string) string {
	if v, ok := c[k]; ok && v != "" {
		return v
	}
	return def
}

// parseTomlConf loads a .toml VM config via BurntSushi/toml — the same
// library quickemu-toml wraps (Bash toml.sh parity). The flat config
// model keeps scalar top-level keys only; nested tables/arrays are
// ignored with the same warning as loader.sh.
func parseTomlConf(path string) Conf {
	c := Conf{}
	var doc map[string]any
	if _, err := toml.DecodeFile(path, &doc); err != nil {
		return c
	}
	for k, v := range doc {
		// QE-060/061: [[share]] tables decode as []map[string]any —
		// flatten into share_dirs/share_tags/share_in_dirs before the
		// generic nested-key warning fires.
		if k == "share" {
			flattenShares(c, v)
			continue
		}
		switch x := v.(type) {
		case string:
			c[k] = x
		case bool:
			if x {
				c[k] = "true"
			}
		case int64, float64:
			c[k] = fmt.Sprintf("%v", x)
		case []any:
			// TOML array -> bash-array literal so confList parses both.
			parts := make([]string, 0, len(x))
			for _, e := range x {
				parts = append(parts, fmt.Sprintf("%q", fmt.Sprint(e)))
			}
			c[k] = "(" + strings.Join(parts, " ") + ")"
		default:
			fmt.Fprintf(os.Stderr, "WARNING! Ignoring nested TOML key %q (flat config model).\n", k)
		}
	}
	return c
}

// flattenShares: [[share]] path="..." tag="..." direction="in|out"
// accumulates into space-separated flat keys (matching what a plain
// .conf writes by hand). direction="in" is the QE-061 guest→host
// inbox; anything else is a host→guest share. Accepts either decode
// shape ([]map[string]any from BurntSushi, []any in tests).
func flattenShares(c Conf, v any) {
	var arr []any
	switch t := v.(type) {
	case []map[string]any:
		for _, m := range t {
			arr = append(arr, m)
		}
	case []any:
		arr = t
	default:
		fmt.Fprintf(os.Stderr, "WARNING! Ignoring malformed share key (flat config model).\n")
		return
	}
	for _, e := range arr {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		path, _ := m["path"].(string)
		if path == "" {
			fmt.Fprintf(os.Stderr, "WARNING! [[share]] without path — ignored.\n")
			continue
		}
		if dir, _ := m["direction"].(string); dir == "in" {
			c["share_in_dirs"] = strings.TrimSpace(c["share_in_dirs"] + " " + path)
			continue
		}
		c["share_dirs"] = strings.TrimSpace(c["share_dirs"] + " " + path)
		if tag, _ := m["tag"].(string); tag != "" {
			c["share_tags"] = strings.TrimSpace(c["share_tags"] + " " + tag)
		}
	}
}

// dotdir: Bash launches with cwd=vmdir so artifacts render as ./name —
// emit the same prefix when the conf sits in the current directory.
func dotdir(dir string) string {
	if dir == "." {
		return "./"
	}
	return dir + "/"
}

// vmDir: Bash vm_identify parity — runtime state (pidfile, sockets,
// .ports, .log, .runtime.json, locks) lives in the disk's directory:
// dirname(disk_img) resolved against the conf directory for relative
// paths. With no disk_img configured the quickget convention applies:
// a per-VM directory named after the conf, alongside it.
// cliName: historical CLI releases materialized flag overrides as a
// hidden ".<name>.cli.conf" next to the original. The JSON env transport
// no longer writes that file, but keep recognizing leftover/manual copies:
// they are launch artifacts, not a second VM identity. Everything derived
// from the conf basename (pid, sockets, .ports, -name, locks) must stay
// anchored to <name>, or `--vm x.conf --display none` orphans every later
// x.conf command (status=stopped, stop unreachable, duplicate-start until
// QEMU's disk lock catches it).
func cliName(base string) string {
	if n := strings.TrimPrefix(base, "."); n != base && strings.HasSuffix(n, ".cli") {
		return strings.TrimSuffix(n, ".cli")
	}
	return base
}

func vmDir(conf Conf, confPath string) string {
	dir := filepath.Dir(confPath)
	name := cliName(strings.TrimSuffix(filepath.Base(confPath), filepath.Ext(confPath)))
	if d := strings.TrimSpace(conf.get("disk_img", "")); d != "" {
		if filepath.IsAbs(d) {
			return filepath.Dir(d)
		}
		// Relative disk_img must stay inside the conf dir — "../x"
		// would scatter .pid/.sock/.ports outside the VM tree, and
		// diverge from the CLI's vmdir() which clamps the same way.
		j := filepath.Join(dir, d)
		if rel, err := filepath.Rel(dir, j); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return filepath.Dir(j)
		}
	}
	return filepath.Join(dir, name)
}

// confOn: quickemu conf booleans are "on" (with "true"/"yes"/"1"
// tolerated — "1" is a common shell-style spelling and at least one
// producer emitted it, silently disabling keep_media and leaving
// macOS guests without RecoveryImage).
func confOn(c Conf, key string) bool {
	v := c.get(key, "")
	return v == "on" || v == "true" || v == "yes" || v == "1"
}
