// security_paths_test.go — security: path traversal on ISO
// extraction (Rock Ridge NM zip-slip), predictable-temp symlink
// attacks on the initramfs rewriter, and secret material leaking
// into run artifacts.
package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kdomanski/iso9660"
)

// TestIsoEntryName pins the single-component contract every ISO
// extraction write relies on.
func TestIsoEntryName(t *testing.T) {
	valid := []string{
		"vmlinuz", "initrd.img", "AAAABBBB", "...",
		"a.b-c_d", "ファイル", "x",
	}
	for _, n := range valid {
		got, ok := isoEntryName(n)
		if !ok || got != n {
			t.Fatalf("isoEntryName(%q) = %q,%v want valid", n, got, ok)
		}
	}
	invalid := []string{
		"", ".", "..", "../x", "a/b", `a\b`, "a\x00b",
		"/abs", "x/", "..\\win",
	}
	for _, n := range invalid {
		if got, ok := isoEntryName(n); ok {
			t.Fatalf("isoEntryName(%q) = %q,true want rejected", n, got)
		}
	}
}

// zipSlipISO builds a tiny Rock Ridge ISO holding two files under
// /sets/ — one of them gets its NM entry patched into a traversal
// payload afterwards.
func zipSlipISO(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "sets"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"AAAABBBB": "EVIL", "CCCCDDDD": "GOOD",
	} {
		if err := os.WriteFile(filepath.Join(tree, "sets", name),
			[]byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	iso := filepath.Join(dir, "zs.iso")
	for _, tool := range []string{"xorriso", "genisoimage"} {
		bin, err := exec.LookPath(tool)
		if err != nil {
			continue
		}
		args := []string{"-as", "mkisofs", "-V", "ZS", "-r", "-J",
			"-o", iso, tree}
		if tool == "genisoimage" {
			args = []string{"-V", "ZS", "-r", "-J", "-o", iso, tree}
		}
		if exec.Command(bin, args...).Run() == nil {
			return iso
		}
	}
	t.Skip("no ISO mastering tool on PATH")
	return ""
}

// patchNMName rewrites a Rock Ridge NM entry's name bytes in place —
// len(from) must equal len(to). This is how a hostile ISO would smuggle
// "../" past every consumer that trusts entry names.
func patchNMName(t *testing.T, iso, from, to string) {
	t.Helper()
	if len(from) != len(to) {
		t.Fatalf("patch needs equal lengths: %q vs %q", from, to)
	}
	b, err := os.ReadFile(iso)
	if err != nil {
		t.Fatal(err)
	}
	// NM SUSP entry: 'N','M',len,version,flags,name… — len =
	// 5+len(name); xorriso emits flags=0 for a complete inline name.
	needle := append([]byte{'N', 'M', byte(5 + len(from)), 1, 0}, from...)
	idx := bytes.Index(b, needle)
	if idx < 0 {
		t.Skipf("NM entry for %q not found — fixture not Rock Ridge", from)
	}
	copy(b[idx+5:idx+5+len(from)], to)
	if err := os.WriteFile(iso, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// extractISODir must refuse entry names that are not single clean
// path components — a patched NM "../etc/x" would otherwise write
// outside outDir.
func TestExtractISODirZipSlip(t *testing.T) {
	iso := zipSlipISO(t)
	patchNMName(t, iso, "AAAABBBB", "../etc/x")
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	names, err := extractISODir(iso, "sets", out)
	if err != nil {
		t.Fatalf("extractISODir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "ccccdddd")); err != nil {
		t.Fatalf("legit sibling not extracted: %v", err)
	}
	for _, n := range names {
		if strings.ContainsAny(n, "/\\") || n == ".." {
			t.Fatalf("hostile name leaked into results: %q", n)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "etc", "x")); !os.IsNotExist(err) {
		t.Fatal("zip-slip: file written outside outDir")
	}
}

// extractBootfiles shares the write path — a hostile name must be
// rejected even when the caller explicitly asks for it (the casper
// fallback feeds listISODir names back as wants).
func TestExtractBootfilesZipSlipWant(t *testing.T) {
	iso := zipSlipISO(t)
	patchNMName(t, iso, "AAAABBBB", "../etc/x")
	dir := t.TempDir()
	_, err := extractBootfiles(iso, "", filepath.Join(dir, "out"),
		[]string{"../etc/x"})
	if err == nil {
		t.Fatal("hostile want name extracted without error")
	}
	if _, e := os.Stat(filepath.Join(dir, "etc", "x")); !os.IsNotExist(e) {
		t.Fatal("zip-slip: file written outside outDir")
	}
}

// encodeInitramfs used to stage through the predictable name
// "<initrd>.inj" — a symlink planted there would have redirected the
// compressed rewrite onto an arbitrary file. CreateTemp's random
// O_EXCL name makes the plant inert.
func TestEncodeInitramfsIgnoresPlantedTempSymlink(t *testing.T) {
	dir := t.TempDir()
	initrd := filepath.Join(dir, "initrd")
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte("cpio")); err != nil {
		t.Fatal(err)
	}
	zw.Close()
	if err := os.WriteFile(initrd, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("ORIGINAL"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, initrd+".inj"); err != nil {
		t.Fatal(err)
	}
	if err := injectInitramfsFile(initrd, "qp.sh",
		[]byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatalf("injectInitramfsFile: %v", err)
	}
	b, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "ORIGINAL" {
		t.Fatalf("victim overwritten through temp symlink: %q", b)
	}
	if _, err := decodeInitramfs(initrd, codecGzip); err != nil {
		t.Fatalf("initrd no longer decodes: %v", err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".inj-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

// seedLog must log the escaped request path — URL.Path arrives
// decoded, so %0a would otherwise forge extra http.log lines.
func TestSeedLogRejectsNewlineInjection(t *testing.T) {
	dir := t.TempDir()
	port, srv, err := startSeedHTTPServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	resp, err := http.Get(fmt.Sprintf(
		"http://127.0.0.1:%d/install.sh%%0aFORGED-LOG-LINE", port))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	b, err := os.ReadFile(filepath.Join(dir, "http.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "\nFORGED-LOG-LINE") {
		t.Fatalf("log injection succeeded:\n%s", b)
	}
	if !strings.Contains(string(b), "%0a") &&
		!strings.Contains(string(b), "%0A") {
		t.Fatalf("escaped path not preserved in log:\n%s", b)
	}
}

// Artifact writers must never copy secret material into summaries or
// checksum manifests — they hash and describe, they don't quote.
func TestArtifactFilesDoNotLeakSecrets(t *testing.T) {
	dir := t.TempDir()
	secret := "-----BEGIN OPENSSH PRIVATE KEY-----\n" +
		"QP-SECRET-MATERIAL-9f8e7d\n" +
		"-----END OPENSSH PRIVATE KEY-----\n"
	if err := os.WriteFile(filepath.Join(dir, "id_ed25519"),
		[]byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "install.sh"),
		[]byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeSHA256SUMS(dir)
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"QP-SECRET-MATERIAL", "PRIVATE KEY"} {
		if strings.Contains(string(sums), bad) {
			t.Fatalf("SHA256SUMS leaks %q:\n%s", bad, sums)
		}
	}

	r, _ := testRunCtx(t)
	r.artDir = dir
	r.vmDir = dir
	writeRunSummary(r, map[string]any{"durationSeconds": 1}, "")
	summary, err := os.ReadFile(filepath.Join(dir, "summary.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"QP-SECRET-MATERIAL", "PRIVATE KEY"} {
		if strings.Contains(string(summary), bad) {
			t.Fatalf("summary.txt leaks %q:\n%s", bad, summary)
		}
	}
}

// Rock Ridge symlink entries must never reach the filesystem: the
// reader marks them ModeSymlink but never parses SL records, so a
// materialized "file" would be meaningless extent bytes — and on the
// extractBootfiles path a symlink named like a wanted kernel would
// shadow the real one with garbage. Every walker skips them.
func TestExtractISODirSkipsRockRidgeSymlinks(t *testing.T) {
	geniso, err := exec.LookPath("genisoimage")
	if err != nil {
		t.Skip("genisoimage not installed — Rock Ridge symlink fixture unavailable")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "root", "live")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "real-file"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Absolute-target symlink: the classic escape shape. RR stores it
	// as SL records; the reader surfaces ModeSymlink without parsing.
	if err := os.Symlink("/etc/passwd", filepath.Join(src, "evil-link")); err != nil {
		t.Fatal(err)
	}
	// A symlink wearing a wanted basename must not satisfy wantSet.
	if err := os.Symlink("../outside", filepath.Join(src, "vmlinuz")); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(dir, "links.iso")
	if out, err := exec.Command(geniso, "-o", iso, "-R", "-V", "LINKS",
		filepath.Join(dir, "root")).CombinedOutput(); err != nil {
		t.Fatalf("genisoimage: %v\n%s", err, out)
	}

	// Fixture sanity: the raw reader must actually surface the
	// symlinks as ModeSymlink — otherwise the skip assertions below
	// pass vacuously on an ISO that never carried them.
	{
		fh, err := os.Open(iso)
		if err != nil {
			t.Fatal(err)
		}
		img, err := iso9660.OpenImage(fh)
		if err != nil {
			t.Fatal(err)
		}
		root, err := img.RootDir()
		if err != nil {
			t.Fatal(err)
		}
		var sawLink bool
		var scan func(d *iso9660.File)
		scan = func(d *iso9660.File) {
			kids, err := isoChildren(d)
			if err != nil {
				return
			}
			for _, k := range kids {
				if k.Mode()&os.ModeSymlink != 0 {
					sawLink = true
				}
				if k.IsDir() {
					scan(k)
				}
			}
		}
		scan(root)
		fh.Close()
		if !sawLink {
			t.Fatal("fixture ISO carries no symlink entries — test is vacuous")
		}
	}

	out := t.TempDir()
	names, err := extractISODir(iso, "live", out)
	if err != nil {
		t.Fatalf("extractISODir: %v", err)
	}
	for _, n := range names {
		if n == "evil-link" || n == "vmlinuz" {
			t.Fatalf("symlink %q materialized in extraction: %v", n, names)
		}
	}
	if _, err := os.Lstat(filepath.Join(out, "evil-link")); !os.IsNotExist(err) {
		t.Fatal("evil-link exists on disk — symlink escaped extraction")
	}
	b, err := os.ReadFile(filepath.Join(out, "real-file"))
	if err != nil || string(b) != "data" {
		t.Fatalf("real-file lost: %v %q", err, b)
	}

	// extractBootfiles must treat a symlinked want-name as absent —
	// erroring beats handing back a file of SL-record bytes.
	if _, err := extractBootfiles(iso, "live", t.TempDir(),
		[]string{"vmlinuz"}); err == nil {
		t.Fatal("extractBootfiles accepted a symlink as vmlinuz")
	}
	got, err := extractBootfiles(iso, "live", t.TempDir(),
		[]string{"real-file"})
	if err != nil {
		t.Fatalf("real file under symlinked dir: %v", err)
	}
	if b, _ := os.ReadFile(got["real-file"]); string(b) != "data" {
		t.Fatalf("real-file content %q", b)
	}
}
