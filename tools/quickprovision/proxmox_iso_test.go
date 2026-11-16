package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"testing"
)

// makeTestDebb packs a minimal .deb: ar archive whose data.tar.gz
// holds usr/bin/proxmox-auto-install-assistant with the given bytes.
func makeTestDebb(t *testing.T, payload []byte) []byte {
	t.Helper()
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	if err := tw.WriteHeader(&tar.Header{
		Name: "./usr/bin/proxmox-auto-install-assistant",
		Mode: 0o755, Size: int64(len(payload)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	if _, err := zw.Write(tarBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	dataTar := gzBuf.Bytes()

	var deb bytes.Buffer
	deb.WriteString("!<arch>\n")
	writeArMember(&deb, "debian-binary", []byte("2.0\n"))
	writeArMember(&deb, "control.tar.gz", []byte("fake"))
	writeArMember(&deb, "data.tar.gz", dataTar)
	return deb.Bytes()
}

func writeArMember(b *bytes.Buffer, name string, body []byte) {
	fmt.Fprintf(b, "%-16s%-12d%-6d%-6d%-8o%-10d`\n",
		name, 0, 0, 0, 0o644, len(body))
	b.Write(body)
	if len(body)%2 == 1 {
		b.WriteByte('\n')
	}
}

func TestExtractProxmoxAIBin(t *testing.T) {
	payload := []byte("#!/bin/sh\necho fake-assistant\n")
	deb := makeTestDebb(t, payload)
	got, err := extractProxmoxAIBin(deb)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: %q", got)
	}
}

func TestExtractProxmoxAIBinMissing(t *testing.T) {
	var deb bytes.Buffer
	deb.WriteString("!<arch>\n")
	writeArMember(&deb, "debian-binary", []byte("2.0\n"))
	if _, err := extractProxmoxAIBin(deb.Bytes()); err == nil {
		t.Fatal("deb without data.tar must fail")
	}
}
