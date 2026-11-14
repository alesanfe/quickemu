package main

import (
	"archive/tar"
	"os"
	"path/filepath"

	"strings"
	"testing"
)

func TestOvaRamMiB(t *testing.T) {
	for in, want := range map[string]int{
		"4G": 4096, "512M": 512, "2G": 2048, "": 2048,
		"2048": 2048, "1048576K": 1024, "0": 2048, "abc": 2048,
	} {
		if got := ovaRamMiB(in); got != want {
			t.Fatalf("ovaRamMiB(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestOvaCPU(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "v.conf")
	os.WriteFile(conf, []byte("cpu_cores=\"6\"\n"), 0o644)
	t.Setenv("QE_VMCONF", conf)
	if got := ovaCPU(filepath.Join(dir, "v")); got != 6 {
		t.Fatalf("ovaCPU = %d, want 6", got)
	}
	os.WriteFile(conf, []byte("cpu_cores=\"nope\"\n"), 0o644)
	if got := ovaCPU(filepath.Join(dir, "v")); got != 2 {
		t.Fatalf("ovaCPU(fallback) = %d, want 2", got)
	}
}

func TestOvfXML(t *testing.T) {
	xml := ovfXML("my vm", 4, 4096, 101, "Other Linux (64-bit)",
		"my vm-disk1.vmdk", 67108864)
	for _, want := range []string{
		`ovf:id="my vm"`, `ovf:capacity="67108864"`,
		`<rasd:VirtualQuantity>4</rasd:VirtualQuantity>`,
		`<rasd:VirtualQuantity>4096</rasd:VirtualQuantity>`,
		`streamOptimized`, `ovf:id="101"`,
	} {
		if !strings.Contains(xml, want) {
			t.Fatalf("ovf missing %q:\n%s", want, xml)
		}
	}
}

func TestWriteOvaOrder(t *testing.T) {
	tmp := t.TempDir()
	os.WriteFile(filepath.Join(tmp, "a.ovf"), []byte("ovf"), 0o644)
	os.WriteFile(filepath.Join(tmp, "a.mf"), []byte("mf"), 0o644)
	os.WriteFile(filepath.Join(tmp, "a-disk1.vmdk"), []byte("vmdk"), 0o644)
	out := filepath.Join(tmp, "a.ova")
	if err := writeOva(out, tmp, []string{"a.ovf", "a.mf", "a-disk1.vmdk"}); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(out)
	defer f.Close()
	tr := tar.NewReader(f)
	var names []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	want := []string{"a.ovf", "a.mf", "a-disk1.vmdk"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("member order %v, want %v — the .ovf must stream first", names, want)
	}
}

// NOTE: opOvaExport's LUKS rejection and running-VM rejection die()
// through os.Exit — verified against the built binary, not in-process.
