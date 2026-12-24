package main

// convert.go — QE-09 standalone disk format conversion. The compact
// verb already converts qcow2→qcow2 internally; this is the general
// cross-format operation the storage epic requires on its own.
//
// Contract:
//
//	quickemu-vm convert <vmdir> <target-format>
//
// target ∈ qcow2/raw/vmdk/vdi/vhdx/qed. The converted image is a NEW
// file beside the source (never in-place: the original stays intact
// as the user's rollback), the conf repoints disk_img/disk_format
// only after a successful conversion, and a partial target is always
// removed. Fail-closed edges:
//
//   - LUKS sources are refused outright: cross-format conversion
//     silently writes plaintext (qcow2 LUKS is a qcow2 feature), and
//     re-encrypting in one pass is a UX decision the user must make
//     consciously — decrypt/rekey workflows already exist.
//   - same-format requests are refused pointing at compact.
//   - an existing target is never clobbered.
//   - a backing-chained source flattens into the target; the plan
//     says so because the rollback copy semantics change.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// convertFormats: the qemu-img -O formats supported as targets.
// qcow2 is kept even though same-format is refused — it is the
// correct target for raw/vmdk/vdi sources.
var convertFormats = map[string]bool{
	"qcow2": true, "raw": true, "vmdk": true,
	"vdi": true, "vhdx": true, "qed": true,
}

// convertTargetPath derives the target image path: source basename
// with the extension swapped for the target format.
func convertTargetPath(disk, target string) string {
	ext := filepath.Ext(disk)
	return strings.TrimSuffix(disk, ext) + "." + target
}

// convertProbe inspects the source with qemu-img — backing chain and
// virtual size feed the plan. Tolerates probe failure on the real
// path (qemu-img convert fails with its own error), but the planner
// requires it: the backing fact is part of what the user signs off.
func convertProbe(disk string) (backing string, virtBytes int64, err error) {
	out, err := execCommand("qemu-img", "info", "--output=json", disk).Output()
	if err != nil {
		return "", 0, err
	}
	var qi struct {
		BackingFilename string `json:"backing-filename"`
		VirtualSize     int64  `json:"virtual-size"`
	}
	if json.Unmarshal(out, &qi) == nil {
		backing = qi.BackingFilename
		virtBytes = qi.VirtualSize
	}
	return backing, virtBytes, nil
}

// rewriteConfDisk repoints disk_img/disk_format in the conf at the
// converted image. An explicit disk_img keeps its original spelling
// with the extension swapped; an implicit one (absent key) stays
// implicit — writing disk_format alone retargets the default
// disk.<format> lookup. Keys present are rewritten in place, missing
// ones append; every other byte of the conf is preserved verbatim.
func rewriteConfDisk(conf, newImgVal, target string) error {
	b, err := os.ReadFile(conf)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	seenImg, seenFmt := false, false
	for i, l := range lines {
		k := strings.SplitN(l, "=", 2)[0]
		switch strings.TrimSpace(k) {
		case "disk_img":
			lines[i] = `disk_img="` + newImgVal + `"`
			seenImg = true
		case "disk_format":
			lines[i] = `disk_format="` + target + `"`
			seenFmt = true
		}
	}
	if !seenFmt {
		lines = append(lines, `disk_format="`+target+`"`)
	}
	if !seenImg && newImgVal != "" {
		lines = append(lines, `disk_img="`+newImgVal+`"`)
	}
	return os.WriteFile(conf, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func opConvert(dir string, args []string) int {
	target := ""
	if len(args) > 2 {
		target = strings.ToLower(strings.TrimSpace(args[2]))
	}
	if !convertFormats[target] {
		valid := []string{}
		for f := range convertFormats {
			valid = append(valid, f)
		}
		die("INVALID_ARGS", "convert needs a target format ("+strings.Join(valid, ", ")+")")
	}
	vmStoppedOrDie(dir, "converting its disk")
	disk := confDisk(dir)
	shown := disk
	if shown == "" {
		shown = "disk_img"
	}
	if _, err := os.Stat(disk); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s not found.\n", shown)
		return 1
	}
	srcFmt := confGet(dir, "disk_format")
	if srcFmt == "" {
		srcFmt = "qcow2"
	}
	if srcFmt == target {
		die("INVALID_ARGS", disk+" is already "+target+" — use disk-compact to reclaim space instead")
	}
	if _, err := os.Stat(disk + ".key"); err == nil {
		die("CONVERT_LUKS", disk+": cross-format conversion of a LUKS-encrypted disk would write "+
			"plaintext — decrypt/rekey workflows exist for the explicit path")
	}
	out := convertTargetPath(disk, target)
	if _, err := os.Stat(out); err == nil {
		die("CONVERT_EXISTS", out+" already exists — move or remove it before converting")
	}
	conf := vmConfPath(dir)
	backing, virtBytes, probeErr := convertProbe(disk)
	if dryRun {
		if _, err := exec.LookPath("qemu-img"); err != nil {
			die("NO_QEMU_IMG", "qemu-img not found on PATH")
		}
		if probeErr != nil {
			die("VERIFY_FAILED", "cannot inspect "+disk+" before conversion: "+probeErr.Error())
		}
		data := map[string]any{
			"disk": disk, "sourceFormat": srcFmt, "targetFormat": target,
			"target": out, "virtualBytes": virtBytes,
			"backingFlattened": backing != "", "confUpdate": conf,
		}
		lines := []string{" - Would convert " + disk + " (" + srcFmt + ") to " + out + " (" + target + ")."}
		if backing != "" {
			lines = append(lines, "             The backing chain via "+backing+" would flatten into the target.")
		}
		lines = append(lines,
			"             The conf would repoint disk_img/disk_format only after a successful conversion;",
			"             the original image is kept untouched. No disk bytes or metadata were changed.")
		return dryOK(data, lines...)
	}
	if err := execCommand("qemu-img", "convert", "-O", target, disk, out).Run(); err != nil {
		os.Remove(out)
		fmt.Fprintln(os.Stderr, "ERROR! Failed to convert "+disk+" to "+target+".")
		return 1
	}
	// Conf repoint: the explicit disk_img value keeps its spelling
	// with the extension swapped so relative/absolute style survives.
	newImgVal := ""
	if v := confGet(dir, "disk_img"); v != "" {
		ext := filepath.Ext(v)
		newImgVal = strings.TrimSuffix(v, ext) + "." + target
	}
	if conf != "" {
		if err := rewriteConfDisk(conf, newImgVal, target); err != nil {
			// The converted image is valid — a conf rewrite failure is
			// not worth destroying it over. Report both states plainly.
			fmt.Fprintln(os.Stderr, "ERROR! Converted image written to "+out+
				" but the conf update failed: "+err.Error())
			return 1
		}
	}
	info(" - Converted " + disk + " to " + out + " (" + target + ")")
	cname := filepath.Base(dir)
	if conf != "" {
		cname = strings.TrimSuffix(filepath.Base(conf), ".conf")
	}
	vmEvent(dir, cname, "vm.disk-converted", map[string]any{
		"sourceFormat": srcFmt, "targetFormat": target, "target": out,
	})
	okMap(map[string]any{
		"converted": disk, "target": out, "targetFormat": target,
		"backingFlattened": backing != "",
	})
	return 0
}
