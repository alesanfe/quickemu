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

// vomPickDisk chooses the guest system disk from extracted files:
// the largest regular file carrying a known disk-image suffix.
func vomPickDisk(root string) (string, int64, error) {
	var best string
	var bestSize int64
	err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		low := strings.ToLower(p)
		ok := false
		for _, ext := range vomDiskExtensions {
			if strings.HasSuffix(low, ext) {
				ok = true
				break
			}
		}
		// Plain "disk"/"hda" names without a suffix still count when
		// nothing better exists — handled by caller fallback.
		if !ok {
			return nil
		}
		if fi.Size() > bestSize {
			best, bestSize = p, fi.Size()
		}
		return nil
	})
	if best == "" {
		return "", 0, fmt.Errorf("no disk image found")
	}
	return best, bestSize, err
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
	disk, _, err := vomPickDisk(tmp)
	if err != nil {
		fmt.Println("vom: " + err.Error())
		return "", false
	}
	ext := strings.ToLower(filepath.Ext(disk))
	if ext == ".qcow_img" {
		ext = ".qcow2"
	}
	// mediaLines only recognises a fixed suffix set — convert
	// anything else (raw .bin/.dsk payloads) to disk.qcow2.
	known := false
	for _, e := range []string{".qcow2", ".vmdk", ".raw", ".img", ".vdi"} {
		if ext == e {
			known = true
			break
		}
	}
	dst := filepath.Join(vmPath, "disk"+ext)
	if known {
		if err := os.Rename(disk, dst); err != nil {
			fmt.Println("vom: move disk: " + err.Error())
			return "", false
		}
		return filepath.Base(dst), true
	}
	if err := run("qemu-img", "convert", "-O", "qcow2", disk,
		filepath.Join(vmPath, "disk.qcow2")); err != nil {
		fmt.Println("vom: qemu-img convert: " + err.Error())
		return "", false
	}
	return "disk.qcow2", true
}
