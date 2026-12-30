// image_deb_test.go — .deb ar+tar extraction for museum machine images.
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildDeb assembles a minimal .deb: ar archive with debian-binary and
// a gzipped data.tar holding the given (name, content, typeflag) files.
// tarLinkEntry is a symlink/hardlink member for buildDebExt.
type tarLinkEntry struct {
	name, target string
	hard         bool
}

func buildDeb(t *testing.T, files map[string]string) []byte {
	t.Helper()
	// A symlink member escaping dest — extraction must skip it.
	return buildDebExt(t, files, []tarLinkEntry{
		{name: "/var/lib/os_museum/images/pcx86/x/x_config/x_boot",
			target: "../../../scripts/std_boot"},
	})
}

func buildDebExt(t *testing.T, files map[string]string, links []tarLinkEntry) []byte {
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
	for _, l := range links {
		flag := tar.TypeSymlink
		if l.hard {
			flag = tar.TypeLink
		}
		if err := tw.WriteHeader(&tar.Header{
			Name: l.name, Mode: 0777, Typeflag: byte(flag), Linkname: l.target,
		}); err != nil {
			t.Fatal(err)
		}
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

// arMemberRaw emits one ar member with an explicit header name field —
// used to exercise the '//', '/<off>' and '#1/' extended-name forms.
func arMemberRaw(name string, data []byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%-16s%-12d%-6d%-6d%-8o%-10d`\n", name, 0, 0, 0, 0644, len(data))
	b.Write(data)
	if len(data)%2 == 1 {
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func TestArNextMember(t *testing.T) {
	// GNU '//' long-name table + '/<off>' reference.
	longName := "control.tar.gz/with/a/very/long/member/name"
	shortOff := len(longName) + 1
	tab := []byte(longName + "\nshort-name\n")
	var ar bytes.Buffer
	ar.WriteString("!<arch>\n")
	ar.Write(arMemberRaw("debian-binary", []byte("2.0\n")))
	ar.Write(arMemberRaw("//", tab))
	ar.Write(arMemberRaw("/0", []byte("payload")))
	ar.Write(arMemberRaw(fmt.Sprintf("/%d", shortOff), []byte("x")))
	br := bufio.NewReader(bytes.NewReader(ar.Bytes()))
	magic := make([]byte, 8)
	if _, err := io.ReadFull(br, magic); err != nil {
		t.Fatal(err)
	}
	var longs string
	name, size, pad, err := arNextMember(br, &longs)
	if err != nil || name != "debian-binary" || size != 4 {
		t.Fatalf("member1: %q %d %v", name, size, err)
	}
	io.CopyN(io.Discard, br, size+pad)
	name, size, pad, err = arNextMember(br, &longs)
	if err != nil || name != longName || size != 7 {
		t.Fatalf("long-name member: %q %d %v", name, size, err)
	}
	io.CopyN(io.Discard, br, size+pad)
	name, size, pad, err = arNextMember(br, &longs)
	if err != nil || name != "short-name" || size != 1 {
		t.Fatalf("second long-name member: %q %d %v", name, size, err)
	}
}

func TestArNextMemberBSDName(t *testing.T) {
	// BSD '#1/<len>': the name is the first len bytes of the payload.
	payload := append([]byte("data.tar.gz"), []byte("TARDATA")...)
	var ar bytes.Buffer
	ar.WriteString("!<arch>\n")
	ar.Write(arMemberRaw(fmt.Sprintf("#1/%d", len("data.tar.gz")), payload))
	br := bufio.NewReader(bytes.NewReader(ar.Bytes()))
	magic := make([]byte, 8)
	if _, err := io.ReadFull(br, magic); err != nil {
		t.Fatal(err)
	}
	var longs string
	name, size, _, err := arNextMember(br, &longs)
	if err != nil {
		t.Fatal(err)
	}
	if name != "data.tar.gz" {
		t.Fatalf("bsd name: %q", name)
	}
	if size != int64(len("TARDATA")) {
		t.Fatalf("bsd payload size: %d", size)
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
// VM dir under their quickemu-conf names (hdb → extra_disks).
func TestVomExtractDiskRoles(t *testing.T) {
	requireQemuImg(t)
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/hda.qcow2": strings.Repeat("H", 8192),
		"var/lib/os_museum/images/pcx86/demo/demo_config/fda.img":   "FL2HDISK",
		"var/lib/os_museum/images/pcx86/demo/demo_config/cdrom.iso": "CDDATA",
		"var/lib/os_museum/images/pcx86/demo/demo_config/hdb.img":   "SECONDDISK",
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
	if _, err := os.Stat(filepath.Join(vmPath, "hdb.img")); err != nil {
		t.Fatalf("hdb payload not promoted: %v", err)
	}
	lines := vomExtraMediaLines(vmPath)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, `floppy="`+vmPath+`/floppy.img"`) {
		t.Fatalf("missing floppy line: %v", lines)
	}
	if !strings.Contains(joined, `iso="`+vmPath+`/cdrom.iso"`) {
		t.Fatalf("missing iso line: %v", lines)
	}
	if !strings.Contains(joined, `extra_disks="`+vmPath+`/hdb.img:raw"`) {
		t.Fatalf("missing extra_disks line: %v", lines)
	}
	// hda is the system disk; floppy and cdrom ride as boot fallbacks.
	assertVomBoot(t, vmPath, "cad")
}

// assertVomBoot checks the .vom-boot marker extraction drops for
// mkconf's boot_order= fallback.
func assertVomBoot(t *testing.T, vmPath, want string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(vmPath, vomBootMarker))
	if err != nil {
		t.Fatalf(".vom-boot marker missing: %v", err)
	}
	if got := strings.TrimSpace(string(b)); got != want {
		t.Fatalf(".vom-boot = %q, want %q", got, want)
	}
}

// extractDebShots keeps only */screenshots/* regular files, flattened
// to basename — INFO siblings and non-shot payloads stay behind.
func TestExtractDebShots(t *testing.T) {
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/INFO/info":                 "Long-Name: Demo\n",
		"var/lib/os_museum/images/pcx86/demo/demo_config/INFO/screenshots/00_a.png": "PNG0",
		"var/lib/os_museum/images/pcx86/demo/demo_config/INFO/screenshots/01_b.png": "PNG1",
		"var/lib/os_museum/images/pcx86/demo/demo_config/INFO/README":               "docs",
		"var/lib/os_museum/images/pcx86/demo/demo_config/hda.qcow2":                 "DISK",
	})
	dir := t.TempDir()
	debPath := filepath.Join(dir, "demo-info_1_all.deb")
	if err := os.WriteFile(debPath, deb, 0644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "shots")
	n, err := extractDebShots(debPath, out)
	if err != nil || n != 2 {
		t.Fatalf("want 2 shots, got n=%d err=%v", n, err)
	}
	for _, want := range []string{"00_a.png", "01_b.png"} {
		if _, err := os.Stat(filepath.Join(out, want)); err != nil {
			t.Fatalf("%s not extracted: %v", want, err)
		}
	}
	if ents, _ := filepath.Glob(filepath.Join(out, "*")); len(ents) != 2 {
		t.Fatalf("non-shot files leaked into dest: %v", ents)
	}
}

// A deb without screenshots extracts zero files and creates no dir.
func TestExtractDebShotsNone(t *testing.T) {
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/INFO/info": "Long-Name: Demo\n",
	})
	dir := t.TempDir()
	debPath := filepath.Join(dir, "demo-info_1_all.deb")
	if err := os.WriteFile(debPath, deb, 0644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "shots")
	n, err := extractDebShots(debPath, out)
	if err != nil || n != 0 {
		t.Fatalf("want 0 shots, got n=%d err=%v", n, err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("dest dir should not be created for empty shot sets")
	}
}

func TestVomSlugFromImageDeb(t *testing.T) {
	for in, want := range map[string]string{
		"os-museum-machine-templeos-5.03-image_0_all.deb": "templeos-5.03",
		"os-museum-machine-demo-image_3_all.deb":          "demo",
		"plain-name":                                      "plain-name",
	} {
		if got := vomSlugFromImageDeb(in); got != want {
			t.Fatalf("vomSlugFromImageDeb(%q) = %q, want %q", in, got, want)
		}
	}
}

// 86box.cfg is the authoritative media list for 86Box packages —
// payload names carry no fda/hda prefix.
func TestVomCfgMediaRoles86Box(t *testing.T) {
	root := t.TempDir()
	cfgDir := filepath.Join(root, "demo_1.0_config")
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfg := `[Floppy and CD-ROM drives]
fdd_01_fn = demo_1.0.img
fdd_01_type = 35_2hd
hdd_01_fn = hda.img
hdd_01_ide_channel = 0:0
cdrom_01_fn = "cd.iso"
`
	if err := os.WriteFile(filepath.Join(cfgDir, "86box.cfg"), []byte(cfg), 0644); err != nil {
		t.Fatal(err)
	}
	roles, boot := vomCfgMediaRoles(root)
	if boot != "" {
		t.Fatalf("86box.cfg must not yield a boot order, got %q", boot)
	}
	want := map[string]string{
		filepath.Join(cfgDir, "demo_1.0.img"): "fda",
		filepath.Join(cfgDir, "hda.img"):      "hda",
		filepath.Join(cfgDir, "cd.iso"):       "cdrom",
	}
	for p, role := range want {
		if roles[p].role != role {
			t.Fatalf("%s: got %q, want %q", p, roles[p].role, role)
		}
	}
	if len(roles) != len(want) {
		t.Fatalf("unexpected extra roles: %v", roles)
	}
}

// bochsrc declares floppies and ATA disks in `key: value` form.
func TestVomCfgMediaRolesBochs(t *testing.T) {
	root := t.TempDir()
	cfgDir := filepath.Join(root, "cnix_config")
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	bochsrc := `megs: 32
boot: floppy
floppya: 1_44="cnix.bin", status=inserted
ata0: enabled=1
ata0-master: type=disk, mode=flat, path="cnix.img", cylinders=20
ata0-slave: type=cdrom, path="cnix-cd.iso"
`
	if err := os.WriteFile(filepath.Join(cfgDir, "bochsrc"), []byte(bochsrc), 0644); err != nil {
		t.Fatal(err)
	}
	roles, boot := vomCfgMediaRoles(root)
	if boot != "a" {
		t.Fatalf("bochsrc boot: floppy must map to order a, got %q", boot)
	}
	if roles[filepath.Join(cfgDir, "cnix.bin")].role != "fda" {
		t.Fatalf("floppya not mapped to fda: %v", roles)
	}
	if roles[filepath.Join(cfgDir, "cnix.img")].role != "hda" {
		t.Fatalf("ata0-master disk not mapped to hda: %v", roles)
	}
	if roles[filepath.Join(cfgDir, "cnix-cd.iso")].role != "cdrom" {
		t.Fatalf("ata0-slave cdrom not mapped: %v", roles)
	}
}

// A dcp-style package: one unprefixed floppy .img plus 86box.cfg —
// the cfg must win over the unprefixed→hda filename fallback.
func TestVomExtractDiskEmulatorCfgFloppy(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not on PATH")
	}
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/86box.cfg": `[Floppy and CD-ROM drives]
fdd_01_fn = demo_3.2.img
fdd_01_type = 35_2hd
`,
		"var/lib/os_museum/images/pcx86/demo/demo_config/demo_3.2.img": "FDABOOT",
	})
	vmPath := t.TempDir()
	debPath := filepath.Join(vmPath, "demo-image_0_all.deb")
	if err := os.WriteFile(debPath, deb, 0644); err != nil {
		t.Fatal(err)
	}
	name, ok := vomExtractDisk(debPath, vmPath)
	if !ok {
		t.Fatal("vomExtractDisk failed")
	}
	if name != "disk.qcow2" {
		t.Fatalf("want scratch disk.qcow2, got %q", name)
	}
	if _, err := os.Stat(filepath.Join(vmPath, "floppy.img")); err != nil {
		t.Fatalf("cfg floppy not promoted: %v", err)
	}
	assertVomBoot(t, vmPath, "a")
}

// linux-0.00-replica-style package: the floppy payload is an
// extensionless file and fda.img is a symlink alias for it. The
// extractor must materialise the link so role classification sees
// the fda.* name — without it the package reports "no disk image".
func TestVomExtractDiskSymlinkedFloppy(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not on PATH")
	}
	cfgDir := "var/lib/os_museum/images/pcx86/unixlike/unix/conventional/linux/misc/linux_0.00_replica_config"
	deb := buildDebExt(t, map[string]string{
		cfgDir + "/linux-0.00": "BOOTSEC",
	}, []tarLinkEntry{
		{name: "/" + cfgDir + "/fda.img", target: "linux-0.00"},
	})
	vmPath := t.TempDir()
	debPath := filepath.Join(vmPath, "demo-image_0_all.deb")
	if err := os.WriteFile(debPath, deb, 0644); err != nil {
		t.Fatal(err)
	}
	name, ok := vomExtractDisk(debPath, vmPath)
	if !ok {
		t.Fatal("vomExtractDisk failed on symlinked floppy")
	}
	if name != "disk.qcow2" {
		t.Fatalf("want scratch disk.qcow2, got %q", name)
	}
	b, err := os.ReadFile(filepath.Join(vmPath, "floppy.img"))
	if err != nil {
		t.Fatalf("floppy.img missing: %v", err)
	}
	if !bytes.Contains(b, []byte("BOOTSEC")) {
		t.Fatal("floppy.img lacks the symlinked payload")
	}
	assertVomBoot(t, vmPath, "a")
}

// cnix-style package: bochsrc floppy + ATA disk, both unprefixed —
// the disk becomes the system disk and the floppy attaches too.
func TestVomExtractDiskEmulatorCfgBochs(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not on PATH")
	}
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/bochsrc": `boot: floppy
floppya: 1_44="cnix.bin", status=inserted
ata0-master: type=disk, path="cnix.img"
`,
		"var/lib/os_museum/images/pcx86/demo/demo_config/cnix.bin": "FL2HDISK",
		"var/lib/os_museum/images/pcx86/demo/demo_config/cnix.img": strings.Repeat("H", 8192),
	})
	vmPath := t.TempDir()
	debPath := filepath.Join(vmPath, "demo-image_0_all.deb")
	if err := os.WriteFile(debPath, deb, 0644); err != nil {
		t.Fatal(err)
	}
	name, ok := vomExtractDisk(debPath, vmPath)
	if !ok {
		t.Fatal("vomExtractDisk failed")
	}
	if name != "disk.img" {
		t.Fatalf("want disk.img, got %q", name)
	}
	for _, want := range []string{"disk.img", "floppy.img"} {
		if _, err := os.Stat(filepath.Join(vmPath, want)); err != nil {
			t.Fatalf("%s not promoted: %v", want, err)
		}
	}
	// bochsrc `boot: floppy` leads; the ATA disk rides as fallback.
	assertVomBoot(t, vmPath, "ac")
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
	assertVomBoot(t, vmPath, "a")
}

// vomBootSectorPayload builds a synthetic BIOS-bootable sector
// stream: 0x55AA signature closing sector zero, no "HdrS" setup
// header — the shape linux-0.01's vmlinux-* payload has.
func vomBootSectorPayload() string {
	b := make([]byte, 2048)
	b[0] = 0xEB
	b[0x1FE], b[0x1FF] = 0x55, 0xAA
	return string(b)
}

// A kernel-named payload that is really a boot-sector floppy image
// must become floppy media: QEMU -kernel only loads bzImages, so
// emitting kernel= would leave the guest at "Booting from ROM".
func TestVomExtractDiskKernelIsFloppy(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not on PATH")
	}
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/vmlinux-0.01-3.3": vomBootSectorPayload(),
		"var/lib/os_museum/images/pcx86/demo/demo_config/hdb.qcow_img":     "HDBDATA",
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
	fi, err := os.Stat(filepath.Join(vmPath, "floppy.img"))
	if err != nil {
		t.Fatalf("floppy.img missing: %v", err)
	}
	// Reclassified payloads are padded to a standard floppy size.
	if fi.Size() != 1474560 {
		t.Fatalf("floppy.img size = %d, want 1474560", fi.Size())
	}
	if _, err := os.Stat(filepath.Join(vmPath, "kernel")); !os.IsNotExist(err) {
		t.Fatal("boot-sector payload must not be promoted as kernel")
	}
	assertVomBoot(t, vmPath, "a")
	lines := strings.Join(vomExtraMediaLines(vmPath), "\n")
	if !strings.Contains(lines, `floppy="`) {
		t.Fatalf("missing floppy conf line: %v", lines)
	}
	if strings.Contains(lines, `kernel="`) {
		t.Fatalf("kernel= must not be emitted: %v", lines)
	}
}

// A genuine bzImage (HdrS setup header present) keeps the kernel
// role — only sector images without it are reclassified.
func TestVomExtractDiskRealKernelStays(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not on PATH")
	}
	b := make([]byte, 2048)
	copy(b[0x202:], "HdrS")
	b[0x1FE], b[0x1FF] = 0x55, 0xAA
	deb := buildDeb(t, map[string]string{
		"var/lib/os_museum/images/pcx86/demo/demo_config/bzImage.efi": string(b),
	})
	vmPath := t.TempDir()
	debPath := filepath.Join(vmPath, "demo-image_1_all.deb")
	if err := os.WriteFile(debPath, deb, 0644); err != nil {
		t.Fatal(err)
	}
	if _, ok := vomExtractDisk(debPath, vmPath); !ok {
		t.Fatal("vomExtractDisk failed")
	}
	if _, err := os.Stat(filepath.Join(vmPath, "kernel")); err != nil {
		t.Fatalf("bzImage not promoted as kernel: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vmPath, "floppy.img")); !os.IsNotExist(err) {
		t.Fatal("bzImage must not become a floppy")
	}
}

// vomBootSectorImage magic checks: signature present/absent and
// the HdrS veto.
func TestVomBootSectorImage(t *testing.T) {
	dir := t.TempDir()
	sector := filepath.Join(dir, "sector")
	if err := os.WriteFile(sector, []byte(vomBootSectorPayload()), 0644); err != nil {
		t.Fatal(err)
	}
	if !vomBootSectorImage(sector) {
		t.Fatal("55AA sector image not detected")
	}
	bz := make([]byte, 2048)
	copy(bz[0x202:], "HdrS")
	bz[0x1FE], bz[0x1FF] = 0x55, 0xAA
	bzPath := filepath.Join(dir, "bz")
	if err := os.WriteFile(bzPath, bz, 0644); err != nil {
		t.Fatal(err)
	}
	if vomBootSectorImage(bzPath) {
		t.Fatal("bzImage wrongly detected as sector image")
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("NOSECTOR"), 0644); err != nil {
		t.Fatal(err)
	}
	if vomBootSectorImage(plain) {
		t.Fatal("plain file wrongly detected as sector image")
	}
}
