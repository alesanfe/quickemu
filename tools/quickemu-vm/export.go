package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

func isRuntimeArtifact(name string) bool {
	for _, e := range runtimeExts {
		if strings.HasSuffix(name, e) || strings.Contains(name, ".lock") {
			return true
		}
	}
	return false
}

// exportVm: tar.gz of <name>.conf + <name>/ (runtime artifacts
// excluded) + quickvm-manifest.json + quickvm-checksums.sha256 —
// byte-layout parity with export_vm. The conf is the real file the
// user passed (QE_VMCONF), not <dir>.conf: a conf may live inside or
// beside the VM dir (Bash resolves it after its pushd into VMPATH).
func exportVm(dir, out string) int {
	if dryRun {
		return exportVmDry(dir, out)
	}
	name, parent := resolveExportConf(dir)
	// op_new "export" — created before the running check, exactly like
	// Bash (a die there leaves the op "running" for op_recover).
	opID := opNew(dir, "export", name)
	armOpCancel(dir, opID)
	opSet(dir, opID, "running", 10)
	// Bash: ERROR! Stop ${VMNAME} before exporting. — the archive must
	// be a consistent snapshot, not live guest state.
	vmStoppedOrDie(dir, "exporting")
	opSet(dir, opID, "running", 40)
	// Member list: conf + every non-runtime file under the VM dir
	// (<parent>/<name>/ — Bash only archives the convention dir named
	// after the VM, present or not).
	members := collectExportMembers(parent, name)
	if out == "" {
		out = name + ".quickvm.tar.gz"
	}
	opCancelCleanup(out)
	if err := writeArchive(out, parent, name, members); err != nil {
		opCheckCancel()
		die("EXPORT_FAILED", err.Error())
	}
	// STO-05: a .key member means the archive can decrypt the disk —
	// warn so users treat the tarball as a credential, not just a VM.
	for _, m := range members {
		if strings.HasSuffix(m, ".key") {
			fmt.Fprintf(os.Stderr, " - WARNING! %s contains a LUKS key file — anyone holding this archive can decrypt the disk.\n", out)
			break
		}
	}
	opDone(dir, opID)
	infof(" - Exported %s to %s (operation %s)\n", name, out, opTag(opID))
	okMap(map[string]any{"export": out})
	return 0
}

// exportVmDry validates the same preconditions as exportVm and reports
// the archive members without creating the op journal or output file.
func exportVmDry(dir, out string) int {
	return exportVmDryMode(dir, out, false)
}

// exportVmDryMode: parentAuto covers backup, whose target directory
// is created by the operation itself — the plan reports the creation
// instead of rejecting the missing directory.
func exportVmDryMode(dir, out string, parentAuto bool) int {
	name, parent := resolveExportConf(dir)
	vmStoppedOrDie(dir, "exporting")
	members := collectExportMembers(parent, name)
	if out == "" {
		out = name + ".quickvm.tar.gz"
	}
	createDir := ""
	if dirPart := filepath.Dir(out); dirPart != "." {
		if st, err := os.Stat(dirPart); err != nil || !st.IsDir() {
			if parentAuto {
				createDir = dirPart
			} else {
				die("EXPORT_FAILED", "export destination directory "+dirPart+" does not exist")
			}
		}
	}
	if st, err := os.Stat(out); err == nil && st.IsDir() {
		die("EXPORT_FAILED", "export destination "+out+" is a directory")
	}
	var total int64
	missing := []string{}
	luksKey := false
	for _, m := range members {
		if strings.HasSuffix(m, ".key") {
			luksKey = true
		}
		path := filepath.Join(parent, filepath.FromSlash(m))
		st, err := os.Stat(path)
		if err != nil {
			missing = append(missing, m)
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			die("EXPORT_FAILED", "export member is not readable: "+m)
		}
		f.Close()
		total += st.Size()
	}
	if len(missing) > 0 {
		die("EXPORT_FAILED", "export member disappeared: "+missing[0])
	}
	overwrite := fileExists(out)
	data := map[string]any{
		"vm":          name,
		"export":      out,
		"members":     members,
		"memberCount": len(members),
		"bytes":       total,
		"overwrite":   overwrite,
		"luksKey":     luksKey,
	}
	lines := []string{
		" - Would export " + name + " to " + out,
		fmt.Sprintf(" - %d members (%d bytes before compression) would be archived", len(members), total),
	}
	if createDir != "" {
		data["createDir"] = createDir
		lines = append(lines, " - backup directory "+createDir+" would be created")
	}
	if overwrite {
		lines = append(lines, " - existing archive would be overwritten")
	}
	if luksKey {
		lines = append(lines, " - WARNING! archive would contain a LUKS key file")
	}
	return dryOK(data, lines...)
}

