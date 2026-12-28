package main

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// buildXar assembles a minimal xar: header, zlib TOC naming the
// members, then the heap with their byte runs back to back.
func buildXar(t *testing.T, members map[string][]byte) []byte {
	t.Helper()
	var toc bytes.Buffer
	toc.WriteString(`<?xml version="1.0"?><xar><toc>`)
	var heap bytes.Buffer
	type ent struct {
		name string
		off  int64
	}
	var ents []ent
	for name, data := range members {
		ents = append(ents, ent{name, int64(heap.Len())})
		heap.Write(data)
	}
	for _, e := range ents {
		data := members[e.name]
		toc.WriteString(`<file><type>file</type><name>` + e.name + `</name><data>` +
			`<length>` + itoa(int64(len(data))) + `</length>` +
			`<offset>` + itoa(e.off) + `</offset>` +
			`<size>` + itoa(int64(len(data))) + `</size>` +
			`<encoding style="application/octet-stream"/></data></file>`)
	}
	toc.WriteString(`</toc></xar>`)
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	if _, err := zw.Write(toc.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	hdr := make([]byte, 28)
	copy(hdr, "xar!")
	binary.BigEndian.PutUint16(hdr[4:6], 28)
	binary.BigEndian.PutUint64(hdr[8:16], uint64(comp.Len()))
	var out bytes.Buffer
	out.Write(hdr)
	out.Write(comp.Bytes())
	out.Write(heap.Bytes())
	return out.Bytes()
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// TestXarExtractPieces round-trips a synthetic pkg: the reader must
// pull exactly the member bytes the TOC advertised.
func TestXarExtractPieces(t *testing.T) {
	dir := t.TempDir()
	esdBody := bytes.Repeat([]byte("ESD"), 4096)
	chunkBody := []byte("chunklist-bytes")
	xar := buildXar(t, map[string][]byte{
		"InstallESD.dmg":       esdBody,
		"InstallESD.chunklist": chunkBody,
		"PackageInfo":          []byte("noise"),
	})
	pkg := filepath.Join(dir, "InstallMacOSX.pkg")
	if err := os.WriteFile(pkg, xar, 0o644); err != nil {
		t.Fatal(err)
	}
	esd, chunk, err := xarExtractPieces(pkg, dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(esd)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, esdBody) {
		t.Fatalf("esd bytes differ: %d vs %d", len(got), len(esdBody))
	}
	gotC, err := os.ReadFile(chunk)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotC, chunkBody) {
		t.Fatalf("chunklist bytes differ")
	}
}

// TestXarRejectsNonXar fails loud on a non-xar input instead of
// extracting garbage.
func TestXarRejectsNonXar(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "fake.pkg")
	if err := os.WriteFile(pkg, []byte("not a xar at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := xarExtractPieces(pkg, dir); err == nil {
		t.Fatal("want error for non-xar input")
	}
}
