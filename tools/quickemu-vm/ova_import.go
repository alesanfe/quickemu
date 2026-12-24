// tools/quickemu-vm/ova_import.go: OVA/OVF import — extract the tar,
// verify the manifest, parse the descriptor, convert the disk.
package main

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// ovfParsed: the OVF fields quickemu honours — mirrors the Dart
// OvfDescriptor domain model so backend and preview agree on what
// translates and what gets reported as unsupported.
type ovfParsed struct {
	name        string
	cpu         int
	ramMiB      int
	diskHref    string // first Disk ovf:fileRef resolved through File href
	netBridged  bool
	unsupported []string
}

var (
	reOvItem  = regexp.MustCompile(`(?s)<Item>(.*?)</Item>`)
	reOvQuant = regexp.MustCompile(`<rasd:(?:Virtual)?Quantity>(\d+)</rasd:(?:Virtual)?Quantity>`)
	reOvUnits = regexp.MustCompile(`<rasd:AllocationUnits>([^<]+)</rasd:AllocationUnits>`)
	reOvFile  = regexp.MustCompile(`<(?:ovf:)?File\b[^>]*>`)
	reOvAttr  = regexp.MustCompile(`ovf:(id|href)="([^"]+)"`)
	reOvDisk  = regexp.MustCompile(`<(?:ovf:)?Disk[^>]*ovf:fileRef="([^"]+)"`)
	reOvName  = regexp.MustCompile(`<VirtualSystem[^>]*ovf:id="([^"]+)"`)
	reOvConn  = regexp.MustCompile(`<(?:rasd:)?Connection[^>]*>([^<]+)</`)
)

// parseOVF: minimal RASD scan — same regex strategy as the Dart
// parser (vendor OVF is well-formed; hostile XML yields empties).
func parseOVF(xml string) ovfParsed {
	var p ovfParsed
	if m := reOvName.FindStringSubmatch(xml); m != nil {
		p.name = m[1]
	}
	// ResourceType 3 = CPU, 4 = RAM — same per-Item scan as Dart.
	for _, m := range reOvItem.FindAllStringSubmatch(xml, -1) {
		item := m[1]
		q := reOvQuant.FindStringSubmatch(item)
		if q == nil {
			continue
		}
		n, _ := strconv.Atoi(q[1])
		switch {
		case strings.Contains(item, "<rasd:ResourceType>3<"):
			p.cpu = n
		case strings.Contains(item, "<rasd:ResourceType>4<"):
			p.ramMiB = n
			// "byte * 2^10" = KiB units → MiB; absent units ≈ MiB.
			if u := reOvUnits.FindStringSubmatch(item); u != nil &&
				strings.Contains(u[1], "byte * 2^10") {
				p.ramMiB = n / 1024
			}
		}
	}
	fileByID := map[string]string{}
	for _, m := range reOvFile.FindAllString(xml, -1) {
		var id, href string
		for _, a := range reOvAttr.FindAllStringSubmatch(m, -1) {
			if a[1] == "id" {
				id = a[2]
			} else {
				href = a[2]
			}
		}
		if id != "" && href != "" {
			fileByID[id] = href
		}
	}
	if m := reOvDisk.FindStringSubmatch(xml); m != nil {
		if h, ok := fileByID[m[1]]; ok {
			p.diskHref = h
		} else {
			p.diskHref = m[1]
		}
	}
	if m := reOvConn.FindStringSubmatch(xml); m != nil {
		p.netBridged = strings.Contains(strings.ToLower(m[1]), "bridged")
	}
	// Report — never silently drop — what we cannot translate.
	if strings.Contains(xml, "ResourceType>6<") {
		p.unsupported = append(p.unsupported, "scsi-controller")
	}
	if strings.Contains(xml, "ResourceType>23<") {
		p.unsupported = append(p.unsupported, "usb")
	}
	if strings.Contains(xml, "ResourceType>35<") {
		p.unsupported = append(p.unsupported, "sound")
	}
	if strings.Contains(xml, "SharedFolder") {
		p.unsupported = append(p.unsupported, "shared-folders")
	}
	if strings.Contains(xml, "ResourceType>20<") {
		p.unsupported = append(p.unsupported, "floppy/optical media")
	}
	return p
}

