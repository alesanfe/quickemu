// tools/quickemu-vm/vmutil.go: vm fs/config helpers + exec seam + profile presets
package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

func xdgData() string { return qelib.XDGData() }

// confGet: read a bare key="value" line from the VM's .conf.
// pathWithin: p resolves inside base (no '..' escape).
func pathWithin(base, p string) bool {
	rel, err := filepath.Rel(base, p)
	return err == nil && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// snapTagExists: snapshot_tag_exists parity — `qemu-img snapshot -l`
// output contains the tag as a whole field (grep -qw).
func snapTagExists(disk, tag string) bool {
	if disk == "" {
		return false
	}
	if _, err := os.Stat(disk); err != nil {
		return false
	}
	out, err := execCommand("qemu-img", "snapshot", "-l", "-U", disk).Output()
	if err != nil {
		return false
	}
	for _, f := range strings.Fields(string(out)) {
		if f == tag {
			return true
		}
	}
	return false
}

func confGet(dir, key string) string {
	conf := vmConfPath(dir)
	if conf == "" {
		return ""
	}
	f, err := os.Open(conf)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, key+"=") {
			return strings.Trim(strings.SplitN(line, "=", 2)[1], `"'`)
		}
	}
	return ""
}

// luksImgArgs: STO-05 — a <disk>.key sidecar marks a LUKS image;
// qemu-img subcommands that open it (check/resize) need the secret
// through --image-opts since they do not take -o. nil for plain disks.
func luksImgArgs(disk string) []string {
	key := disk + ".key"
	if _, err := os.Stat(key); err != nil {
		return nil
	}
	return []string{"--object", "secret,id=sec0,file=" + key,
		"--image-opts", "driver=qcow2,file.filename=" +
			strings.ReplaceAll(disk, ",", ",,") + ",encrypt.key-secret=sec0"}
}

func confDisk(dir string) string {
	conf := vmConfPath(dir)
	if conf == "" {
		return ""
	}
	f, err := os.Open(conf)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "disk_img=") {
			v := strings.SplitN(line, "=", 2)[1]
			v = strings.Trim(v, `\"'`)
			if filepath.IsAbs(v) {
				return v
			}
			// Bash resolves a relative disk_img against the conf's
			// directory (VMPATH) — VMDIR is derived from its dirname —
			// so '<vm>/disk.qcow2' in a sibling <vm>.conf lands inside
			// the VM dir. Ops act on the resolved path
			// (compact/resize/delete): keep it under the conf's dir or
			// the VM dir so '..' can't hit files outside the VM tree.
			base := filepath.Dir(conf)
			joined := filepath.Join(base, v)
			if !pathWithin(base, joined) && !pathWithin(dir, joined) {
				return ""
			}
			return joined
		}
	}
	return ""
}

// Command construction seam (ADR-0009): tests substitute stubs to
// observe/fake subprocesses. Restore via t.Cleanup; never t.Parallel
// while a stub is installed.
var execCommand = exec.Command

// ProfileDefaults mirrors vm_profile_defaults — conf overrides per preset.
func ProfileDefaults(name string) (map[string]string, error) {
	p, ok := qelib.ProfileDefaults(name)
	if !ok {
		return nil, fmt.Errorf("unknown profile %q", name)
	}
	return p, nil
}

// NetworkPreset mirrors vm_network_preset — maps preset name to network= value.
func NetworkPreset(name string) (string, error) {
	switch name {
	case "nat", "user":
		return "user", nil
	case "bridge":
		return "bridge", nil
	case "hostonly":
		return "host", nil
	case "isolated", "none":
		return "none", nil
	}
	return "", fmt.Errorf("unknown preset %q", name)
}
