// iso.go: ISO9660 extraction — pull the casper kernel/initrd out of
// an Ubuntu server ISO so the installer can boot via -kernel/-initrd
// with the autoinstall seed, no media-swap needed mid-install.
// Mirrors quickget-vm's isoExtractBootfiles walk.
package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/kdomanski/iso9660"
	"github.com/klauspost/compress/zstd"
	"github.com/pierrec/lz4/v4"
	"github.com/ulikunitz/xz"
)

// dirNorm folds an ISO9660 dir name to alnum lowercase — the base
// descriptor cannot hold '.' or '_' reliably (genisoimage maps them,
// diskfs truncates at the dot), so "install.amd" may surface as
// INSTALL, INSTALL_AMD or INSTALLAM depending on the tool that wrote
// the ISO. Normalised matching survives all of those.
func dirNorm(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// dirMatch reports whether the on-disc dir name is an acceptable
// rendering of dirPrefix after normalisation — exact match, or one
// contains the other (covers truncation both ways).
func dirMatch(discName, dirPrefix string) bool {
	if dirPrefix == "" {
		return true
	}
	d, p := dirNorm(discName), dirNorm(dirPrefix)
	return d == p || strings.Contains(d, p) || strings.Contains(p, d)
}

// extractBootfiles copies the wanted basenames found under dirPrefix
// (e.g. "casper") into outDir — ISO9660 names may carry ";1" version
// suffixes, stripped before matching. Every directory is walked and
// candidates are ranked: a file whose parent dir normalises to the
// prefix beats a same-named file elsewhere on the disc (the gtk
// installer's initrd.gz must not shadow the text installer's).
// Returns basename→dest map.
// isoPanicGuard recovers a panic raised by the vendored iso9660
// reader and reports it as a normal read failure. The reader indexes
// directory-entry and SystemUse fields without bounds checks, so
// malformed media — El Torito blobs read as directories, directory
// entries shorter than the 34-byte fixed header, truncated Rock
// Ridge NM/PX payloads (guix's install ISO trips several) — crashes
// instead of erroring. Every caller already degrades on read
// errors (try the next candidate / report "not found"); a panic
// must degrade identically rather than kill the run.
func isoPanicGuard(isoPath string, err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("malformed ISO9660 in %s: %v", isoPath, r)
	}
}

// isoChildren lists a directory's entries, degrading a reader panic
// on a malformed record to the same skip-subtree error the walks
// already swallow — one corrupt subtree must not sink the whole
// extraction (guix's ISO carries an El Torito blob that parses as
// a directory full of truncated records).
func isoChildren(dir *iso9660.File) (kids []*iso9660.File, err error) {
	defer func() {
		if r := recover(); r != nil {
			kids, err = nil, fmt.Errorf("malformed directory record: %v", r)
		}
	}()
	return dir.GetChildren()
}

// isoLimits bounds a single ISO tree walk (ISO-R-004): hostile or
// corrupt media must not exhaust host stack, memory or disk. The
// values are vars (not consts) so tests can shrink them — generous
// for real installer media (tens of thousands of entries, shallow
// trees) while still failing fast on ISO bombs.
var (
	isoMaxEntries = 200_000
	isoMaxDepth   = 64
	isoMaxFile    = int64(2 << 30) // 2 GiB per extracted file
	isoMaxTotal   = int64(4 << 30) // 4 GiB across one walk
)

var errISOLimit = errors.New("ISO9660 resource limit exceeded")

// isoBudget tracks entries visited and bytes copied during one walk.
// maxFile/maxTotal override the global caps when non-zero — payloads
// like KIWI .raw.squashfs legitimately exceed the 2GiB file cap.
type isoBudget struct {
	entries  int
	bytes    int64
	maxFile  int64
	maxTotal int64
}

func (b *isoBudget) fileCap() int64 {
	if b.maxFile > 0 {
		return b.maxFile
	}
	return isoMaxFile
}

func (b *isoBudget) totalCap() int64 {
	if b.maxTotal > 0 {
		return b.maxTotal
	}
	return isoMaxTotal
}

// enter records one directory visit at the given depth.
func (b *isoBudget) enter(depth int) error {
	b.entries++
	if b.entries > isoMaxEntries || depth > isoMaxDepth {
		return errISOLimit
	}
	return nil
}

// copy streams r to w enforcing the per-file and total byte caps.
// size is the ISO-declared extent length — a cheap pre-check before
// reading; the LimitReader still catches understated extents.
func (b *isoBudget) copy(w io.Writer, r io.Reader, size int64) error {
	cap := b.fileCap()
	if size > cap {
		return errISOLimit
	}
	n, err := io.Copy(w, io.LimitReader(r, cap+1))
	b.bytes += n
	if n > cap || b.bytes > b.totalCap() {
		return errISOLimit
	}
	return err
}

