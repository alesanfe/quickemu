// macos_golden_test.go — tests for the cocoon-macos golden-image
// pipeline: the release→image table, digest verification, the ghcr
// Range-resume fetcher and customPipeline routing. The multi-GB blob
// itself is exercised by the live e2e, not unit tests.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The release table must only carry well-formed ghcr digests and
// .qcow2 filenames — a typo here corrupts every golden VM silently.
func TestGoldenImagesTable(t *testing.T) {
	if len(goldenImages) == 0 {
		t.Fatal("no golden images registered")
	}
	for rel, gi := range goldenImages {
		if !strings.HasPrefix(gi.digest, "sha256:") || len(gi.digest) != 71 {
			t.Fatalf("%s: bad digest %q", rel, gi.digest)
		}
		if _, err := hex.DecodeString(gi.digest[7:]); err != nil {
			t.Fatalf("%s: digest not hex: %v", rel, err)
		}
		if !strings.HasPrefix(gi.repo, "cocoonstack/cocoon-macos/") {
			t.Fatalf("%s: unexpected repo %q", rel, gi.repo)
		}
		if !strings.HasSuffix(gi.file, ".qcow2") {
			t.Fatalf("%s: file %q not qcow2", rel, gi.file)
		}
		if gi.tag == "" {
			t.Fatalf("%s: empty tag", rel)
		}
	}
	// sequoia is the reference release the e2e matrix pins.
	if _, ok := goldenImages["sequoia"]; !ok {
		t.Fatal("sequoia golden image missing")
	}
}

// verifySHA256File must accept a matching digest and reject both a
// wrong digest and a missing file.
func TestVerifySHA256File(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "img.qcow2")
	payload := []byte("golden-image-bytes")
	if err := os.WriteFile(p, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	good := "sha256:" + hex.EncodeToString(sum[:])
	if err := verifySHA256File(p, good); err != nil {
		t.Fatalf("valid digest rejected: %v", err)
	}
	if err := verifySHA256File(p, "sha256:"+strings.Repeat("0", 64)); err == nil {
		t.Fatal("wrong digest accepted")
	}
	if err := verifySHA256File(filepath.Join(dir, "nope"), good); err == nil {
		t.Fatal("missing file accepted")
	}
}

// ghcrFetchOnce must resume a partial .part via the Range header and
// stop at EOF — verified against a local Range-aware server.
func TestGhcrFetchOnceResume(t *testing.T) {
	payload := []byte(strings.Repeat("A", 1000) + strings.Repeat("B", 1000))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Accept-Ranges", "bytes")
		if rg := r.Header.Get("Range"); rg != "" {
			var start int
			fmt.Sscanf(rg, "bytes=%d-", &start)
			w.WriteHeader(http.StatusPartialContent)
			w.Write(payload[start:])
			return
		}
		w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	part := filepath.Join(dir, "blob.part")
	// Pre-seed half the payload so the fetcher must resume mid-stream.
	if err := os.WriteFile(part, payload[:1000], 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := ghcrFetchOnce("tok", srv.URL, part); rc != 0 {
		t.Fatalf("ghcrFetchOnce rc=%d", rc)
	}
	got, err := os.ReadFile(part)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("resumed blob mismatch: got %d bytes want %d", len(got), len(payload))
	}
}

// A seed-staged .part that is a read-only stash hardlink (QE_FETCH_SEED
// on the same filesystem) must still complete via the 416 path — the
// fetcher may not need write access at all. Regression for the tahoe
// e2e where OpenFile(O_WRONLY) on the 0444 stash hardlink failed before
// the request was even sent.
func TestGhcrFetchOnceReadonlyCompletePart(t *testing.T) {
	payload := []byte("complete-golden-blob")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	part := filepath.Join(dir, "blob.part")
	if err := os.WriteFile(part, payload, 0o444); err != nil {
		t.Fatal(err)
	}
	if rc := ghcrFetchOnce("tok", srv.URL, part); rc != 0 {
		t.Fatalf("ghcrFetchOnce on read-only complete part rc=%d", rc)
	}
}

// disableNet stubs both HTTP seams to error — any network attempt in
// the covered path fails the test instead of hitting ghcr for real.
func disableNet(t *testing.T) {
	t.Helper()
	oldP, oldD := httpProbe, httpDL
	bad := rtFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("network disabled in test")
	})
	httpProbe = &http.Client{Transport: bad}
	httpDL = &http.Client{Transport: bad}
	t.Cleanup(func() { httpProbe, httpDL = oldP, oldD })
}

// fakeGoldenImage builds a goldenImage whose digest matches payload —
// ghcrFetchGolden takes the struct directly, so tests never need the
// real 15 GiB blobs.
func fakeGoldenImage(payload []byte) goldenImage {
	sum := sha256.Sum256(payload)
	return goldenImage{
		repo:   "example/golden",
		tag:    "1",
		digest: "sha256:" + hex.EncodeToString(sum[:]),
		file:   "fake.qcow2",
	}
}

