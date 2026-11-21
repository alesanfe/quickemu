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

// debMember is one ar archive member.
type debMember struct {
	name string
	data []byte
}

// readAr parses a .deb ar archive into its members. Member names may
// use the GNU extended-name table (// member) — debs produced by dpkg
// don't need it for control/data, but handle "#1/" BSD-style names
// defensively by falling back to positional lookup.
func readAr(b []byte) ([]debMember, error) {
	if len(b) < 8 || string(b[:8]) != "!<arch>\n" {
		return nil, fmt.Errorf("not an ar archive")
	}
	var out []debMember
	off := 8
	for off+60 <= len(b) {
		hdr := b[off : off+60]
		if hdr[58] != '`' || hdr[59] != '\n' {
			break
		}
		var size int64
		if _, err := fmt.Sscanf(string(hdr[48:58]), "%d", &size); err != nil || size < 0 {
			break
		}
		name := strings.TrimSpace(string(hdr[:16]))
		name = strings.TrimSuffix(name, "/")
		dataOff := off + 60
		dataEnd := dataOff + int(size)
		if dataEnd > len(b) {
			break
		}
		// GNU long-name member "//" holds '\n'-separated names for
		// following members; museum debs don't use it, skip tracking.
		if name != "//" && name != "/" {
			out = append(out, debMember{name: name, data: b[dataOff:dataEnd]})
		}
		off = dataOff + int(size)
		if size%2 == 1 {
			off++ // ar pads odd-sized members to even
		}
	}
	return out, nil
}

// decompressMember returns a reader over a possibly-compressed tar
// payload, sniffing the compression magic rather than the suffix.
func decompressMember(data []byte) (io.Reader, error) {
	switch {
	case len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b:
		return gzip.NewReader(bytes.NewReader(data))
	case len(data) >= 6 && bytes.Equal(data[:6], []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		return xz.NewReader(bytes.NewReader(data))
	case len(data) >= 4 && bytes.Equal(data[:4], []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return zstd.NewReader(bytes.NewReader(data))
	case len(data) >= 3 && bytes.Equal(data[:3], []byte{'B', 'Z', 'h'}):
		return bzip2.NewReader(bytes.NewReader(data)), nil
	default:
		return bytes.NewReader(data), nil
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

// extractDeb extracts the data.tar payload of a .deb into dest,
// returning the extracted root directory contents (flat files only).
func extractDeb(debPath, dest string) error {
	raw, err := os.ReadFile(debPath)
	if err != nil {
		return err
	}
	members, err := readAr(raw)
	if err != nil {
		return err
	}
	var dataTar []byte
	for _, m := range members {
		if strings.HasPrefix(m.name, "data.tar") {
			dataTar = m.data
			break
		}
	}
	if dataTar == nil {
		return fmt.Errorf("deb has no data.tar member")
	}
	r, err := decompressMember(dataTar)
	if err != nil {
		return err
	}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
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
	return nil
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
			fmt.Println("vom: skipping cdrom payload " + filepath.Base(m.cdrom))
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