func vmVersion() string { return qelib.QEVersion }

// importVm: safe extract of a .quickvm.tar.gz into the cwd —
// anti-bomb limits, path whitelist, manifest/checksum verification.
func importVm(in, destDir, opVmdir string) int {
	if dryRun {
		return importVmDry(in, destDir)
	}
	st, err := os.Stat(in)
	if err != nil || st.IsDir() {
		fmt.Fprintln(os.Stderr, "ERROR! '--import' needs an existing .tar.gz file.")
		return 1
	}
	f, err := os.Open(in)
	if err != nil {
		die("IMPORT_FAILED", err.Error())
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR! Not a gzip tar.")
		return 1
	}
	// Pass 1: enumerate + validate members (same limits as Bash).
	base, _, _ := scanImportArchive(tar.NewReader(gz))
	if rc := checkImportTarget(in, base, destDir); rc != 0 {
		return rc
	}
	// op_new "import" — op_dir resolves on the --vm context's VMDIR
	// (the dir arg), same as Bash.
	opID := opNew(opVmdir, "import", base)
	armOpCancel(opVmdir, opID)
	opSet(opVmdir, opID, "running", 10)
	// Pass 2: extract to a private staging dir — same fd as pass 1
	// (reopening the path would let a swapped file bypass validation).
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		die("IMPORT_FAILED", err.Error())
	}
	gz2, err := gzip.NewReader(f)
	if err != nil {
		die("IMPORT_FAILED", err.Error())
	}
	tmp, err := os.MkdirTemp("", "quickemu-import.")
	if err != nil {
		die("IMPORT_FAILED", err.Error())
	}
	defer os.RemoveAll(tmp)
	// os.Exit skips the defer above — cancellation removes the staging
	// dir explicitly through the registered cleanup.
	opCancelCleanup(tmp)
	opSet(opVmdir, opID, "running", 30)
	if rc := extractImportArchive(tar.NewReader(gz2), tmp, in); rc != 0 {
		return rc
	}
	// Manifest + checksum verification.
	verifyImport(tmp, in, base)
	// Install is the point of no return: the per-entry renames are
	// atomic and fast, but a cancel landing mid-install would leave a
	// half-placed VM no rollback can reconstruct — once it starts, it
	// completes, and completion wins the race honestly.
	opCheckCancel()
	// Install: move staged entries into destDir.
	if rc := installStaged(tmp, destDir); rc != 0 {
		return rc
	}
	opDone(opVmdir, opID)
	infof(" - Imported %s from %s (operation %s)\n", base, in, opTag(opID))
	fmt.Fprintf(os.Stderr, " - WARNING! %s.conf is executed as code on launch; review it before running the VM.\n", base)
	okMap(map[string]any{"import": base})
	return 0
}

// importVmDry runs the read-only portion of an import — open, scan
// pass 1 and target validation — and reports what would be installed
// without staging, verifying or moving a single byte. The scan is a
// full sequential read of the archive because tar member enumeration
// cannot skip the payloads.
func importVmDry(in, destDir string) int {
	st, err := os.Stat(in)
	if err != nil || st.IsDir() {
		fmt.Fprintln(os.Stderr, "ERROR! '--import' needs an existing .tar.gz file.")
		return 1
	}
	f, err := os.Open(in)
	if err != nil {
		die("IMPORT_FAILED", err.Error())
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR! Not a gzip tar.")
		return 1
	}
	base, nMembers, totalBytes := scanImportArchive(tar.NewReader(gz))
	if rc := checkImportTarget(in, base, destDir); rc != 0 {
		return rc
	}
	data := map[string]any{
		"import":      base,
		"archive":     in,
		"dest":        destDir,
		"memberCount": nMembers,
		"bytes":       totalBytes,
		"wouldVerify": true,
	}
	lines := []string{
		" - Would import " + base + " from " + in + " into " + destDir,
		fmt.Sprintf(" - %d members (%d bytes uncompressed) would be staged, checksum-verified and installed", nMembers, totalBytes),
		" - no files were extracted or moved",
	}
	return dryOK(data, lines...)
}

// scanImportArchive enumerates members, enforcing the anti-bomb
// limits and the path/type whitelist; returns the VM base name taken
// from the first .conf member (empty when absent) plus the member
// count and uncompressed byte total for plan reporting.
func scanImportArchive(tr *tar.Reader) (base string, nMembers int, totalBytes int64) {
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		nMembers++
		totalBytes += h.Size
		if nMembers > 100000 {
			die("UNSAFE_ARCHIVE", "Archive has >100000 members.")
		}
		if strings.HasPrefix(h.Name, "/") || h.Name == ".." ||
			strings.HasPrefix(h.Name, "../") || strings.Contains(h.Name, "/..") {
			die("UNSAFE_ARCHIVE", "Unsafe path in archive: '"+h.Name+"'")
		}
		if strings.Count(h.Name, "/") > 16 {
			die("UNSAFE_ARCHIVE", "Path too deep in archive: '"+h.Name+"'")
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			die("UNSAFE_ARCHIVE", "Archive contains links or special files; refusing import.")
		}
		if base == "" && strings.HasSuffix(h.Name, ".conf") {
			base = strings.TrimSuffix(filepath.Base(h.Name), ".conf")
		}
	}
	return base, nMembers, totalBytes
}

