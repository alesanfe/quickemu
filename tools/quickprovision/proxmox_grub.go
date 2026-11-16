// proxmox_grub.go: post-prepare patch that adds console=ttyS0 to the
// automated-installation kernel line inside the rewritten ISO. The
// prepare-iso tool emits the entry without serial args (its audience
// is in iDRAC/IPMI), which would leave quickprovision's serial.log
// blind for the whole install — kernel args decide whether
// unconfigured.sh even sets serial=1 (80x24 terminal mode).
//
// The patch is an in-place extent overwrite, NOT an ISO rebuild:
// xorriso -map/-commit drops the El Torito catalog (UEFI boot dies
// with "DVD-ROM Not Found") and refuses to grow the image while
// -hfsplus is enabled. grub.cfg lives in a fixed-size extent, so the
// patched text is padded to the recorded file size and written at
// LBA*2048 — every boot record, partition table and other extent
// stays byte-identical.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// patchProxmoxSerialConsole rewrites every grub.cfg inside isoPath
// that carries the automated-installation entry, appending
// console=ttyS0,115200 to its linux line so install progress reaches
// the captured serial log. ISOs with no such entry (stock media, or
// a prepare-iso that changed its template) are left untouched.
func patchProxmoxSerialConsole(isoPath string) error {
	if _, err := exec.LookPath("xorriso"); err != nil {
		return fmt.Errorf("xorriso not on PATH")
	}
	paths, err := findISOFiles(isoPath, "grub.cfg")
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return fmt.Errorf("no grub.cfg found in %s", filepath.Base(isoPath))
	}
	sawEntry := false
	for _, isoName := range paths {
		offset, size, err := isoFileExtent(isoPath, isoName)
		if err != nil {
			return err
		}
		orig, err := readISOExtent(isoPath, offset, size)
		if err != nil {
			return fmt.Errorf("read %s: %w", isoName, err)
		}
		cfg := string(orig)
		if grubCfgHasAutoEntry(cfg) {
			sawEntry = true
		}
		out, changed := serialPatchGrubCfg(cfg)
		if !changed {
			continue
		}
		final, err := fitGrubCfg([]byte(out), int(size))
		if err != nil {
			return fmt.Errorf("fit %s: %w", isoName, err)
		}
		if err := writeISOExtent(isoPath, offset, final); err != nil {
			return fmt.Errorf("write %s: %w", isoName, err)
		}
	}
	// Already-patched media is a success (idempotent re-run); only a
	// complete absence of the automated entry is an error — that
	// means prepare-iso changed its template and serial stays blind.
	if !sawEntry {
		return fmt.Errorf("no grub.cfg with an automated-install entry found in %s",
			filepath.Base(isoPath))
	}
	return nil
}

// findISOFiles lists image paths whose basename matches name, via
// xorriso -find (output is one quoted path per line).
func findISOFiles(isoPath, name string) ([]string, error) {
	out, err := exec.Command("xorriso", "-indev", isoPath,
		"-find", "/", "-name", name).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("xorriso -find: %w: %s",
			err, strings.TrimSpace(string(out)))
	}
	var paths []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if len(line) > 1 && line[0] == '\'' && line[len(line)-1] == '\'' {
			paths = append(paths, line[1:len(line)-1])
		}
	}
	return paths, nil
}

// isoFileExtent returns the byte offset and recorded size of isoName
// inside the image, parsed from `xorriso -find <path> -exec
// report_lba` ("File data lba: 0 , <lba> , <blocks> , <size> ,
// '<path>'"). ISO sectors are 2048 bytes.
func isoFileExtent(isoPath, isoName string) (offset, size int64, err error) {
	out, err := exec.Command("xorriso", "-indev", isoPath,
		"-find", isoName, "-exec", "report_lba").CombinedOutput()
	if err != nil {
		return 0, 0, fmt.Errorf("xorriso report_lba %s: %w: %s",
			isoName, err, strings.TrimSpace(string(out)))
	}
	for _, line := range strings.Split(string(out), "\n") {
		lba, sz, ok := parseReportLBA(strings.TrimSpace(line), isoName)
		if ok {
			return lba * 2048, sz, nil
		}
	}
	return 0, 0, fmt.Errorf("xorriso report_lba: no extent for %s", isoName)
}

