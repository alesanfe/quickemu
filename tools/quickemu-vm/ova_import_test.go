// ova_import_test.go: OVA/OVF import coverage — hostile-archive gates
// run in a helper subprocess because die() terminates via os.Exit;
// parsers (parseOVF/ovaGuessOS) and the happy path run in-process.
package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ovaMember describes one tar member for fixture archives.
type ovaMember struct {
	name     string
	body     string
	typeflag byte // 0 = regular
	mode     int64
}

// writeOvaTar builds a fixture archive at path.
func writeOvaTar(t *testing.T, path string, members []ovaMember) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	for _, m := range members {
		mode := m.mode
		if mode == 0 {
			mode = 0o644
		}
		if err := tw.WriteHeader(&tar.Header{
			Name: m.name, Mode: mode,
			Typeflag: m.typeflag, Size: int64(len(m.body)),
		}); err != nil {
			t.Fatal(err)
		}
		if m.typeflag == tar.TypeSymlink || m.typeflag == tar.TypeLink {
			continue
		}
		if _, err := tw.Write([]byte(m.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

const testOvf = `<Envelope><VirtualSystem ovf:id="ovm">
<Section><Item><rasd:ResourceType>3</rasd:ResourceType>
<rasd:VirtualQuantity>4</rasd:VirtualQuantity></Item>
<Item><rasd:ResourceType>4</rasd:ResourceType>
<rasd:AllocationUnits>byte * 2^20</rasd:AllocationUnits>
<rasd:VirtualQuantity>2048</rasd:VirtualQuantity></Item></Section>
<OperatingSystemSection ovf:id="Ubuntu_64"><Info>u</Info></OperatingSystemSection>
<References><File ovf:href="ovm-disk1.vmdk" ovf:id="file1"/></References>
<DiskSection><Disk ovf:fileRef="file1" ovf:capacity="100"/></DiskSection>
</VirtualSystem></Envelope>`

// TestOvaImportHelperProcess re-executes the test binary so opOvaImport
// (whose die() is os.Exit) can run against hostile fixtures. Env vars
// carry the parameters.
func TestOvaImportHelperProcess(t *testing.T) {
	if os.Getenv("OVA_HELPER") != "1" {
		return
	}
	os.Exit(opOvaImport(os.Getenv("OVA_OPVMDIR"), []string{
		"ova-import", "vm", os.Getenv("OVA_FILE"), os.Getenv("OVA_DEST"),
	}))
}

// runOvaImport spawns the helper; returns exit code and combined output.
func runOvaImport(t *testing.T, ova, dest, opVmdir string) (int, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestOvaImportHelperProcess")
	cmd.Env = append(os.Environ(),
		"OVA_HELPER=1", "OVA_FILE="+ova,
		"OVA_DEST="+dest, "OVA_OPVMDIR="+opVmdir)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err == nil {
		return 0, out.String()
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), out.String()
	}
	t.Fatalf("helper spawn failed: %v", err)
	return -1, ""
}

func TestOvaImportRejectsHostile(t *testing.T) {
	cases := []struct {
		name    string
		members []ovaMember
		want    string // substring on stderr
	}{
		{"first-not-ovf", []ovaMember{
			{name: "readme.txt", body: "x"},
			{name: "v.ovf", body: testOvf},
		}, "must start with the .ovf"},
		{"absolute-path", []ovaMember{
			{name: "/etc/pwned.ovf", body: testOvf},
		}, "Unsafe path"},
		{"dotdot-escape", []ovaMember{
			{name: "../evil.ovf", body: testOvf},
		}, "Unsafe path"},
		{"nested-dotdot", []ovaMember{
			{name: "a/../b.ovf", body: testOvf},
		}, "Unsafe path"},
		{"too-deep", []ovaMember{
			{name: strings.Repeat("a/", 17) + "v.ovf", body: testOvf},
		}, "Path too deep"},
		{"symlink-member", []ovaMember{
			{name: "v.ovf", body: "", typeflag: tar.TypeSymlink},
		}, "regular files only"},
		{"hardlink-member", []ovaMember{
			{name: "v.ovf", body: "", typeflag: tar.TypeLink},
		}, "regular files only"},
		{"char-device", []ovaMember{
			{name: "v.ovf", body: "", typeflag: tar.TypeChar},
		}, "regular files only"},
		{"no-ovf", []ovaMember{
			{name: "v.mf", body: "x"},
		}, "must start with the .ovf"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			ova := filepath.Join(dir, "in.ova")
			writeOvaTar(t, ova, c.members)
			code, out := runOvaImport(t, ova, dir, dir)
			if code == 0 {
				t.Fatalf("expected refusal, got success: %s", out)
			}
			if !strings.Contains(out, c.want) {
				t.Fatalf("output %q missing %q", out, c.want)
			}
		})
	}
}

func TestOvaImportManifest(t *testing.T) {
	diskBody := "fake-vmdk-content"
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(diskBody)))

	// Mismatch → BAD_MANIFEST.
	t.Run("checksum-mismatch", func(t *testing.T) {
		dir := t.TempDir()
		ova := filepath.Join(dir, "in.ova")
		writeOvaTar(t, ova, []ovaMember{
			{name: "ovm.ovf", body: testOvf},
			{name: "ovm.mf", body: "SHA256(ovm-disk1.vmdk)= " + strings.Repeat("0", 64)},
			{name: "ovm-disk1.vmdk", body: diskBody},
		})
		code, out := runOvaImport(t, ova, dir, dir)
		if code == 0 || !strings.Contains(out, "checksum mismatch") {
			t.Fatalf("code=%d out=%q", code, out)
		}
	})

	// Manifest lists a member absent from the archive → BAD_MANIFEST.
	t.Run("missing-member", func(t *testing.T) {
		dir := t.TempDir()
		ova := filepath.Join(dir, "in.ova")
		writeOvaTar(t, ova, []ovaMember{
			{name: "ovm.ovf", body: testOvf},
			{name: "ovm.mf", body: "SHA256(ghost.vmdk)= " + sum},
			{name: "ovm-disk1.vmdk", body: diskBody},
		})
		code, out := runOvaImport(t, ova, dir, dir)
		if code == 0 || !strings.Contains(out, "missing member") {
			t.Fatalf("code=%d out=%q", code, out)
		}
	})
}

