package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pfdcFixture builds a minimal PFDC image: header + SECT/DATA chunk
// pairs. sectors[i] is the payload for sector i; nil means a
// compressed-empty sector (no DATA chunk, fill byte 0xF6).
func pfdcFixture(t *testing.T, sectors [][]byte) []byte {
	t.Helper()
	out := []byte("PFDC")
	out = append(out, make([]byte, 12)...) // version/format/crc — unused by decoder
	for i, payload := range sectors {
		sect := make([]byte, 18)
		sect[8], sect[9] = byte(i>>8), byte(i) // sequential sector index
		sect[13] = 0xF6                        // fill byte for compressed sectors
		out = append(out, "SECT"...)
		var sz [4]byte
		binary.BigEndian.PutUint32(sz[:], 18)
		out = append(out, sz[:]...)
		out = append(out, sect...)
		var crc [4]byte
		out = append(out, crc[:]...)
		if payload != nil {
			out = append(out, "DATA"...)
			binary.BigEndian.PutUint32(sz[:], uint32(len(payload)))
			out = append(out, sz[:]...)
			out = append(out, payload...)
			out = append(out, crc[:]...)
		}
	}
	out = append(out, "END "...)
	var zero [8]byte
	out = append(out, zero[:]...)
	return out
}

func TestVomDecodePfdc(t *testing.T) {
	s0 := make([]byte, 512)
	copy(s0, "BOOT")
	// sector 1 compressed-empty (fill 0xF6), sector 2 has data.
	s2 := make([]byte, 512)
	copy(s2, "DATA2")
	fixture := pfdcFixture(t, [][]byte{s0, nil, s2})
	path := filepath.Join(t.TempDir(), "fd0.pfdc")
	if err := os.WriteFile(path, fixture, 0644); err != nil {
		t.Fatal(err)
	}
	img, err := vomDecodePfdc(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(img) != 3*512 {
		t.Fatalf("decoded size = %d, want %d", len(img), 3*512)
	}
	if string(img[:4]) != "BOOT" {
		t.Fatal("sector 0 payload misplaced")
	}
	mid := img[512:1024]
	for _, b := range mid {
		if b != 0xF6 {
			t.Fatalf("compressed sector fill = %#x, want 0xf6", b)
		}
	}
	if string(img[1024:1029]) != "DATA2" {
		t.Fatal("sector 2 payload misplaced")
	}
}

func TestVomConvertPimg(t *testing.T) {
	// PIMG: 512-byte header + raw payload.
	header := make([]byte, 512)
	copy(header, "PIMG")
	payload := []byte("SECTORS")
	src := filepath.Join(t.TempDir(), "hd0.pimg")
	dst := filepath.Join(t.TempDir(), "hd0.img")
	if err := os.WriteFile(src, append(header, payload...), 0644); err != nil {
		t.Fatal(err)
	}
	if got := vomDiskFormat(src); got != "pimg" {
		t.Fatalf("format = %q, want pimg", got)
	}
	if err := vomConvertPimg(src, dst); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(dst)
	if string(out) != string(payload) {
		t.Fatalf("converted = %q, want %q", out, payload)
	}
}

func TestVomDiskFormatSniff(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"PIMGxxxx":   "pimg",
		"PFDCxxxx":   "pfdc",
		"PSI xxxxx":  "psi",
		"PBI xxxxx":  "pbi",
		"MComprHDx":  "chd",
		"QCOWxxxx":   "",
		"\x7fELFxxx": "",
	}
	for magic, want := range cases {
		p := filepath.Join(dir, "f"+magic[:2])
		if err := os.WriteFile(p, []byte(magic), 0644); err != nil {
			t.Fatal(err)
		}
		if got := vomDiskFormat(p); got != want {
			t.Fatalf("magic %q: format = %q, want %q", magic, got, want)
		}
	}
}

func TestVomContainerMagic(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]bool{
		"QFI\xfb\x00\x00":      true,  // qcow v1/v2/v3 share the magic
		"KDMV\x00\x00\x00\x00": true,  // vmdk sparse extent
		"# Di":                 true,  // vmdk text descriptor
		"\xeb\x3c\x90\x00":     false, // raw boot sector
		"\x7fELF\x02\x01":      false,
	}
	for magic, want := range cases {
		p := filepath.Join(dir, "m"+strings.ReplaceAll(magic[:2], "/", "_"))
		if err := os.WriteFile(p, []byte(magic), 0644); err != nil {
			t.Fatal(err)
		}
		if got := vomContainerMagic(p); got != want {
			t.Fatalf("magic %q: container = %v, want %v", magic, got, want)
		}
	}
	// Missing file must not panic or report a container.
	if vomContainerMagic(filepath.Join(dir, "absent.img")) {
		t.Fatal("missing file reported as container")
	}
}

func TestVomConvertMediaToRawUnsupported(t *testing.T) {
	dir := t.TempDir()
	psi := filepath.Join(dir, "fd0.psi")
	if err := os.WriteFile(psi, []byte("PSI \x00\x00\x00\x04"), 0644); err != nil {
		t.Fatal(err)
	}
	reason := vomConvertMediaToRaw(psi, filepath.Join(dir, "out.img"))
	if reason == "" {
		t.Fatal("psi should report unsupported")
	}
	if _, err := os.Stat(filepath.Join(dir, "out.img")); !os.IsNotExist(err) {
		t.Fatal("unsupported format must not produce output")
	}
}