// ovaGuessOS: OVF OSType ids ("Ubuntu_64", "Windows10_64", "MacOS")
// map to quickemu guest_os families.
func ovaGuessOS(xml string) string {
	if m := regexp.MustCompile(`ovf:id="(\d+)"`).FindStringSubmatch(
		regexp.MustCompile(`(?s)<OperatingSystemSection[^>]*>`).FindString(xml)); m != nil {
		// DMTF numeric ids — rarely present; descriptive names below
		// cover VirtualBox/VMware output better.
		_ = m
	}
	var tag string
	if m := regexp.MustCompile(`<OperatingSystemSection[^>]*ovf:id="([^"]+)"`).FindStringSubmatch(xml); m != nil {
		tag = strings.ToLower(m[1])
	}
	if m := regexp.MustCompile(`<Info>([^<]+)</Info>`).FindStringSubmatch(xml); m != nil && tag == "" {
		tag = strings.ToLower(m[1])
	}
	switch {
	case strings.Contains(tag, "windows"):
		return "windows"
	case strings.Contains(tag, "mac"), strings.Contains(tag, "darwin"):
		return "macos"
	case tag != "":
		return "linux"
	}
	return ""
}

// ovaScan enumerates members under the same anti-slip gates as
// scanImportArchive; OVA adds the "first member must be the .ovf"
// rule because import tools stream-read it first. The descriptor
// bytes are captured in memory (capped — real OVF descriptors are
// tens of kilobytes) so the dry-run planner can parse them without
// extracting the archive.
func ovaScan(tr *tar.Reader) (ovf string, mf string, members map[string]int64, ovfXML []byte) {
	members = map[string]int64{}
	n := 0
	first := true
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		n++
		if n > 100000 {
			die("UNSAFE_ARCHIVE", "Archive has >100000 members.")
		}
		if strings.HasPrefix(h.Name, "/") || h.Name == ".." ||
			strings.HasPrefix(h.Name, "../") || strings.Contains(h.Name, "/..") {
			die("UNSAFE_ARCHIVE", "Unsafe path in archive: '"+h.Name+"'")
		}
		if strings.Count(h.Name, "/") > 16 {
			die("UNSAFE_ARCHIVE", "Path too deep in archive: '"+h.Name+"'")
		}
		if h.Typeflag != tar.TypeReg {
			die("UNSAFE_ARCHIVE", "OVA must contain regular files only; refusing import.")
		}
		if first && !strings.HasSuffix(h.Name, ".ovf") {
			die("INVALID_OVA", "OVA must start with the .ovf descriptor, got '"+h.Name+"'")
		}
		first = false
		base := filepath.Base(h.Name)
		switch {
		case strings.HasSuffix(base, ".ovf"):
			ovf = h.Name
			if h.Size > 16<<20 {
				die("INVALID_OVA", "OVF descriptor is implausibly large")
			}
			b, err := io.ReadAll(io.LimitReader(tr, h.Size+1))
			if err != nil || int64(len(b)) != h.Size {
				die("INVALID_OVA", "corrupt archive member '"+h.Name+"'")
			}
			ovfXML = b
		case strings.HasSuffix(base, ".mf"):
			mf = h.Name
		}
		members[h.Name] = h.Size
	}
	return ovf, mf, members, ovfXML
}

// ovaExtract streams regular members into tmp; mirrors
// extractImportArchive's truncation abort.
func ovaExtract(tr *tar.Reader, tmp string) {
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		fp := filepath.Join(tmp, h.Name)
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			die("IMPORT_FAILED", err.Error())
		}
		out, err := os.Create(fp)
		if err != nil {
			die("IMPORT_FAILED", err.Error())
		}
		if _, err := io.Copy(cancelWriter{out}, tr); err != nil {
			out.Close()
			opCheckCancel()
			die("IMPORT_FAILED", "corrupt archive member '"+h.Name+"'")
		}
		out.Close()
	}
}

// ovaVerifyMF validates the manifest when present: every listed
// member must exist and match its SHA256. An absent .mf is a
// warning (VirtualBox always writes one); a mismatch is fatal.
func ovaVerifyMF(tmp, mf string, warn *[]string) {
	if mf == "" {
		*warn = append(*warn, "manifest-missing")
		return
	}
	b, err := os.ReadFile(filepath.Join(tmp, mf))
	if err != nil {
		die("IMPORT_FAILED", err.Error())
	}
	re := regexp.MustCompile(`SHA256\(([^)]+)\)=\s*([0-9a-fA-F]+)`)
	for _, m := range re.FindAllStringSubmatch(string(b), -1) {
		fp := filepath.Join(tmp, m[1])
		f, err := os.Open(fp)
		if err != nil {
			die("BAD_MANIFEST", "manifest lists missing member "+m[1])
		}
		h := sha256.New()
		io.Copy(h, cancelReader{f})
		f.Close()
		opCheckCancel()
		if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), m[2]) {
			die("BAD_MANIFEST", "checksum mismatch on "+m[1])
		}
	}
}

