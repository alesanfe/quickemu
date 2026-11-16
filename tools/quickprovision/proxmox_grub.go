// proxmox_grub.go: post-prepare patch that adds console=ttyS0 to the
// automated-installation kernel line inside the rewritten ISO. The
// prepare-iso tool emits the entry without serial args (its audience
// is iDRAC/IPMI), which would leave quickprovision's serial.log blind
// for the whole install — kernel args decide whether unconfigured.sh
// even sets serial=1 (80x24 terminal mode).
package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/kdomanski/iso9660"
)

// patchProxmoxSerialConsole rewrites every grub.cfg inside isoPath
// that carries the automated-installation entry, appending
// console=ttyS0,115200 to its linux line so install progress reaches
// the captured serial log. ISOs with no such entry (stock media, or
// a prepare-iso that changed its template) are left untouched.
func patchProxmoxSerialConsole(isoPath string) error {
	patched := false
	var walkErr error
	f, err := os.Open(isoPath)
	if err != nil {
		return err
	}
	img, err := iso9660.OpenImage(f)
	if err != nil {
		f.Close()
		return fmt.Errorf("open iso: %w", err)
	}
	root, err := img.RootDir()
	if err != nil {
		f.Close()
		return err
	}
	var cfgs []struct {
		isoPath string
		body    []byte
	}
	var walk func(dir *iso9660.File, prefix string) error
	walk = func(dir *iso9660.File, prefix string) error {
		kids, err := dir.GetChildren()
		if err != nil {
			return err
		}
		for _, k := range kids {
			name := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
			name = strings.TrimSuffix(name, ".")
			p := prefix + "/" + name
			if k.IsDir() {
				if err := walk(k, p); err != nil {
					return err
				}
				continue
			}
			if name != "grub.cfg" {
				continue
			}
			body, err := io.ReadAll(k.Reader())
			if err != nil {
				return err
			}
			cfgs = append(cfgs, struct {
				isoPath string
				body    []byte
			}{p, body})
		}
		return nil
	}
	walkErr = walk(root, "")
	f.Close()
	if walkErr != nil {
		return walkErr
	}
	for _, c := range cfgs {
		out, changed := serialPatchGrubCfg(string(c.body))
		if !changed {
			continue
		}
		if err := replaceISOFile(isoPath, c.isoPath, []byte(out)); err != nil {
			return fmt.Errorf("patch %s: %w", c.isoPath, err)
		}
		patched = true
	}
	if !patched {
		return fmt.Errorf("no grub.cfg with an automated-install entry found in %s",
			filepath.Base(isoPath))
	}
	return nil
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

// replaceISOFile swaps one file inside an ISO9660 image via xorriso
// in-place edit (-rm + -map + -commit): boot records and every other
// extent stay untouched, which a rebuild-from-scratch would risk.
func replaceISOFile(isoPath, isoName string, data []byte) error {
	if _, err := exec.LookPath("xorriso"); err != nil {
		return fmt.Errorf("xorriso not on PATH")
	}
	tmp, err := os.CreateTemp("", "qp-grub-*.cfg")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// xorriso paths inside the image are absolute-from-root. -map to
	// an existing path replaces the file — no -rm needed (and -rm is
	// variadic: it would swallow the following commands as paths).
	inISO := "/" + strings.TrimPrefix(isoName, "/")
	cmd := exec.Command("xorriso", "-dev", isoPath,
		"-map", tmp.Name(), inISO,
		"-commit", "-end")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("xorriso: %w: %s", err,
			strings.TrimSpace(stderr.String()))
	}
	return nil
}
