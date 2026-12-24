package main

// disksecondary.go — QE-174/188: the secondary-disk lifecycle.
// extra_disks always was the conf mechanism, but nothing managed it:
// --create-disk was registered in the arg normalizer without ever
// being implemented, and attach/detach did not exist at all. The
// three verbs are deliberately distinct operations, mirroring the
// master's separation: creating an image is not attaching it, and
// detaching is not deleting it.
//
// Boot-time semantics: extra_disks render as virtio-blk devices at
// launch, so like port forwards the mutations apply at next boot —
// the verbs say so rather than pretending a running VM picked them
// up. Format support mirrors the launcher: qcow2 default, raw/vmdk/
// vdi/vhdx via the :format suffix.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// secDiskFormats: the suffix words the launcher parses — anything
// else would be reinterpreted as part of the path.
var secDiskFormats = map[string]bool{
	"qcow2": true, "raw": true, "vmdk": true, "vdi": true, "vhdx": true,
}

// parseCreateSpec parses name:size[:format] — pure for testing. The
// name becomes <vmdir>/<name>.<format-ext>; it must be a bare filename
// word because extra_disks is space-separated and the file belongs to
// the VM directory.
func parseCreateSpec(spec string) (name, size, format string, err error) {
	parts := strings.Split(spec, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return "", "", "", fmt.Errorf("%q: expected name:size[:format]", spec)
	}
	name, size = parts[0], parts[1]
	format = "qcow2"
	if len(parts) == 3 {
		format = strings.ToLower(parts[2])
	}
	if name == "" || strings.ContainsAny(name, "/\\ \t\"'") || strings.HasPrefix(name, "-") || strings.Contains(name, "..") {
		return "", "", "", fmt.Errorf("%q: name must be a bare filename word (no spaces, slashes or dots-dot)", spec)
	}
	if !validDiskSize(size) {
		return "", "", "", fmt.Errorf("%q: size must look like 32G, 512M or 1T", spec)
	}
	if !secDiskFormats[format] {
		return "", "", "", fmt.Errorf("%q: format must be qcow2, raw, vmdk, vdi or vhdx", spec)
	}
	return name, size, format, nil
}