// opOvaImport installs an OVA as <destdir>/<name>.conf + disk.qcow2.
// Usage inside the tool: ova-import <vmdir-context> <file.ova> [destdir]
func opOvaImport(opVmdir string, args []string) int {
	if len(args) < 3 {
		die("INVALID_ARGS", "ova-import needs a .ova file")
	}
	in := args[2]
	destDir := "."
	if len(args) > 3 && args[3] != "" {
		destDir = args[3]
	}
	if dryRun {
		return ovaImportDry(in, destDir)
	}
	f, err := os.Open(in)
	if err != nil {
		die("IMPORT_FAILED", in+": "+err.Error())
	}
	defer f.Close()
	ovfName, mfName, members, _ := ovaScan(tar.NewReader(f))
	if ovfName == "" {
		die("INVALID_OVA", "no .ovf descriptor in "+in)
	}
	base := strings.TrimSuffix(filepath.Base(ovfName), ".ovf")
	if base == "." || base == ".." || strings.ContainsAny(base, "/") ||
		strings.HasPrefix(base, "-") {
		die("INVALID_OVA", "unsafe VM name '"+base+"'")
	}
	if _, err := os.Stat(filepath.Join(destDir, base+".conf")); err == nil {
		die("ALREADY_EXISTS", base+" already exists")
	}
	if _, err := os.Stat(filepath.Join(destDir, base)); err == nil {
		die("ALREADY_EXISTS", base+" already exists")
	}
	opID := opNew(opVmdir, "import", base)
	armOpCancel(opVmdir, opID)
	opSet(opVmdir, opID, "running", 10)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		die("IMPORT_FAILED", err.Error())
	}
	tmp, err := os.MkdirTemp("", "quickemu-ovain.")
	if err != nil {
		die("IMPORT_FAILED", err.Error())
	}
	defer os.RemoveAll(tmp)
	opCancelCleanup(tmp)
	ovaExtract(tar.NewReader(f), tmp)
	opSet(opVmdir, opID, "running", 40)
	var warnings []string
	ovaVerifyMF(tmp, mfName, &warnings)

	ovXML, err := os.ReadFile(filepath.Join(tmp, ovfName))
	if err != nil {
		die("IMPORT_FAILED", err.Error())
	}
	ovf := parseOVF(string(ovXML))
	if n := ovf.name; n != "" && n != "." && n != ".." &&
		!strings.ContainsAny(n, "/\\") && !strings.HasPrefix(n, "-") {
		base = n // prefer the descriptor's own id when safe
	}
	// Re-check collisions — the OVF id may differ from the member name.
	if _, err := os.Stat(filepath.Join(destDir, base+".conf")); err == nil {
		die("ALREADY_EXISTS", base+" already exists")
	}
	if _, err := os.Stat(filepath.Join(destDir, base)); err == nil {
		die("ALREADY_EXISTS", base+" already exists")
	}
	warnings = append(warnings, ovf.unsupported...)
	if ovf.diskHref == "" {
		die("INVALID_OVA", "descriptor references no disk")
	}
	srcDisk := filepath.Join(tmp, ovf.diskHref)
	if _, ok := members[ovf.diskHref]; !ok {
		// Descriptor lies about the archive contents.
		die("INVALID_OVA", "disk '"+ovf.diskHref+"' not present in archive")
	}

	vmDir := filepath.Join(destDir, base)
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		die("IMPORT_FAILED", err.Error())
	}
	// Cancellation rolls the whole import back: the VM did not exist
	// before the op (collisions were validated), so the partial
	// disk.qcow2 plus the created dir are the cleanup. The conf lands
	// later and is registered when written.
	opCancelCleanup(vmDir)
	dstDisk := filepath.Join(vmDir, "disk.qcow2")
	opSet(opVmdir, opID, "running", 55)
	// Every OVA disk flavour goes through qemu-img: streamOptimized/
	// monolithic vmdk, vdi, vhd all read; output is always qcow2.
	conv := opCommand("qemu-img", "convert", "-O", "qcow2", srcDisk, dstDisk)
	conv.Stdout, conv.Stderr = os.Stdout, os.Stderr
	if err := conv.Run(); err != nil {
		opCheckCancel()
		os.RemoveAll(vmDir)
		die("IMPORT_FAILED", "qemu-img convert: "+err.Error())
	}
	opSet(opVmdir, opID, "running", 85)

	conf := []string{
		`disk_img="` + base + `/disk.qcow2"`,
	}
	if g := ovaGuessOS(string(ovXML)); g != "" {
		conf = append(conf, `guest_os="`+g+`"`)
	} else {
		conf = append(conf, `guest_os="linux"`)
		warnings = append(warnings, "guest-os-guessed-linux")
	}
	if ovf.cpu > 0 {
		conf = append(conf, `cpu_cores="`+strconv.Itoa(ovf.cpu)+`"`)
	}
	if ovf.ramMiB > 0 {
		conf = append(conf, `ram="`+strconv.Itoa(ovf.ramMiB)+`M"`)
	}
	if ovf.netBridged {
		conf = append(conf, `network="bridge"`)
	}
	confPath := filepath.Join(destDir, base+".conf")
	opCancelCleanup(confPath)
	if err := os.WriteFile(confPath, []byte(strings.Join(conf, "\n")+"\n"), 0o644); err != nil {
		opCheckCancel()
		os.RemoveAll(vmDir)
		die("IMPORT_FAILED", err.Error())
	}
	opDone(opVmdir, opID)
	infof(" - Imported %s from %s (operation %s)\n", base, in, opTag(opID))
	if len(warnings) > 0 {
		fmt.Fprintf(os.Stderr, " - WARNING! unsupported OVF elements: %s\n",
			strings.Join(warnings, ", "))
	}
	data := map[string]any{"import": base}
	if len(warnings) > 0 {
		data["warnings"] = warnings
	}
	okMap(data)
	return 0
}

