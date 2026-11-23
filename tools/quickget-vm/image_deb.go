// image_deb.go — Debian package (.deb) extraction for preinstalled
// disk-image artifacts (Virtual OS Museum machine packages).
//
// A .deb is an `ar` archive holding debian-binary, control.tar.* and
// data.tar.*; the payload is a tar stream, itself gz/xz/zst/bz2 or
// uncompressed. Museum image packages place the guest disk under
// var/lib/os_museum/images/<platform>/<machine>/<machine>_config/
// alongside a RUN_QEMU scriptlet — we extract regular files only
// (symlinks like _boot→scripts are launcher plumbing, not payload).
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
	"github.com/ulikunitz/xz/lzma"
)

// arLongName resolves a GNU '//' table reference: member names are
// '\n'-separated and "/<off>" points at the name's first byte.
func arLongName(tab string, off int) string {
	if off < 0 || off >= len(tab) {
		return ""
	}
	if end := strings.IndexByte(tab[off:], '\n'); end >= 0 {
		return tab[off : off+end]
	}
	return tab[off:]
}

// arNextMember reads the next real ar member header, resolving the
// GNU '//' long-name table and BSD '#1/' extended names, and returns
// the member name, remaining payload size and pad bytes. '//'
// (name table) and '/' (symbol table) pseudo-members are consumed
// internally. For '#1/' the name bytes are read here so size is the
// payload left in br; pad still aligns on the header's declared size.
func arNextMember(br *bufio.Reader, longs *string) (name string, size, pad int64, err error) {
	for {
		hdr := make([]byte, 60)
		if _, err := io.ReadFull(br, hdr); err != nil {
			return "", 0, 0, err
		}
		if hdr[58] != '`' || hdr[59] != '\n' {
			return "", 0, 0, fmt.Errorf("bad ar header")
		}
		var dsize int64
		if _, err := fmt.Sscanf(string(hdr[48:58]), "%d", &dsize); err != nil || dsize < 0 {
			return "", 0, 0, fmt.Errorf("bad ar member size")
		}
		pad = 0
		if dsize%2 == 1 {
			pad = 1
		}
		raw := strings.TrimSpace(string(hdr[:16]))
		switch {
		case raw == "//":
			tab := make([]byte, dsize)
			if _, err := io.ReadFull(br, tab); err != nil {
				return "", 0, 0, err
			}
			*longs = string(tab)
			br.Discard(int(pad))
			continue
		case raw == "/":
			br.Discard(int(dsize + pad))
			continue
		case strings.HasPrefix(raw, "#1/"):
			var n int
			if _, err := fmt.Sscanf(raw[3:], "%d", &n); err != nil || n < 0 || int64(n) > dsize {
				return "", 0, 0, fmt.Errorf("bad ar extended name %q", raw)
			}
			nb := make([]byte, n)
			if _, err := io.ReadFull(br, nb); err != nil {
				return "", 0, 0, err
			}
			return string(nb), dsize - int64(n), pad, nil
		case strings.HasPrefix(raw, "/") && len(raw) > 1:
			var off int
			if _, err := fmt.Sscanf(raw[1:], "%d", &off); err != nil {
				return "", 0, 0, fmt.Errorf("bad ar long-name ref %q", raw)
			}
			return arLongName(*longs, off), dsize, pad, nil
		default:
			return strings.TrimSuffix(raw, "/"), dsize, pad, nil
		}
	}
}

// decompressMemberStream wraps r in the decompressor matching the
// payload's magic bytes, sniffing through a buffered reader so the
// caller's stream position is preserved.
func decompressMemberStream(r io.Reader) (io.ReadCloser, error) {
	br := bufio.NewReader(r)
	head, _ := br.Peek(6) // short reads at EOF are fine — checks are len-guarded
	switch {
	case len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b:
		return gzip.NewReader(br)
	case len(head) >= 6 && bytes.Equal(head[:6], []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		xr, err := xz.NewReader(br)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(xr), nil
	case len(head) >= 4 && bytes.Equal(head[:4], []byte{0x28, 0xb5, 0x2f, 0xfd}):
		zr, err := zstd.NewReader(br)
		if err != nil {
			return nil, err
		}
		return zr.IOReadCloser(), nil
	case len(head) >= 3 && bytes.Equal(head[:3], []byte{'B', 'Z', 'h'}):
		return io.NopCloser(bzip2.NewReader(br)), nil
	case vomLooksLZMA(head):
		// Legacy .lzma has no magic — the probe is conservative
		// (canonical props byte or all-FF unknown-size marker) and a
		// failed decode falls back to the raw-tar path.
		if lr, err := lzma.NewReader(br); err == nil {
			return io.NopCloser(lr), nil
		}
		return io.NopCloser(br), nil
	default:
		return io.NopCloser(br), nil
	}
}

// vomLooksLZMA recognises a .lzma member header: props byte (≤ 0xe0;
// 0x5d is the lc=3/lp=0/pb=2 canonical value dpkg-era packages use),
// 4-byte dict size, then either an explicit size or the 8×0xFF
// "unknown" marker.
func vomLooksLZMA(head []byte) bool {
	if len(head) < 13 || head[0] > 0xe0 {
		return false
	}
	if head[0] == 0x5d {
		return true
	}
	for _, b := range head[5:13] {
		if b != 0xff {
			return false
		}
	}
	return true
}

// extractTarPayload writes the regular-file members of a tar stream
// into dest — tar-slip safe, symlinks/devices skipped.
func extractTarPayload(r io.Reader, dest string) error {
	tr := tar.NewReader(r)
	// Museum packages alias media through symlinks (fda.img ->
	// linux-0.00): the role-bearing name sits on the link while the
	// payload is an extensionless sibling. Regular-file extraction
	// drops the link and classification then finds nothing, so safe
	// internal links are remembered and materialised as copies once
	// every regular file exists.
	type tarLink struct {
		link, target string
		hard         bool // TypeLink: target is archive-root-relative
	}
	var links []tarLink
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		// tar-slip: member names must stay inside dest. Museum tars
		// carry a leading '/' ("/var/lib/...") — strip it like GNU
		// tar does, then require the remainder to be local.
		name := strings.TrimPrefix(hdr.Name, "/")
		name = strings.TrimPrefix(name, "./")
		if !filepath.IsLocal(name) {
			continue
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			target := strings.TrimPrefix(hdr.Linkname, "/")
			target = strings.TrimPrefix(target, "./")
			if filepath.IsLocal(target) {
				links = append(links, tarLink{name, target,
					hdr.Typeflag == tar.TypeLink})
			}
			continue
		}
		// Only regular files — museum symlinks (_boot→scripts) are
		// launcher plumbing; device nodes/FIFOs are never payload.
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if uint64(hdr.Size) > extractMaxMember {
			continue
		}
		out := filepath.Join(dest, name)
		if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
			return err
		}
		w, err := os.Create(out)
		if err != nil {
			return err
		}
		if _, err := io.Copy(w, tr); err != nil {
			w.Close()
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
	}
	// Resolve links iteratively: a link may alias another link, so
	// repeat until a pass makes no progress. Only already-extracted
	// regular files qualify — dangling or out-of-tree targets stay
	// unresolved rather than materialising host paths.
	done := make([]bool, len(links))
	for pass := 0; pass < len(links); pass++ {
		progress := false
		for i, l := range links {
			if done[i] {
				continue
			}
			rel := l.target
			if !l.hard {
				// Symlink targets resolve against the link's own
				// directory (fda.img -> linux-0.00 means a sibling).
				rel = filepath.Join(filepath.Dir(l.link), l.target)
			}
			src := filepath.Join(dest, rel)
			st, err := os.Stat(src)
			if err != nil || !st.Mode().IsRegular() {
				continue
			}
			dst := filepath.Join(dest, l.link)
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				continue
			}
			if err := copyFile(src, dst); err != nil {
				continue
			}
			done[i] = true
			progress = true
		}
		if !progress {
			break
		}
	}
	return nil
}