func extractBootfiles(isoPath, dirPrefix, outDir string, want []string) (got map[string]string, err error) {
	defer isoPanicGuard(isoPath, &err)
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return nil, err
	}
	root, err := img.RootDir()
	if err != nil {
		return nil, err
	}
	wantSet := map[string]bool{}
	for _, w := range want {
		wantSet[strings.ToLower(w)] = true
	}
	type cand struct {
		dst     string // extracted path
		inMatch bool   // parent dir matched the prefix
	}
	cands := map[string][]cand{}
	budget := &isoBudget{}
	var walk func(dir *iso9660.File, parentMatch bool, depth int) error
	walk = func(dir *iso9660.File, parentMatch bool, depth int) error {
		if err := budget.enter(depth); err != nil {
			return err
		}
		kids, err := isoChildren(dir)
		if err != nil {
			// A malformed dir record (non-canonical LSB/MSB field,
			// an El Torito blob read as a dir — guix's ISO hit this)
			// must not sink the whole walk: skip the subtree, the
			// want-set check at the end still catches any lost entry.
			return nil
		}
		for _, k := range kids {
			name := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
			// ISO9660 level-2 names carry a trailing '.' when the file
			// has no extension (nixos' BZIMAGE./INITRD.) — drop it so
			// it compares equal to the wanted basename.
			name = strings.TrimSuffix(name, ".")
			if k.IsDir() {
				if err := walk(k, dirMatch(name, dirPrefix), depth+1); err != nil {
					return err
				}
				continue
			}
			// Rock Ridge symlinks are never materialized — their SL
			// records aren't parsed, so Reader() would yield extent
			// bytes that mean nothing as a regular file.
			if k.Mode()&os.ModeSymlink != 0 {
				continue
			}
			// Only file basenames reach the filesystem — dir names
			// feed dirMatch alone, and legit media produces odd ones
			// (d-i's /.install reads back as "").
			if _, ok := isoEntryName(name); !ok {
				continue
			}
			if !wantSet[name] {
				continue
			}
			dst := filepath.Join(outDir, name)
			// duplicate basenames: first candidate keeps the slot —
			// the better parent still wins by insertion order below.
			w, err := os.Create(dst)
			if err != nil {
				return err
			}
			err = budget.copy(w, k.Reader(), k.Size())
			w.Close()
			if err != nil {
				return err
			}
			if parentMatch || dirPrefix == "" {
				// matching parents prepend so they win selection.
				cands[name] = append([]cand{{dst: dst, inMatch: true}}, cands[name]...)
			} else {
				cands[name] = append(cands[name], cand{dst: dst})
			}
		}
		return nil
	}
	if err := walk(root, dirPrefix == "", 0); err != nil {
		return nil, err
	}
	got = map[string]string{}
	for _, w := range want {
		cs := cands[strings.ToLower(w)]
		// A non-empty prefix is a requirement, not just a ranking
		// hint: Fedora-family media keep vmlinuz/initrd.img under
		// /images/pxeboot, and without the in-match gate they
		// satisfy debianlive's {"live", ...} set — the live boot
		// then gets live-boot args instead of dracut's
		// root=live:CDLABEL= and strands in an emergency shell.
		if len(cs) == 0 || (dirPrefix != "" && !cs[0].inMatch) {
			return got, fmt.Errorf("%s not found under %s/ in %s", w, dirPrefix, isoPath)
		}
		got[w] = cs[0].dst
	}
	return got, nil
}

