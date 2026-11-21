// seed_helpers_test.go — seedCopy, verifyRawImgSeed and
// payloadSeedDir: the QE_FETCH_SEED staging helpers used by the
// macOS payload path.
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib/qetest"
)

func TestSeedCopy(t *testing.T) {
	d := t.TempDir()
	src := filepath.Join(d, "seed.img")
	body := strings.Repeat("seed-", 100)
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(d, "copy.img")
	if !seedCopy(src, dst) {
		t.Fatal("seedCopy failed")
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != body {
		t.Fatalf("copy content %q err=%v", b, err)
	}
	// Missing source → false.
	if seedCopy(filepath.Join(d, "missing"), filepath.Join(d, "x")) {
		t.Fatal("missing src copied")
	}
	// Existing dst → false (O_EXCL, no clobber).
	if seedCopy(src, dst) {
		t.Fatal("existing dst overwritten")
	}
	// dst is a directory → false.
	if seedCopy(src, d) {
		t.Fatal("dir dst accepted")
	}
}

// rawImgFixture builds a sparse ≥16 MiB image: signature bytes at the
// MBR offsets plus non-zero data at every verifyRawImgContent sample
// point (64 × 4 KiB windows evenly spaced).
func rawImgFixture(t *testing.T, sig bool, fill bool) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "disk.img")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size = 17 << 20 // > 16<<20 minimum
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if fill {
		chunk := make([]byte, 4096)
		for i := range chunk {
			chunk[i] = 'x'
		}
		for i := 0; i < 64; i++ {
			off := size * int64(i) / 64
			if _, err := f.WriteAt(chunk, off); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Signature last — the fill chunk at offset 0 covers bytes
	// 510-511 and would clobber it.
	if sig {
		if _, err := f.WriteAt([]byte{0x55, 0xAA}, 510); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func TestVerifyRawImgSeed(t *testing.T) {
	// Missing / non-regular / too-small inputs decline.
	if verifyRawImgSeed(filepath.Join(t.TempDir(), "missing")) {
		t.Fatal("missing file accepted")
	}
	if verifyRawImgSeed(t.TempDir()) {
		t.Fatal("directory accepted")
	}
	small := filepath.Join(t.TempDir(), "small.img")
	os.WriteFile(small, make([]byte, 1<<20), 0o644)
	if verifyRawImgSeed(small) {
		t.Fatal("sub-16MiB file accepted")
	}
	// Right size + 55AA signature + sampled data → accept.
	if !verifyRawImgSeed(rawImgFixture(t, true, true)) {
		t.Fatal("valid MBR image rejected")
	}
	// 'PM' Apple Partition Map signature at 512 also accepts.
	pm := filepath.Join(t.TempDir(), "pm.img")
	f, _ := os.Create(pm)
	f.Truncate(17 << 20)
	chunk := make([]byte, 4096)
	for i := range chunk {
		chunk[i] = 'y'
	}
	for i := 0; i < 64; i++ {
		f.WriteAt(chunk, (17<<20)*int64(i)/64)
	}
	f.WriteAt([]byte{'P', 'M'}, 512) // after fill — chunk 0 covers it
	f.Close()
	if !verifyRawImgSeed(pm) {
		t.Fatal("valid PM image rejected")
	}
	// No signature → reject even with data.
	if verifyRawImgSeed(rawImgFixture(t, false, true)) {
		t.Fatal("unsigned image accepted")
	}
	// Signature but hollow content → reject (the high-sierra bug
	// verifyRawImgContent exists to catch).
	if verifyRawImgSeed(rawImgFixture(t, true, false)) {
		t.Fatal("hollow image accepted")
	}
}

func TestPayloadSeedDir(t *testing.T) {
	t.Setenv("QE_FETCH_SEED", "")
	if got := payloadSeedDir("sequoia"); got != "" {
		t.Fatalf("unset env → %q", got)
	}
	t.Setenv("QE_FETCH_SEED", "/tmp/seeds")
	want := filepath.Join("/tmp/seeds", "macos-payload-sequoia")
	if got := payloadSeedDir("sequoia"); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestPayloadSeedStage(t *testing.T) {
	d := t.TempDir()
	if payloadSeedStage("", "x", filepath.Join(d, "y")) {
		t.Fatal("empty seedDir staged")
	}
	seed := filepath.Join(d, "seed")
	os.Mkdir(seed, 0o755)
	// Missing piece → false.
	if payloadSeedStage(seed, "absent", filepath.Join(d, "y")) {
		t.Fatal("missing piece staged")
	}
	// Present piece → hardlinked (same inode on same fs).
	src := filepath.Join(seed, "chunk")
	os.WriteFile(src, []byte("data"), 0o644)
	dst := filepath.Join(d, "dst")
	if !payloadSeedStage(seed, "chunk", dst) {
		t.Fatal("stage failed")
	}
	if b, _ := os.ReadFile(dst); string(b) != "data" {
		t.Fatalf("content %q", b)
	}
}

func TestPrintSupportTable(t *testing.T) {
	rows := []SupportRow{
		{Provider: "macos-recovery", Release: "sequoia",
			SupportLevel: SupportVerified,
			Capabilities: ProviderCapabilities{ReasonCode: ReasonNone}},
		{Provider: "macos-golden", Release: "tahoe",
			SupportLevel: SupportAvailableUnverified,
			Capabilities: ProviderCapabilities{ReasonCode: ReasonUnverifiedCombination}},
	}
	out := qetest.CaptureStdout(t, func() { printSupportTable(rows) })
	for _, want := range []string{
		"RELEASE", "PROVIDER", "SUPPORT", "REASON",
		"sequoia", "macos-recovery", "verified", "-",
		"tahoe", "macos-golden", "available-unverified",
		"UNVERIFIED_COMBINATION",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("table missing %q:\n%s", want, out)
		}
	}
}
