package main

// image_extract_test.go — regression coverage for the pure-Go
// decompressors. decompressGZ specifically guards the OpenWrt
// trailing-garbage case: distro .img.gz artifacts can carry a few
// padding bytes after the gzip member, and a multistream reader
// mis-parses them as a second header and fails the whole decompress.

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gzWithTail writes payload gzipped, then appends `tail` raw bytes —
// reproducing the OpenWrt "gzip stream + padding" artifact shape.
func gzWithTail(t *testing.T, payload []byte, tail []byte) string {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	buf.Write(tail)
	p := filepath.Join(t.TempDir(), "disk.img.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDecompressGZClean(t *testing.T) {
	p := gzWithTail(t, []byte("disk-image-bytes"), nil)
	if !decompressGZ(p) {
		t.Fatal("clean gzip rejected")
	}
	got, err := os.ReadFile(strings.TrimSuffix(p, ".gz"))
	if err != nil || string(got) != "disk-image-bytes" {
		t.Fatalf("payload mismatch: %q err=%v", got, err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("source .gz not removed after success")
	}
}

func TestDecompressGZTrailingGarbage(t *testing.T) {
	// 34 bytes of non-gzip padding after the member — exactly what
	// older OpenWrt combined-efi images ship. Must still succeed.
	p := gzWithTail(t, []byte("openwrt-disk"), bytes.Repeat([]byte{0xAB}, 34))
	if !decompressGZ(p) {
		t.Fatal("trailing-garbage gzip rejected — OpenWrt images won't normalize")
	}
	got, err := os.ReadFile(strings.TrimSuffix(p, ".gz"))
	if err != nil || string(got) != "openwrt-disk" {
		t.Fatalf("payload mismatch: %q err=%v", got, err)
	}
}