// validDiskSize accepts the qemu-img size suffixes — pure for testing.
func validDiskSize(s string) bool {
	if len(s) < 2 {
		return false
	}
	switch s[len(s)-1] {
	case 'K', 'M', 'G', 'T', 'P', 'E', 'k', 'm', 'g', 't':
	default:
		return false
	}
	for _, c := range s[:len(s)-1] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// splitExtraDisk separates path and format of one extra_disks entry,
// mirroring the launcher exactly because dedup and detach must model
// the file the launcher actually opens: remote URIs split the :format
// suffix only when the tail is a known format word (their ':' carries
// protocol options) and default raw; local entries split at the last
// colon unconditionally — even a bogus tail — and default qcow2.
// Pure for testing.
func splitExtraDisk(entry string) (path, format string) {
	if remoteishURI(entry) {
		if j := strings.LastIndex(entry, ":"); j >= 0 {
			if tail := entry[j+1:]; secDiskFormats[tail] {
				return entry[:j], tail
			}
		}
		return entry, "raw"
	}
	if j := strings.LastIndex(entry, ":"); j >= 0 {
		return entry[:j], entry[j+1:]
	}
	return entry, "qcow2"
}

// extraDiskEntries reads the conf's extra_disks as entries (verbatim,
// format suffixes included). Pure.
func extraDiskEntries(conf map[string]string) []string {
	return strings.Fields(conf["extra_disks"])
}

func actCreateDisk() int {
	spec := cli.extra["create-disk"]
	name, size, format, err := parseCreateSpec(spec)
	if err != nil {
		emitSecErr("vm.create-disk", "INVALID_ARGS", err.Error())
		return 1
	}
	target := filepath.Join(vmdir(), name+"."+format)
	if _, err := os.Stat(target); err == nil {
		emitSecErr("vm.create-disk", "ALREADY_EXISTS", target+" already exists — refusing to overwrite an image")
		return 1
	}
	if cli.dryRunFlag {
		if cli.outFmt == "json" {
			emitOK("vm.create-disk", map[string]any{
				"conf": cli.vmConf, "dryRun": true, "file": target,
				"size": size, "format": format,
			})
		} else {
			fmt.Printf("DRY-RUN — would create %s (%s, %s) — attach it with --attach-disk %s\n",
				target, size, format, name+"."+format)
		}
		return 0
	}
	if _, err := exec.LookPath("qemu-img"); err != nil {
		emitSecErr("vm.create-disk", "NO_QEMU_IMG", "qemu-img not found on PATH — install qemu-utils")
		return 1
	}
	out, err := exec.Command("qemu-img", "create", "-f", format, target, size).CombinedOutput()
	if err != nil {
		emitSecErr("vm.create-disk", "QEMU_IMG_FAILED", strings.TrimSpace(string(out)))
		return 1
	}
	if cli.outFmt == "json" {
		emitOK("vm.create-disk", map[string]any{
			"conf": cli.vmConf, "file": target, "size": size, "format": format,
		})
	} else {
		fmt.Printf(" - Created %s (%s, %s) — attach it with --attach-disk %s\n",
			target, size, format, name+"."+format)
	}
	return 0
}

func emitSecErr(envelope, code, msg string) {
	if cli.outFmt == "json" {
		emitFail(envelope, code, msg)
	} else {
		fmt.Println("ERROR! " + msg)
	}
}

// parseAttachSpec validates one attach operand — pure for testing.
// Returns the canonical conf entry (path[:format] — bare path when
// qcow2 since that is the launcher's default). A colon in a local
// path must introduce a valid format word: anything else is a typo
// the launcher would silently reinterpret as part of the filename.
func parseAttachSpec(spec string) (entry, path, format string, err error) {
	if spec == "" || strings.ContainsAny(spec, " \t") {
		return "", "", "", fmt.Errorf("%q: expected path[:format] with no spaces", spec)
	}
	path, format = splitExtraDisk(spec)
	if !remoteishURI(spec) {
		if j := strings.LastIndex(spec, ":"); j >= 0 && !secDiskFormats[spec[j+1:]] {
			return "", "", "", fmt.Errorf("%q: format must be qcow2, raw, vmdk, vdi or vhdx", spec)
		}
	}
	entry = path
	if format != "qcow2" && !remoteishURI(spec) {
		entry = path + ":" + format
	} else if remoteishURI(spec) {
		entry = spec // remote entries pass through verbatim, suffix included
	}
	return entry, path, format, nil
}

// remoteishURI mirrors the launcher's remote disk detection loosely —
// nbd/iscsi/rbd/ssh-ish scheme strings. Local paths never contain "://".
func remoteishURI(s string) bool {
	return strings.Contains(s, "://")
}

func actAttachDisk() int {
	spec := cli.extra["attach-disk"]
	entry, path, _, err := parseAttachSpec(spec)
	if err != nil {
		emitSecErr("vm.attach-disk", "INVALID_ARGS", err.Error())
		return 1
	}
	conf := confKV()
	// Never attach the main disk as a secondary — qemu would open it
	// twice. Compare verbatim and after resolving both against the
	// VM dir.
	if diskConf := conf["disk_img"]; diskConf != "" {
		resolve := func(p string) string {
			if filepath.IsAbs(p) {
				return filepath.Clean(p)
			}
			return filepath.Clean(filepath.Join(vmdir(), p))
		}
		if path == diskConf || resolve(path) == resolve(diskConf) {
			emitSecErr("vm.attach-disk", "RULE_CONFLICT", path+" is the VM's main disk_img — attaching it as a secondary would open the image twice")
			return 1
		}
	}
	entries := extraDiskEntries(conf)
	for _, ex := range entries {
		ep, _ := splitExtraDisk(ex)
		if ep == path {
			emitSecErr("vm.attach-disk", "RULE_CONFLICT", path+" is already attached ("+ex+")")
			return 1
		}
	}
	// Local images must exist and parse — attaching a missing or
	// corrupt image is a rule the launcher silently skips at boot.
	if !remoteishURI(path) {
		p := path
		if !filepath.IsAbs(p) {
			p = filepath.Join(vmdir(), p)
		}
		st, err := os.Stat(p)
		if err != nil {
			emitSecErr("vm.attach-disk", "NOT_FOUND", path+" not found — create it with --create-disk or fix the path")
			return 1
		}
		if st.IsDir() {
			emitSecErr("vm.attach-disk", "INVALID_ARGS", path+" is a directory")
			return 1
		}
		if err := exec.Command("qemu-img", "info", "-U", p).Run(); err != nil {
			emitSecErr("vm.attach-disk", "UNREADABLE", path+" does not parse as a disk image (qemu-img info failed)")
			return 1
		}
	}
	next := append(append([]string{}, entries...), entry)
	value := strings.Join(next, " ")
	return mutateConfKey("vm.attach-disk", "extra_disks", value,
		"attached "+entry+" — applies at next boot")
}

func actDetachDisk() int {
	spec := cli.extra["detach-disk"]
	if spec == "" || strings.ContainsAny(spec, " \t") {
		emitSecErr("vm.detach-disk", "INVALID_ARGS", "detach needs a single path operand")
		return 1
	}
	conf := confKV()
	entries := extraDiskEntries(conf)
	// Match by the path part so "data.qcow2" also detaches an entry
	// carrying a format suffix ("data.qcow2:raw"); an exact verbatim
	// match wins the same comparison either way.
	wantPath, _ := splitExtraDisk(spec)
	out := make([]string, 0, len(entries))
	found := ""
	for _, ex := range entries {
		ep, _ := splitExtraDisk(ex)
		if ep == wantPath || ex == spec {
			found = ex
			continue
		}
		out = append(out, ex)
	}
	if found == "" {
		emitSecErr("vm.detach-disk", "RULE_CONFLICT", "no attached disk "+spec+" in "+cli.vmConf)
		return 1
	}
	value := strings.Join(out, " ")
	return mutateConfKey("vm.detach-disk", "extra_disks", value,
		"detached "+found+" — the image file is kept; delete it by hand if unwanted")
}

// mutateConfKey shares the read-rewrite-write-report flow of the conf
// management verbs — atomic, style-preserving, dry-run aware.
func mutateConfKey(envelope, key, value, humanNote string) int {
	if cli.dryRunFlag {
		if cli.outFmt == "json" {
			emitOK(envelope, map[string]any{
				"conf": cli.vmConf, "dryRun": true, "key": key, "resulting": value,
			})
		} else {
			fmt.Printf("DRY-RUN — would set %s=%q in %s (%s)\n", key, value, cli.vmConf, humanNote)
		}
		return 0
	}
	b, err := os.ReadFile(cli.vmConf)
	if err != nil {
		emitSecErr(envelope, "NOT_FOUND", cli.vmConf+" not found.")
		return 1
	}
	body := rewriteConfKey(string(b), key, value)
	if err := qelib.AtomicWriteFile(cli.vmConf, []byte(body), 0o644); err != nil {
		emitSecErr(envelope, "WRITE_FAILED", err.Error())
		return 1
	}
	if cli.outFmt == "json" {
		emitOK(envelope, map[string]any{"conf": cli.vmConf, "key": key, "resulting": value})
	} else {
		fmt.Printf(" - %s\n", humanNote)
	}
	return 0
}
