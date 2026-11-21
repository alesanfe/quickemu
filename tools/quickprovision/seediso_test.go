package main

// seediso_test.go — offline tests of seed.go: user-data/meta-data/
// vendor-data payload files and seed.iso construction via the pure-Go
// ISO9660 writer, including the missing-source failure path.

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// seedISOFiles lists a seed ISO's root files as RR-name→content. It
// parses the ISO9660 directory records + Rock Ridge NM entries
// directly rather than going through kdomanski/iso9660: the diskfs
// writer emits Rock Ridge under the IEEE_P1282 identifier (RRIP 1.12),
// which kdomanski does not recognise (it only honours RRIP_1991A), so
// File.Name() falls back to the lossy ISO9660 name — "user-data"
// surfaces truncated as "USER_DAT". The image itself is correct
// (isoinfo -R / kernel isofs / cloud-init resolve the RR name), so the
// test reads the NM entries to verify the real on-disk filename.
func seedISOFiles(t *testing.T, iso string) (map[string]string, int) {
	t.Helper()
	img, err := os.ReadFile(iso)
	if err != nil {
		t.Fatal(err)
	}
	const sector = 2048
	if len(img) < 17*sector {
		t.Fatalf("%s too small for a PVD", iso)
	}
	// Primary Volume Descriptor at sector 16; the root directory
	// record is a fixed 34-byte field at offset 156.
	pvd := img[16*sector:]
	if pvd[0] != 1 {
		t.Fatalf("%s: no primary volume descriptor", iso)
	}
	rootExtent, rootLen := dirExtentLen(pvd[156:190])
	dir := img[int(rootExtent)*sector : int(rootExtent)*sector+int(rootLen)]

	type ent struct {
		name    string
		extent  uint32
		length  uint32
		isDir   bool
		hasName bool
	}
	var ents []ent
	for off := 0; off+34 <= len(dir); {
		rec := dir[off:]
		recLen := int(rec[0])
		if recLen == 0 {
			break // zero-padded tail
		}
		if recLen < 34 || off+recLen > len(dir) {
			break
		}
		rec = rec[:recLen]
		idLen := int(rec[32])
		id := rec[33 : 33+idLen]
		// "." (0x00) and ".." (0x01) carry no payload.
		self := len(id) == 1 && (id[0] == 0x00 || id[0] == 0x01)
		// System-use area begins after id + pad-to-even.
		su := 33 + idLen
		if su%2 != 0 {
			su++
		}
		extent, length := dirExtentLen(rec)
		nm := rockRidgeName(rec[su:])
		ents = append(ents, ent{
			name:    nm,
			extent:  extent,
			length:  length,
			isDir:   rec[25]&0x02 != 0,
			hasName: nm != "" && !self,
		})
		off += recLen
	}

	out := map[string]string{}
	count := 0
	for _, e := range ents {
		if e.isDir || !e.hasName {
			continue
		}
		start := int(e.extent) * sector
		if start+int(e.length) > len(img) {
			t.Fatalf("%s: extent out of range for %q", iso, e.name)
		}
		out[e.name] = string(img[start : start+int(e.length)])
		count++
	}
	return out, count
}

// dirExtentLen decodes the both-endian extent-location and data-length
// fields of a 34-byte ISO9660 directory record.
func dirExtentLen(rec []byte) (extent, length uint32) {
	extent = binary.LittleEndian.Uint32(rec[2:6])
	length = binary.LittleEndian.Uint32(rec[10:14])
	return extent, length
}

// rockRidgeName extracts the Rock Ridge NM (name) entries from a
// directory record's system-use area, concatenating continuation
// segments. Returns "" when no NM is present.
func rockRidgeName(su []byte) string {
	var name bytes.Buffer
	for off := 0; off+4 <= len(su); {
		if su[off] == 0 {
			break
		}
		sig := string(su[off : off+2])
		l := int(su[off+2])
		if l < 4 || off+l > len(su) {
			break
		}
		if sig == "NM" {
			// NM payload: flags(1) then name bytes; continuation NM
			// entries append their name segment in order.
			name.Write(su[off+5 : off+l])
		}
		off += l
	}
	return name.String()
}

// --- seed.go + iso.go -------------------------------------------------------