// extractLivePair handles archiso respins whose kernel/initrd carry a
// flavour suffix the exact-name want sets cannot spell —
// vmlinuz-linux-zen / initramfs-linux-t2.img (omarchy, ultimate
// edition, athenaos all ship single-flavour pairs). Kernel and initrd
// are matched BY flavour: vmlinuz-linux-<f> pairs with
// initramfs-linux-<f>.img, so a dir shipping several flavours
// (cachyos carries -cachyos and -cachyos-lts side by side) yields one
// deterministic pick — the smallest flavour name — while an initrd
// without a same-flavoured kernel (arch's -fallback) stays out.
// Exactly one qualifying dir may remain; zero or several fail
// honestly so the caller can fall through to visual.
func extractLivePair(isoPath, outDir string) (got map[string]string, err error) {
	defer isoPanicGuard(isoPath, &err)
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return nil, err
	}
	root, err := img.RootDir()
	if err != nil {
		return nil, err
	}
	type slot struct {
		file *iso9660.File
		name string
	}
	// liveFlavour splits "vmlinuz-linux-cachyos" → ("cachyos", true):
	// the flavour is whatever trails "linux" (dashes trimmed); "" is
	// the stock kernel name. initramfs-linux-fallback pairs by the
	// same rule and correctly finds no vmlinuz-linux-fallback. Runs on
	// the raw lower-cased name — dirNorm's dash/dot stripping would
	// erase the flavour boundary.
	liveFlavour := func(name, prefix string) (string, bool) {
		if !strings.HasPrefix(name, prefix) {
			return "", false
		}
		rest := strings.TrimPrefix(name[len(prefix):], "-")
		rest = strings.TrimSuffix(rest, ".img")
		if !strings.HasPrefix(rest, "linux") {
			return "", false
		}
		return strings.TrimPrefix(rest[len("linux"):], "-"), true
	}
	type pair struct {
		kernels map[string]slot
		initrds map[string]slot
	}
	dirs := map[string]*pair{}
	budget := &isoBudget{}
	var walk func(dir *iso9660.File, path string, depth int) error
	walk = func(dir *iso9660.File, path string, depth int) error {
		if err := budget.enter(depth); err != nil {
			return err
		}
		kids, err := isoChildren(dir)
		if err != nil {
			return nil
		}
		for _, k := range kids {
			name := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
			name = strings.TrimSuffix(name, ".")
			if k.IsDir() {
				if err := walk(k, path+"/"+name, depth+1); err != nil {
					return err
				}
				continue
			}
			if k.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if _, ok := isoEntryName(name); !ok {
				continue
			}
			flav, isK := liveFlavour(name, "vmlinuz")
			flavI, isI := liveFlavour(name, "initramfs")
			if !isK && !isI {
				continue
			}
			p := dirs[path]
			if p == nil {
				p = &pair{kernels: map[string]slot{}, initrds: map[string]slot{}}
				dirs[path] = p
			}
			if isK {
				p.kernels[flav] = slot{k, name}
			} else {
				p.initrds[flavI] = slot{k, name}
			}
		}
		return nil
	}
	if err := walk(root, "", 0); err != nil {
		return nil, err
	}
	var pickK, pickI slot
	pickDir := ""
	for d, p := range dirs {
		// Complete flavours = kernel and initrd share the suffix.
		var flavs []string
		for fl := range p.kernels {
			if _, ok := p.initrds[fl]; ok {
				flavs = append(flavs, fl)
			}
		}
		if len(flavs) == 0 {
			continue
		}
		if pickDir != "" {
			return nil, fmt.Errorf("multiple live kernel pairs under %s (e.g. %s and %s)", isoPath, pickDir, d)
		}
		sort.Strings(flavs)
		fl := flavs[0]
		pickK, pickI, pickDir = p.kernels[fl], p.initrds[fl], d
	}
	if pickDir == "" {
		return nil, fmt.Errorf("no vmlinuz*linux*/initramfs*linux* pair in %s", isoPath)
	}
	got = map[string]string{}
	for _, s := range []struct {
		canon string
		slot  slot
	}{{"vmlinuz-linux", pickK}, {"initramfs-linux.img", pickI}} {
		dst := filepath.Join(outDir, s.slot.name)
		w, err := os.Create(dst)
		if err != nil {
			return nil, err
		}
		err = budget.copy(w, s.slot.file.Reader(), s.slot.file.Size())
		w.Close()
		if err != nil {
			return nil, err
		}
		got[s.canon] = dst
	}
	return got, nil
}

// extractDirPair finds a kernel+initrd pair among the DIRECT children
// of one ISO directory — for media whose boot names are versioned
// (rancheros ships vmlinuz-4.14.138-rancher + initrd-v1.5.8) so no
// exact want set can spell them. Kernels match vmlinuz|kernel|
// bzimage prefixes, initrds initrd|initramfs|initrfs — deliberately
// narrower than extractLivePair's linux-flavoured matchers so
// isolinux helpers (linux.c32, linux-current.cfg) can never pair.
// Exactly one of each must exist or extraction fails: ambiguous or
// incomplete layouts stay honest rather than guessing a pair.
func extractDirPair(isoPath, isoDir, outDir string) (got map[string]string, err error) {
	defer isoPanicGuard(isoPath, &err)
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return nil, err
	}
	root, err := img.RootDir()
	if err != nil {
		return nil, err
	}
	// Navigate to the exact directory — each segment must match a
	// child dir name, no fuzzy/containment matching.
	dir := root
	segs := strings.FieldsFunc(isoDir, func(r rune) bool { return r == '/' })
	for _, seg := range segs {
		want := dirNorm(seg)
		kids, kerr := isoChildren(dir)
		if kerr != nil {
			return nil, fmt.Errorf("iso dir %s: %w", isoDir, kerr)
		}
		var next *iso9660.File
		for _, k := range kids {
			if !k.IsDir() {
				continue
			}
			nm := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
			nm = strings.TrimSuffix(nm, ".")
			if dirNorm(nm) == want {
				next = k
				break
			}
		}
		if next == nil {
			return nil, fmt.Errorf("iso dir %s not found in %s", isoDir, isoPath)
		}
		dir = next
	}
	kids, err := isoChildren(dir)
	if err != nil {
		return nil, fmt.Errorf("iso dir %s: %w", isoDir, err)
	}
	var kern, init *iso9660.File
	var kernName, initName string
	var nK, nI int
	for _, k := range kids {
		// Zero-length placeholders (minios ships VMLINUZ./INITRFS.IMG
		// stubs beside the real versioned pair) are never bootable —
		// counting them breaks the exactly-1+1 invariant.
		if k.IsDir() || k.Mode()&os.ModeSymlink != 0 || k.Size() == 0 {
			continue
		}
		name := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
		name = strings.TrimSuffix(name, ".")
		if _, ok := isoEntryName(name); !ok {
			continue
		}
		nn := dirNorm(name)
		switch {
		case strings.HasPrefix(nn, "vmlinuz") || strings.HasPrefix(nn, "kernel") ||
			strings.HasPrefix(nn, "bzimage"):
			nK++
			if nK == 1 {
				kern, kernName = k, name
			}
		case strings.HasPrefix(nn, "initrd") || strings.HasPrefix(nn, "initramfs") ||
			strings.HasPrefix(nn, "initrfs"):
			nI++
			if nI == 1 {
				init, initName = k, name
			}
		}
	}
	if nK != 1 || nI != 1 {
		return nil, fmt.Errorf("iso dir %s in %s holds %d kernels + %d initrds — need exactly 1+1",
			isoDir, isoPath, nK, nI)
	}
	got = map[string]string{}
	budget := &isoBudget{}
	for _, s := range []struct {
		canon string
		file  *iso9660.File
		name  string
	}{{"kernel", kern, kernName}, {"initrd", init, initName}} {
		dst := filepath.Join(outDir, s.name)
		w, err := os.Create(dst)
		if err != nil {
			return nil, err
		}
		err = budget.copy(w, s.file.Reader(), s.file.Size())
		w.Close()
		if err != nil {
			return nil, err
		}
		got[s.canon] = dst
	}
	return got, nil
}

