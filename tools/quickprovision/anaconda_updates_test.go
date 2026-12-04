package main

// anaconda_updates_test.go — the updates.img payload must be a
// well-formed gzipped newc cpio: anaconda's dracut hook unpacks it
// into the installer root and a malformed archive silently drops the
// dbus timeout drop-in TCG installs need.

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"runtime"
	"testing"
)

func TestAnacondaUpdatesImg(t *testing.T) {
	img, err := anacondaUpdatesImg()
	if err != nil {
		t.Fatalf("anacondaUpdatesImg: %v", err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(img))
	if err != nil {
		t.Fatalf("not gzip: %v", err)
	}
	raw, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	if !bytes.HasPrefix(raw, []byte("070701")) {
		t.Fatalf("missing newc magic")
	}
	if !bytes.Contains(raw, []byte(updatesBusConfPath)) {
		t.Fatalf("bus conf path absent")
	}
	if !bytes.Contains(raw, []byte(updatesDropinPath)) {
		t.Fatalf("drop-in path absent")
	}
	// The stock 600000 must be gone entirely — the replacement conf
	// and the drop-in both carry 3600000.
	if !bytes.Contains(raw, []byte("service_start_timeout\">3600000")) {
		t.Fatalf("raised limit absent")
	}
	if bytes.Contains(raw, []byte("service_start_timeout\">600000")) {
		t.Fatalf("stock limit leaked through")
	}
	if !bytes.Contains(raw, []byte("TRAILER!!!")) {
		t.Fatalf("missing trailer")
	}
	if len(raw)%512 != 0 {
		t.Fatalf("archive not 512-aligned: %d", len(raw))
	}
}

// TCG guests get inst.updates=; KVM guests must not (no-op guard).
func TestInstallRunsTCG(t *testing.T) {
	r := &runCtx{}
	dir := t.TempDir()
	r.confPath = dir + "/vm.conf"
	if err := os.WriteFile(r.confPath, []byte("guest_os=\"linux\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// arm64 conf on a non-arm64 host can only run under TCG.
	if err := confSet(r.confPath, map[string]string{"arch": "aarch64"}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOARCH != "arm64" && !installRunsTCG(r) {
		t.Fatalf("arm64 conf on %s host must emulate", runtime.GOARCH)
	}

	// Explicit accel override wins either way.
	if err := confSet(r.confPath, map[string]string{"qemu_accel": "tcg"}); err != nil {
		t.Fatal(err)
	}
	if !installRunsTCG(r) {
		t.Fatalf("qemu_accel=tcg must emulate")
	}
	if err := confSet(r.confPath, map[string]string{"qemu_accel": "kvm", "arch": "x86_64"}); err != nil {
		t.Fatal(err)
	}
	if fileExists("/dev/kvm") && installRunsTCG(r) {
		t.Fatalf("x86_64+kvm on a KVM host must not emulate")
	}
}
