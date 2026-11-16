// macos_golden_test.go — coverage for the cocoon-macos golden-image
// pipeline: the release→image table, digest verification, the ghcr
// Range-resume fetcher and customPipeline routing. The multi-GB blob
// itself is exercised by the live e2e, not unit tests.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

// customPipeline must claim macos-golden before catalog resolution.
// An unknown release proves the route without touching the network —
// getMacosGolden rejects it before any download, and customPipeline
// still reports hit=true.
func TestCustomPipelineMacosGoldenHit(t *testing.T) {
	t.Setenv("QE_BASE_CACHE", t.TempDir())
	t.Setenv("QE_FETCH_SEED", t.TempDir())
	rc, hit := customPipeline("macos-golden", "big-sur", "", "", "")
	if !hit {
		t.Fatal("customPipeline did not claim macos-golden")
	}
	if rc == 0 {
		t.Fatal("unknown golden release should fail")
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