// isoLiveBasedir locates the archiso basedir — the top-level ISO
// directory holding airootfs.sfs — so the kernel cmdline can pass
// archisobasedir=… for respins that renamed it (blackarch, instos,
// sysresccd all ship <basedir>/boot/x86_64 + <basedir>/airootfs.sfs).
// Without it the initramfs looks for /arch/ and drops to a shell.
// Returns "" when no squashfs is found.
func isoLiveBasedir(isoPath string) (basedir string, err error) {
	defer isoPanicGuard(isoPath, &err)
	f, err := os.Open(isoPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return "", err
	}
	root, err := img.RootDir()
	if err != nil {
		return "", err
	}
	budget := &isoBudget{}
	// top carries the first path component under root — the basedir
	// candidate once airootfs.sfs is found inside it.
	var found string
	var walk func(dir *iso9660.File, top string, depth int) error
	walk = func(dir *iso9660.File, top string, depth int) error {
		if found != "" {
			return nil
		}
		if err := budget.enter(depth); err != nil {
			return err
		}
		kids, err := isoChildren(dir)
		if err != nil {
			return nil
		}
		for _, k := range kids {
			name := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
			name = strings.TrimSuffix(name, ".")
			if k.IsDir() {
				nt := top
				if nt == "" {
					nt = name
				}
				if err := walk(k, nt, depth+1); err != nil {
					return err
				}
				continue
			}
			if k.Mode()&os.ModeSymlink != 0 {
				continue
			}
			nn := dirNorm(name)
			// Any squashfs in a top-level dir marks the live basedir:
			// airootfs.sfs for archiso, rootfs/desktopfs/gnomefs.sfs
			// for the miso forks (manjaro, garuda). dirNorm strips the
			// dot — match the bare "sfs" tail.
			if strings.HasSuffix(nn, "sfs") && top != "" {
				found = top
				return nil
			}
		}
		return nil
	}
	if err := walk(root, "", 0); err != nil {
		return "", err
	}
	return found, nil
}

// isoLabel reads the Primary Volume Descriptor's volume identifier —
// live-boot cmdlines key on it (dracut's root=live:CDLABEL=…).
func isoLabel(isoPath string) (label string, err error) {
	defer isoPanicGuard(isoPath, &err)
	f, err := os.Open(isoPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return "", err
	}
	return img.Label()
}

// isoEntryName validates an ISO directory-entry name as a single
// clean path component before it is joined under outDir. A hostile
// Rock Ridge NM entry can carry "../" or a backslash and would
// otherwise escape the extraction directory (zip-slip); legitimate
// media never needs separators inside one entry name.
func isoEntryName(name string) (string, bool) {
	if name == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, "/\\") || strings.ContainsRune(name, 0) {
		return "", false
	}
	return name, true
}

// extractISODir copies every file living under a directory named
// dirName (matched case-insensitively anywhere in the tree) into
// outDir, returning the extracted basenames. Used to expose an ISO's
// payload over the seed HTTP server — e.g. NetBSD's binary/sets when
// the guest cannot mount the second cdrom at all.
func extractISODir(isoPath, dirName, outDir string) (names []string, err error) {
	defer isoPanicGuard(isoPath, &err)
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return nil, err
	}
	root, err := img.RootDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	want := strings.ToLower(dirName)
	budget := &isoBudget{}
	var walk func(dir *iso9660.File, inWant bool, depth int) error
	walk = func(dir *iso9660.File, inWant bool, depth int) error {
		if err := budget.enter(depth); err != nil {
			return err
		}
		kids, err := isoChildren(dir)
		if err != nil {
			return nil // malformed dir record — skip subtree (see extractBootfiles)
		}
		for _, k := range kids {
			name := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
			name = strings.TrimSuffix(name, ".")
			if k.IsDir() {
				if err := walk(k, inWant || name == want, depth+1); err != nil {
					return err
				}
				continue
			}
			if k.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if !inWant {
				continue
			}
			if _, ok := isoEntryName(name); !ok {
				continue
			}
			dst := filepath.Join(outDir, name)
			w, err := os.Create(dst)
			if err != nil {
				return err
			}
			err = budget.copy(w, k.Reader(), k.Size())
			w.Close()
			if err != nil {
				return err
			}
			names = append(names, name)
		}
		return nil
	}
	if err := walk(root, false, 0); err != nil {
		return nil, err
	}
	sort.Strings(names)
	return names, nil
}