func TestOvaImportDescriptorLies(t *testing.T) {
	// OVF references a fileRef whose href is not in the archive.
	ovf := strings.Replace(testOvf,
		`ovf:href="ovm-disk1.vmdk"`, `ovf:href="phantom.vmdk"`, 1)
	dir := t.TempDir()
	ova := filepath.Join(dir, "in.ova")
	writeOvaTar(t, ova, []ovaMember{
		{name: "ovm.ovf", body: ovf},
		{name: "ovm-disk1.vmdk", body: "x"},
	})
	code, out := runOvaImport(t, ova, dir, dir)
	if code == 0 || !strings.Contains(out, "not present in archive") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestOvaImportCollision(t *testing.T) {
	dir := t.TempDir()
	// Both the conf name and the ovf:id resolve to "ovm" — pre-create
	// the conf so the second collision check fires.
	os.WriteFile(filepath.Join(dir, "ovm.conf"), []byte("x"), 0o644)
	ova := filepath.Join(dir, "in.ova")
	writeOvaTar(t, ova, []ovaMember{
		{name: "ovm.ovf", body: testOvf},
		{name: "ovm-disk1.vmdk", body: "x"},
	})
	code, out := runOvaImport(t, ova, dir, dir)
	if code == 0 || !strings.Contains(out, "already exists") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

// Happy path — needs qemu-img for the convert; skipped without it.
func TestOvaImportHappyPath(t *testing.T) {
	qimg, err := exec.LookPath("qemu-img")
	if err != nil {
		t.Skip("qemu-img not on PATH")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src.vmdk")
	if out, err := exec.Command(qimg, "create", "-f", "vmdk",
		"-o", "subformat=streamOptimized", src, "8M").CombinedOutput(); err != nil {
		t.Fatalf("qemu-img create: %v\n%s", err, out)
	}
	disk, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	mf := fmt.Sprintf("SHA256(ovm-disk1.vmdk)= %x\n", sha256.Sum256(disk))
	ova := filepath.Join(dir, "in.ova")
	writeOvaTar(t, ova, []ovaMember{
		{name: "ovm.ovf", body: testOvf},
		{name: "ovm.mf", body: mf},
		{name: "ovm-disk1.vmdk", body: string(disk)},
	})
	dest := filepath.Join(dir, "dest")
	os.MkdirAll(dest, 0o755)
	code, out := runOvaImport(t, ova, dest, dir)
	if code != 0 {
		t.Fatalf("import failed: %s", out)
	}
	conf, err := os.ReadFile(filepath.Join(dest, "ovm.conf"))
	if err != nil {
		t.Fatalf("no conf written: %v\n%s", err, out)
	}
	cs := string(conf)
	for _, want := range []string{
		`disk_img="ovm/disk.qcow2"`, `cpu_cores="4"`, `ram="2048M"`,
	} {
		if !strings.Contains(cs, want) {
			t.Fatalf("conf missing %q:\n%s", want, cs)
		}
	}
	qcow := filepath.Join(dest, "ovm", "disk.qcow2")
	if out, err := exec.Command(qimg, "info", "--output=json",
		qcow).CombinedOutput(); err != nil ||
		!strings.Contains(string(out), `"format": "qcow2"`) {
		t.Fatalf("disk not converted to qcow2: %v\n%s", err, out)
	}
}