// extractDeb streams the data.tar.* member of a .deb into dest.
// Members are walked sequentially — non-data members are discarded
// without buffering, so peak memory stays at the decompressor's
// window rather than the .deb size (museum debs reach ~2.4 GB).
func extractDeb(debPath, dest string) error {
	f, err := os.Open(debPath)
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<20)
	magic := make([]byte, 8)
	if _, err := io.ReadFull(br, magic); err != nil || string(magic) != "!<arch>\n" {
		return fmt.Errorf("not an ar archive")
	}
	var longs string
	for {
		name, size, pad, err := arNextMember(br, &longs)
		if err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return fmt.Errorf("deb has no data.tar member")
			}
			return err
		}
		if strings.HasPrefix(name, "data.tar") {
			rc, err := decompressMemberStream(io.LimitReader(br, size))
			if err != nil {
				return err
			}
			defer rc.Close()
			return extractTarPayload(rc, dest)
		}
		if _, err := io.CopyN(io.Discard, br, size); err != nil {
			return err
		}
		br.Discard(int(pad))
	}
}

// vomDiskExtensions are suffixes mediaLines maps to disk_img=.
// Anything else gets converted through qemu-img to disk.qcow2.
// Museum-proprietary containers (.pimg/.pfdc/.psi/…) classify too —
// vomPromoteMedia converts or reports them unsupported.
var vomDiskExtensions = []string{".qcow2", ".vmdk", ".raw", ".img", ".vdi", ".qcow_img",
	".pimg", ".pfdc", ".psi", ".pbi", ".imd", ".chd"}

// vomMediaSuffixes are the image suffixes the museum's img_opts
// recognises (pc platform): cdrom/hda/fda/hdb + <role><suffix>.
var vomMediaSuffixes = []string{
	".qcow2", ".vmdk", ".raw", ".img", ".vdi", ".qcow_img",
	".iso", ".dsk", ".bin", ".fdi", ".ima", ".hdm", ".fdd", ".tdd",
	".pimg", ".pfdc", ".psi", ".pbi", ".imd", ".chd",
}

// vomMedia holds the role-classified payload files of a museum
// machine package: the hard disk becomes the system disk, hdb
// attaches via conf extra_disks=, the floppy via floppy= (raw only)
// and the cdrom via iso=. boot carries the -boot order letters the
// extraction derived (emulator cfg boot: key first, then every
// present role as fallback) — persisted as .vom-boot so mkconf can
// emit boot_order= even when the -info boot_script is a non-QEMU
// launcher with no qemu_hd/fd/cd mapping.
type vomMedia struct {
	disk      string
	disk2     string
	floppy    string
	cdrom     string
	kernel    string
	boot      string
	floppyPad bool
}

// vomRoleOf maps a basename to its museum drive role, mirroring
// get_img_name: "<role><suffix>" where role is fda/hda/hdb/cdrom.
func vomRoleOf(base string) (string, bool) {
	low := strings.ToLower(base)
	for _, suf := range vomMediaSuffixes {
		if !strings.HasSuffix(low, suf) {
			continue
		}
		stem := strings.TrimSuffix(low, suf)
		// Suffix may itself end in _fd (floppy variant markers).
		stem = strings.TrimSuffix(stem, "_fd")
		for _, role := range []string{"cdrom", "fda", "hda", "hdb"} {
			if stem == role {
				return role, true
			}
		}
		return "", false
	}
	return "", false
}

// vomCfgRef is a drive role declared by an emulator config file
// shipped inside the machine package. role uses the vomClassifyMedia
// buckets (fda/hda/hdb/cdrom); ord is the drive index inside the
// family so several floppies/disks resolve deterministically — the
// lowest index wins, then the largest file.
type vomCfgRef struct {
	role string
	ord  int
}