// extractNixosBootfiles pulls the installer's kernel+initrd out of a
// NixOS ISO. They live under /boot/nix/store/<store-path>/bzImage and
// .../initrd, and the ISO ships several kernels (LTS + latest): each
// kernel's store dir and its initrd's share a version extension on the
// ISO9660-truncated name (…PFNB.63 ↔ …QXG3.63 for 6.18.63, …A6F.4 ↔
// …I6R.4 for 7.3.4). Picking basenames independently could pair an LTS
// kernel with the bleeding-edge initrd and unbootably split modules —
// group by that extension and take the first complete pair.
func extractNixosBootfiles(isoPath, outDir string) (got map[string]string, err error) {
	defer isoPanicGuard(isoPath, &err)
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return nil, err
	}
	root, err := img.RootDir()
	if err != nil {
		return nil, err
	}
	type file struct {
		dir  string // normalised parent dir name
		node *iso9660.File
	}
	var files []file
	budget := &isoBudget{}
	var walk func(dir *iso9660.File, depth int) error
	walk = func(dir *iso9660.File, depth int) error {
		if err := budget.enter(depth); err != nil {
			return err
		}
		kids, err := isoChildren(dir)
		if err != nil {
			return nil // malformed dir record — skip subtree (see extractBootfiles)
		}
		for _, k := range kids {
			name := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
			name = strings.TrimSuffix(name, ".")
			if k.IsDir() {
				if err := walk(k, depth+1); err != nil {
					return err
				}
				continue
			}
			if k.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if name == "bzimage" || name == "initrd" {
				pdir := ""
				if p := dir.Name(); p != "" {
					pdir = strings.ToLower(strings.SplitN(p, ";", 2)[0])
				}
				files = append(files, file{dir: pdir, node: k})
			}
		}
		return nil
	}
	if err := walk(root, 0); err != nil {
		return nil, err
	}
	// versionExt is the trailing ".NN" the ISO9660 name-truncation leaves
	// on each store dir — the kernel/initrd version tail that pairs them.
	versionExt := func(dir string) string {
		if i := strings.LastIndex(dir, "."); i >= 0 {
			return dir[i:]
		}
		return ""
	}
	byExt := map[string]map[string]*iso9660.File{}
	var order []string
	for _, fl := range files {
		ext := versionExt(fl.dir)
		m := byExt[ext]
		if m == nil {
			m = map[string]*iso9660.File{}
			byExt[ext] = m
			order = append(order, ext)
		}
		name := strings.ToLower(strings.SplitN(fl.node.Name(), ";", 2)[0])
		name = strings.TrimSuffix(name, ".")
		if m[name] == nil {
			m[name] = fl.node
		}
	}
	got = map[string]string{}
	for _, ext := range order {
		m := byExt[ext]
		if m["bzimage"] == nil || m["initrd"] == nil {
			continue
		}
		for base, node := range m {
			dst := filepath.Join(outDir, base)
			w, err := os.Create(dst)
			if err != nil {
				return nil, err
			}
			if err := budget.copy(w, node.Reader(), node.Size()); err != nil {
				w.Close()
				return nil, err
			}
			w.Close()
			if base == "bzimage" {
				got["bzImage"] = dst
			} else {
				got["initrd"] = dst
			}
		}
		return got, nil
	}
	return got, fmt.Errorf("no paired bzImage+initrd under boot/nix/store in %s", isoPath)
}

// isoAppendArgs reads the default boot-args line out of an ISO's own
// bootloader config — isolinux `APPEND …` or grub `linux <path> …` —
// so serial-boot providers inherit the live-media params (root=live,
// store-path init=, labels) that differ per build and cannot be
// guessed. ok=false when no cfg or arg line is found.
func isoAppendArgs(isoPath string) (args string, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			args, ok = "", false
		}
	}()
	f, err := os.Open(isoPath)
	if err != nil {
		return "", false
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return "", false
	}
	root, err := img.RootDir()
	if err != nil {
		return "", false
	}
	var cfg *iso9660.File
	var walk func(dir *iso9660.File) error
	walk = func(dir *iso9660.File) error {
		kids, err := isoChildren(dir)
		if err != nil {
			return nil // malformed dir record — skip subtree (see extractBootfiles)
		}
		for _, k := range kids {
			name := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
			name = strings.TrimSuffix(name, ".")
			if k.IsDir() {
				if err := walk(k); err != nil {
					return err
				}
				continue
			}
			if k.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if name == "isolinux.cfg" || name == "grub.cfg" {
				if cfg == nil {
					cfg = k
				}
			}
		}
		return nil
	}
	if err := walk(root); err != nil || cfg == nil {
		return "", false
	}
	body, err := io.ReadAll(cfg.Reader())
	if err != nil {
		return "", false
	}
	// isolinux: `APPEND init=... nohibernate root=fstab ...`
	// grub:     `linux /boot/.../bzImage ${isoboot} init=... ...`
	// The args land verbatim in conf boot_args="..." — a hostile ISO
	// could smuggle `"` (breaks the conf quoting for every parser)
	// or mid-token `$(...)`/backticks (the old filter only caught
	// tokens STARTING with those, and .conf files are still
	// sourceable by legacy tooling). sanitizeBootArgs drops any
	// field carrying shell-active characters; kernel cmdlines never
	// legitimately contain them.
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "APPEND ") {
			return sanitizeBootArgs(
				strings.TrimSpace(strings.TrimPrefix(line, "APPEND "))), true
		}
		if strings.HasPrefix(line, "linux ") {
			f := strings.Fields(line)
			// drop `linux` and the kernel path; drop ${isoboot}
			var out []string
			for i, t := range f {
				if i < 2 || strings.HasPrefix(t, "${") || strings.HasPrefix(t, "$(") {
					continue
				}
				out = append(out, t)
			}
			return sanitizeBootArgs(strings.Join(out, " ")), true
		}
	}
	return "", false
}