func TestBuildSeed(t *testing.T) {
	dir := t.TempDir()
	seed, err := buildSeed(dir, "#cloud-config\nhostname: h", "instance-id: i", "vend")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(seed) != "seed.iso" {
		t.Fatalf("seed %s", seed)
	}
	st, err := os.Stat(seed)
	if err != nil || st.Size() == 0 {
		t.Fatal("seed.iso not written")
	}
	for _, f := range []string{"user-data", "meta-data", "vendor-data"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("%s missing", f)
		}
	}
	// rebuild over an existing seed must not fail (diskfs refuses overwrite).
	if _, err := buildSeed(dir, "x", "y", ""); err != nil {
		t.Fatalf("rebuild %v", err)
	}
	// vendor-data omitted on the second build — only user/meta required.
}

func TestWriteSeedISOMissingSrc(t *testing.T) {
	dir := t.TempDir()
	// A missing source file aborts the build with the read error.
	out := filepath.Join(dir, "s.iso")
	if err := writeSeedISO(out, map[string]string{
		"/user-data": filepath.Join(dir, "ghost")}); err == nil {
		t.Fatal("missing source must fail")
	}
}

// QP-NC-002/003: rebuilding seed.iso over an existing file must
// produce an INTACT image — no stale entries from the previous
// fileset — and identical inputs must yield equivalent content.
// diskfs.Create refuses to overwrite, so writeSeedISO removes the
// old file first; the risk is a torn remove+create leaving a
// half-old/half-new directory.
func TestWriteSeedISORebuildContent(t *testing.T) {
	dir := t.TempDir()
	ud1 := filepath.Join(dir, "ud1")
	md1 := filepath.Join(dir, "md1")
	os.WriteFile(ud1, []byte("first-user-data"), 0o600)
	os.WriteFile(md1, []byte("first-meta-data"), 0o600)
	out := filepath.Join(dir, "seed.iso")
	if err := writeSeedISO(out, map[string]string{
		"/user-data": ud1, "/meta-data": md1}); err != nil {
		t.Fatal(err)
	}

	// Rebuild with a DIFFERENT fileset: meta-data is dropped, and
	// user-data carries new content. The new ISO must reflect only
	// the second build.
	ud2 := filepath.Join(dir, "ud2")
	os.WriteFile(ud2, []byte("second-user-data"), 0o600)
	if err := writeSeedISO(out, map[string]string{
		"/user-data": ud2}); err != nil {
		t.Fatalf("rebuild: %v", err)
	}

	files, count := seedISOFiles(t, out)
	// Exactly one entry — meta-data dropped, nothing stale survives.
	if count != 1 {
		t.Fatalf("rebuilt ISO holds %d files, want 1: %v", count, files)
	}
	if got := files["user-data"]; got != "second-user-data" {
		t.Fatalf("user-data=%q — stale or torn rebuild", got)
	}
	if _, ok := files["meta-data"]; ok {
		t.Fatal("meta-data from the first build survived the rebuild")
	}
}

func TestWriteSeedISOIdempotent(t *testing.T) {
	dir := t.TempDir()
	ud := filepath.Join(dir, "ud")
	md := filepath.Join(dir, "md")
	os.WriteFile(ud, []byte("#cloud-config\nhostname: h\n"), 0o600)
	os.WriteFile(md, []byte("instance-id: i-1\n"), 0o600)
	files := map[string]string{"/user-data": ud, "/meta-data": md}

	a := filepath.Join(dir, "a.iso")
	b := filepath.Join(dir, "b.iso")
	if err := writeSeedISO(a, files); err != nil {
		t.Fatal(err)
	}
	if err := writeSeedISO(b, files); err != nil {
		t.Fatal(err)
	}
	// Byte equality is NOT required (timestamps/ordering may differ);
	// what must hold is that both images expose the same entries
	// with the same content.
	ga, na := seedISOFiles(t, a)
	gb, nb := seedISOFiles(t, b)
	if na != 2 || nb != 2 {
		t.Fatalf("seed ISOs must each hold 2 files (got %d and %d)", na, nb)
	}
	for _, n := range []string{"user-data", "meta-data"} {
		if ga[n] != gb[n] {
			t.Fatalf("non-idempotent %s:\n%v\n%v", n, ga, gb)
		}
	}
}