// vomCfgMediaRoles returns the media roles declared by the emulator
// configs inside a museum machine package (86box.cfg, bochsrc,
// pce-*.cfg), keyed by cleaned absolute path. Non-QEMU packages name
// payload files arbitrarily (dcp_3.2.img) because those emulators
// attach media through their own config — parsing it is the only
// authoritative classification.
func vomCfgMediaRoles(root string) (map[string]vomCfgRef, string) {
	roles := map[string]vomCfgRef{}
	boot := ""
	var cfgs []string
	_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		base := strings.ToLower(filepath.Base(p))
		if base == "86box.cfg" || base == "bochsrc" ||
			(strings.HasPrefix(base, "pce-") && strings.HasSuffix(base, ".cfg")) {
			cfgs = append(cfgs, p)
		}
		return nil
	})
	for _, cfg := range cfgs {
		data, err := os.ReadFile(cfg)
		if err != nil {
			continue
		}
		dir := filepath.Dir(cfg)
		base := strings.ToLower(filepath.Base(cfg))
		switch {
		case base == "86box.cfg":
			vomParse86BoxCfg(string(data), dir, roles)
		case base == "bochsrc":
			if b := vomParseBochsCfg(string(data), dir, roles); b != "" && boot == "" {
				boot = b
			}
		default:
			vomParsePceCfg(string(data), dir, roles)
		}
	}
	return roles, boot
}

// vomSetCfgRole records fn (relative to the cfg's directory) under
// role; the lowest drive index wins when several entries collide.
func vomSetCfgRole(roles map[string]vomCfgRef, dir, fn, role string, ord int) {
	fn = strings.Trim(strings.TrimSpace(fn), `"'`)
	if fn == "" || strings.Contains(fn, "..") {
		return
	}
	p := filepath.Clean(filepath.Join(dir, fn))
	if old, ok := roles[p]; ok && old.ord <= ord {
		return
	}
	roles[p] = vomCfgRef{role: role, ord: ord}
}

var vom86FnRe = regexp.MustCompile(`(?i)^\s*(fdd|hdd|cdrom)_(\d+)_fn\s*=\s*(.+?)\s*$`)

// vomParse86BoxCfg reads 86box.cfg drive assignments: fdd_XX_fn →
// floppy, hdd_01_fn → system disk, hdd_02+_fn → extra disk,
// cdrom_XX_fn → cdrom.
func vomParse86BoxCfg(text, dir string, roles map[string]vomCfgRef) {
	for _, line := range strings.Split(text, "\n") {
		m := vom86FnRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		idx, _ := strconv.Atoi(m[2])
		var role string
		switch strings.ToLower(m[1]) {
		case "fdd":
			role = "fda"
		case "hdd":
			if idx <= 1 {
				role = "hda"
			} else {
				role = "hdb"
			}
		default:
			role = "cdrom"
		}
		vomSetCfgRole(roles, dir, m[3], role, idx)
	}
}

// vomBochsPath extracts the first quoted (or bare) filename from a
// bochsrc value such as `1_44="cnix.bin", status=inserted` or
// `type=disk, path="cnix.img", cylinders=20`.
func vomBochsPath(val string) string {
	if i := strings.Index(val, `"`); i >= 0 {
		if j := strings.Index(val[i+1:], `"`); j >= 0 {
			return val[i+1 : i+1+j]
		}
	}
	for _, tok := range strings.FieldsFunc(val, func(r rune) bool {
		return r == ',' || r == ' '
	}) {
		if tok != "" {
			return strings.Trim(tok, `"'`)
		}
	}
	return ""
}

// vomParseBochsCfg reads bochsrc drive lines: floppya/floppyb →
// floppy, ataN-master/slave with type=disk → hard disks in channel
// order, type=cdrom → cdrom. The `boot:` key names the curator's
// first-boot device (floppy/disk/cdrom/network) — returned as the
// matching -boot order letter ("" when absent/unrecognised).
func vomParseBochsCfg(text, dir string, roles map[string]vomCfgRef) string {
	type ataDev struct {
		ord  int
		path string
	}
	var flops []ataDev
	var disks, cds []ataDev
	boot := ""
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)
		switch {
		case key == "boot":
			if f := strings.Fields(val); len(f) > 0 {
				switch strings.ToLower(f[0]) {
				case "floppy":
					boot = "a"
				case "disk":
					boot = "c"
				case "cdrom":
					boot = "d"
				case "network":
					boot = "n"
				}
			}
		case key == "floppya" || key == "floppyb":
			if fn := vomBochsPath(val); fn != "" {
				ord := 0
				if key == "floppyb" {
					ord = 1
				}
				flops = append(flops, ataDev{ord: ord, path: fn})
			}
		case strings.HasPrefix(key, "ata") &&
			(strings.HasSuffix(key, "-master") || strings.HasSuffix(key, "-slave")):
			fn := vomBochsPath(val)
			if fn == "" {
				continue
			}
			ch := 0
			if len(key) > 3 && key[3] >= '0' && key[3] <= '9' {
				ch = int(key[3] - '0')
			}
			ord := ch*2 + boolInt(strings.HasSuffix(key, "-slave"))
			switch {
			case strings.Contains(val, "type=cdrom"):
				cds = append(cds, ataDev{ord: ord, path: fn})
			case strings.Contains(val, "type=disk"):
				disks = append(disks, ataDev{ord: ord, path: fn})
			}
		}
	}
	sort.Slice(flops, func(i, j int) bool { return flops[i].ord < flops[j].ord })
	if len(flops) > 0 {
		vomSetCfgRole(roles, dir, flops[0].path, "fda", flops[0].ord)
	}
	sort.Slice(disks, func(i, j int) bool { return disks[i].ord < disks[j].ord })
	for i, d := range disks {
		role := "hda"
		if i > 0 {
			role = "hdb"
		}
		vomSetCfgRole(roles, dir, d.path, role, d.ord)
	}
	sort.Slice(cds, func(i, j int) bool { return cds[i].ord < cds[j].ord })
	if len(cds) > 0 {
		vomSetCfgRole(roles, dir, cds[0].path, "cdrom", cds[0].ord)
	}
	return boot
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// vomParsePceCfg reads pce-*.cfg disk blocks: `disk { … file = "x" }`
// entries under the fdc section are floppy drives (drive = 0x00-0x03);
// hdd/cdrom blocks map likewise. Best-effort — .imd payloads still
// need a format converter downstream.
func vomParsePceCfg(text, dir string, roles map[string]vomCfgRef) {
	block := ""
	ord := 0
	var files []string
	var blockRole string
	flush := func() {
		// PCE lists alternative files per drive (fd0.pfdc then
		// fd0.img): the emulator uses the first that exists, so do
		// the same — stat each candidate relative to the cfg dir.
		// disk {} blocks serve both controllers: drive 0x00-0x03 is
		// the fdc (floppy), 0x80+ the hdc (hard disk).
		role := blockRole
		if role == "fda" {
			switch {
			case ord > 0x80:
				role = "hdb"
			case ord == 0x80:
				role = "hda"
			}
		}
		if role != "" {
			for _, fn := range files {
				fn = strings.Trim(strings.TrimSpace(fn), `"'`)
				if fn == "" || strings.Contains(fn, "..") {
					continue
				}
				if _, err := os.Stat(filepath.Join(dir, fn)); err == nil {
					vomSetCfgRole(roles, dir, fn, role, ord)
					break
				}
			}
		}
		files = nil
	}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasSuffix(line, "{") {
			flush()
			block = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(line, "{")))
			blockRole = ""
			switch {
			case block == "disk" || block == "floppy":
				blockRole = "fda"
			case strings.Contains(block, "hdd") || strings.Contains(block, "hard"):
				blockRole = "hda"
			case strings.Contains(block, "cd"):
				blockRole = "cdrom"
			}
			continue
		}
		if line == "}" {
			flush()
			block = ""
			blockRole = ""
			continue
		}
		if blockRole == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "file":
			files = append(files, strings.Trim(strings.TrimSpace(v), `"`))
		case "drive":
			if n, err := strconv.ParseUint(strings.TrimSpace(v), 0, 8); err == nil {
				ord = int(n)
			}
		}
	}
	flush()
}