// bootArgUnsafeChars are the characters that make a kernel-cmdline
// token dangerous once it lands inside a double-quoted conf value:
// quoting breakout, command substitution, sequencing and redirection.
// Kernel parameters are key=value tokens — none of these are ever
// legitimate.
const bootArgUnsafeChars = "$`\"';|&<>\\"

// sanitizeBootArgs drops whitespace-separated fields containing any
// shell-active character and rejoins the survivors.
func sanitizeBootArgs(s string) string {
	var keep []string
	for _, tok := range strings.Fields(s) {
		if !strings.ContainsAny(tok, bootArgUnsafeChars) {
			keep = append(keep, tok)
		}
	}
	return strings.Join(keep, " ")
}

// nixosBootArgs reads the default APPEND line out of the installer
// ISO's isolinux.cfg — it carries the store-path `init=` the initrd
// needs, which changes every build and cannot be guessed. Falls back
// to just root=fstab when the cfg cannot be read.
func nixosBootArgs(isoPath string) string {
	if args, ok := isoAppendArgs(isoPath); ok {
		return args
	}
	return "root=fstab"
}

// listISODir returns the basenames of regular files whose parent dir
// normalises to dirPrefix — the read side of extractBootfiles' walk,
// used to discover which kernel flavour an installer image ships.
func listISODir(isoPath, dirPrefix string) (out []string, err error) {
	defer isoPanicGuard(isoPath, &err)
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return nil, err
	}
	root, err := img.RootDir()
	if err != nil {
		return nil, err
	}
	var names []string
	budget := &isoBudget{}
	var walk func(dir *iso9660.File, parentMatch bool, depth int) error
	walk = func(dir *iso9660.File, parentMatch bool, depth int) error {
		if err := budget.enter(depth); err != nil {
			return err
		}
		kids, err := isoChildren(dir)
		if err != nil {
			return nil // malformed dir record — skip subtree (see extractBootfiles)
		}
		for _, k := range kids {
			name := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
			// ISO9660 level-2 names carry a trailing '.' when the file
			// has no extension (nixos' BZIMAGE./INITRD.) — drop it so
			// it compares equal to the wanted basename.
			name = strings.TrimSuffix(name, ".")
			if k.IsDir() {
				if err := walk(k, dirMatch(name, dirPrefix), depth+1); err != nil {
					return err
				}
				continue
			}
			if k.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if parentMatch {
				names = append(names, name)
			}
		}
		return nil
	}
	if err := walk(root, dirPrefix == "", 0); err != nil {
		return nil, err
	}
	return names, nil
}

// isoDebianSuite reports the codename of the Debian suite carried by
// the ISO's own /dists/ tree — the authoritative answer when a respin
// rebases the installer onto a newer Debian without changing the
// product version (OMV 8.3.1's ISO is trixie while earlier 8.x were
// bookworm, so no release-keyed pin can track it). Returns "" when no
// known suite directory is present.
func isoDebianSuite(isoPath string) string {
	for _, suite := range []string{
		"trixie", "forky", "bookworm", "bullseye",
		"buster", "stretch", "jessie", "wheezy",
	} {
		// A real suite dir holds Release/InRelease directly under
		// it; suite aliases (stable→trixie) are symlinks, which
		// listISODir does not descend into.
		if names, err := listISODir(isoPath, "dists/"+suite); err == nil && len(names) > 0 {
			return suite
		}
	}
	return ""
}

// alpineKernelFlavor returns the kernel suffix the ISO ships —
// "virt" for alpine-virt, "lts" for standard/extended — by pairing
// vmlinuz-* with initramfs-* under boot/.
func alpineKernelFlavor(isoPath string) (string, error) {
	names, err := listISODir(isoPath, "boot")
	if err != nil {
		return "", err
	}
	f, ok := pickAlpineFlavor(names, strings.ToLower(filepath.Base(isoPath)))
	if !ok {
		return "", fmt.Errorf("no vmlinuz-*/initramfs-* pair under boot/ in %s", isoPath)
	}
	return f, nil
}

// pickAlpineFlavor derives the flavour from a boot/ name list: a pair
// exists only where vmlinuz-<x> and initramfs-<x> both appear. The ISO
// filename usually names its flavour (alpine-virt-*.iso), which
// decides when several kernels coexist. ISO9660 base names cannot
// hold '-' — a reader skipping the Rock Ridge/Joliet extensions
// reports VMLINUZ_VIRT — so names are folded to alnum first.
func pickAlpineFlavor(names []string, isoBase string) (string, bool) {
	kernels, initrds := map[string]bool{}, map[string]bool{}
	for _, n := range names {
		d := dirNorm(n)
		if s, ok := strings.CutPrefix(d, "vmlinuz"); ok && s != "" {
			kernels[s] = true
		}
		if s, ok := strings.CutPrefix(d, "initramfs"); ok && s != "" {
			initrds[s] = true
		}
	}
	var pairs []string
	for k := range kernels {
		if initrds[k] {
			pairs = append(pairs, k)
		}
	}
	if len(pairs) == 0 {
		return "", false
	}
	sort.Strings(pairs)
	for _, p := range pairs {
		if strings.Contains(isoBase, "-"+p) {
			return p, true
		}
	}
	return pairs[0], true
}

