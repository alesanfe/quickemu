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
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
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
	default:
		return io.NopCloser(br), nil
	}
}

// extractTarPayload writes the regular-file members of a tar stream
// into dest — tar-slip safe, symlinks/devices skipped.
func extractTarPayload(r io.Reader, dest string) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		// Only regular files — museum symlinks (_boot→scripts) are
		// launcher plumbing; device nodes/FIFOs are never payload.
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		// tar-slip: member names must stay inside dest. Museum tars
		// carry a leading '/' ("/var/lib/...") — strip it like GNU
		// tar does, then require the remainder to be local.
		name := strings.TrimPrefix(hdr.Name, "/")
		name = strings.TrimPrefix(name, "./")
		if !filepath.IsLocal(name) {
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
var vomDiskExtensions = []string{".qcow2", ".vmdk", ".raw", ".img", ".vdi", ".qcow_img"}

// vomMediaSuffixes are the image suffixes the museum's img_opts
// recognises (pc platform): cdrom/hda/fda/hdb + <role><suffix>.
var vomMediaSuffixes = []string{
	".qcow2", ".vmdk", ".raw", ".img", ".vdi", ".qcow_img",
	".iso", ".dsk", ".bin", ".fdi", ".ima", ".hdm", ".fdd", ".tdd",
}

// vomMedia holds the role-classified payload files of a museum
// machine package: the hard disk becomes the system disk, the
// floppy attaches via conf floppy= (raw only) and the cdrom via
// iso=. hdb payloads have no conf equivalent and are skipped.
type vomMedia struct {
	disk   string
	floppy string
	cdrom  string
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

// vomClassifyMedia walks extracted files and returns the largest
// payload per drive role. Files without a role prefix fall back to
// the historical behaviour: the largest disk-suffix file is the
// system disk, and a stray .iso is treated as cdrom media.
func vomClassifyMedia(root string) (vomMedia, error) {
	var m vomMedia
	var best map[string]int64 = map[string]int64{}
	var path map[string]string = map[string]string{}
	err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		base := filepath.Base(p)
		role, ok := vomRoleOf(base)
		low := strings.ToLower(p)
		if !ok {
			// Unprefixed payload: .iso → cdrom, known disk suffix
			// → candidate system disk (only used when no hda exists).
			switch {
			case strings.HasSuffix(low, ".iso"):
				role = "cdrom"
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
		if role == "hdb" {
			return nil // no conf slot for a second hard disk
		}
		if fi.Size() > best[role] {
			best[role] = fi.Size()
			path[role] = p
		}
		return nil
	})
	if err != nil {
		return m, err
	}
	m.disk, m.floppy, m.cdrom = path["hda"], path["fda"], path["cdrom"]
	if m.disk == "" && m.floppy == "" && m.cdrom == "" {
		return m, fmt.Errorf("no disk image found")
	}
	return m, nil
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
	return promoted, true
}

// vomPromote converts one extracted payload to its VM-dir name and
// returns the system-disk basename for mediaLines. disk<ext> is the
// boot disk, floppy.img is raw floppy media (conf floppy=), cdrom.iso
// is cdrom media (conf iso=) — the conf_gen hook wires the extras.
func vomPromoteMedia(m vomMedia, vmPath string) (string, bool) {
	ext := strings.ToLower(filepath.Ext(m.disk))
	if ext == ".qcow_img" {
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
		if !known {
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
	// Aux media are best-effort: a failure loses the floppy/cdrom
	// attachment but never the system disk.
	if m.floppy != "" {
		// conf floppy= always emits -drive if=floppy,format=raw.
		if strings.HasSuffix(strings.ToLower(m.floppy), ".img") ||
			strings.HasSuffix(strings.ToLower(m.floppy), ".raw") {
			if err := os.Rename(m.floppy, filepath.Join(vmPath, "floppy.img")); err != nil {
				fmt.Println("vom: move floppy: " + err.Error())
			}
		} else if err := run("qemu-img", "convert", "-O", "raw", m.floppy,
			filepath.Join(vmPath, "floppy.img")); err != nil {
			fmt.Println("vom: floppy convert: " + err.Error())
		}
	}
	// CD-ROM media: QEMU's -cdrom accepts ISO9660 and raw sector
	// images — keep the payload under a cdrom* name; conf_gen wires
	// it as iso= when the extension is one the launcher handles.
	if m.cdrom != "" {
		cext := strings.ToLower(filepath.Ext(m.cdrom))
		switch cext {
		case ".iso", ".img", ".bin":
			if err := os.Rename(m.cdrom,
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

// vomExtraMediaLines emits the conf lines for aux media the museum
// package carried beyond the system disk: floppy.img → floppy=,
// cdrom.<ext> → iso=. Paths are dir-relative like disk_img=.
func vomExtraMediaLines(dir string) []string {
	var out []string
	if _, err := os.Stat(filepath.Join(dir, "floppy.img")); err == nil {
		out = append(out, `floppy="`+dir+`/floppy.img"`)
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