// vomClassifyMedia walks extracted files and returns the largest
// payload per drive role. Files without a role prefix fall back to
// the historical behaviour: the largest disk-suffix file is the
// system disk, and a stray .iso is treated as cdrom media — but only
// when the package ships no emulator config, which is then the
// authoritative media list.
func vomClassifyMedia(root string) (vomMedia, error) {
	var m vomMedia
	cfgRoles, cfgBoot := vomCfgMediaRoles(root)
	hasCfg := len(cfgRoles) > 0
	type cand struct {
		ord  int
		size int64
	}
	best := map[string]cand{}
	path := map[string]string{}
	consider := func(p string, size int64, role string, ord int) {
		cur, ok := best[role]
		if !ok || ord < cur.ord || (ord == cur.ord && size > cur.size) {
			best[role] = cand{ord: ord, size: size}
			path[role] = p
		}
	}
	err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		base := filepath.Base(p)
		low := strings.ToLower(p)
		if ref, hit := cfgRoles[filepath.Clean(p)]; hit {
			consider(p, fi.Size(), ref.role, ref.ord)
			return nil
		}
		role, ok := vomRoleOf(base)
		if !ok {
			if hasCfg {
				// With an emulator config present, unprefixed
				// payloads are launcher plumbing (ROMs, NVRAM,
				// logs) — only cfg-referenced files are media.
				return nil
			}
			// Unprefixed payload: .iso → cdrom, kernel image names
			// → kernel (direct-boot boot_root packages), known disk
			// suffix → candidate system disk.
			switch {
			case strings.HasSuffix(low, ".iso"):
				role = "cdrom"
			case vomKernelRole(base):
				role = "kernel"
			default:
				known := false
				for _, ext := range vomDiskExtensions {
					if strings.HasSuffix(low, ext) {
						known = true
						break
					}
				}
				if !known {
					return nil
				}
				role = "hda"
			}
		}
		consider(p, fi.Size(), role, 1<<30)
		return nil
	})
	if err != nil {
		return m, err
	}
	m.disk = path["hda"]
	m.disk2 = path["hdb"]
	m.floppy = path["fda"]
	m.cdrom = path["cdrom"]
	m.kernel = path["kernel"]
	// Kernel-named payloads that carry a boot sector but no bzImage
	// setup header are floppy images (linux-0.01 boot/root): QEMU's
	// x86 -kernel loader requires "HdrS" at 0x202, so kernel= would
	// silently fall back to ROM boot. Reclassify as floppy media —
	// BIOS executes the sector directly. Verified end-to-end: the
	// image boots, loads the kernel and reaches its own panic.
	if m.kernel != "" && m.floppy == "" && vomBootSectorImage(m.kernel) {
		m.floppy, m.kernel = m.kernel, ""
		m.floppyPad = true
	}
	// hdb-only packages (kernel-direct boot_root variants whose
	// launcher needs media we cannot express) still classify: the
	// secondary disk is promoted and the conf honestly reports no
	// boot device instead of mis-wiring the .deb as an image.
	if m.disk == "" && m.disk2 == "" && m.floppy == "" && m.cdrom == "" && m.kernel == "" {
		return m, fmt.Errorf("no disk image found")
	}
	m.boot = vomBootOrder(cfgBoot, m)
	return m, nil
}

// vomBootOrder builds the -boot order string for a museum machine:
// the emulator cfg's own boot: device (bochsrc) leads, then every
// present boot role follows as firmware fallback in hda→fda→cdrom
// priority (c,a,d). hdb/fathd are data disks and never boot. The
// result persists as .vom-boot so mkconf can emit boot_order= for
// non-QEMU boot_scripts the -info mapping cannot honour.
func vomBootOrder(cfgBoot string, m vomMedia) string {
	var b strings.Builder
	seen := map[byte]bool{}
	add := func(l byte) {
		if !seen[l] {
			seen[l] = true
			b.WriteByte(l)
		}
	}
	if cfgBoot != "" {
		for i := 0; i < len(cfgBoot); i++ {
			add(cfgBoot[i])
		}
	}
	for _, r := range []struct {
		set bool
		l   byte
	}{
		{m.disk != "", 'c'},
		{m.floppy != "", 'a'},
		{m.cdrom != "", 'd'},
	} {
		if r.set {
			add(r.l)
		}
	}
	return b.String()
}

