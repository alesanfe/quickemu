package main

import (
	"archive/tar"
	"bytes"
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

func TestParseOVF(t *testing.T) {
	xml := `<Envelope><VirtualSystem ovf:id="vbvm">
<Section><Item><rasd:ResourceType>3</rasd:ResourceType>
<rasd:VirtualQuantity>4</rasd:VirtualQuantity></Item>
<Item><rasd:ResourceType>4</rasd:ResourceType>
<rasd:AllocationUnits>byte * 2^20</rasd:AllocationUnits>
<rasd:VirtualQuantity>2048</rasd:VirtualQuantity></Item></Section>
<References><File ovf:href="vbvm-disk1.vmdk" ovf:id="file1"/></References>
<DiskSection><Disk ovf:fileRef="file1" ovf:capacity="100"/></DiskSection>
<Item><rasd:Connection>Bridged</rasd:Connection></Item>
</VirtualSystem></Envelope>`
	p := parseOVF(xml)
	if p.name != "vbvm" || p.cpu != 4 || p.ramMiB != 2048 ||
		p.diskHref != "vbvm-disk1.vmdk" || !p.netBridged {
		t.Fatalf("parseOVF = %+v", p)
	}
	// href-before-id File order (VirtualBox) must resolve the same —
	// this is the bug the attr-scan fix covers.
	if p2 := parseOVF(`<File ovf:id="f" ovf:href="d.vmdk"/>` +
		`<Disk ovf:fileRef="f"/>`); p2.diskHref != "d.vmdk" {
		t.Fatalf("fileRef resolution broke: %+v", p2)
	}
}

func TestOvaScanMembers(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range []string{"v.ovf", "v.mf", "v-disk1.vmdk"} {
		body := "x"
		tw.WriteHeader(&tar.Header{Name: m, Mode: 0o644, Size: int64(len(body))})
		tw.Write([]byte(body))
	}
	tw.Close()
	ovf, mf, members, ovfXML := ovaScan(tar.NewReader(&buf))
	if ovf != "v.ovf" || mf != "v.mf" || len(members) != 3 {
		t.Fatalf("ovaScan = %q %q %v", ovf, mf, members)
	}
	if string(ovfXML) != "x" {
		t.Fatalf("ovaScan captured ovf = %q", ovfXML)
	}
}

// ovaRamMiB must fall back to the 2048 default on overflow instead
// of returning a wrapped (negative) MiB count.
func TestOvaRamMiBOverflow(t *testing.T) {
	for _, in := range []string{
		"9007199254740993G",    // n*1024 wraps negative
		"4611686018427387904G", // 2^62 GiB
	} {
		if got := ovaRamMiB(in); got != 2048 {
			t.Fatalf("ovaRamMiB(%q) = %d, want 2048", in, got)
		}
	}
}