// checkImportTarget rejects a missing/unsafe VM name and any
// collision with existing entries in destDir.
func checkImportTarget(in, base, destDir string) int {
	if base == "" {
		fmt.Fprintln(os.Stderr, "ERROR! No .conf found inside "+in+".")
		return 1
	}
	if base == "." || base == ".." || strings.ContainsAny(base, "/") || strings.HasPrefix(base, "-") {
		fmt.Fprintln(os.Stderr, "ERROR! Unsafe VM name '"+base+"' in archive.")
		return 1
	}
	if _, err := os.Stat(filepath.Join(destDir, base+".conf")); err == nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s already exists.\n", base)
		return 1
	}
	if _, err := os.Stat(filepath.Join(destDir, base)); err == nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s already exists.\n", base)
		return 1
	}
	return 0
}

// extractImportArchive streams members into the private staging dir.
// A truncated/corrupt member aborts the import — a short io.Copy
// lands a partial file that only a checksum entry would catch, and
// unlisted members have none.
func extractImportArchive(tr *tar.Reader, tmp, in string) int {
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		dest := filepath.Join(tmp, h.Name)
		if h.FileInfo().IsDir() {
			os.MkdirAll(dest, 0755)
			continue
		}
		os.MkdirAll(filepath.Dir(dest), 0755)
		w, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY, h.FileInfo().Mode())
		if err != nil {
			fmt.Fprintln(os.Stderr, "ERROR! Failed to extract "+in+".")
			return 1
		}
		if _, err := io.Copy(cancelWriter{w}, tr); err != nil {
			w.Close()
			opCheckCancel()
			fmt.Fprintln(os.Stderr, "ERROR! Failed to extract "+h.Name+" from "+in+".")
			return 1
		}
		if err := w.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR! Failed to extract "+in+".")
			return 1
		}
	}
	return 0
}

// verifyImport validates the manifest + per-member checksums when a
// manifest is present; a manifest-less archive warns and continues.
func verifyImport(tmp, in, base string) {
	mf := filepath.Join(tmp, "quickvm-manifest.json")
	b, err := os.ReadFile(mf)
	if err != nil {
		fmt.Fprintf(os.Stderr, " - WARNING! %s has no manifest; integrity is not verified.\n", in)
		return
	}
	var m struct {
		FormatVersion int    `json:"formatVersion"`
		VM            string `json:"vm"`
	}
	json.Unmarshal(b, &m)
	if m.FormatVersion > 1 {
		die("UNSAFE_ARCHIVE", fmt.Sprintf("Unsupported manifest formatVersion '%d'.", m.FormatVersion))
	}
	if m.VM != "" && m.VM != base {
		die("IMPORT_CONFLICT", fmt.Sprintf("Manifest vm '%s' does not match '%s'.", m.VM, base))
	}
	sf := filepath.Join(tmp, "quickvm-checksums.sha256")
	sb, err := os.ReadFile(sf)
	if err != nil {
		die("UNSAFE_ARCHIVE", "Manifest present but checksums missing.")
	}
	for _, l := range strings.Split(string(sb), "\n") {
		flds := strings.Fields(l)
		if len(flds) != 2 {
			continue
		}
		// The sums file is archive content: its paths must stay
		// inside the staging dir.
		if !filepath.IsLocal(flds[1]) {
			die("CHECKSUM_MISMATCH", "Archive checksum verification failed.")
		}
		opCheckCancel()
		// Stream the hash — whole-file reads OOM on real qcow2
		// members, and the cancelReader keeps a cancellation prompt
		// even mid-member.
		vf, err := os.Open(filepath.Join(tmp, filepath.FromSlash(flds[1])))
		if err != nil {
			die("CHECKSUM_MISMATCH", "Archive checksum verification failed.")
		}
		vh := sha256.New()
		_, cerr := io.Copy(vh, cancelReader{vf})
		vf.Close()
		opCheckCancel()
		if cerr != nil || fmt.Sprintf("%x", vh.Sum(nil)) != flds[0] {
			die("CHECKSUM_MISMATCH", "Archive checksum verification failed.")
		}
	}
}