// vomKernelRole reports whether a basename looks like a direct-boot
// kernel image — vmlinux*, bzImage*, kernel* followed by a version
// separator or nothing (kernel4.19, bzImage.efi, vmlinux-0.01). Plain
// "kernel" config files (kernelconfig, kernel.org) are rejected.
func vomKernelRole(base string) bool {
	low := strings.ToLower(base)
	for _, p := range []string{"vmlinux", "bzimage", "kernel"} {
		if !strings.HasPrefix(low, p) {
			continue
		}
		rest := low[len(p):]
		if rest == "" {
			return true
		}
		switch rest[0] {
		case '-', '.', '_', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			return true
		}
	}
	return false
}

// vomContainerMagic reports whether path holds a QEMU/VMDK container
// rather than a raw sector stream. Museum payloads named *.img/*.bin
// are sometimes QCOW v1 or VMDK inside — renaming those to floppy.img
// feeds container bytes to the guest as sectors (unbootable). The
// disk path already sniffs via diskFormatFor; aux media need the
// same check before a rename shortcut.
func vomContainerMagic(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [4]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return false
	}
	return hdr == [4]byte{'Q', 'F', 'I', 0xfb} || // QCOW v1/v2/v3
		string(hdr[:]) == "KDMV" || // VMDK sparse extent
		string(hdr[:]) == "# Di" // VMDK text descriptor
}

// vomBootSectorImage reports whether path holds a BIOS-bootable
// sector image rather than a QEMU-loadable kernel: no "HdrS"
// setup header at 0x202 (what x86 -kernel requires) but the
// classic 0x55AA boot signature closing sector zero. Payloads
// like linux-0.01's vmlinux-* are concatenated bootsect+setup+
// system images written to a floppy, not bzImages.
func vomBootSectorImage(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [1024]byte
	n, _ := io.ReadFull(f, hdr[:])
	if n < 512 {
		return false
	}
	if n > 0x206 && string(hdr[0x202:0x206]) == "HdrS" {
		return false
	}
	return hdr[0x1FE] == 0x55 && hdr[0x1FF] == 0xAA
}

// vomPadFile extends path with zero bytes up to size when smaller.
// Reclassified boot-sector payloads are raw sector streams, not a
// standard floppy geometry — padding to 1.44M gives QEMU's floppy
// controller a well-defined CHS layout (the geometry period
// software expects when dd'd to a real drive).
func vomPadFile(path string, size int64) {
	st, err := os.Stat(path)
	if err != nil || st.Size() >= size {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Seek(size-1, io.SeekStart); err != nil {
		return
	}
	_, _ = f.Write([]byte{0})
}

// vomPickDisk chooses the guest system disk from extracted files:
// the largest regular file carrying a known disk-image suffix.
func vomPickDisk(root string) (string, int64, error) {
	m, err := vomClassifyMedia(root)
	if err != nil {
		return "", 0, err
	}
	if m.disk == "" {
		return "", 0, fmt.Errorf("no disk image found")
	}
	st, err := os.Stat(m.disk)
	if err != nil {
		return "", 0, err
	}
	return m.disk, st.Size(), nil
}

// vomExtractDisk downloads-extracts a museum .deb inside vmPath,
// moves the guest disk to vmPath/disk<ext> and returns its basename.
// Returns "" + error text via ok=false so the normRule can fall back
// to leaving the .deb in place (mediaLines would mis-wire it, but a
// loud failure beats a silently wrong conf).
func vomExtractDisk(debPath, vmPath string) (string, bool) {
	tmp := filepath.Join(vmPath, ".vom-extract")
	os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0755); err != nil {
		fmt.Println("vom: " + err.Error())
		return "", false
	}
	defer os.RemoveAll(tmp)
	if err := extractDeb(debPath, tmp); err != nil {
		fmt.Println("vom: deb extract failed: " + err.Error())
		return "", false
	}
	m, err := vomClassifyMedia(tmp)
	if err != nil {
		fmt.Println("vom: " + err.Error())
		return "", false
	}
	// Pure floppy/cdrom machines ship no hda payload — give them an
	// empty scratch disk so the conf's disk_img= resolves; SeaBIOS
	// finds no boot sector on it and falls through to fda/cdrom.
	if m.disk == "" {
		if err := run("qemu-img", "create", "-f", "qcow2",
			filepath.Join(vmPath, "disk.qcow2"), "512M"); err != nil {
			fmt.Println("vom: scratch disk: " + err.Error())
			return "", false
		}
		m.disk = filepath.Join(vmPath, "disk.qcow2")
	}
	promoted, ok := vomPromoteMedia(m, vmPath)
	if !ok {
		return "", false
	}
	// Persist the derived boot order: mkconf may run in a separate
	// invocation (or on an already-extracted dir) where the media
	// roles are no longer visible — the marker carries them.
	if m.boot != "" {
		if err := os.WriteFile(filepath.Join(vmPath, ".vom-boot"),
			[]byte(m.boot+"\n"), 0644); err != nil {
			fmt.Println("vom: boot marker: " + err.Error())
		}
	}
	return promoted, true
}

