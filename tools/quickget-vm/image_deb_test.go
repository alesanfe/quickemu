// image_deb_test.go — .deb ar+tar extraction for museum machine images.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// buildDeb assembles a minimal .deb: ar archive with debian-binary and
// a gzipped data.tar holding the given (name, content, typeflag) files.
func buildDeb(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var tarBuf bytes.Buffer
	gw := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gw)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name: "/" + name, Mode: 0644, Size: int64(len(content)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	// A symlink member — extraction must skip it.
	if err := tw.WriteHeader(&tar.Header{
		Name: "/var/lib/os_museum/images/pcx86/x/x_config/x_boot",
		Mode: 0777, Typeflag: tar.TypeSymlink, Linkname: "../../../scripts/std_boot",
	}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	arMember := func(name string, data []byte) []byte {
		var b bytes.Buffer
		fmt.Fprintf(&b, "%-16s%-12d%-6d%-6d%-8o%-10d`\n", name, 0, 0, 0, 0644, len(data))
		b.Write(data)
		if len(data)%2 == 1 {
			b.WriteByte('\n')
		}
		return b.Bytes()
	}
	var ar bytes.Buffer
	ar.WriteString("!<arch>\n")
	ar.Write(arMember("debian-binary", []byte("2.0\n")))
	ar.Write(arMember("data.tar.gz", tarBuf.Bytes()))
	return ar.Bytes()
}

func TestReadAr(t *testing.T) {
	deb := buildDeb(t, map[string]string{"a/b.txt": "hello"})
	members, err := readAr(deb)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 {
		t.Fatalf("want 2 members, got %d", len(members))
	}
	if members[0].name != "debian-binary" || members[1].name != "data.tar.gz" {
		t.Fatalf("bad members: %+v", members)
	}
}

func TestExtractDeb(t *testing.T) {
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/hda.qcow2": "QCOW2FAKEDATA",
		"var/lib/os_museum/images/pcx86/demo/demo_config/RUN_QEMU":  "run_qemu -m 512\n",
	})
	dir := t.TempDir()
	debPath := filepath.Join(dir, "demo-image_1_all.deb")
	if err := os.WriteFile(debPath, deb, 0644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "extract")
	if err := extractDeb(debPath, out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out,
		"var/lib/os_museum/images/pcx86/demo/demo_config/hda.qcow2")); err != nil {
		t.Fatal("disk image not extracted")
	}
	// Symlink members must not be materialised.
	if _, err := os.Lstat(filepath.Join(out,
		"var/lib/os_museum/images/pcx86/x/x_config/x_boot")); !os.IsNotExist(err) {
		t.Fatal("symlink member should have been skipped")
	}
}

func TestVomExtractDisk(t *testing.T) {
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/hda.qcow2": strings.Repeat("Q", 4096),
		"var/lib/os_museum/images/pcx86/demo/demo_config/small.img":  "tiny",
	})
	vmPath := t.TempDir()
	debPath := filepath.Join(vmPath, "demo-image_1_all.deb")
	if err := os.WriteFile(debPath, deb, 0644); err != nil {
		t.Fatal(err)
	}
	name, ok := vomExtractDisk(debPath, vmPath)
	if !ok {
		t.Fatal("vomExtractDisk failed")
	}
	if name != "disk.qcow2" {
		t.Fatalf("want disk.qcow2, got %q", name)
	}
	st, err := os.Stat(filepath.Join(vmPath, "disk.qcow2"))
	if err != nil || st.Size() != 4096 {
		t.Fatalf("disk.qcow2 missing/wrong size: %v %v", st, err)
	}
	// Largest image wins (hda.qcow2 4K over small.img 4B).
	b, _ := os.ReadFile(filepath.Join(vmPath, "disk.qcow2"))
	if !bytes.Equal(b, []byte(strings.Repeat("Q", 4096))) {
		t.Fatal("wrong disk content promoted")
	}
}

func TestVomExtractDiskNoImage(t *testing.T) {
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/README": "no disk here",
	})
	vmPath := t.TempDir()
	debPath := filepath.Join(vmPath, "demo-image_1_all.deb")
	if err := os.WriteFile(debPath, deb, 0644); err != nil {
		t.Fatal(err)
	}
	if _, ok := vomExtractDisk(debPath, vmPath); ok {
		t.Fatal("expected failure for deb without disk image")
	}
}