// initramfsCodec is the compression wrapper around a cpio archive —
// gzip for most distro initrds, zstd for drakx all.rdz (Mageia),
// xz/lz4 for the distros that still ship them.
type initramfsCodec int

const (
	codecGzip initramfsCodec = iota
	codecZstd
	// codecNone is an already-uncompressed cpio stream — Mageia 10's
	// all.rdz ships as bare newc, no compression wrapper at all.
	codecNone
	codecXz
	codecLz4
)

// initramfsMagic sniffs the compression from the first bytes of the
// file — gzip 1f 8b, zstd 28 b5 2f fd, xz fd 37 7a 58 5a 00, lz4 frame
// 04 22 4d 18, or a plain newc/crc cpio (ASCII magic 070701 / 070702)
// that needs no decoding at all. lzma-alone has no reliable magic and
// is intentionally not detected.
func initramfsMagic(path string) (initramfsCodec, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var magic [6]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return 0, err
	}
	switch {
	case magic[0] == 0x1f && magic[1] == 0x8b:
		return codecGzip, nil
	case magic[0] == 0x28 && magic[1] == 0xb5 && magic[2] == 0x2f && magic[3] == 0xfd:
		return codecZstd, nil
	case magic[0] == 0xfd && magic[1] == '7' && magic[2] == 'z' &&
		magic[3] == 'X' && magic[4] == 'Z' && magic[5] == 0x00:
		return codecXz, nil
	case magic[0] == 0x04 && magic[1] == 0x22 && magic[2] == 0x4d && magic[3] == 0x18:
		return codecLz4, nil
	case string(magic[:]) == "070701" || string(magic[:]) == "070702":
		return codecNone, nil
	}
	return 0, fmt.Errorf("initramfs %s: unrecognised compression magic %x", path, magic)
}

// decodeInitramfs returns the raw cpio stream of a compressed
// initramfs file.
func decodeInitramfs(path string, codec initramfsCodec) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader
	switch codec {
	case codecGzip:
		zr, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("initramfs %s: %w", path, err)
		}
		defer zr.Close()
		r = zr
	case codecZstd:
		zr, err := zstd.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("initramfs %s: %w", path, err)
		}
		defer zr.Close()
		r = zr.IOReadCloser()
	case codecXz:
		zr, err := xz.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("initramfs %s: %w", path, err)
		}
		r = zr
	case codecLz4:
		r = lz4.NewReader(f)
	case codecNone:
		r = f
	default:
		return nil, fmt.Errorf("initramfs %s: unknown codec %d", path, codec)
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("initramfs %s: %w", path, err)
	}
	return raw, nil
}