// vomPromote converts one extracted payload to its VM-dir name and
// returns the system-disk basename for mediaLines. disk<ext> is the
// boot disk, floppy.img is raw floppy media (conf floppy=), cdrom.iso
// is cdrom media (conf iso=) — the conf_gen hook wires the extras.
func vomPromoteMedia(m vomMedia, vmPath string) (string, bool) {
	// Museum-proprietary containers (PCE PIMG/PFDC/…, MAME CHD):
	// convert the supported ones to raw, fail loudly on the rest.
	if vomMediaNeedsConvert(m.disk) {
		if reason := vomConvertMediaToRaw(m.disk,
			filepath.Join(vmPath, "disk.img")); reason != "" {
			fmt.Println("vom: " + reason)
			return "", false
		}
		m.disk = filepath.Join(vmPath, "disk.img")
	}
	ext := strings.ToLower(filepath.Ext(m.disk))
	// Museum .qcow_img payloads are QCOW v1, not qcow2 — they need a
	// real qemu-img convert, not a rename that would produce a file
	// modern QEMU rejects ("Unsupported qcow2 version 1").
	qcowV1 := ext == ".qcow_img"
	if qcowV1 {
		ext = ".qcow2"
	}
	diskName := "disk" + ext
	// mediaLines only recognises a fixed suffix set — convert
	// anything else (raw .bin/.dsk payloads) to disk.qcow2.
	known := false
	for _, e := range []string{".qcow2", ".vmdk", ".raw", ".img", ".vdi"} {
		if ext == e {
			known = true
			break
		}
	}
	if !known {
		diskName = "disk.qcow2"
	}
	// The scratch disk was already created at this name in vmPath;
	// a real payload always has a different basename (hda.*).
	if filepath.Base(m.disk) != diskName {
		if !known || qcowV1 {
			if err := run("qemu-img", "convert", "-O", "qcow2", m.disk,
				filepath.Join(vmPath, diskName)); err != nil {
				fmt.Println("vom: qemu-img convert: " + err.Error())
				return "", false
			}
		} else if err := os.Rename(m.disk, filepath.Join(vmPath, diskName)); err != nil {
			fmt.Println("vom: move disk: " + err.Error())
			return "", false
		}
	}
	// Second hard disk (hdb.* payload): keep known VM formats as-is
	// and flatten anything else to a raw image — extra_disks carries
	// the explicit :format suffix so the launcher never guesses.
	if m.disk2 != "" {
		dext := strings.ToLower(filepath.Ext(m.disk2))
		if vomMediaNeedsConvert(m.disk2) {
			if reason := vomConvertMediaToRaw(m.disk2,
				filepath.Join(vmPath, "hdb.img")); reason != "" {
				fmt.Println("vom: hdb " + reason)
				m.disk2 = ""
			} else {
				m.disk2 = filepath.Join(vmPath, "hdb.img")
				dext = ".img"
			}
		}
		if m.disk2 == "" {
			// Unsupported proprietary hdb payload — already reported.
		} else {
			switch dext {
			case ".qcow2", ".vmdk", ".vdi":
				if err := os.Rename(m.disk2,
					filepath.Join(vmPath, "hdb"+dext)); err != nil {
					fmt.Println("vom: move hdb: " + err.Error())
				}
			case ".qcow_img":
				// QCOW v1 → qcow2 (same conversion the system disk needs).
				if err := run("qemu-img", "convert", "-O", "qcow2", m.disk2,
					filepath.Join(vmPath, "hdb.qcow2")); err != nil {
					fmt.Println("vom: hdb qcow convert: " + err.Error())
				}
			default:
				if err := run("qemu-img", "convert", "-O", "raw", m.disk2,
					filepath.Join(vmPath, "hdb.img")); err != nil {
					fmt.Println("vom: hdb convert: " + err.Error())
				}
			}
		}
	}
	// Direct-boot kernel payloads (boot_root packages): keep the file
	// under a fixed name so conf_gen can wire kernel= deterministically.
	if m.kernel != "" {
		if err := os.Rename(m.kernel, filepath.Join(vmPath, "kernel")); err != nil {
			fmt.Println("vom: move kernel: " + err.Error())
		}
	}
	// Aux media are best-effort: a failure loses the floppy/cdrom
	// attachment but never the system disk.
	if m.floppy != "" {
		// conf floppy= always emits -drive if=floppy,format=raw.
		if vomMediaNeedsConvert(m.floppy) {
			if reason := vomConvertMediaToRaw(m.floppy,
				filepath.Join(vmPath, "floppy.img")); reason != "" {
				fmt.Println("vom: floppy " + reason)
				m.floppy = ""
			} else {
				m.floppy = filepath.Join(vmPath, "floppy.img")
			}
		}
		low := strings.ToLower(m.floppy)
		if (strings.HasSuffix(low, ".img") || strings.HasSuffix(low, ".raw")) &&
			!vomContainerMagic(m.floppy) {
			if err := os.Rename(m.floppy, filepath.Join(vmPath, "floppy.img")); err != nil {
				fmt.Println("vom: move floppy: " + err.Error())
			}
		} else {
			// Containers (.qcow/.vmdk inside .img names) and unknown
			// suffixes both flatten to raw — qemu-img handles raw
			// input as a plain copy.
			if err := run("qemu-img", "convert", "-O", "raw", m.floppy,
				filepath.Join(vmPath, "floppy.img")); err != nil {
				fmt.Println("vom: floppy convert: " + err.Error())
			}
		}
		// Boot-sector payloads reclassified from kernel= arrive as
		// arbitrary-length raw streams; pad to a standard floppy
		// geometry so QEMU's drive reports sane CHS parameters.
		if m.floppyPad {
			vomPadFile(filepath.Join(vmPath, "floppy.img"), 1474560)
		}
	}
	// CD-ROM media: QEMU's -cdrom accepts ISO9660 and raw sector
	// images — keep the payload under a cdrom* name; conf_gen wires
	// it as iso= when the extension is one the launcher handles.
	if m.cdrom != "" {
		cext := strings.ToLower(filepath.Ext(m.cdrom))
		switch cext {
		case ".iso", ".img", ".bin":
			if vomContainerMagic(m.cdrom) {
				// Container bytes inside an .img/.bin name: QEMU's
				// -cdrom would feed them as sectors. Flatten to raw.
				if err := run("qemu-img", "convert", "-O", "raw", m.cdrom,
					filepath.Join(vmPath, "cdrom.img")); err != nil {
					fmt.Println("vom: cdrom convert: " + err.Error())
				}
			} else if err := os.Rename(m.cdrom,
				filepath.Join(vmPath, "cdrom"+cext)); err != nil {
				fmt.Println("vom: move cdrom: " + err.Error())
			}
		default:
			// Unrecognised cdrom suffix (.dsk/.fdi/…): convert to a
			// raw image — QEMU -cdrom accepts raw sector payloads.
			if err := run("qemu-img", "convert", "-O", "raw", m.cdrom,
				filepath.Join(vmPath, "cdrom.img")); err != nil {
				fmt.Println("vom: cdrom convert: " + err.Error())
			}
		}
	}
	return diskName, true
}

