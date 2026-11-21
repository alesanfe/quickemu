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
