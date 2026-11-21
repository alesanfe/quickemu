// iso_engine_test.go — ISO/initramfs engine edge-case tests: volume
// labels, cpio codec round-trips, initramfs injection and casper /
// Debian-suite / dir extraction over real writeFilesISO fixtures.
package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- isoLabel -------------------------------------------------------

func TestIsoLabelHappy(t *testing.T) {
	for _, volid := range []string{"CDROM", "MY LABEL", "UBUNTU_ESPRESO", "X"} {
		iso := isoFixture(t, volid, map[string]string{"/f": "x"})
		got, err := isoLabel(iso)
		if err != nil {
			t.Fatalf("isoLabel(%q): %v", volid, err)
		}
		if !strings.Contains(got, strings.TrimSpace(volid)) &&
			!strings.Contains(strings.ToUpper(got), strings.ToUpper(volid)) {
			t.Fatalf("isoLabel(%q) = %q, want it to contain %q", volid, got, volid)
		}
	}
}

func TestIsoLabelNegative(t *testing.T) {
	if _, err := isoLabel(filepath.Join(t.TempDir(), "missing.iso")); err == nil {
		t.Fatal("missing ISO must error")
	}
	junk := filepath.Join(t.TempDir(), "junk.iso")
	if err := os.WriteFile(junk, []byte("not an iso image at all, just noise"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := isoLabel(junk); err == nil {
		t.Fatal("non-ISO file must error")
	}
}

// ---- initramfsMagic -------------------------------------------------

func TestInitramfsMagic(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, head []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, append(head, []byte("payload")...), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if c, err := initramfsMagic(mk("g.gz", []byte{0x1f, 0x8b, 0x08})); err != nil || c != codecGzip {
		t.Fatalf("gzip magic: codec=%v err=%v", c, err)
	}
	if c, err := initramfsMagic(mk("z.zst", []byte{0x28, 0xb5, 0x2f, 0xfd})); err != nil || c != codecZstd {
		t.Fatalf("zstd magic: codec=%v err=%v", c, err)
	}
	if c, err := initramfsMagic(mk("x.xz", []byte{0xfd, '7', 'z', 'X', 'Z', 0x00})); err != nil || c != codecXz {
		t.Fatalf("xz magic: codec=%v err=%v", c, err)
	}
	if c, err := initramfsMagic(mk("l.lz4", []byte{0x04, 0x22, 0x4d, 0x18})); err != nil || c != codecLz4 {
		t.Fatalf("lz4 magic: codec=%v err=%v", c, err)
	}
	if c, err := initramfsMagic(mk("n.cpio", []byte("070701"))); err != nil || c != codecNone {
		t.Fatalf("cpio newc magic: codec=%v err=%v", c, err)
	}
	if c, err := initramfsMagic(mk("n2.cpio", []byte("070702"))); err != nil || c != codecNone {
		t.Fatalf("cpio crc magic: codec=%v err=%v", c, err)
	}
	if _, err := initramfsMagic(mk("rand.bin", []byte{0xde, 0xad, 0xbe, 0xef, 0x00, 0x11})); err == nil {
		t.Fatal("random data must not be recognised")
	}
	short := filepath.Join(dir, "short.bin")
	if err := os.WriteFile(short, []byte{0x1f}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := initramfsMagic(short); err == nil {
		t.Fatal("truncated header must error")
	}
}

// ---- encode/decodeInitramfs round-trip ------------------------------

func TestInitramfsCodecRoundTrip(t *testing.T) {
	dir := t.TempDir()
	raw := bytes.Repeat([]byte("cpio-payload-"), 64)
	for _, codec := range []initramfsCodec{codecGzip, codecNone, codecXz, codecLz4} {
		p := filepath.Join(dir, "ir-"+string(rune('0'+codec))+".img")
		if err := encodeInitramfs(p, codec, raw); err != nil {
			t.Fatalf("encode codec=%d: %v", codec, err)
		}
		got, err := decodeInitramfs(p, codec)
		if err != nil {
			t.Fatalf("decode codec=%d: %v", codec, err)
		}
		if !bytes.Equal(got, raw) {
			t.Fatalf("codec=%d round-trip mismatch", codec)
		}
	}
	// gzip output must carry the gzip magic so initramfsMagic agrees.
	p := filepath.Join(dir, "ir.gz")
	if err := encodeInitramfs(p, codecGzip, raw); err != nil {
		t.Fatal(err)
	}
	if c, err := initramfsMagic(p); err != nil || c != codecGzip {
		t.Fatalf("encoded gzip not re-detected: codec=%v err=%v", c, err)
	}
}

func TestDecodeInitramfsCorrupt(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.gz")
	if err := os.WriteFile(bad, []byte{0x1f, 0x8b, 0x08, 0xff, 0xff}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeInitramfs(bad, codecGzip); err == nil {
		t.Fatal("corrupt gzip must error")
	}
}

// ---- injectInitramfsFile ----------------------------------------------

// codecNone (plain cpio) path — the runtime test only exercises gzip.
func TestInjectInitramfsFileCodecNone(t *testing.T) {
	dir := t.TempDir()
	ir := filepath.Join(dir, "initrd.cpio")
	var arc bytes.Buffer
	writeNewcEntry(&arc, "seed", []byte("orig"), 0o444)
	writeNewcEntry(&arc, "TRAILER!!!", nil, 0)
	padTo(&arc, 512)
	if err := os.WriteFile(ir, arc.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	payload := []byte("echo injected\n")
	if err := injectInitramfsFile(ir, "etc/inject.sh", payload, 0o755); err != nil {
		t.Fatalf("inject codecNone: %v", err)
	}
	c, err := initramfsMagic(ir)
	if err != nil || c != codecNone {
		t.Fatalf("post-inject codec=%v err=%v", c, err)
	}
	raw, err := decodeInitramfs(ir, c)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("etc/inject.sh")) ||
		!bytes.Contains(raw, payload) ||
		!bytes.Contains(raw, []byte("orig")) {
		t.Fatal("codecNone injection lost content")
	}
	// Second injection must append, not corrupt.
	if err := injectInitramfsFile(ir, "etc/second.sh", []byte("x"), 0o644); err != nil {
		t.Fatalf("second inject: %v", err)
	}
	raw2, err := decodeInitramfs(ir, c)
	if err != nil || !bytes.Contains(raw2, []byte("etc/second.sh")) {
		t.Fatal("second injected entry missing")
	}
}

// ---- extractCasperBootfiles -------------------------------------------

func TestExtractCasperBootfiles(t *testing.T) {
	iso := isoFixture(t, "UBUNTU", map[string]string{
		"/casper/vmlinuz":             "KERNEL",
		"/casper/initrd.lz":           "INITRD",
		"/casper/filesystem.squashfs": "SQUASH",
	})
	vmDir := t.TempDir()
	got, err := extractCasperBootfiles(iso, vmDir)
	if err != nil {
		t.Fatalf("extractCasperBootfiles: %v", err)
	}
	if got["vmlinuz"] == "" || got["initrd"] == "" {
		t.Fatalf("missing keys: %v", got)
	}
	for _, p := range got {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("extracted file %s: %v", p, err)
		}
	}
}

func TestExtractCasperBootfilesMissingKernel(t *testing.T) {
	iso := isoFixture(t, "X", map[string]string{
		"/casper/initrd": "INITRD",
	})
	if _, err := extractCasperBootfiles(iso, t.TempDir()); err == nil {
		t.Fatal("casper dir without kernel must error")
	}
}

func TestExtractCasperBootfilesNoCasperDir(t *testing.T) {
	iso := isoFixture(t, "X", map[string]string{"/other/vmlinuz": "K"})
	if _, err := extractCasperBootfiles(iso, t.TempDir()); err == nil {
		t.Fatal("ISO without casper/ must error")
	}
}

// ---- extractISODir ----------------------------------------------------

func TestExtractISODir(t *testing.T) {
	iso := isoFixture(t, "NETBSD", map[string]string{
		"/usr/INSTALL/kernel": "k",
		"/sets/base.tgz":      "s1",
		"/sets/comp.tgz":      "s2",
		"/boot/boot.cfg":      "b",
	})
	out := t.TempDir()
	names, err := extractISODir(iso, "sets", out)
	if err != nil {
		t.Fatalf("extractISODir: %v", err)
	}
	if len(names) != 2 {
		t.Fatalf("names=%v want 2 set files", names)
	}
	for _, n := range names {
		if _, err := os.Stat(filepath.Join(out, n)); err != nil {
			t.Fatalf("extracted %s missing: %v", n, err)
		}
	}
}

func TestExtractISODirMissing(t *testing.T) {
	iso := isoFixture(t, "X", map[string]string{"/a/b": "x"})
	names, err := extractISODir(iso, "nosuchdir", t.TempDir())
	if err == nil && len(names) != 0 {
		t.Fatalf("missing dir: names=%v err=%v", names, err)
	}
}

// dirName matches case-insensitively and anywhere in the tree —
// /deep/NESTED/SETS still counts as "sets".
func TestExtractISODirCaseAndDepth(t *testing.T) {
	iso := isoFixture(t, "X", map[string]string{
		"/deep/NESTED/SETS/a.tgz": "A",
		"/other/b.tgz":            "B",
	})
	names, err := extractISODir(iso, "sets", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "a.tgz" {
		t.Fatalf("names=%v want [a.tgz]", names)
	}
}

// Two wanted dirs at different depths with same-basename files:
// extraction is flat — the later file wins on disk; names records
// both. Documented behaviour, pinned so a refactor notices.
func TestExtractISODirBasenameCollision(t *testing.T) {
	iso := isoFixture(t, "X", map[string]string{
		"/a/sets/dup.txt":      "ONE",
		"/deep/b/sets/dup.txt": "TWO",
	})
	out := t.TempDir()
	names, err := extractISODir(iso, "sets", out)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 {
		t.Fatalf("names=%v want both dup.txt entries", names)
	}
	body, _ := os.ReadFile(filepath.Join(out, "dup.txt"))
	if string(body) != "ONE" && string(body) != "TWO" {
		t.Fatalf("collision winner unexpected: %q", body)
	}
}

// An ISO with no wanted dir yields empty names and no error.
func TestExtractISODirEmptyResult(t *testing.T) {
	iso := isoFixture(t, "X", map[string]string{"/only/file": "x"})
	names, err := extractISODir(iso, "absent", t.TempDir())
	if err != nil {
		t.Fatalf("absent dir must not error: %v", err)
	}
	if len(names) != 0 {
		t.Fatalf("names=%v want empty", names)
	}
}

// ---- isoDebianSuite ---------------------------------------------------

func TestIsoDebianSuite(t *testing.T) {
	iso := isoFixture(t, "DEBIAN", map[string]string{
		"/dists/bookworm/Release":                       "r",
		"/dists/bookworm/InRelease":                     "ir",
		"/dists/bookworm/main/binary-amd64/Packages.gz": "p",
	})
	if got := isoDebianSuite(iso); got != "bookworm" {
		t.Fatalf("suite=%q want bookworm", got)
	}
}

func TestIsoDebianSuiteUnknown(t *testing.T) {
	iso := isoFixture(t, "X", map[string]string{"/dists/forky-dev/Release": "r"})
	// forky-dev is not a real suite dir name; sid is absent from the
	// candidate list — neither must be detected.
	if got := isoDebianSuite(iso); got != "" {
		t.Fatalf("unknown suite detected as %q", got)
	}
}

// Candidates are probed newest-first: an ISO carrying both trixie
// and bookworm reports trixie.
func TestIsoDebianSuitePriority(t *testing.T) {
	iso := isoFixture(t, "X", map[string]string{
		"/dists/trixie/Release":   "r",
		"/dists/bookworm/Release": "r",
	})
	if got := isoDebianSuite(iso); got != "trixie" {
		t.Fatalf("suite=%q want trixie (priority order)", got)
	}
}

func TestIsoDebianSuiteMore(t *testing.T) {
	for _, suite := range []string{"bullseye", "buster", "stretch"} {
		iso := isoFixture(t, "X", map[string]string{
			"/dists/" + suite + "/Release": "r",
		})
		if got := isoDebianSuite(iso); got != suite {
			t.Fatalf("suite=%q want %s", got, suite)
		}
	}
	// ISO without dists/ at all.
	iso := isoFixture(t, "X", map[string]string{"/README": "x"})
	if got := isoDebianSuite(iso); got != "" {
		t.Fatalf("no-dists ISO suite=%q want empty", got)
	}
}

// ---- fuzz targets ------------------------------------------------------

// FuzzIsoLabel hammers the ISO9660 reader with arbitrary bytes — the
// isoPanicGuard exists because the parser can panic on malformed
// media; this keeps that guarantee honest.
func FuzzIsoLabel(f *testing.F) {
	f.Add([]byte("CDROM"))
	f.Add([]byte{0, 1, 2, 3, 4, 5})
	f.Fuzz(func(t *testing.T, data []byte) {
		p := filepath.Join(t.TempDir(), "f.iso")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, _ = isoLabel(p) // must not panic; error is fine
	})
}

// FuzzInitramfsMagic: arbitrary bytes must either detect a known
// codec or return a clean error — never panic.
func FuzzInitramfsMagic(f *testing.F) {
	f.Add([]byte{0x1f, 0x8b})
	f.Add([]byte("070701"))
	f.Fuzz(func(t *testing.T, data []byte) {
		p := filepath.Join(t.TempDir(), "f.img")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, _ = initramfsMagic(p)
	})
}

// ---- bootfile extraction (moved from quickprovision_test.go) ----

func TestExtractBootfiles(t *testing.T) {
	iso := NewTestISO(t, map[string]string{
		"/casper/vmlinuz": "kernel-bytes",
		"/casper/initrd":  "initrd-bytes",
		"/casper/other":   "skip-me",
	})
	out := t.TempDir()
	got, err := extractBootfiles(iso, "casper", out, []string{"vmlinuz", "initrd"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("extracted %v", got)
	}
	b, _ := os.ReadFile(got["vmlinuz"])
	if string(b) != "kernel-bytes" {
		t.Fatalf("vmlinuz %q", b)
	}
	if _, err := os.Stat(filepath.Join(out, "other")); !os.IsNotExist(err) {
		t.Fatal("unwanted file must not be extracted")
	}
	// missing wanted file → error naming it.
	if _, err := extractBootfiles(iso, "casper", out, []string{"vmlinuz", "nope"}); err == nil ||
		!strings.Contains(err.Error(), "nope") {
		t.Fatalf("missing want %v", err)
	}
	// bad ISO path / non-ISO content.
	if _, err := extractBootfiles(iso+".none", "casper", out, nil); err == nil {
		t.Fatal("missing iso must fail")
	}
	junk := filepath.Join(t.TempDir(), "junk.iso")
	os.WriteFile(junk, []byte("not an iso"), 0o600)
	if _, err := extractBootfiles(junk, "casper", out, nil); err == nil {
		t.Fatal("bad image must fail")
	}
}

// isoVolumeID reads the ISO9660 primary volume descriptor — the label
// dracut's root=live:CDLABEL= matches against. writeFilesISO stamps a
// real PVD, so the fixtures exercise the true on-disk layout.
func TestIsoVolumeID(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "f")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(dir, "v.iso")
	if err := writeFilesISO(iso, "ULT-LIVE-40", map[string]string{
		"/a": src,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := isoVolumeID(iso)
	if err != nil {
		t.Fatal(err)
	}
	if got != "ULT-LIVE-40" {
		t.Fatalf("volume id %q", got)
	}
	// cidata seed ISOs report their label through the same path.
	seed := NewTestISO(t, map[string]string{"/user-data": src})
	if got, err := isoVolumeID(seed); err != nil || got != "cidata" {
		t.Fatalf("cidata volid %q err=%v", got, err)
	}
	// Missing file, non-ISO content and truncated images all fail.
	if _, err := isoVolumeID(iso + ".none"); err == nil {
		t.Fatal("missing iso must fail")
	}
	junk := filepath.Join(dir, "junk.iso")
	if err := os.WriteFile(junk, []byte("not an iso"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := isoVolumeID(junk); err == nil {
		t.Fatal("non-ISO content must fail")
	}
	short := filepath.Join(dir, "short.iso")
	if err := os.WriteFile(short, make([]byte, 100), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := isoVolumeID(short); err == nil {
		t.Fatal("truncated image must fail")
	}
}

// ultramarineLive.prepare: the -live-anaconda ISO keeps its loader
// pair under boot/ (not images/pxeboot) and its volume label must land
// in root=live:CDLABEL=. The fixture needs Rock Ridge names —
// initramfs.img has a 9-char stem that diskfs ISOs truncate — so the
// image is built with genisoimage when available (same tool class the
// e2e lane uses for real media); without it the case skips honestly.

func TestPickAlpineFlavor(t *testing.T) {
	if f, ok := pickAlpineFlavor(
		[]string{"vmlinuz-virt", "initramfs-virt", "modloop-virt"},
		"alpine-virt-3.22.7-x86_64.iso"); !ok || f != "virt" {
		t.Fatalf("virt iso -> %q %v", f, ok)
	}
	if f, ok := pickAlpineFlavor(
		[]string{"vmlinuz-lts", "initramfs-lts"},
		"alpine-standard-3.22.7-x86_64.iso"); !ok || f != "lts" {
		t.Fatalf("lts iso -> %q %v", f, ok)
	}
	// Mangled base renderings still pair by normalised suffix.
	if f, ok := pickAlpineFlavor(
		[]string{"vmlinuz_virt", "initramfs_virt"},
		"x.iso"); !ok || f != "virt" {
		t.Fatalf("mangled -> %q %v", f, ok)
	}
	// Kernel without its initramfs is not a usable pair.
	if _, ok := pickAlpineFlavor([]string{"vmlinuz-virt"}, "x.iso"); ok {
		t.Fatal("unpaired kernel must fail")
	}
}