// encodeInitramfs writes raw cpio back out under the same codec. The
// temp file gets a random O_EXCL name in the same directory — a
// predictable ".inj" suffix would let a planted symlink redirect the
// write onto an arbitrary host file.
func encodeInitramfs(path string, codec initramfsCodec, raw []byte) error {
	out, err := os.CreateTemp(filepath.Dir(path), ".inj-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	fail := func(err error) error {
		out.Close()
		os.Remove(tmp)
		return err
	}
	switch codec {
	case codecGzip:
		zw := gzip.NewWriter(out)
		if _, err := zw.Write(raw); err != nil {
			return fail(err)
		}
		if err := zw.Close(); err != nil {
			return fail(err)
		}
	case codecZstd:
		zw, err := zstd.NewWriter(out)
		if err != nil {
			return fail(err)
		}
		if _, err := zw.Write(raw); err != nil {
			zw.Close()
			return fail(err)
		}
		if err := zw.Close(); err != nil {
			return fail(err)
		}
	case codecXz:
		zw, err := xz.NewWriter(out)
		if err != nil {
			return fail(err)
		}
		if _, err := zw.Write(raw); err != nil {
			zw.Close()
			return fail(err)
		}
		if err := zw.Close(); err != nil {
			return fail(err)
		}
	case codecLz4:
		zw := lz4.NewWriter(out)
		if _, err := zw.Write(raw); err != nil {
			zw.Close()
			return fail(err)
		}
		if err := zw.Close(); err != nil {
			return fail(err)
		}
	case codecNone:
		if _, err := out.Write(raw); err != nil {
			return fail(err)
		}
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// injectInitramfsFile appends a file to a compressed initramfs cpio
// (gzip or zstd) or a plain uncompressed one. The kernel unpacks concatenated archives, so the
// payload is added as a second newc archive after the original stream
// — no walk or rewrite of the existing entries needed.
func injectInitramfsFile(initrd, name string, data []byte, mode int64) error {
	codec, err := initramfsMagic(initrd)
	if err != nil {
		return err
	}
	raw, err := decodeInitramfs(initrd, codec)
	if err != nil {
		return err
	}

	var buf bytes.Buffer
	buf.Write(raw)
	padTo(&buf, 512)
	writeNewcEntry(&buf, name, data, mode)
	writeNewcEntry(&buf, "TRAILER!!!", nil, 0)
	padTo(&buf, 512)
	return encodeInitramfs(initrd, codec, buf.Bytes())
}

// padTo zero-pads the buffer up to a multiple of n — cpio archives
// start on 512-byte boundaries, entry fields align to 4.
func padTo(buf *bytes.Buffer, n int) {
	for buf.Len()%n != 0 {
		buf.WriteByte(0)
	}
}

// writeNewcEntry emits one SVR4-newc header + name + data block. The
// thirteen hex fields follow "070701": ino, mode, uid, gid, nlink,
// mtime, size, dev-major/minor, rdev-major/minor, namesize, check.
func writeNewcEntry(buf *bytes.Buffer, name string, data []byte, mode int64) {
	fmt.Fprintf(buf, "070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x",
		1, 0o100000|mode, 0, 0, 1, 0, len(data), 0, 0, 0, 0, len(name)+1, 0)
	buf.WriteString(name)
	buf.WriteByte(0)
	padTo(buf, 4)
	buf.Write(data)
	padTo(buf, 4)
}

// alpineRelease extracts the repository tag ("v3.22") from an
// alpine-virt-3.22.7-x86_64.iso style name so the written
// repositories match the release actually being installed.
var alpineReleaseRe = regexp.MustCompile(`(\d+)\.(\d+)`)

func alpineRelease(isoPath string) string {
	if m := alpineReleaseRe.FindStringSubmatch(
		filepath.Base(isoPath)); m != nil {
		return "v" + m[1] + "." + m[2]
	}
	return "latest-stable"
}

// isoVolumeID reads the ISO9660 primary volume descriptor's volume
// identifier — the string dracut's root=live:CDLABEL= matches against
// the attached media's filesystem label.
func isoVolumeID(isoPath string) (string, error) {
	f, err := os.Open(isoPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, 2048)
	if _, err := f.ReadAt(buf, 16*2048); err != nil {
		return "", err
	}
	if buf[0] != 1 || string(buf[1:6]) != "CD001" {
		return "", fmt.Errorf("no ISO9660 primary volume descriptor")
	}
	id := string(buf[40:72])
	if i := strings.IndexByte(id, 0); i >= 0 {
		id = id[:i]
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("empty volume identifier")
	}
	return id, nil
}

// extractCasperBootfiles pulls the casper/ kernel+initrd pair from a
// live-ISO and returns them keyed "vmlinuz"/"initrd". Respins rename
// the initrd across initrd, initrd.gz, initrd.lz and further variants
// (Zorin 17 ships none of those spellings) — when the fixed candidates
// miss, take whatever vmlinuz*/initrd* the casper dir carries.
func extractCasperBootfiles(isoPath, vmDir string) (map[string]string, error) {
	got, err := extractCandidates(isoPath, vmDir, [][]string{
		{"casper", "vmlinuz", "initrd"},
		{"casper", "vmlinuz", "initrd.gz"},
		{"casper", "vmlinuz", "initrd.lz"},
	})
	if err == nil {
		// Normalise keys: callers expect "vmlinuz"/"initrd" regardless
		// of the on-disc initrd flavour — extractCandidates keys the
		// map by the real filename (initrd.lz etc.).
		for _, k := range []string{"initrd", "initrd.gz", "initrd.lz"} {
			if p, ok := got[k]; ok {
				return map[string]string{
					"vmlinuz": got["vmlinuz"], "initrd": p}, nil
			}
		}
	}
	names, lerr := listISODir(isoPath, "casper")
	if lerr != nil {
		return nil, err
	}
	var kern, init string
	for _, n := range names {
		if kern == "" && strings.HasPrefix(n, "vmlinuz") {
			kern = n
		}
		if init == "" && strings.HasPrefix(n, "initrd") {
			init = n
		}
	}
	if kern == "" || init == "" {
		return nil, err
	}
	got, err = extractBootfiles(isoPath, "casper", vmDir,
		[]string{kern, init})
	if err != nil {
		return nil, err
	}
	return map[string]string{"vmlinuz": got[kern], "initrd": got[init]}, nil
}

// isoHasTopDir reports whether any of names appears as a directory
// entry in the ISO's root (normalised name matching). Cheap marker
// probe for family detection — manjaro media carries a top-level
// MISO or MANJARO dir where stock archiso has ARCH/.
func isoHasTopDir(isoPath string, names ...string) (hit bool, err error) {
	defer isoPanicGuard(isoPath, &err)
	f, err := os.Open(isoPath)
	if err != nil {
		return false, err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return false, err
	}
	root, err := img.RootDir()
	if err != nil {
		return false, err
	}
	kids, err := isoChildren(root)
	if err != nil {
		return false, err
	}
	for _, k := range kids {
		if !k.IsDir() {
			continue
		}
		name := strings.SplitN(k.Name(), ";", 2)[0]
		name = strings.TrimSuffix(name, ".")
		for _, want := range names {
			if dirMatch(name, want) {
				return true, nil
			}
		}
	}
	return false, nil
}