// installStaged moves the verified staging entries into destDir.
func installStaged(tmp, destDir string) int {
	ents, _ := os.ReadDir(tmp)
	for _, e := range ents {
		src := filepath.Join(tmp, e.Name())
		dst := filepath.Join(destDir, e.Name())
		if err := os.Rename(src, dst); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR! Failed to install %s.\n", e.Name())
			return 1
		}
	}
	return 0
}

// resolveExportConf: the VM name/parent come from the dir — unless
// QE_VMCONF points at a conf elsewhere (overrides both).
func resolveExportConf(dir string) (name, parent string) {
	name = filepath.Base(dir)
	parent = filepath.Dir(dir)
	conf := filepath.Join(parent, name+".conf")
	if qc := os.Getenv("QE_VMCONF"); qc != "" {
		if abs, err := filepath.Abs(qc); err == nil {
			qc = abs
		}
		if _, err := os.Stat(qc); err == nil {
			conf = qc
			parent = filepath.Dir(conf)
			name = strings.TrimSuffix(filepath.Base(conf), filepath.Ext(conf))
		}
	}
	if _, err := os.Stat(conf); err != nil {
		die("NO_CONF", "no "+conf)
	}
	return name, parent
}

// collectExportMembers: conf + every non-runtime file under
// <parent>/<name>/ — Bash only archives the convention dir named
// after the VM, present or not. Members[0] is always the conf;
// the rest are sorted for deterministic archives.
func collectExportMembers(parent, name string) []string {
	members := []string{name + ".conf"}
	vdir := filepath.Join(parent, name)
	if st, err := os.Stat(vdir); err == nil && st.IsDir() {
		filepath.WalkDir(vdir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				// .s/ carries bound sockets + the vm sidecar — runtime
				// state, not exportable content.
				if d.Name() == qelib.SockSubdir {
					return fs.SkipDir
				}
				return nil
			}
			// Only regular files: os.Open follows symlinks, so archiving
			// a link would embed the *target's* contents (and import
			// refuses links anyway — they could never round-trip).
			if !d.Type().IsRegular() {
				return nil
			}
			rel, _ := filepath.Rel(parent, p)
			if !isRuntimeArtifact(d.Name()) {
				members = append(members, filepath.ToSlash(rel))
			}
			return nil
		})
	}
	slices.Sort(members[1:])
	return members
}

// writeArchive streams members into <out> (tar.gz), then appends the
// manifest + accumulated sha256 checksum file. Streams are closed
// BEFORE the caller reports success: a failed finalise (ENOSPC, EIO)
// would otherwise leave a truncated archive believed complete.
func writeArchive(out, parent, name string, members []string) error {
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	// cancelWriter aborts the stream within a chunk once cancellation
	// fires — multi-GB disk members must not stream to completion
	// behind the user's back. Inert when no journaled op armed it.
	gz := gzip.NewWriter(cancelWriter{f})
	tw := tar.NewWriter(gz)
	// Checksum file accumulated while streaming members.
	var sums strings.Builder
	writeFile := func(arcName, diskPath string) error {
		f, err := os.Open(diskPath)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		// Stream through the hasher — whole-file reads OOM on qcow2s.
		h := sha256.New()
		if err := tw.WriteHeader(&tar.Header{Name: arcName, Mode: 0644,
			Size: st.Size(), ModTime: st.ModTime()}); err != nil {
			return err
		}
		if _, err := io.Copy(io.MultiWriter(h, tw), f); err != nil {
			return err
		}
		sums.WriteString(fmt.Sprintf("%x  %s\n", h.Sum(nil), arcName))
		return nil
	}
	for _, m := range members {
		if err := writeFile(m, filepath.Join(parent, filepath.FromSlash(m))); err != nil {
			return err
		}
	}
	mb, _ := json.Marshal(map[string]any{
		"formatVersion": 1, "quickemuVersion": vmVersion(),
		"createdAt": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"vm":        name, "checksums": "quickvm-checksums.sha256"})
	manifest := string(mb) + "\n"
	if err := tw.WriteHeader(&tar.Header{Name: "quickvm-manifest.json", Mode: 0644, Size: int64(len(manifest))}); err != nil {
		return err
	}
	if _, err := tw.Write([]byte(manifest)); err != nil {
		return err
	}
	sumb := sums.String()
	if err := tw.WriteHeader(&tar.Header{Name: "quickvm-checksums.sha256", Mode: 0644, Size: int64(len(sumb))}); err != nil {
		return err
	}
	if _, err := tw.Write([]byte(sumb)); err != nil {
		return err
	}
	// Flush+close the streams BEFORE reporting success: a failed
	// gzip/tar finalise (ENOSPC, EIO) would otherwise leave a
	// truncated archive the caller believes is complete.
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}
