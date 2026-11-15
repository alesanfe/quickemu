// providers_epic13_test.go — EPIC 13 ISO-extraction edge coverage:
// duplicate basenames ranked by parent dir, Rock Ridge long names on
// real genisoimage media, PVD volume-id padding, and ambiguous
// dirPrefix matching.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// helper: writeFilesISO fixture with {isoPath: content}.
func isoFixture(t *testing.T, volid string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	mapped := map[string]string{}
	for inIso, body := range files {
		src := filepath.Join(dir, "src"+strings.ReplaceAll(inIso, "/", "_"))
		if err := os.WriteFile(src, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		mapped[inIso] = src
	}
	iso := filepath.Join(dir, "x.iso")
	if err := writeFilesISO(iso, volid, mapped); err != nil {
		t.Fatal(err)
	}
	return iso
}

// A basename living under BOTH the wanted dir and an unrelated dir
// must resolve to the wanted dir's copy — the gtk installer's
// initrd.gz must never shadow the text installer's. The decoy dir is
// named to sort FIRST so a naive first-match walk would pick wrong.
func TestExtractBootfilesParentRanking(t *testing.T) {
	iso := isoFixture(t, "DVD", map[string]string{
		"/aaa-decoy/vmlinuz": "WRONG",
		"/casper/vmlinuz":    "RIGHT",
		"/casper/initrd":     "initrd-data",
	})
	out := t.TempDir()
	got, err := extractBootfiles(iso, "casper", out,
		[]string{"vmlinuz", "initrd"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(got["vmlinuz"])
	if string(b) != "RIGHT" {
		t.Fatalf("vmlinuz picked %q — parent ranking failed", b)
	}
}

// Same basename under TWO dirs that both match the prefix: the
// winner is deterministic (last in ISO walk order wins among
// in-match candidates) — pin it so a refactor can't silently flip
// which layout an ambiguous ISO resolves to.
func TestExtractBootfilesAmbiguousPrefix(t *testing.T) {
	// ".install" sorts before "install.amd" in the ISO; both
	// normalise-match prefix "install".
	iso := isoFixture(t, "DVD", map[string]string{
		"/.install/vmlinuz":    "dot-install",
		"/install.amd/vmlinuz": "install-amd",
	})
	out := t.TempDir()
	got, err := extractBootfiles(iso, "install", out, []string{"vmlinuz"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(got["vmlinuz"])
	// Last-walked in-match candidate wins → install.amd (sorted after
	// .install). If this flips, the ambiguity resolution changed.
	if string(b) != "install-amd" {
		t.Fatalf("ambiguous prefix resolved to %q", b)
	}
}

// Rock Ridge names: real distro ISOs carry stems >8 chars that plain
// ISO9660 mangles ("vmlinuz-6.12-x86_64" → VMLINUZ_6.;1). genisoimage
// -R preserves them via NM entries — extractBootfiles must see the
// RR name. Without -R the same want must FAIL, proving the RR path
// is what makes long names resolvable.
func TestExtractBootfilesRockRidge(t *testing.T) {
	geniso, err := exec.LookPath("genisoimage")
	if err != nil {
		t.Skip("genisoimage not installed — Rock Ridge fixture unavailable")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "root")
	if err := os.MkdirAll(filepath.Join(src, "boot"), 0o755); err != nil {
		t.Fatal(err)
	}
	long := "vmlinuz-6.12-x86_64"
	for name, body := range map[string]string{
		long:                  "kbytes",
		"initrd.img-6.12.img": "ibytes",
	} {
		if err := os.WriteFile(filepath.Join(src, "boot", name),
			[]byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk := func(rr bool) string {
		iso := filepath.Join(dir, map[bool]string{true: "rr.iso", false: "norr.iso"}[rr])
		args := []string{"-o", iso, "-V", "RRTEST", "-quiet"}
		if rr {
			args = append(args, "-R")
		}
		args = append(args, src)
		if out, err := exec.Command(geniso, args...).CombinedOutput(); err != nil {
			t.Fatalf("genisoimage rr=%v: %v\n%s", rr, err, out)
		}
		return iso
	}

	// With Rock Ridge the long names resolve.
	got, err := extractBootfiles(mk(true), "boot", dir,
		[]string{long, "initrd.img-6.12.img"})
	if err != nil {
		t.Fatalf("RR extraction: %v", err)
	}
	b, _ := os.ReadFile(got[long])
	if string(b) != "kbytes" {
		t.Fatalf("%s content %q", long, b)
	}

	// Without RR the 9+-char stems are mangled beyond recognition —
	// this is exactly why real media ships RR and why our own
	// diskfs seed ISOs (IEEE_P1282) need xorriso to verify.
	if _, err := extractBootfiles(mk(false), "boot",
		t.TempDir(), []string{long}); err == nil {
		t.Fatal("non-RR ISO must not resolve the long RR name")
	}
}

// PVD volume id: space-padded to 32 bytes — interior spaces survive,
// trailing pad is trimmed, and the field never leaks past byte 72.
func TestIsoVolumeIDPadding(t *testing.T) {
	iso := isoFixture(t, "MY VOL", map[string]string{"/a": "x"})
	got, err := isoVolumeID(iso)
	if err != nil {
		t.Fatal(err)
	}
	if got != "MY VOL" {
		t.Fatalf("volume id %q — interior space must survive, pad trimmed", got)
	}
	// 32-char id fills the whole field with no NUL terminator.
	long := strings.Repeat("V", 32)
	iso2 := isoFixture(t, long, map[string]string{"/a": "x"})
	got, err = isoVolumeID(iso2)
	if err != nil {
		t.Fatal(err)
	}
	if got != long {
		t.Fatalf("32-char volume id %q", got)
	}
}

// dirNorm/dirMatch contract: ISO9660 can't hold '.' or '_' in base
// names reliably, so prefixes match on alnum-normalised forms —
// "install.amd", ".install" and "INSTALLAMD" are all the same dir.
// The match is substring-both-ways ON PURPOSE: nested prefixes like
// "install/gtk" rely on the leaf dir ("gtk") substring-matching the
// normalised prefix ("installgtk") — tightening to HasPrefix would
// demote gtk's files below /install/'s own copies.
func TestDirMatchNormalisation(t *testing.T) {
	for _, tc := range []struct{ disc, prefix string }{
		{"INSTALL_AMD", "install.amd"},
		{"installamd", "install.amd"},
		{".INSTALL", "install"},
		{"INSTALL", "install/gtk"}, // truncation both ways
		{"gtk", "install/gtk"},     // nested leaf — substring is load-bearing
		{"boot", "images/pxeboot"}, // loose but harmless: ranking + alts decide
	} {
		if !dirMatch(tc.disc, tc.prefix) {
			t.Fatalf("dirMatch(%q,%q) false", tc.disc, tc.prefix)
		}
	}
	for _, tc := range []struct{ disc, prefix string }{
		{"casper", "install.amd"},
		{"ubuntu", "boot"},
	} {
		if dirMatch(tc.disc, tc.prefix) {
			t.Fatalf("dirMatch(%q,%q) should be false", tc.disc, tc.prefix)
		}
	}
}