// vomInfoRef asks quickget-catalog for the machine's -info deb
// {url, sha256} — the small metadata package bundling INFO/info and
// the curator's INFO/screenshots/*.png set. Empty strings when the
// ref cannot be resolved (unknown slug, index offline without a baked
// fallback — best-effort callers tolerate it).
func vomInfoRef(slug string) (string, string) {
	cat, err := qelib.FindTool("quickget-catalog")
	if err != nil {
		return "", ""
	}
	out, err := execCommand(cat, "vom-info-ref", slug).Output()
	if err != nil {
		return "", ""
	}
	var ref struct {
		URL    string `json:"url"`
		SHA256 string `json:"sha256"`
	}
	if json.Unmarshal(out, &ref) != nil || ref.URL == "" {
		return "", ""
	}
	return ref.URL, ref.SHA256
}

// extractTarShots writes regular-file members whose path contains
// "/screenshots/" into dest, flattened to basename (the museum names
// them "NN_<desc>.png"). Count written.
func extractTarShots(r io.Reader, dest string) (int, error) {
	tr := tar.NewReader(r)
	n := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := filepath.Base(hdr.Name)
		if !strings.Contains(hdr.Name, "/screenshots/") ||
			!filepath.IsLocal(base) || base == "." {
			continue
		}
		if uint64(hdr.Size) > extractMaxMember {
			continue
		}
		if err := os.MkdirAll(dest, 0755); err != nil {
			return n, err
		}
		w, err := os.Create(filepath.Join(dest, base))
		if err != nil {
			return n, err
		}
		_, cpErr := io.Copy(w, tr)
		w.Close()
		if cpErr != nil {
			return n, cpErr
		}
		n++
	}
}

// extractDebShots streams a .deb's data.tar member like extractDeb
// but only keeps INFO*/screenshots payload files, flattened into dest.
func extractDebShots(debPath, dest string) (int, error) {
	f, err := os.Open(debPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<20)
	magic := make([]byte, 8)
	if _, err := io.ReadFull(br, magic); err != nil || string(magic) != "!<arch>\n" {
		return 0, fmt.Errorf("not an ar archive")
	}
	var longs string
	for {
		name, size, pad, err := arNextMember(br, &longs)
		if err != nil {
			return 0, fmt.Errorf("deb has no data.tar member")
		}
		if strings.HasPrefix(name, "data.tar") {
			rc, err := decompressMemberStream(io.LimitReader(br, size))
			if err != nil {
				return 0, err
			}
			defer rc.Close()
			return extractTarShots(rc, dest)
		}
		if _, err := io.CopyN(io.Discard, br, size); err != nil {
			return 0, err
		}
		br.Discard(int(pad))
	}
}

// vomFetchScreenshots drops the machine's museum-curated screenshots
// into <vmPath>/screenshots/ — fetched from its -info deb. Best-effort
// like vomFetchCommonImages: offline or ref failures leave nothing.
func vomFetchScreenshots(vmPath, slug string) {
	url, sha := vomInfoRef(slug)
	if url == "" {
		return
	}
	debPath := filepath.Join(vmPath, ".vom-info.deb")
	defer os.Remove(debPath)
	if fetchImage(url, debPath, sha) != 0 {
		return
	}
	_, _ = extractDebShots(debPath, filepath.Join(vmPath, "screenshots"))
}

// vomSlugFromImageDeb recovers the machine slug from its -image deb
// basename "os-museum-machine-<slug>-image_<rev>_all.deb". Slugs are
// hyphen/dot only, so the first "_" marks the deb-version boundary and
// the package name always ends in "-image".
func vomSlugFromImageDeb(base string) string {
	s := strings.TrimPrefix(base, "os-museum-machine-")
	s = strings.TrimSuffix(s, ".deb")
	if i := strings.Index(s, "_"); i > 0 {
		s = s[:i]
	}
	return strings.TrimSuffix(s, "-image")
}

