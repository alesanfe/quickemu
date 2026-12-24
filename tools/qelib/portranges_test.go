package qelib

import (
	"os"
	"path/filepath"
	"testing"
)

// QE-256: the ranges file format round-trip and the allocation
// exclusion semantics.

func TestParsePortRangesLine(t *testing.T) {
	r, err := ParsePortRangesLine("22220 22229 infra keep-free-for-ssh")
	if err != nil {
		t.Fatal(err)
	}
	if r.Lo != 22220 || r.Hi != 22229 || r.Owner != "infra" || r.Note != "keep-free-for-ssh" {
		t.Fatalf("%+v", r)
	}
	// Round-trip byte-identical.
	if got := RenderPortRangesLine(r); got != "22220 22229 infra keep-free-for-ssh" {
		t.Fatalf("render = %q", got)
	}
	// Note-less row.
	r, err = ParsePortRangesLine("8000 8999 ci")
	if err != nil || r.Note != "" {
		t.Fatalf("note-less: %+v %v", r, err)
	}
	if got := RenderPortRangesLine(r); got != "8000 8999 ci" {
		t.Fatalf("render note-less = %q", got)
	}
	// Errors.
	for _, bad := range []string{"", "1 2", "x 2 o", "1 y o", "0 5 o", "65530 65536 o", "100 50 o"} {
		if _, err := ParsePortRangesLine(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestReadWritePortRanges(t *testing.T) {
	reg := t.TempDir()
	// Missing file = no reservations.
	if rs := ReadPortRanges(reg); len(rs) != 0 {
		t.Fatalf("missing file must yield empty: %v", rs)
	}
	in := []PortRange{{Lo: 100, Hi: 199, Owner: "a"}, {Lo: 300, Hi: 300, Owner: "b", Note: "single port"}}
	if err := WritePortRanges(reg, in); err != nil {
		t.Fatal(err)
	}
	got := ReadPortRanges(reg)
	if len(got) != 2 || got[0].Owner != "a" || got[1].Hi != 300 || got[1].Note != "single port" {
		t.Fatalf("roundtrip = %+v", got)
	}
	// Empty write yields an empty-read file, not an error.
	if err := WritePortRanges(reg, nil); err != nil {
		t.Fatal(err)
	}
	if rs := ReadPortRanges(reg); len(rs) != 0 {
		t.Fatalf("cleared = %v", rs)
	}
	// Corrupt lines are skipped, valid neighbours survive.
	os.WriteFile(filepath.Join(reg, "ranges"), []byte("garbage\n400 499 c\n"), 0o600)
	if rs := ReadPortRanges(reg); len(rs) != 1 || rs[0].Owner != "c" {
		t.Fatalf("corrupt tolerance = %+v", rs)
	}
}

func TestPortInRangesAndOverlap(t *testing.T) {
	rs := []PortRange{{Lo: 100, Hi: 199, Owner: "a"}, {Lo: 300, Hi: 300, Owner: "b"}}
	for _, p := range []int{100, 150, 199, 300} {
		if !PortInRanges(rs, p) {
			t.Errorf("%d must be reserved", p)
		}
	}
	for _, p := range []int{99, 200, 299, 301} {
		if PortInRanges(rs, p) {
			t.Errorf("%d must be free", p)
		}
	}
	if !PortRangesOverlap(PortRange{Lo: 50, Hi: 120}, rs[0]) {
		t.Error("50-120 must overlap 100-199")
	}
	if PortRangesOverlap(PortRange{Lo: 200, Hi: 299}, rs[0]) {
		t.Error("200-299 must not overlap 100-199")
	}
	// Boundary touch counts as overlap (inclusive intervals).
	if !PortRangesOverlap(PortRange{Lo: 199, Hi: 200}, rs[0]) {
		t.Error("199-200 touches 100-199 at 199")
	}
}