// ovaImportDry validates the read-only portion of an OVA import —
// scan, descriptor parse, name resolution and collision checks — and
// reports the exact conf and disk conversion the real import would
// produce. Nothing is extracted, converted or written; the manifest
// verification is reported but not run (unlike backup-restore, where
// verification is the operation's documented first step, the OVA
// manifest check is internal to the import pipeline).
func ovaImportDry(in, destDir string) int {
	st, err := os.Stat(in)
	if err != nil || st.IsDir() {
		die("IMPORT_FAILED", in+": "+err.Error())
	}
	f, err := os.Open(in)
	if err != nil {
		die("IMPORT_FAILED", in+": "+err.Error())
	}
	defer f.Close()
	ovfName, mfName, members, ovfXML := ovaScan(tar.NewReader(f))
	if ovfName == "" {
		die("INVALID_OVA", "no .ovf descriptor in "+in)
	}
	base := strings.TrimSuffix(filepath.Base(ovfName), ".ovf")
	if base == "." || base == ".." || strings.ContainsAny(base, "/") ||
		strings.HasPrefix(base, "-") {
		die("INVALID_OVA", "unsafe VM name '"+base+"'")
	}
	if _, err := os.Stat(filepath.Join(destDir, base+".conf")); err == nil {
		die("ALREADY_EXISTS", base+" already exists")
	}
	if _, err := os.Stat(filepath.Join(destDir, base)); err == nil {
		die("ALREADY_EXISTS", base+" already exists")
	}
	ovf := parseOVF(string(ovfXML))
	if n := ovf.name; n != "" && n != "." && n != ".." &&
		!strings.ContainsAny(n, "/\\") && !strings.HasPrefix(n, "-") {
		base = n
	}
	if _, err := os.Stat(filepath.Join(destDir, base+".conf")); err == nil {
		die("ALREADY_EXISTS", base+" already exists")
	}
	if _, err := os.Stat(filepath.Join(destDir, base)); err == nil {
		die("ALREADY_EXISTS", base+" already exists")
	}
	var warnings []string
	if mfName == "" {
		warnings = append(warnings, "manifest-missing")
	}
	warnings = append(warnings, ovf.unsupported...)
	if ovf.diskHref == "" {
		die("INVALID_OVA", "descriptor references no disk")
	}
	if _, ok := members[ovf.diskHref]; !ok {
		die("INVALID_OVA", "disk '"+ovf.diskHref+"' not present in archive")
	}
	conf := []string{
		`disk_img="` + base + `/disk.qcow2"`,
	}
	if g := ovaGuessOS(string(ovfXML)); g != "" {
		conf = append(conf, `guest_os="`+g+`"`)
	} else {
		conf = append(conf, `guest_os="linux"`)
		warnings = append(warnings, "guest-os-guessed-linux")
	}
	if ovf.cpu > 0 {
		conf = append(conf, `cpu_cores="`+strconv.Itoa(ovf.cpu)+`"`)
	}
	if ovf.ramMiB > 0 {
		conf = append(conf, `ram="`+strconv.Itoa(ovf.ramMiB)+`M"`)
	}
	if ovf.netBridged {
		conf = append(conf, `network="bridge"`)
	}
	var total int64
	for _, sz := range members {
		total += sz
	}
	data := map[string]any{
		"import":              base,
		"archive":             in,
		"dest":                destDir,
		"disk":                ovf.diskHref,
		"memberCount":         len(members),
		"bytes":               total,
		"conf":                conf,
		"wouldVerifyManifest": mfName != "",
	}
	if len(warnings) > 0 {
		data["warnings"] = warnings
	}
	lines := []string{
		" - Would import " + base + " from " + in + " into " + destDir,
		" - would convert " + ovf.diskHref + " to qcow2 and write " + base + ".conf",
	}
	for _, c := range conf {
		lines = append(lines, "   "+c)
	}
	lines = append(lines, " - nothing was extracted, converted or written")
	return dryOK(data, lines...)
}
