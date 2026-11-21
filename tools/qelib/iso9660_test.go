package qelib

// iso9660_test.go: characterization tests for the unified ISO9660
// writer (ISO-W-001) — the single implementation both quickget-vm and
// quickprovision delegate to.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteISO9660Basic(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(src, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "test.iso")
	files := map[string]string{"/hello.txt": src, "/sub/dir/deep.txt": src}
	if err := WriteISO9660(out, "TESTVOL", files, false); err != nil {
		t.Fatalf("WriteISO9660: %v", err)
	}
	st, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() < 1<<20 {
		t.Fatalf("iso too small: %d", st.Size())
	}
	// ISO9660 PVD at sector 16: type byte 0x01 then "CD001".
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 6)
	if _, err := f.ReadAt(buf, 16*2048); err != nil {
		t.Fatal(err)
	}
	if buf[0] != 0x01 || string(buf[1:]) != "CD001" {
		t.Fatalf("bad ISO9660 signature % x", buf)
	}
}

func TestWriteISO9660Overwrite(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.txt")
	os.WriteFile(src, []byte("x"), 0o600)
	out := filepath.Join(dir, "t.iso")
	files := map[string]string{"/a.txt": src}
	if err := WriteISO9660(out, "V", files, false); err != nil {
		t.Fatal(err)
	}
	// overwrite=false must refuse a pre-existing destination.
	if err := WriteISO9660(out, "V", files, false); err == nil {
		t.Fatal("expected error on existing file with overwrite=false")
	}
	// overwrite=true rebuilds in place.
	if err := WriteISO9660(out, "V", files, true); err != nil {
		t.Fatalf("overwrite rebuild: %v", err)
	}
}

func TestWriteISO9660BadDir(t *testing.T) {
	dir := t.TempDir()
	err := WriteISO9660(filepath.Join(dir, "no", "x.iso"), "V", nil, false)
	if err == nil {
		t.Fatal("expected create error for missing parent dir")
	}
}
