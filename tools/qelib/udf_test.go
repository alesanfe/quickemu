package qelib

import (
	"encoding/binary"
	"errors"
	"testing"
)

// udfImage builds a synthetic ISO: sector 256 anchor pointing at a
// main VDS extent of n blocks starting at block loc. tags are the
// descriptor tag ids written one per 2048-byte block.
func udfImage(loc int64, tags []uint16) []byte {
	size := (loc + int64(len(tags)) + 8) * udfSectorSize
	img := make([]byte, size)
	// Anchor descriptor at sector 256.
	a := img[udfAnchorOff:]
	binary.LittleEndian.PutUint16(a[0:2], udfTagAnchor)
	a[2] = 2 // version
	binary.LittleEndian.PutUint32(a[16:20], uint32(len(tags)*udfSectorSize))
	binary.LittleEndian.PutUint32(a[20:24], uint32(loc))
	for i, tag := range tags {
		h := img[(loc+int64(i))*udfSectorSize:]
		binary.LittleEndian.PutUint16(h[0:2], tag)
		h[2] = 2
	}
	return img
}

func readerAtOf(img []byte) UDFReadAt {
	return func(off, n int64) ([]byte, error) {
		if off < 0 || off+n > int64(len(img)) {
			return nil, errors.New("short read")
		}
		return img[off : off+n], nil
	}
}

// Mirrors the real Windows Server ISO layout: PVD, LVID, PD, FSD,
// LVD, terminating — anchor version 2.
func TestProbeUDFValidChain(t *testing.T) {
	img := udfImage(257, []uint16{
		udfTagPVD, 6, udfTagPD, udfTagFSD, udfTagLVD, udfTagTerm,
	})
	info, err := ProbeUDF(readerAtOf(img))
	if err != nil {
		t.Fatalf("valid UDF rejected: %v", err)
	}
	if info.MainExtentLoc != 257 || info.MainExtentBytes != 6*2048 {
		t.Fatalf("extent fields wrong: %+v", info)
	}
	want := []uint16{1, 6, 5, 7, 4}
	if len(info.Tags) != len(want) {
		t.Fatalf("tags %v, want %v", info.Tags, want)
	}
	for i := range want {
		if info.Tags[i] != want[i] {
			t.Fatalf("tags %v, want %v", info.Tags, want)
		}
	}
}

func TestProbeUDFRejects(t *testing.T) {
	cases := []struct {
		name string
		img  []byte
	}{
		{"no anchor", make([]byte, 600*2048)},
		{"no terminator",
			udfImage(257, []uint16{udfTagPVD, udfTagLVD, udfTagPD, udfTagFSD})},
		{"missing file set",
			udfImage(257, []uint16{udfTagPVD, udfTagLVD, udfTagPD, udfTagTerm})},
		{"terminator only",
			udfImage(257, []uint16{udfTagTerm})},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := ProbeUDF(readerAtOf(c.img)); err == nil {
				t.Fatal("malformed UDF accepted")
			}
		})
	}
}

func TestProbeUDFAnchorVersionAndBounds(t *testing.T) {
	// Version 1 anchor is pre-ECMA-167 — reject.
	img := udfImage(257, []uint16{udfTagPVD, udfTagLVD, udfTagPD, udfTagFSD, udfTagTerm})
	img[udfAnchorOff+2] = 1
	if _, err := ProbeUDF(readerAtOf(img)); err == nil {
		t.Fatal("anchor version 1 accepted")
	}
	// Absurd extent length must be refused before the fetch.
	img = udfImage(257, []uint16{udfTagPVD, udfTagLVD, udfTagPD, udfTagFSD, udfTagTerm})
	binary.LittleEndian.PutUint32(img[udfAnchorOff+16:], udfMaxVDSBytes+1)
	if _, err := ProbeUDF(readerAtOf(img)); err == nil {
		t.Fatal("oversized VDS extent accepted")
	}
}

func TestProbeUDFShortImage(t *testing.T) {
	img := make([]byte, 100*2048) // shorter than anchor sector
	if _, err := ProbeUDF(readerAtOf(img)); err == nil {
		t.Fatal("truncated image accepted")
	}
}

// ---- UDFStatPath fixtures (HP-10) ---------------------------------

