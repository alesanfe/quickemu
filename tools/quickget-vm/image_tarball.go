// image_tarball.go — tar.bz2/tar.gz archive extraction for preinstalled
// disk images shipped as tarballs (webOS OSE QEMU images: a single
// *.wic.vmdk member that is itself a bootable disk).
package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ulikunitz/xz"
)

// extractTarMembers streams a (possibly still-compressed) tar payload
// into dest, regular files only, tar-slip safe — same rules as
// extractDeb's payload walk.
func extractTarMembers(r io.Reader, dest string) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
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

// fileReadCloser pairs a decompression reader with the closers it
// owns (the decompressor itself and the underlying file) — the
// decompressors' own Close methods don't release the fd.
type fileReadCloser struct {
	io.Reader
	closers []io.Closer
}

func (rc fileReadCloser) Close() error {
	errs := make([]error, 0, len(rc.closers))
	for _, c := range rc.closers {
		errs = append(errs, c.Close())
	}
	return errors.Join(errs...)
}

// tarReader opens path and returns a reader over its tar payload,
// decompressing .gz/.xz by suffix (bz2 handled by caller via
// decompressBZ2 since it needs a file, not a stream).
func tarReader(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	low := strings.ToLower(path)
	switch {
	case strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz"):
		gr, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		return fileReadCloser{Reader: gr, closers: []io.Closer{gr, f}}, nil
	case strings.HasSuffix(low, ".tar.xz"):
		xr, err := xz.NewReader(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		return fileReadCloser{Reader: xr, closers: []io.Closer{f}}, nil
	case strings.HasSuffix(low, ".tar"):
		return f, nil
	}
	f.Close()
	return nil, fmt.Errorf("not a tar archive: %s", path)
}

// tarballExtractDisk extracts a downloaded tarball into a temp dir and
// promotes the largest disk-image member (*.vmdk/*.vdi/*.qcow2/*.img)
// to vmPath/disk<ext>, returning its basename for mediaLines. Kernel
// payloads (uImage/zImage/bzImage/vmlinuz*/uInitrd/*initrd*) are kept
// under stable names so conf_gen can wire kernel=/initrd= when the
// image needs direct boot.
func tarballExtractDisk(archivePath, vmPath string) (string, bool) {
	tmp := filepath.Join(vmPath, ".tarball-extract")
	os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0755); err != nil {
		fmt.Println("tarball: " + err.Error())
		return "", false
	}
	defer os.RemoveAll(tmp)

	low := strings.ToLower(archivePath)
	var payload string
	switch {
	case strings.HasSuffix(low, ".tar.bz2"):
		if !decompressBZ2(archivePath) {
			fmt.Println("tarball: bunzip2 failed")
			return "", false
		}
		payload = strings.TrimSuffix(archivePath, ".bz2")
		defer os.Remove(payload)
	default:
		payload = archivePath
	}
	r, err := tarReader(payload)
	if err != nil {
		fmt.Println("tarball: " + err.Error())
		return "", false
	}
	defer r.Close()
	if err := extractTarMembers(r, tmp); err != nil {
		fmt.Println("tarball: extract failed: " + err.Error())
		return "", false
	}

	// Promote the largest disk-image member; keep kernel/initrd
	// payloads for direct-boot wiring.
	var disk string
	var diskSize int64
	kernel, initrd := "", ""
	err = filepath.Walk(tmp, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		base := strings.ToLower(filepath.Base(p))
		switch {
		// Kernel/initrd checks run before the disk suffixes — a
		// payload named initrd.img must not win the disk slot.
		case kernel == "" && (base == "uimage" || strings.HasPrefix(base, "zimage") ||
			strings.HasPrefix(base, "bzimage") || strings.HasPrefix(base, "vmlinuz")):
			kernel = p
		case initrd == "" && (strings.Contains(base, "initrd") ||
			strings.HasSuffix(base, ".cpio")):
			initrd = p
		case strings.HasSuffix(base, ".vmdk"), strings.HasSuffix(base, ".vdi"),
			strings.HasSuffix(base, ".qcow2"), strings.HasSuffix(base, ".img"),
			strings.HasSuffix(base, ".raw"):
			if fi.Size() > diskSize {
				disk, diskSize = p, fi.Size()
			}
		}
		return nil
	})
	if err != nil || disk == "" {
		fmt.Println("tarball: no disk image member found")
		return "", false
	}
	ext := strings.ToLower(filepath.Ext(disk))
	name := "disk" + ext
	if err := os.Rename(disk, filepath.Join(vmPath, name)); err != nil {
		fmt.Println("tarball: move disk: " + err.Error())
		return "", false
	}
	if kernel != "" {
		os.Rename(kernel, filepath.Join(vmPath, "kernel"+strings.ToLower(filepath.Ext(kernel))))
	}
	if initrd != "" {
		os.Rename(initrd, filepath.Join(vmPath, "initrd"+strings.ToLower(filepath.Ext(initrd))))
	}
	return name, true
}

// webosBootLines emits kernel=/initrd=/boot_args= conf lines when the
// extracted tarball carried direct-boot payloads. webOS OSE serial
// console is ttyS0 @115200 — the same args upstream's run scripts use.
func webosBootLines(dir string) []string {
	var kernel, initrd string
	for _, e := range []string{"", ".img", ".bin", ".cpio", ".gz"} {
		if _, err := os.Stat(filepath.Join(dir, "kernel"+e)); err == nil {
			kernel = dir + "/kernel" + e
			break
		}
	}
	if kernel == "" {
		return nil
	}
	for _, e := range []string{"", ".img", ".cpio", ".gz"} {
		if _, err := os.Stat(filepath.Join(dir, "initrd"+e)); err == nil {
			initrd = dir + "/initrd" + e
			break
		}
	}
	out := []string{`kernel="` + kernel + `"`}
	if initrd != "" {
		out = append(out, `initrd="`+initrd+`"`)
	}
	out = append(out, `boot_args="console=ttyS0,115200n8 quiet"`)
	return out
}
