// bench_test.go — performance baselines. Each benchmark
// builds its fixture once outside the timed loop; the numbers are the
// regression tripwire (>10% drift deserves a look, not a reflex).
package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// benchISO builds a small writeFilesISO fixture — kernel/initrd
// under /boot plus a payload dir — deterministic and tool-free.
// testing.TB so both benchmarks and race tests share it.
func benchISO(tb testing.TB, nfiles int) string {
	tb.Helper()
	dir := tb.TempDir()
	files := map[string]string{}
	put := func(name, body string) {
		src := filepath.Join(dir, "src"+name)
		os.MkdirAll(filepath.Dir(src), 0o755)
		os.WriteFile(src, []byte(body), 0o644)
		files[name] = src
	}
	put("/boot/vmlinuz", "KERNEL")
	put("/boot/initrd", "INITRD")
	for i := 0; i < nfiles; i++ {
		put(fmt.Sprintf("/sets/file%03d.tgz", i), "PAYLOAD")
	}
	iso := filepath.Join(dir, "bench.iso")
	if err := writeFilesISO(iso, "BENCH", files); err != nil {
		tb.Fatal(err)
	}
	return iso
}

func BenchmarkExtractISODirSmall(b *testing.B) {
	iso := benchISO(b, 4)
	out := b.TempDir()
	b.ResetTimer()
	for b.Loop() {
		os.RemoveAll(out)
		os.MkdirAll(out, 0o755)
		if _, err := extractISODir(iso, "sets", out); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkExtractISODirMany(b *testing.B) {
	iso := benchISO(b, 200)
	out := b.TempDir()
	b.ResetTimer()
	for b.Loop() {
		os.RemoveAll(out)
		os.MkdirAll(out, 0o755)
		if _, err := extractISODir(iso, "sets", out); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkExtractBootfiles(b *testing.B) {
	iso := benchISO(b, 4)
	out := b.TempDir()
	b.ResetTimer()
	for b.Loop() {
		os.RemoveAll(out)
		os.MkdirAll(out, 0o755)
		if _, err := extractBootfiles(iso, "boot", out,
			[]string{"vmlinuz", "initrd"}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkIsoLabel(b *testing.B) {
	iso := benchISO(b, 4)
	b.ResetTimer()
	for b.Loop() {
		if _, err := isoLabel(iso); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkIsoVolumeID(b *testing.B) {
	iso := benchISO(b, 4)
	b.ResetTimer()
	for b.Loop() {
		if _, err := isoVolumeID(iso); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkListISODir(b *testing.B) {
	iso := benchISO(b, 200)
	b.ResetTimer()
	for b.Loop() {
		if _, err := listISODir(iso, "sets"); err != nil {
			b.Fatal(err)
		}
	}
}

// benchInitrd writes a gzip initrd once; each inject iteration works
// on a fresh copy because inject rewrites the file in place.
func benchInitrd(b *testing.B) (string, []byte) {
	b.Helper()
	dir := b.TempDir()
	path := filepath.Join(dir, "initrd")
	var cpio bytes.Buffer
	writeNewcEntry(&cpio, "init", []byte("#!/bin/sh\n"), 0o755)
	writeNewcEntry(&cpio, "TRAILER!!!", nil, 0)
	padTo(&cpio, 512)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(cpio.Bytes())
	zw.Close()
	os.WriteFile(path, buf.Bytes(), 0o644)
	return path, buf.Bytes()
}

func BenchmarkInjectInitramfsFile(b *testing.B) {
	_, raw := benchInitrd(b)
	dir := b.TempDir()
	b.ResetTimer()
	for b.Loop() {
		initrd := filepath.Join(dir, "initrd")
		os.WriteFile(initrd, raw, 0o644)
		if err := injectInitramfsFile(initrd, "qp-hook.sh",
			[]byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeInitramfs(b *testing.B) {
	path, _ := benchInitrd(b)
	b.ResetTimer()
	for b.Loop() {
		if _, err := decodeInitramfs(path, codecGzip); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncodeInitramfs(b *testing.B) {
	path, _ := benchInitrd(b)
	raw, err := decodeInitramfs(path, codecGzip)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		if err := encodeInitramfs(path, codecGzip, raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWriteFilesISO(b *testing.B) {
	dir := b.TempDir()
	files := map[string]string{}
	for i := 0; i < 50; i++ {
		src := filepath.Join(dir, fmt.Sprintf("src%d", i))
		os.WriteFile(src, []byte("PAYLOAD"), 0o644)
		files[fmt.Sprintf("/sets/f%03d.tgz", i)] = src
	}
	out := filepath.Join(dir, "out.iso")
	b.ResetTimer()
	for b.Loop() {
		os.Remove(out)
		if err := writeFilesISO(out, "BENCH", files); err != nil {
			b.Fatal(err)
		}
	}
}

// benchProfile is the minimal profile the render benchmarks need —
// renderers only read fields, they don't validate.
func benchProfile() *Profile {
	var p Profile
	p.System.OS = "debian"
	p.System.Release = "bookworm"
	p.Profile.Name = "bench"
	p.Identity.Username = "quickemu"
	p.Identity.Hostname = "bench"
	p.Machine.RAM = "4G"
	p.Machine.CPUs = 2
	return &p
}

func BenchmarkRenderPreseed(b *testing.B) {
	p := benchProfile()
	b.ResetTimer()
	for b.Loop() {
		_ = renderPreseed(p, "HASH", []string{"ssh-ed25519 KEY"})
	}
}

func BenchmarkRenderAutounattend(b *testing.B) {
	p := benchProfile()
	b.ResetTimer()
	for b.Loop() {
		_ = renderAutounattend(p, "ssh-ed25519 KEY")
	}
}

func BenchmarkPickAlpineFlavor(b *testing.B) {
	names := []string{
		"vmlinuz-lts", "initramfs-lts", "vmlinuz-virt", "initramfs-virt",
		"vmlinuz", "initrd", "kernel",
	}
	b.ResetTimer()
	for b.Loop() {
		pickAlpineFlavor(names, "alpine-virt-3.22-x86_64.iso")
	}
}

func BenchmarkConfGet(b *testing.B) {
	dir := b.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	os.WriteFile(conf, []byte("iso=/x.iso\nram=4G\ncpu_cores=2\n"), 0o644)
	b.ResetTimer()
	for b.Loop() {
		_ = confGet(conf, "iso")
	}
}