// udfFSImage builds a volume with a real file set: partition start
// 300, FSD at LBN 0 pointing at a root dir FE, and a 3-deep tree
// EFI/BOOT/BOOTX64.EFI (fileType byte-stream, infoLen 12345).
func udfFSImage() []byte {
	const part = 300
	img := udfImage(257, []uint16{udfTagPVD, udfTagLVD, udfTagPD, udfTagFSD, udfTagTerm})
	// Partition lives far past the VDS — grow the backing image.
	big := make([]byte, 340*udfSectorSize)
	copy(big, img)
	img = big
	sec := func(lbn int64) []byte { return img[lbn*udfSectorSize:] }
	// LVD: blockSize @149, FileSet long_ad @185 (len 2048, lbn 0).
	binary.LittleEndian.PutUint32(sec(258)[149:153], 2048)
	binary.LittleEndian.PutUint32(sec(258)[185:189], 2048)
	// PD: partitionStart @68.
	binary.LittleEndian.PutUint32(sec(259)[68:72], part)
	lbn := func(p int64) []byte { return img[(part+p)*udfSectorSize:] }
	putLong := func(ad []byte, l int64) {
		binary.LittleEndian.PutUint32(ad[0:4], 2048)
		binary.LittleEndian.PutUint32(ad[4:8], uint32(l))
	}
	// FSD at lbn 0 → root dir FE at lbn 10.
	fsd := lbn(0)
	binary.LittleEndian.PutUint16(fsd[0:2], udfTagFSDesc)
	putLong(fsd[400:], 10)
	// File entry builder: dir via long_ad extent, file embedded.
	fileEntry := func(p int64, ft uint8, extentLBN int64, sz int64) {
		fe := lbn(p)
		binary.LittleEndian.PutUint16(fe[0:2], udfTagFileEntry)
		fe[27] = ft
		binary.LittleEndian.PutUint64(fe[56:64], uint64(sz))
		if extentLBN >= 0 {
			binary.LittleEndian.PutUint16(fe[34:36], udfICBLong)
			binary.LittleEndian.PutUint32(fe[188:192], 16)
			putLong(fe[192:], extentLBN)
		} else {
			binary.LittleEndian.PutUint16(fe[34:36], udfICBImm)
			binary.LittleEndian.PutUint32(fe[188:192], 8)
		}
	}
	fid := func(dir []byte, name string, l int64) int {
		binary.LittleEndian.PutUint16(dir[0:2], udfTagFID)
		n := 1 + len(name)
		dir[19] = byte(n)
		putLong(dir[20:], l)
		dir[38] = 8 // 8-bit OSTA-Unicode
		copy(dir[39:], name)
		return (38 + n + 3) &^ 3
	}
	fileEntry(10, udfFileTypeDir, 20, 0) // root → dir lbn 20
	off := fid(lbn(20), "EFI", 11)
	fileEntry(11, udfFileTypeDir, 21, 0) // EFI → dir lbn 21
	off = fid(lbn(21), "BOOT", 12)
	fileEntry(12, udfFileTypeDir, 22, 0) // BOOT → dir lbn 22
	off = fid(lbn(22), "BOOTX64.EFI", 13)
	_ = off
	fileEntry(13, 6, -1, 12345) // byte-stream file
	return img
}

func TestUDFStatPathFindsBootEFI(t *testing.T) {
	img := udfFSImage()
	f, err := UDFStatPath(readerAtOf(img), "/EFI/BOOT/BOOTX64.EFI")
	if err != nil {
		t.Fatalf("boot path rejected: %v", err)
	}
	if f.FileType != 6 || f.Size != 12345 {
		t.Fatalf("wrong endpoint: %+v", f)
	}
	// Case-insensitive match (Windows media mixes freely).
	if _, err := UDFStatPath(readerAtOf(img), "/efi/boot/bootx64.efi"); err != nil {
		t.Fatalf("lowercase path rejected: %v", err)
	}
}

func TestUDFStatPathRejects(t *testing.T) {
	img := udfFSImage()
	for _, p := range []string{
		"/EFI/BOOT/BOOTX86.EFI", // absent file
		"/NOSUCH/X",
		"/EFI/BOOT/BOOTX64.EFI/CHILD", // descend into a file
	} {
		if _, err := UDFStatPath(readerAtOf(img), p); err == nil {
			t.Fatalf("path %q resolved", p)
		}
	}
	// Hostile inputs: corrupt FID tag, truncated dir extent,
	// absurd infoLen. All must fail, never panic.
	bad := udfFSImage()
	bad[(300+20)*udfSectorSize] = 0xFF // FID tag corrupt
	if _, err := UDFStatPath(readerAtOf(bad), "/EFI"); err == nil {
		t.Fatal("corrupt FID tag accepted")
	}
	bad = udfFSImage()
	tr := bad[:(300+21)*udfSectorSize] // dir payload for EFI cut off
	if _, err := UDFStatPath(readerAtOf(tr), "/EFI/BOOT"); err == nil {
		t.Fatal("truncated dir extent accepted")
	}
}
