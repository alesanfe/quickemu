package main

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// STO-12: OVA export — an OVA is an *uncompressed* tar whose first
// member must be the .ovf descriptor (streaming parsers read it
// first), followed by the .mf manifest and the disk files. VirtualBox,
// VMware and GNOME Boxes all import this layout.

// ovaRamMiB parses conf ram= ("4G", "512M", "2048") into MiB.
func ovaRamMiB(v string) int {
	v = strings.ToUpper(strings.TrimSpace(v))
	if v == "" {
		return 2048
	}
	mult := 1
	switch {
	case strings.HasSuffix(v, "G"):
		mult, v = 1024, strings.TrimSuffix(v, "G")
	case strings.HasSuffix(v, "M"):
		v = strings.TrimSuffix(v, "M")
	case strings.HasSuffix(v, "K"):
		v = strings.TrimSuffix(v, "K")
		mult = 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 2048
	}
	if mult == 0 {
		n /= 1024
		if n == 0 {
			n = 1
		}
		return n
	}
	if n > math.MaxInt/mult {
		return 2048
	}
	return n * mult
}

// ovaCPU reads cpu_cores= (default 2).
func ovaCPU(dir string) int {
	n, err := strconv.Atoi(strings.TrimSpace(confGet(dir, "cpu_cores")))
	if err != nil || n <= 0 {
		return 2
	}
	return n
}

// ovaOsType maps guest_os to the OVF os identifier; the numeric id is
// CIM 101 ("Other 64-bit") whenever we lack a precise mapping — the
// Description string carries the real value either way.
func ovaOsType(guestOS string) (id int, desc string) {
	switch strings.ToLower(guestOS) {
	case "windows":
		return 112, "Windows 10 (64-bit)" // CIM: Other Windows? keep generic
	case "macos":
		return 101, "macOS"
	case "linux":
		return 101, "Other Linux (64-bit)"
	case "freebsd", "openbsd", "netbsd":
		return 101, "Other BSD (64-bit)"
	default:
		return 101, "Other (64-bit)"
	}
}

// ovfXML renders a minimal OVF 1.0 descriptor VirtualBox/VMware/Boxes
// accept: cpu + memory items, one SATA controller + disk, one NAT
// adapter. Capacity is the disk's virtual size in bytes.
func ovfXML(name string, cpus, memMiB int, osID int, osDesc, diskFile string, diskBytes int64) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<Envelope xmlns="http://schemas.dmtf.org/ovf/envelope/1"
  xmlns:ovf="http://schemas.dmtf.org/ovf/envelope/1"
  xmlns:rasd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_ResourceAllocationSettingData"
  xmlns:vssd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_VirtualSystemSettingData">
  <References>
    <File ovf:href="%s" ovf:id="file1" ovf:size="%d"/>
  </References>
  <DiskSection>
    <Info>Virtual disk information</Info>
    <Disk ovf:capacity="%d" ovf:diskId="vmdisk1" ovf:fileRef="file1"
      ovf:format="http://www.vmware.com/interfaces/specifications/vmdk.html#streamOptimized"/>
  </DiskSection>
  <NetworkSection>
    <Info>Logical networks</Info>
    <Network ovf:name="nat"><Description>NAT network</Description></Network>
  </NetworkSection>
  <VirtualSystem ovf:id="%s">
    <Info>A virtual machine</Info>
    <Name>%s</Name>
    <OperatingSystemSection ovf:id="%d">
      <Info>Guest operating system</Info>
      <Description>%s</Description>
    </OperatingSystemSection>
    <VirtualHardwareSection>
      <Info>Virtual hardware</Info>
      <Item>
        <rasd:Caption>%d virtual cpu</rasd:Caption>
        <rasd:ElementName>%d virtual cpu</rasd:ElementName>
        <rasd:InstanceID>1</rasd:InstanceID>
        <rasd:ResourceType>3</rasd:ResourceType>
        <rasd:VirtualQuantity>%d</rasd:VirtualQuantity>
      </Item>
      <Item>
        <rasd:AllocationUnits>MegaBytes</rasd:AllocationUnits>
        <rasd:Caption>%d MB of memory</rasd:Caption>
        <rasd:ElementName>%d MB of memory</rasd:ElementName>
        <rasd:InstanceID>2</rasd:InstanceID>
        <rasd:ResourceType>4</rasd:ResourceType>
        <rasd:VirtualQuantity>%d</rasd:VirtualQuantity>
      </Item>
      <Item>
        <rasd:Caption>sataController0</rasd:Caption>
        <rasd:ElementName>SATA Controller</rasd:ElementName>
        <rasd:InstanceID>3</rasd:InstanceID>
        <rasd:ResourceSubType>AHCI</rasd:ResourceSubType>
        <rasd:ResourceType>20</rasd:ResourceType>
      </Item>
      <Item>
        <rasd:Caption>disk1</rasd:Caption>
        <rasd:ElementName>Disk Image</rasd:ElementName>
        <rasd:HostResource>/disk/vmdisk1</rasd:HostResource>
        <rasd:InstanceID>4</rasd:InstanceID>
        <rasd:Parent>3</rasd:Parent>
        <rasd:ResourceType>17</rasd:ResourceType>
      </Item>
      <Item>
        <rasd:AutomaticAllocation>true</rasd:AutomaticAllocation>
        <rasd:Caption>Ethernet adapter on 'nat'</rasd:Caption>
        <rasd:Connection>nat</rasd:Connection>
        <rasd:ElementName>Ethernet adapter</rasd:ElementName>
        <rasd:InstanceID>5</rasd:InstanceID>
        <rasd:ResourceType>10</rasd:ResourceType>
      </Item>
    </VirtualHardwareSection>
  </VirtualSystem>