// A QE_FETCH_SEED copy matching the pinned digest must install without
// any network I/O — the e2e rerun path. The seed is chmod 0444 like the
// real stash, so the staged .part is a read-only hardlink on the same
// filesystem.
func TestGhcrFetchGoldenSeedFastPath(t *testing.T) {
	payload := []byte("seeded-golden-image")
	gi := fakeGoldenImage(payload)
	dir := t.TempDir()
	seedDir := filepath.Join(dir, "seed")
	if err := os.MkdirAll(seedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(seedDir, gi.file)
	if err := os.WriteFile(seed, payload, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QE_FETCH_SEED", seedDir)
	disableNet(t)

	dest := filepath.Join(dir, "dest.qcow2")
	if rc := ghcrFetchGolden(gi, dest); rc != 0 {
		t.Fatalf("ghcrFetchGolden rc=%d", rc)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("dest mismatch: %v", err)
	}
	// The stash keeps its own name — rename only moved the .part link.
	if _, err := os.Stat(seed); err != nil {
		t.Fatalf("seed removed: %v", err)
	}
}

// A seed whose content does not match the pinned digest must be dropped
// (only the .part name — the stash inode survives) and the fetch must
// fall through to a real download, verified and installed as usual.
func TestGhcrFetchGoldenSeedMismatch(t *testing.T) {
	payload := []byte("real-golden-image")
	gi := fakeGoldenImage(payload)
	dir := t.TempDir()
	seedDir := filepath.Join(dir, "seed")
	if err := os.MkdirAll(seedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(seedDir, gi.file)
	if err := os.WriteFile(seed, []byte("corrupt-seed"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QE_FETCH_SEED", seedDir)

	// ghcr token + blob payload served entirely by stubs.
	oldP, oldD := httpProbe, httpDL
	httpProbe = &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200,
			Body:    io.NopCloser(strings.NewReader(`{"token":"tok"}`)),
			Header:  make(http.Header),
			Request: &http.Request{Method: r.Method, URL: r.URL}}, nil
	})}
	httpDL = &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200,
			Body:    io.NopCloser(bytes.NewReader(payload)),
			Header:  make(http.Header),
			Request: &http.Request{Method: r.Method, URL: r.URL}}, nil
	})}
	t.Cleanup(func() { httpProbe, httpDL = oldP, oldD })

	dest := filepath.Join(dir, "dest.qcow2")
	if rc := ghcrFetchGolden(gi, dest); rc != 0 {
		t.Fatalf("ghcrFetchGolden rc=%d", rc)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("dest mismatch: %v", err)
	}
	// The mismatched seed must be untouched for future runs.
	seedGot, err := os.ReadFile(seed)
	if err != nil || string(seedGot) != "corrupt-seed" {
		t.Fatalf("seed clobbered: %v", err)
	}
}