// parseReportLBA extracts (lba, size) from a `File data lba:` line
// when its trailing quoted path names base. Layout:
// "File data lba: <session> , <startlba> , <blocks> , <filesize> ,
// '<path>'".
func parseReportLBA(line, isoName string) (lba, size int64, ok bool) {
	if !strings.HasPrefix(line, "File data lba:") {
		return 0, 0, false
	}
	parts := strings.Split(line, ",")
	// Last field carries the quoted ISO path — require our file's
	// full path (basenames alone are ambiguous: /boot and /efi both
	// ship a grub.cfg).
	if len(parts) < 5 ||
		!strings.Contains(parts[len(parts)-1], isoName) {
		return 0, 0, false
	}
	lba, err1 := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	sz, err2 := strconv.ParseInt(strings.TrimSpace(parts[3]), 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return lba, sz, true
}

// readISOExtent reads size bytes at offset directly from the image
// file — no xorriso needed for the data path.
func readISOExtent(isoPath string, offset, size int64) ([]byte, error) {
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, size)
	if _, err := f.ReadAt(buf, offset); err != nil {
		return nil, err
	}
	return buf, nil
}

// writeISOExtent overwrites size bytes at offset in the image file.
func writeISOExtent(isoPath string, offset int64, data []byte) error {
	f, err := os.OpenFile(isoPath, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteAt(data, offset); err != nil {
		return err
	}
	return f.Sync()
}

// fitGrubCfg returns content constrained to exactly size bytes: if
// the patch overflowed, cosmetic `--class` menu styling args are
// stripped first (they only affect menu colours), then the result is
// padded with a trailing comment line — grub.cfg whitespace and
// comments are insignificant, and the ISO9660 directory record keeps
// the original size either way.
func fitGrubCfg(content []byte, size int) ([]byte, error) {
	if len(content) > size {
		// Compact cumulatively: --class args are menu colours only,
		// leading indentation is insignificant in grub.cfg.
		compacted := string(content)
		for _, step := range []func(string) string{
			stripGrubClassArgs, dedentGrubCfg,
		} {
			if next := step(compacted); len(next) < len(compacted) {
				compacted = next
			}
			if len(compacted) <= size {
				break
			}
		}
		if len(compacted) > size {
			return nil, fmt.Errorf(
				"patched grub.cfg needs %d bytes, extent holds %d",
				len(content), size)
		}
		content = []byte(compacted)
	}
	pad := size - len(content)
	if pad == 0 {
		return content, nil
	}
	out := make([]byte, 0, size)
	out = append(out, content...)
	// Pad with a comment line so the tail is unambiguously ignored:
	// '#' + spaces + '\n' fills exactly pad bytes (pad>=1 always
	// leaves room since content ends with '\n' and pad counts the
	// whole remainder).
	if pad == 1 {
		out = append(out, ' ')
		return out, nil
	}
	out = append(out, '#')
	out = append(out, strings.Repeat(" ", pad-2)...)
	out = append(out, '\n')
	return out, nil
}

// stripGrubClassArgs removes ` --class <word>` tokens from grub.cfg —
// they only drive menu-entry colours, never boot behaviour.
func stripGrubClassArgs(cfg string) string {
	for {
		i := strings.Index(cfg, " --class ")
		if i < 0 {
			return cfg
		}
		j := i + len(" --class ")
		k := j
		for k < len(cfg) && cfg[k] != ' ' && cfg[k] != '\t' && cfg[k] != '\n' {
			k++
		}
		cfg = cfg[:i] + cfg[k:]
	}
}

// dedentGrubCfg strips leading spaces/tabs from every line — pure
// cosmetics in grub.cfg, never affects parsing.
func dedentGrubCfg(cfg string) string {
	lines := strings.Split(cfg, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimLeft(line, " \t")
	}
	return strings.Join(lines, "\n")
}

// grubCfgHasAutoEntry reports whether cfg carries a linux line with
// the auto-installer kernel flag, patched or not.
func grubCfgHasAutoEntry(cfg string) bool {
	for _, line := range strings.Split(cfg, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "linux ") &&
			(strings.Contains(trim, "proxauto") ||
				strings.Contains(trim, "proxmox-start-auto-installer")) {
			return true
		}
	}
	return false
}

// serialPatchGrubCfg appends console=ttyS0,115200 to linux lines that
// carry the auto-installer kernel flag, inside the prepared ISO's
// grub.cfg. Returns the new content and whether anything changed.
func serialPatchGrubCfg(cfg string) (string, bool) {
	const flag = "console=ttyS0,115200"
	lines := strings.Split(strings.TrimSuffix(cfg, "\n"), "\n")
	changed := false
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "linux ") &&
			(strings.Contains(trim, "proxauto") ||
				strings.Contains(trim, "proxmox-start-auto-installer")) &&
			!strings.Contains(trim, "console=ttyS") {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			lines[i] = indent + strings.TrimRight(trim, " \t") + " " + flag
			changed = true
		}
	}
	if !changed {
		return cfg, false
	}
	return strings.Join(lines, "\n") + "\n", true
}