</Envelope>
`, diskFile, diskBytes, diskBytes, xmlEsc(name), xmlEsc(name), osID, xmlEsc(osDesc),
		cpus, cpus, cpus, memMiB, memMiB, memMiB)
}

func xmlEsc(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

// opOvaExport builds <name>.ova: converts the system disk to
// streamOptimized VMDK (the only subformat OVA consumers accept),
// emits the descriptor and the SHA256 manifest, then tars them in
// spec order (ovf first — it is what import tools stream-read first).
func opOvaExport(dir string, args []string) int {
	name, parent := resolveExportConf(dir)
	out := name + ".ova"
	if len(args) > 2 && args[2] != "" {
		out = args[2]
	}
	if dryRun {
		return ovaExportDry(dir, name, parent, out)
	}
	opID := opNew(dir, "export", name)
	armOpCancel(dir, opID)
	opSet(dir, opID, "running", 10)
	vmStoppedOrDie(dir, "exporting")

	src := confDisk(dir)
	if src == "" {
		die("NO_DISK", name+": no disk_img in conf")
	}
	if !filepath.IsAbs(src) {
		src = filepath.Join(parent, src)
	}
	st, err := os.Stat(src)
	if err != nil {
		die("NO_DISK", src+": "+err.Error())
	}
	// LUKS ciphertext cannot ride an OVA: the format has no key
	// metadata, and convert would produce an unreadable blob.
	if _, err := os.Stat(src + ".key"); err == nil {
		die("UNSUPPORTED", name+": LUKS-encrypted disks cannot be exported as OVA — export a .quickvm.tar.gz instead")
	}

	tmp, err := os.MkdirTemp("", "quickemu-ova.")
	if err != nil {
		die("EXPORT_FAILED", err.Error())
	}
	defer os.RemoveAll(tmp)
	// os.Exit skips the defer — cancellation removes the staging dir
	// and any partial output explicitly through the registered cleanup.
	opCancelCleanup(tmp, out)
	opSet(dir, opID, "running", 25)

	diskFile := name + "-disk1.vmdk"
	vmdk := filepath.Join(tmp, diskFile)
	conv := opCommand("qemu-img", "convert", "-O", "vmdk",
		"-o", "subformat=streamOptimized", src, vmdk)
	conv.Stdout, conv.Stderr = os.Stdout, os.Stderr
	if err := conv.Run(); err != nil {
		opCheckCancel()
		die("EXPORT_FAILED", "qemu-img convert: "+err.Error())
	}
	opSet(dir, opID, "running", 70)

	if _, err := os.Stat(vmdk); err != nil {
		die("EXPORT_FAILED", err.Error())
	}
	// OVF capacity is the *virtual* size, not the allocated bytes —
	// ask qemu-img (a sparse qcow2 reports far less than its capacity).
	capacity := st.Size()
	if info, err := exec.Command("qemu-img", "info",
		"--output=json", src).Output(); err == nil {
		var meta struct {
			VirtualSize int64 `json:"virtual-size"`
		}
		if json.Unmarshal(info, &meta) == nil && meta.VirtualSize > 0 {
			capacity = meta.VirtualSize
		}
	}
	osID, osDesc := ovaOsType(confGet(dir, "guest_os"))
	ovf := ovfXML(name, ovaCPU(dir), ovaRamMiB(confGet(dir, "ram")),
		osID, osDesc, diskFile, capacity)
	ovfPath := filepath.Join(tmp, name+".ovf")
	if err := os.WriteFile(ovfPath, []byte(ovf), 0o644); err != nil {
		die("EXPORT_FAILED", err.Error())
	}

	// Manifest: SHA256 of each packaged file (VirtualBox verifies it).
	sum := func(p string) string {
		f, err := os.Open(p)
		if err != nil {
			die("EXPORT_FAILED", err.Error())
		}
		defer f.Close()
		h := sha256.New()
		io.Copy(h, cancelReader{f})
		opCheckCancel()
		return fmt.Sprintf("%x", h.Sum(nil))
	}
	mf := fmt.Sprintf("SHA256(%s)= %s\nSHA256(%s)= %s\n",
		name+".ovf", sum(ovfPath), diskFile, sum(vmdk))
	mfPath := filepath.Join(tmp, name+".mf")
	if err := os.WriteFile(mfPath, []byte(mf), 0o644); err != nil {
		die("EXPORT_FAILED", err.Error())
	}
	opSet(dir, opID, "running", 85)

	if err := writeOva(out, tmp, []string{name + ".ovf", name + ".mf", diskFile}); err != nil {
		opCheckCancel()
		die("EXPORT_FAILED", err.Error())
	}
	opDone(dir, opID)
	infof(" - Exported %s to %s (operation %s)\n", name, out, opTag(opID))
	okMap(map[string]any{"export": out})
	return 0
}

// ovaExportDry validates the same preconditions as opOvaExport —
// VM stopped, disk present, no LUKS sidecar, qemu-img available —
// and reports the conversion and packaging plan without creating the
// op journal, the staging dir or the output archive. The capacity
// probe is the same read-only qemu-img info call the real export
// makes after converting.
func ovaExportDry(dir, name, parent, out string) int {
	vmStoppedOrDie(dir, "exporting")
	src := confDisk(dir)
	if src == "" {
		die("NO_DISK", name+": no disk_img in conf")
	}
	if !filepath.IsAbs(src) {
		src = filepath.Join(parent, src)
	}
	st, err := os.Stat(src)
	if err != nil {
		die("NO_DISK", src+": "+err.Error())
	}
	if _, err := os.Stat(src + ".key"); err == nil {
		die("UNSUPPORTED", name+": LUKS-encrypted disks cannot be exported as OVA — export a .quickvm.tar.gz instead")
	}
	if _, err := exec.LookPath("qemu-img"); err != nil {
		die("NO_QEMU_IMG", "qemu-img not found on PATH")
	}
	if dirPart := filepath.Dir(out); dirPart != "." {
		if st, err := os.Stat(dirPart); err != nil || !st.IsDir() {
			die("EXPORT_FAILED", "export destination directory "+dirPart+" does not exist")
		}
	}
	if st, err := os.Stat(out); err == nil && st.IsDir() {
		die("EXPORT_FAILED", "export destination "+out+" is a directory")
	}
	capacity := st.Size()
	if info, err := exec.Command("qemu-img", "info",
		"--output=json", src).Output(); err == nil {
		var meta struct {
			VirtualSize int64 `json:"virtual-size"`
		}
		if json.Unmarshal(info, &meta) == nil && meta.VirtualSize > 0 {
			capacity = meta.VirtualSize
		}
	}
	diskFile := name + "-disk1.vmdk"
	data := map[string]any{
		"vm":         name,
		"export":     out,
		"sourceDisk": src,
		"diskFile":   diskFile,
		"capacity":   capacity,
		"overwrite":  fileExists(out),
		"members":    []string{name + ".ovf", name + ".mf", diskFile},
	}
	lines := []string{
		" - Would export " + name + " to " + out,
		" - would convert " + src + " to streamOptimized VMDK and package it with the .ovf descriptor and SHA256 manifest",
		" - no archive was written",
	}
	return dryOK(data, lines...)
}

// writeOva streams members into an uncompressed tar — OVA spec.
func writeOva(out, tmp string, members []string) error {
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	tw := tar.NewWriter(cancelWriter{f})
	for _, m := range members {
		fp := filepath.Join(tmp, m)
		st, err := os.Stat(fp)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{
			Name: m, Mode: 0o644, Size: st.Size(), ModTime: st.ModTime(),
		}); err != nil {
			return err
		}
		in, err := os.Open(fp)
		if err != nil {
			return err
		}
		if _, err := io.Copy(tw, in); err != nil {
			in.Close()
			return err
		}
		in.Close()
	}
	return tw.Close()
}