// customPipeline must claim macos golden-<release> variants before the
// recovery pipeline. macosGoldenRelease is the fold predicate: only
// published goldenImages keys route to getMacosGolden.
func TestCustomPipelineMacosGoldenHit(t *testing.T) {
	for rel, want := range map[string]string{
		"golden-sequoia": "sequoia",
		"golden-tahoe":   "tahoe",
		"golden-big-sur": "",
		"sequoia":        "",
		"big-sur":        "",
	} {
		if got := macosGoldenRelease(rel); got != want {
			t.Fatalf("macosGoldenRelease(%q)=%q want %q", rel, got, want)
		}
	}

	// The dispatch itself runs the real pipeline: a pre-seeded base +
	// OpenCore + host OVMF skip only the downloads — overlay creation
	// and conf generation execute for real through customPipeline.
	qemuImgOrSkip(t)
	vmDir := filepath.Join(t.TempDir(), "macos-golden-sequoia")
	cacheDir := t.TempDir()
	t.Setenv("QE_BASE_CACHE", cacheDir)
	t.Setenv("QE_FETCH_SEED", t.TempDir())
	basePath := filepath.Join(cacheDir, baseImageName("macos-golden", "sequoia", "amd64"))
	if err := qemuImg("create", "-f", "qcow2", basePath, "256M"); err != nil {
		t.Fatalf("seed base: %v", err)
	}
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := qemuImg("create", "-f", "qcow2", filepath.Join(vmDir, "OpenCore.qcow2"), "4M"); err != nil {
		t.Fatalf("seed opencore: %v", err)
	}
	fwDir := t.TempDir()
	for _, n := range []string{"OVMF_CODE_4M.fd", "OVMF_VARS_4M.fd"} {
		b, err := os.ReadFile("/usr/share/OVMF/" + n)
		if err != nil {
			t.Skip("host OVMF 4M firmware not present")
		}
		if err := os.WriteFile(filepath.Join(fwDir, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("QE_FIRMWARE_DIR", fwDir)

	rc, hit := customPipeline("macos", "golden-sequoia", "", vmDir, "amd64")
	if !hit || rc != 0 {
		t.Fatalf("customPipeline(macos golden-sequoia) = rc %d hit %v", rc, hit)
	}
	conf, err := os.ReadFile(vmDir + ".conf")
	if err != nil {
		t.Fatalf("conf missing: %v", err)
	}
	text := string(conf)
	for _, want := range []string{
		`guest_os="macos"`, `macos_release="sequoia"`, `macos_cpu="Skylake-Client`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("conf missing %q\n--- conf ---\n%s", want, text)
		}
	}
}

// An unknown golden release must be rejected before any download.
func TestGetMacosGoldenUnknownRelease(t *testing.T) {
	t.Setenv("QE_BASE_CACHE", t.TempDir())
	if rc := getMacosGolden("big-sur", "", ""); rc == 0 {
		t.Fatal("unknown release should fail")
	}
}

// TestGetMacosGoldenOfflineFlow exercises the whole golden pipeline minus
// the 12 GiB blob: a pre-seeded read-only base skips the ghcr download,
// a pre-placed OpenCore.qcow2 skips the ISO+bake, and the host OVMF 4M
// pair is staged under QE_FIRMWARE_DIR. What remains — overlay creation,
// firmware drop and conf generation — is verified end to end.
func TestGetMacosGoldenOfflineFlow(t *testing.T) {
	qemuImgOrSkip(t)
	vmDir := t.TempDir()
	cacheDir := t.TempDir()
	t.Setenv("QE_BASE_CACHE", cacheDir)
	t.Setenv("QE_FETCH_SEED", t.TempDir())

	// A small but valid qcow2 stands in for the golden base — qcowMagic
	// and the overlay only need a real image, not the real 12 GiB.
	arch := ""
	baseName := baseImageName("macos-golden", "sequoia", arch)
	basePath := filepath.Join(cacheDir, baseName)
	if err := qemuImg("create", "-f", "qcow2", basePath, "256M"); err != nil {
		t.Fatalf("seed base: %v", err)
	}
	if err := os.Chmod(basePath, 0o444); err != nil {
		t.Fatal(err)
	}

	// Skip the LongQT ISO download + ESP bake by pre-placing the result.
	ocPath := filepath.Join(vmDir, "OpenCore.qcow2")
	if err := qemuImg("create", "-f", "qcow2", ocPath, "4M"); err != nil {
		t.Fatalf("seed opencore: %v", err)
	}

	// Stage the 4M OVMF pair under QE_FIRMWARE_DIR (what the devshell and
	// the host ovmf package provide); skip if the host lacks them.
	fwDir := t.TempDir()
	fwOK := true
	for _, n := range []string{"OVMF_CODE_4M.fd", "OVMF_VARS_4M.fd"} {
		b, err := os.ReadFile("/usr/share/OVMF/" + n)
		if err != nil {
			fwOK = false
			break
		}
		if err := os.WriteFile(filepath.Join(fwDir, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if !fwOK {
		t.Skip("host OVMF 4M firmware not present")
	}
	t.Setenv("QE_FIRMWARE_DIR", fwDir)

	if rc := getMacosGolden("sequoia", vmDir, arch); rc != 0 {
		t.Fatalf("getMacosGolden rc=%d", rc)
	}

	// The per-VM overlay must exist and point back at the shared base.
	disk := filepath.Join(vmDir, "disk.qcow2")
	if _, err := os.Stat(disk); err != nil {
		t.Fatalf("disk.qcow2 overlay missing: %v", err)
	}
	info, err := qemuImgJSON(disk)
	if err != nil {
		t.Fatalf("qemu-img info overlay: %v", err)
	}
	backing, _ := info["backing-filename"].(string)
	if backing != basePath {
		t.Fatalf("overlay backing %q != base %q", backing, basePath)
	}

	// Firmware lands under the launcher-expected names.
	for _, n := range []string{"OVMF_CODE.fd", "OVMF_VARS-1920x1080.fd"} {
		if _, err := os.Stat(filepath.Join(vmDir, n)); err != nil {
			t.Fatalf("firmware %s missing: %v", n, err)
		}
	}

	// The sibling conf must carry the macOS guest + golden tweaks and the
	// overlay as disk_img — no installer img=/iso= lines.
	confPath := vmDir + ".conf"
	conf, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatalf("conf missing: %v", err)
	}
	text := string(conf)
	for _, want := range []string{
		`guest_os="macos"`, `macos_release="sequoia"`,
		`macos_cpu="Skylake-Client`, `disk_img="` + vmDir + `/disk.qcow2"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("conf missing %q\n--- conf ---\n%s", want, text)
		}
	}
	// Installer-media keys must be absent — match them at line start so
	// disk_img="…" (which contains the substring img=") doesn't trip it.
	for _, line := range strings.Split(text, "\n") {
		for _, k := range []string{"iso=\"", "img=\"", "seed=\"", "fixed_iso=\""} {
			if strings.HasPrefix(line, k) {
				t.Fatalf("conf carries installer key %q: %s", k, line)
			}
		}
	}
}
