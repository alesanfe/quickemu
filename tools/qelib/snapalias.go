// snapalias.go — SNAP-01 alias store: qcow2 internal snapshots carry
// their name inside the image table and qemu-img cannot rename it,
// so user-visible renames live in a sidecar map (internal tag →
// alias). Shared by quickemu-vm (list/rename/verify) and
// quickemu-cli (delvm/loadvm alias resolution on running VMs).
package qelib

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// SnapAliasFile: per-VM sidecar holding tag → alias.
func SnapAliasFile(dir string) string {
	return filepath.Join(dir, ".snapshot-aliases.json")
}

func SnapAliasRead(dir string) map[string]string {
	b, err := os.ReadFile(SnapAliasFile(dir))
	if err != nil {
		return nil
	}
	var m map[string]string
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

func SnapAliasWrite(dir string, m map[string]string) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(SnapAliasFile(dir), append(b, '\n'), 0o644)
}

// SnapAliasResolve: alias (or tag) → internal table tag. Unknown
// input passes through so QEMU/qemu-img errors stay honest.
func SnapAliasResolve(dir, tagOrAlias string) string {
	for tag, alias := range SnapAliasRead(dir) {
		if alias == tagOrAlias {
			return tag
		}
	}
	return tagOrAlias
}
