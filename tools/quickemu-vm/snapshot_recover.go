// snapshot_recover.go — interrupted-restore recovery and post-restore
// verification protocol (QE-10 audit gap: restores must be atomic,
// verifiable and recoverable end-to-end).
//
// The protocol has three legs:
//
//  1. Prevention — every conf mutation goes through atomicWriteFile
//     (tmp + fsync + rename), so a kill/power-loss mid-restore can no
//     longer tear the conf. The snapshot registry already wrote this
//     way; the conf did not.
//  2. Verification — apply paths re-read the mutated state and walk
//     the backing chain after the mutation, surfacing `verified` in
//     the envelope instead of trusting the write.
//  3. Recovery — snapshot-verify detects the states an interrupted
//     restore leaves behind: conf pointing at a missing file, a broken
//     chain, or an unregistered active overlay (recoverable — the
//     qcow2 header carries the parent). Orphan overlay files that no
//     conf, registry entry or chain references are reported for manual
//     cleanup.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// atomicWriteFile writes data to a temp sibling and renames it over
// path — a reader never observes a partially written file. The fsync
// before rename orders the data blocks ahead of the directory update
// on crash.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	tmp := fmt.Sprintf("%s.tmp-%d", path, os.Getpid())
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// parseBackingFile extracts the backing file path from `qemu-img
// info` text output — "" when the image has no backing. Pure for
// testing.
func parseBackingFile(infoOut string) string {
	for _, l := range strings.Split(infoOut, "\n") {
		if strings.HasPrefix(l, "backing file: ") {
			return strings.TrimSpace(strings.TrimPrefix(l, "backing file: "))
		}
	}
	return ""
}

// backingOf reads one image's backing pointer; "" means either no
// backing or an unreadable image — distinguishable through err.
func backingOf(path string) (backing string, err error) {
	out, err := execCommand("qemu-img", "info", "-U", path).Output()
	if err != nil {
		return "", err
	}
	return parseBackingFile(string(out)), nil
}

// resolveBacking turns a backing pointer as stored in the qcow2
// header into the path it actually refers to: relative backing paths
// resolve against the overlay's own directory.
func resolveBacking(overlayPath, backing string) string {
	if filepath.IsAbs(backing) {
		return backing
	}
	return filepath.Join(filepath.Dir(overlayPath), backing)
}

// chainBreakReason walks the backing chain of path downwards. ""
// means the chain is intact down to a backing-less base; otherwise a
// human-readable reason for the FIRST break. Cycles and overlong
// chains are reported rather than followed forever.
func chainBreakReason(path string) string {
	cur := path
	for depth := 0; depth < 64; depth++ {
		if _, err := os.Stat(cur); err != nil {
			return fmt.Sprintf("%s missing", cur)
		}
		backing, err := backingOf(cur)
		if err != nil {
			return fmt.Sprintf("%s unreadable (qemu-img cannot parse it)", cur)
		}
		if backing == "" {
			return ""
		}
		cur = resolveBacking(cur, backing)
	}
	return "backing chain too deep or cyclic"
}

// classifyOrphanImages: pure orphan classification — present image
// files that no reference covers. referenced must contain the exact
// path spellings to compare against after normalisation. Pure for
// testing.
func classifyOrphanImages(present []string, referenced map[string]bool) []string {
	var orphans []string
	for _, p := range present {
		if !referenced[filepath.Clean(p)] {
			orphans = append(orphans, p)
		}
	}
	sort.Strings(orphans)
	return orphans
}

// dirImageFiles lists *.qcow2/*.img regular files directly inside dir
// — snapshot overlays live beside the base disk by construction.
func dirImageFiles(dir string) []string {
	var out []string
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if strings.HasSuffix(n, ".qcow2") || strings.HasSuffix(n, ".img") {
			out = append(out, filepath.Join(dir, n))
		}
	}
	sort.Strings(out)
	return out
}

// referencedImageSet computes every image path the VM legitimately
// depends on: the conf tip, registered overlays and their recorded
// parents, plus the chain members qemu-img reports — the set an
// orphan scan must not flag.
func referencedImageSet(dir string, arr []snapMeta, confTip string) map[string]bool {
	ref := map[string]bool{}
	add := func(p string) {
		if p != "" {
			abs := p
			if !filepath.IsAbs(abs) {
				abs = filepath.Join(dir, p)
			}
			ref[filepath.Clean(abs)] = true
			ref[filepath.Clean(p)] = true
		}
	}
	add(confTip)
	for _, s := range arr {
		add(s.File)
		add(s.Parent)
	}
	// Chain members: backing pointers may name files the registry
	// does not (an external base, an inherited chain) — walk every
	// known tip and absorb the chain.
	tips := append([]string{confTip}, func() []string {
		var f []string
		for _, s := range arr {
			f = append(f, s.File)
		}
		return f
	}()...)
	for _, tip := range tips {
		if tip == "" {
			continue
		}
		cur := tip
		for depth := 0; depth < 64; depth++ {
			backing, err := backingOf(cur)
			if err != nil || backing == "" {
				break
			}
			resolved := resolveBacking(cur, backing)
			add(resolved)
			cur = resolved
		}
	}
	return ref
}

// verifyConfTip inspects where the conf's disk_img currently points
// and classifies the state an interrupted restore can leave behind.
// Pure classification separate from IO for testing.
type tipState int

const (
	tipOK             tipState = iota // exists, parses, chain intact
	tipMissing                        // file gone — mid-restore kill or manual deletion
	tipUnreadable                     // qemu-img cannot parse it — corruption suspected
	tipBrokenChain                    // parses but a backing member is missing/unreadable
	tipUnregistered                   // overlay exists + intact chain but absent from registry
)

func classifyTip(exists, parseable bool, chainBreak string, registered bool) tipState {
	switch {
	case !exists:
		return tipMissing
	case !parseable:
		return tipUnreadable
	case chainBreak != "":
		return tipBrokenChain
	case !registered:
		return tipUnregistered
	default:
		return tipOK
	}
}

// tipRegistrationNeeded reports whether the conf tip is an overlay
// the registry should know: it has a backing pointer (a backing-less
// image is a base disk — legitimately unregistered).
func tipRegistrationNeeded(arr []snapMeta, file string, backing string) bool {
	if backing == "" {
		return false
	}
	for _, s := range arr {
		if s.File == file {
			return false
		}
	}
	return true
}
