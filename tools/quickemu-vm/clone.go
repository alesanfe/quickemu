package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// autostartCreate: systemd user unit (autostart_create).
// cloneVm: clone_vm parity — sibling <name>.conf + new dir with the
// non-runtime files and a qcow2 backed by the source disk (default)
// or a full qemu-img convert copy (--full). Rollback on any failure.
func cloneVm(dir, name string, full bool, into string) int {
	// STO-04: --into redirects the clone into another pool root;
	// empty means the historical sibling-next-to-source behaviour.
	parent := filepath.Dir(dir)
	if into != "" {
		parent = into
	}
	newDir := filepath.Join(parent, name)
	conf := vmConfPath(dir)
	newConf := filepath.Join(parent, name+".conf")
	vmname := filepath.Base(dir)
	if conf != "" {
		vmname = strings.TrimSuffix(filepath.Base(conf), ".conf")
	}
	if _, err := os.Stat(newDir); err == nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s already exists.\n", name)
		return 1
	}
	if _, err := os.Stat(newConf); err == nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s already exists.\n", name)
		return 1
	}
	// Bash: ERROR! Stop ${VMNAME} before cloning. — a linked copy of a
	// live disk backs a mutating base and the conf rewrite races the
	// running instance.
	vmStoppedOrDie(dir, "cloning")
	if dryRun {
		return cloneVmDry(dir, name, full, newDir, newConf, vmname)
	}
	if err := os.MkdirAll(newDir, 0755); err != nil {
		die("CLONE_FAILED", err.Error())
	}
	rollback := func() {
		os.RemoveAll(newDir)
		os.Remove(newConf)
		fmt.Fprintf(os.Stderr, " - Clone aborted; removed partial %s.\n", name)
	}
	// Copy the config, rewriting references to the old VM directory.
	if conf != "" {
		if err := cloneConf(conf, newConf, vmname, name); err != nil {
			rollback()
			die("CLONE_FAILED", err.Error())
		}
	}
	disk := confDisk(dir)
	skip := func(base string) bool {
		if base == filepath.Base(disk) {
			return true
		}
		for _, suf := range []string{".pid", ".sock", ".socket", ".ports", ".log", ".sh",
			".spice", ".monitor", ".runtime.json", ".events.jsonl", ".paused",
			".lock", ".lock.shared", ".qmp"} {
			if strings.HasSuffix(base, suf) {
				return true
			}
		}
		return base == "ops" || base == "backups"
	}
	if err := cloneDirFiles(dir, newDir, name, skip); err != nil {
		rollback()
		die("CLONE_FAILED", err.Error())
	}
	if err := cloneDisk(disk, newDir, dir, full); err != nil {
		rollback()
		die(errCode(err), err.Error())
	}
	reportClone(disk, vmname, name, full)
	// qe_event "vm.cloned" — lands in the source's own event log.
	vmEvent(dir, vmname, "vm.cloned", map[string]any{"clone": name})
	okMap(map[string]any{"clone": newDir})
	return 0
}

// cloneVmDry validates the clone's externally visible preconditions and
// reports the identity/data operations without creating the destination.
func cloneVmDry(dir, name string, full bool, newDir, newConf, vmname string) int {
	disk := confDisk(dir)
	mode := "config-only"
	var diskBytes int64
	targetDisk := ""
	if st, err := os.Stat(disk); err == nil {
		luks := luksImgArgs(disk) != nil
		if luks && !full {
			die("CLONE_FAILED", "linked clone of a LUKS-encrypted disk is not supported — rerun with --full for a byte-identical encrypted copy")
		}
		// cloneDisk probes qemu-img before choosing the copy path, so the
		// dry precondition must match even though a full LUKS clone is
		// conceptually just a byte copy of ciphertext.
		if _, err := exec.LookPath("qemu-img"); err != nil {
			die("NO_QEMU_IMG", "qemu-img not found on PATH")
		}
		diskBytes = st.Size()
		targetDisk = filepath.Join(newDir, filepath.Base(disk))
		if full {
			mode = "full"
		} else {
			mode = "linked"
		}
	}
	data := map[string]any{
		"vm":         vmname,
		"clone":      newDir,
		"conf":       newConf,
		"mode":       mode,
		"full":       full,
		"sourceDisk": disk,
	}
	if targetDisk != "" {
		data["targetDisk"] = targetDisk
		data["diskBytes"] = diskBytes
	}
	lines := []string{" - Would clone " + vmname + " to " + name + " (" + mode + ")"}
	switch mode {
	case "config-only":
		lines = append(lines, " - no source disk image found; only configuration and non-runtime files would be copied")
	case "full":
		lines = append(lines, " - disk would be copied independently to "+targetDisk)
	default:
		lines = append(lines, " - disk would use the source image as a backing file: "+disk)
	}
	lines = append(lines, " - no destination files were created")
	return dryOK(data, lines...)
}

