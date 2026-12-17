package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// kiwiGPTFixture writes a minimal GPT disk image: protective MBR, EFI
// PART header at LBA1, entry array at LBA2 with the given partitions.
// Layout mirrors the KIWI appliance: 2MiB BIOS-boot, 20MiB ESP, then
// a large root volume.
func kiwiGPTFixture(t *testing.T, parts []gptPartFixture) string {
	t.Helper()
	const sector = 512
	img := make([]byte, 4<<20) // 4MiB — covers header + entries + slack
	copy(img[510:512], []byte{0x55, 0xaa})
	// GPT header at LBA1
	hdr := img[sector : 2*sector]
	copy(hdr[0:8], "EFI PART")
	binary.LittleEndian.PutUint64(hdr[72:80], 2) // entries LBA
	binary.LittleEndian.PutUint32(hdr[80:84], uint32(len(parts)))
	binary.LittleEndian.PutUint32(hdr[84:88], 128) // entry size
	// Entry array at LBA2
	for i, p := range parts {
		e := img[2*sector+i*128:]
		copy(e[0:16], p.typ[:])
		binary.LittleEndian.PutUint64(e[32:40], uint64(p.first))
		binary.LittleEndian.PutUint64(e[40:48], uint64(p.last))
	}
	path := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(path, img, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

type gptPartFixture struct {
	typ   [16]byte
	first int64
	last  int64
}

func espGUID() (g [16]byte) {
	copy(g[:], espTypeGUID)
	return
}

func TestGPTFindESP(t *testing.T) {
	path := kiwiGPTFixture(t, []gptPartFixture{
		{typ: espGUID(), first: 6144, last: 47103},
		{first: 47104, last: 8000000},
	})
	start, sectors, err := gptFindESP(path)
	if err != nil {
		t.Fatal(err)
	}
	if start != 6144 || sectors != 47103-6144+1 {
		t.Fatalf("ESP %d/%d, want 6144/40960", start, sectors)
	}
}

func TestGPTFindESPAbsent(t *testing.T) {
	path := kiwiGPTFixture(t, []gptPartFixture{
		{first: 2048, last: 6143},
		{first: 6144, last: 47103}, // FAT but not ESP type-guid
	})
	if _, _, err := gptFindESP(path); err == nil {
		t.Fatal("expected error when no ESP-type partition exists")
	}
}

func TestGPTNotGPT(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mbr.raw")
	if err := os.WriteFile(path, make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gptFindESP(path); err == nil {
		t.Fatal("expected error on non-GPT image")
	}
}

func TestKiwiFSUUID(t *testing.T) {
	stub := "search --no-floppy --fs-uuid --set=root 4d050468-9da2-4943-95a0-ffe7824c677f\n" +
		"set prefix=(${root})/boot/grub2\n"
	if got := kiwiFSUUID(stub); got != "4d050468-9da2-4943-95a0-ffe7824c677f" {
		t.Fatalf("uuid %q", got)
	}
	// Uppercase normalises to lower.
	up := "search --fs-uuid --set=root 4D050468-9DA2-4943-95A0-FFE7824C677F extra\n"
	if got := kiwiFSUUID(up); got != "4d050468-9da2-4943-95a0-ffe7824c677f" {
		t.Fatalf("uuid upper %q", got)
	}
	if got := kiwiFSUUID("no uuid here\n"); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
}

func TestRenderKiwiGrubCfg(t *testing.T) {
	cfg := renderKiwiGrubCfg("4d050468-9da2-4943-95a0-ffe7824c677f")
	for _, want := range []string{
		"fs-uuid --set=root 4d050468-9da2-4943-95a0-ffe7824c677f",
		"root=UUID=4d050468-9da2-4943-95a0-ffe7824c677f",
		"console=ttyS0,115200",
		"/boot/vmlinuz",
		"/boot/initrd",
		"set timeout=",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("renderKiwiGrubCfg missing %q:\n%s", want, cfg)
		}
	}
}

func TestVerifyKiwiRawSum(t *testing.T) {
	work := t.TempDir()
	raw := filepath.Join(work, "disk.raw")
	payload := []byte("fake raw disk image bytes")
	if err := os.WriteFile(raw, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	good := filepath.Join(work, "disk.sha256")
	if err := os.WriteFile(good,
		[]byte(hex.EncodeToString(sum[:])+" 12345 6789\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyKiwiRawSum(raw, good); err != nil {
		t.Fatalf("good sum rejected: %v", err)
	}
	bad := filepath.Join(work, "bad.sha256")
	if err := os.WriteFile(bad, []byte(strings.Repeat("0", 64)+" x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyKiwiRawSum(raw, bad); err == nil {
		t.Fatal("corrupt sum accepted")
	}
	// KIWI ships <name>.sha256 with hash first — whitespace fields ok.
}

func TestKiwiRawProviderShape(t *testing.T) {
	p := &kiwiRaw{}
	if p.id() != "kiwi-raw" {
		t.Fatalf("id %q", p.id())
	}
	if p.needsSecondBoot() {
		t.Fatal("kiwi-raw must not need a second boot — the raw image is pre-installed")
	}
	if p.interactive() || p.selfCompletes() {
		t.Fatal("kiwi-raw is fully unattended")
	}
	if p.sshUser(&Profile{}) != "root" {
		t.Fatal("kiwi-raw sshUser must be root — appliance ships no user accounts")
	}
	// sshBootstrapper is the credential bridge — runner gates on it.
	if _, ok := any(p).(sshBootstrapper); !ok {
		t.Fatal("kiwiRaw must implement sshBootstrapper")
	}
	// Registered in the ctor map.
	if ctor, ok := providerCtors["kiwi-raw"]; !ok || ctor() == nil {
		t.Fatal("kiwi-raw missing from providerCtors")
	}
}

func TestKiwiRawInfer(t *testing.T) {
	p := &Profile{}
	p.System.OS = "grommunio"
	if got := inferProvider(p); got != "kiwi-raw" {
		t.Fatalf("inferProvider(grommunio) = %q, want kiwi-raw", got)
	}
}
