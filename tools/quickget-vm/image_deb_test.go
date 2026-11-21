// image_deb_test.go — .deb ar+tar extraction for museum machine images.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"os/exec"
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
		"var/lib/os_museum/images/pcx86/demo/demo_config/small.img": "tiny",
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

// Museum packages name payloads <role><suffix> (hda/fda/hdb/cdrom) —
// the same convention get_img_name uses. All roles must land in the
// VM dir under their quickemu-conf names; hdb has no conf slot.
func TestVomExtractDiskRoles(t *testing.T) {
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/hda.qcow2": strings.Repeat("H", 8192),
		"var/lib/os_museum/images/pcx86/demo/demo_config/fda.img":   "FL2HDISK",
		"var/lib/os_museum/images/pcx86/demo/demo_config/cdrom.iso": "CDDATA",
		"var/lib/os_museum/images/pcx86/demo/demo_config/hdb.img":   "SHOULDNOTPROMOTE",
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
	for _, want := range []string{"disk.qcow2", "floppy.img", "cdrom.iso"} {
		if _, err := os.Stat(filepath.Join(vmPath, want)); err != nil {
			t.Fatalf("%s not promoted: %v", want, err)
		}
	}
	if _, err := os.Stat(filepath.Join(vmPath, "hdb.img")); !os.IsNotExist(err) {
		t.Fatal("hdb payload should not be promoted")
	}
	lines := vomExtraMediaLines(vmPath)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, `floppy="`+vmPath+`/floppy.img"`) {
		t.Fatalf("missing floppy line: %v", lines)
	}
	if !strings.Contains(joined, `iso="`+vmPath+`/cdrom.iso"`) {
		t.Fatalf("missing iso line: %v", lines)
	}
}

// A floppy-only museum machine ships no hda — extraction must still
// succeed, leaving an empty scratch disk plus the raw floppy image.
func TestVomExtractDiskFloppyOnly(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not on PATH")
	}
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/fda.img": "BOOTSECTOR",
	})
	vmPath := t.TempDir()
	debPath := filepath.Join(vmPath, "demo-image_1_all.deb")
	if err := os.WriteFile(debPath, deb, 0644); err != nil {
		t.Fatal(err)
	}
	name, ok := vomExtractDisk(debPath, vmPath)
	if !ok {
		t.Fatal("floppy-only vomExtractDisk failed")
	}
	if name != "disk.qcow2" {
		t.Fatalf("want disk.qcow2, got %q", name)
	}
	for _, want := range []string{"disk.qcow2", "floppy.img"} {
		if _, err := os.Stat(filepath.Join(vmPath, want)); err != nil {
			t.Fatalf("%s missing: %v", want, err)
		}
	}
}