// runVomShots implements `quickget-vm vom-shots <slug> [outdir]`:
// fetch the machine's -info deb, extract its bundled screenshots to
// outdir (default ~/.cache/quickemu/vom-shots/<slug>) and print
// {"shots": [paths]} — the offline-capable preview path QuickGUI uses
// for the 73 machines whose shots ship inside the deb but are not on
// the museum website.
func runVomShots(args []string) int {
	var pos []string
	capture := false
	vmDir, waitArg, outdir := "", "", ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			i++
			if i >= len(args) {
				return ""
			}
			return args[i]
		}
		switch {
		case a == "--capture" || a == "-capture":
			capture = true
		case a == "--vm" || a == "-vm":
			vmDir = next()
		case a == "--wait" || a == "-wait":
			waitArg = next()
		case a == "--outdir" || a == "-outdir":
			outdir = next()
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(os.Stderr, "vom-shots: unknown flag %q\n", a)
			return 2
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) < 1 {
		fmt.Fprintln(os.Stderr, "usage: quickget-vm vom-shots [--capture --vm <dir> --wait <secs,…> --outdir <dir>] <slug> [outdir|waits]")
		return 2
	}
	slug := pos[0]
	if capture {
		if len(pos) > 1 && waitArg == "" {
			waitArg = pos[1]
		}
		return runVomCapture(slug, vmDir, outdir, waitArg)
	}
	if len(pos) > 1 {
		outdir = pos[1]
	}
	if outdir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintln(os.Stderr, "vom-shots: no home dir:", err)
			return 1
		}
		outdir = filepath.Join(home, ".cache", "quickemu", "vom-shots", slug)
	}
	// Cached shots short-circuit the fetch — repeat invocations from
	// GUI previews stay offline.
	if ents, _ := filepath.Glob(filepath.Join(outdir, "*")); len(ents) > 0 {
		out, _ := json.Marshal(map[string]any{
			"shots": ents, "count": len(ents), "dir": outdir, "cached": true,
		})
		fmt.Println(string(out))
		return 0
	}
	url, sha := vomInfoRef(slug)
	if url == "" {
		fmt.Fprintf(os.Stderr, "vom-shots: no -info ref for %q\n", slug)
		return 1
	}
	tmp, err := os.MkdirTemp("", "vom-shots-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "vom-shots:", err)
		return 1
	}
	defer os.RemoveAll(tmp)
	debPath := filepath.Join(tmp, slug+".deb")
	if rc := fetchImage(url, debPath, sha); rc != 0 {
		fmt.Fprintln(os.Stderr, "vom-shots: fetch failed")
		return rc
	}
	n, err := extractDebShots(debPath, outdir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vom-shots:", err)
		return 1
	}
	ents, _ := filepath.Glob(filepath.Join(outdir, "*"))
	if ents == nil {
		ents = []string{}
	}
	out, _ := json.Marshal(map[string]any{
		"shots": ents, "count": len(ents), "dir": outdir, "written": n,
	})
	fmt.Println(string(out))
	return 0
}

// vomFetchCommonImages resolves the museum's shared STD-images
// package (fathd.img FAT scratch disk, dummy1440 blank floppy) via
// `quickget-catalog vom-common`, downloads it next to the machine
// deb, extracts and promotes the media. Best-effort: any failure
// leaves the VM without the shared images — never blocks the
// machine itself.
func vomFetchCommonImages(vmPath string) {
	cat, err := qelib.FindTool("quickget-catalog")
	if err != nil {
		return
	}
	out, err := execCommand(cat, "vom-common").Output()
	if err != nil {
		return
	}
	var ref struct {
		URL    string `json:"url"`
		SHA256 string `json:"sha256"`
	}
	if json.Unmarshal(out, &ref) != nil || ref.URL == "" {
		return
	}
	debPath := filepath.Join(vmPath, ".vom-common.deb")
	if fetchImage(ref.URL, debPath, ref.SHA256) != 0 {
		os.Remove(debPath)
		return
	}
	tmp := filepath.Join(vmPath, ".vom-common")
	os.RemoveAll(tmp)
	defer os.RemoveAll(tmp)
	if extractDeb(debPath, tmp) != nil {
		return
	}
	os.Remove(debPath)
	var fathd, dummy string
	_ = filepath.Walk(tmp, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		base := strings.ToLower(filepath.Base(p))
		switch {
		case fathd == "" && strings.Contains(base, "fathd"):
			fathd = p
		case dummy == "" && strings.Contains(base, "dummy1440"):
			dummy = p
		}
		return nil
	})
	if fathd != "" {
		if err := os.Rename(fathd, filepath.Join(vmPath, "fathd.img")); err != nil {
			fmt.Println("vom: move fathd: " + err.Error())
		}
	}
	// Blank floppy only fills in when the machine payload carried no
	// fda image of its own.
	if dummy != "" {
		if _, err := os.Stat(filepath.Join(vmPath, "floppy.img")); err != nil {
			if err := os.Rename(dummy, filepath.Join(vmPath, "floppy.img")); err != nil {
				fmt.Println("vom: move dummy1440: " + err.Error())
			}
		}
	}
}

// vomExtraMediaLines emits the conf lines for aux media the museum
// package carried beyond the system disk: floppy.img → floppy=,
// cdrom.<ext> → iso=, hdb.<ext> → extra_disks=. Paths are
// dir-relative like disk_img=.
func vomExtraMediaLines(dir string) []string {
	var out []string
	if _, err := os.Stat(filepath.Join(dir, "kernel")); err == nil {
		out = append(out, `kernel="`+dir+`/kernel"`)
	}
	if _, err := os.Stat(filepath.Join(dir, "floppy.img")); err == nil {
		out = append(out, `floppy="`+dir+`/floppy.img"`)
	}
	// extra_disks is one space-separated list — hdb.<ext> (machine
	// payload) and fathd.img (shared FAT scratch disk) ride together.
	var extra []string
	for _, ext := range []string{".qcow2", ".vmdk", ".vdi", ".img"} {
		p := filepath.Join(dir, "hdb"+ext)
		if _, err := os.Stat(p); err == nil {
			format := strings.TrimPrefix(ext, ".")
			if ext == ".img" {
				format = "raw"
			}
			extra = append(extra, dir+"/hdb"+ext+":"+format)
			break
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "fathd.img")); err == nil {
		extra = append(extra, dir+"/fathd.img:raw")
	}
	if len(extra) > 0 {
		out = append(out, `extra_disks="`+strings.Join(extra, " ")+`"`)
	}
	for _, ext := range []string{".iso", ".img", ".bin"} {
		p := filepath.Join(dir, "cdrom"+ext)
		if _, err := os.Stat(p); err == nil {
			out = append(out, `iso="`+dir+"/cdrom"+ext+`"`)
			break
		}
	}
	return out
}

// vomBootMarker is the file vomExtractDisk drops into the VM dir
// carrying the derived -boot order letters (see vomBootOrder).
const vomBootMarker = ".vom-boot"

// vomBootOrderFile returns the boot order recorded at extraction
// time, validated to QEMU's order-letter alphabet — anything else
// (hand-edited marker, foreign file) is ignored.
func vomBootOrderFile(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, vomBootMarker))
	if err != nil {
		return ""
	}
	var out strings.Builder
	for _, r := range strings.TrimSpace(string(b)) {
		if strings.ContainsRune("abcdn", r) {
			out.WriteRune(r)
		}
	}
	return out.String()
}