// cloneConf copies the conf, rewriting "<src>/" path references to the
// clone's name.
func cloneConf(conf, newConf, vmname, name string) error {
	b, err := os.ReadFile(conf)
	if err != nil {
		return err
	}
	b = []byte(strings.ReplaceAll(string(b), vmname+"/", name+"/"))
	return os.WriteFile(newConf, b, 0644)
}

// cloneDirFiles copies every non-runtime entry of dir into newDir —
// skipping the clone artifacts themselves (when they land inside the
// source dir) and dotfiles (Bash's `*` glob never matches them).
func cloneDirFiles(dir, newDir, name string, skip func(string) bool) error {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.Name() == name || e.Name() == name+".conf" || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if skip(e.Name()) {
			continue
		}
		src := filepath.Join(dir, e.Name())
		dst := filepath.Join(newDir, e.Name())
		var err error
		if e.IsDir() {
			err = cpDir(src, dst)
		} else {
			info, _ := e.Info()
			err = cpFile(src, dst, info.Mode())
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// cloneDiskError carries the die() code for a failed qemu-img lookup.
type cloneDiskError struct{ code string }

func (e cloneDiskError) Error() string { return "qemu-img not found" }

func errCode(err error) string {
	if ce, ok := err.(cloneDiskError); ok {
		return ce.code
	}
	return "CLONE_FAILED"
}

// cloneDisk: qemu-img convert for --full, else a qcow2 backed by the
// source. A missing disk is not an error — the clone is config-only.
func cloneDisk(disk, newDir, dir string, full bool) error {
	if _, err := os.Stat(disk); err != nil {
		return nil
	}
	qi, qerr := exec.LookPath("qemu-img")
	if qerr != nil {
		return cloneDiskError{"NO_QEMU_IMG"}
	}
	dst, _ := filepath.Abs(filepath.Join(newDir, filepath.Base(disk)))
	srcAbs, _ := filepath.Abs(disk)
	// STO-05: qemu-img cannot chain an encrypted base (-b) and convert
	// would silently emit an *unencrypted* copy. A byte copy preserves
	// the ciphertext exactly — the .key sidecar already travelled with
	// cloneDirFiles, so a --full clone keeps the same LUKS key.
	if luksImgArgs(disk) != nil {
		if !full {
			return fmt.Errorf("linked clone of a LUKS-encrypted disk is not supported — rerun with --full for a byte-identical encrypted copy")
		}
		st, _ := os.Stat(srcAbs)
		return cpFile(srcAbs, dst, st.Mode())
	}
	fmt_ := confGet(dir, "disk_format")
	if fmt_ == "" {
		fmt_ = "qcow2"
	}
	if full {
		return execCommand(qi, "convert", "-O", fmt_, srcAbs, dst).Run()
	}
	return execCommand(qi, "create", "-f", "qcow2", "-b", srcAbs, "-F", fmt_, dst).Run()
}

// reportClone prints the outcome line — full copy, shared backing,
// or config-only when the source had no disk.
func reportClone(disk, vmname, name string, full bool) {
	if _, err := os.Stat(disk); err != nil {
		infof(" - Cloned %s to %s (config only; no disk image found).\n", vmname, name)
		return
	}
	if full {
		infof(" - Cloned %s to %s (full disk copy).\n", vmname, name)
	} else {
		infof(" - Cloned %s to %s (shared backing disk).\n", vmname, name)
	}
}
