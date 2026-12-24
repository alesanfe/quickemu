package main

// diskaudit.go — QE-172/173/189/191: inventory-wide disk analysis.
// Per-VM doctor checks the running state; `--disk-audit` answers the
// cross-VM questions: broken backing chains, orphan images eating
// space, disks shared by several VMs (a compaction/resize hazard),
// and how much space compaction could plausibly reclaim.
//
// Architecture: qemu-img probing is isolated behind a seam; the
// classification (broken/orphan/shared/candidates) is a pure function
// of the collected facts — unit-testable without a single image.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// qemuImgInfo mirrors the qemu-img info --output=json fields we need.
type qemuImgInfo struct {
	Filename      string `json:"filename"`
	Format        string `json:"format"`
	VirtualSize   int64  `json:"virtual-size"`
	ActualSize    int64  `json:"actual-size"`
	BackingFname  string `json:"backing-filename"`
	BackingFormat string `json:"backing-filename-format"`
}

// diskRef is one conf-declared reference to a disk path.
type diskRef struct {
	VM   string // owning vm (conf basename)
	Path string // cleaned absolute-ish path as referenced
}

// auditFacts is the raw evidence bag the pure classifier consumes.
type auditFacts struct {
	refs      map[string][]diskRef // normalized disk path -> conf references
	infos     map[string]qemuImgInfo
	infoErrs  map[string]string
	diskFiles []string // every disk-image file discovered on disk
}

// auditFindings is the classified output.
type auditFindings struct {
	BrokenBacking []brokenRow
	Orphans       []string
	Shared        []sharedRow
	Disks         []diskRow
	TotalVirtual  int64
	TotalActual   int64
}

type brokenRow struct {
	Image   string `json:"image"`
	Backing string `json:"backing"`
	VM      string `json:"vm,omitempty"`
}

type sharedRow struct {
	Path string   `json:"path"`
	VMs  []string `json:"vms"`
}

type diskRow struct {
	Path      string `json:"path"`
	Format    string `json:"format,omitempty"`
	Virtual   int64  `json:"virtualSize,omitempty"`
	Actual    int64  `json:"actualSize,omitempty"`
	VMs       int    `json:"vms"`
	Error     string `json:"error,omitempty"`
	Candidate bool   `json:"compactionCandidate,omitempty"`
}

// backingChain walks the backing-filename links from img, resolving
// relative references against each image's directory (qemu-img's own
// resolution rule). Cycle-safe. Returns the ordered chain of existing
// backing files plus the first MISSING reference when the chain
// breaks ("" when intact).
func backingChain(infos map[string]qemuImgInfo, start string) (chain []string, missing string) {
	seen := map[string]bool{normPath(start): true}
	cur := start
	for {
		info, ok := infos[normPath(cur)]
		if !ok || info.BackingFname == "" {
			return chain, ""
		}
		b := info.BackingFname
		if !filepath.IsAbs(b) {
			b = filepath.Join(filepath.Dir(cur), b)
		}
		bn := normPath(b)
		if seen[bn] {
			return chain, "" // cycle — nothing missing, nothing more to learn
		}
		if _, known := infos[bn]; !known {
			return chain, b // the chain references a file we could not probe
		}
		seen[bn] = true
		chain = append(chain, bn)
		cur = bn
	}
}

func normPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return filepath.Clean(a)
	}
	return filepath.Clean(p)
}

// classifyDisks is the pure QE-172/173/189/191 matrix.
func classifyDisks(f auditFacts) auditFindings {
	// Non-nil empty slices — the JSON contract emits [] (never null)
	// so consumers can iterate without a null check (QE-001).
	out := auditFindings{
		BrokenBacking: []brokenRow{},
		Orphans:       []string{},
		Shared:        []sharedRow{},
		Disks:         []diskRow{},
	}

	// QE-172: broken backing references — the chain references a file
	// that does not probe (missing or unreadable). Reported once per
	// chain root, with the VM owner for actionability.
	ownerOf := map[string][]string{}
	for path, refs := range f.refs {
		for _, r := range refs {
			ownerOf[path] = append(ownerOf[path], r.VM)
		}
	}
	chainFiles := map[string]bool{}
	for path := range f.refs {
		chain, missing := backingChain(f.infos, path)
		for _, c := range chain {
			chainFiles[c] = true
		}
		if missing != "" {
			vm := ""
			if owners := ownerOf[path]; len(owners) > 0 {
				vm = owners[0]
			}
			out.BrokenBacking = append(out.BrokenBacking, brokenRow{
				Image: path, Backing: missing, VM: vm,
			})
		}
	}

	// All referenced paths: conf refs + every backing-chain member.
	referenced := map[string]bool{}
	for path := range f.refs {
		referenced[path] = true
	}
	for c := range chainFiles {
		referenced[c] = true
	}

	// QE-189: disks referenced by more than one distinct VM — through
	// conf references AND backing-chain membership. Sharing is normal
	// for linked clones, but resizing/compacting a shared disk is a
	// multi-VM hazard the user must see.
	usersPerPath := map[string]map[string]bool{}
	addUser := func(path, vm string) {
		if usersPerPath[path] == nil {
			usersPerPath[path] = map[string]bool{}
		}
		usersPerPath[path][vm] = true
	}
	for path, refs := range f.refs {
		for _, r := range refs {
			addUser(path, r.VM)
		}
		// backing members belong to the same VM's chain
		chain, _ := backingChain(f.infos, path)
		for _, c := range chain {
			for _, r := range refs {
				addUser(c, r.VM)
			}
		}
	}
	for path, users := range usersPerPath {
		if len(users) > 1 {
			vms := make([]string, 0, len(users))
			for v := range users {
				vms = append(vms, v)
			}
			sort.Strings(vms)
			out.Shared = append(out.Shared, sharedRow{Path: path, VMs: vms})
		}
	}
	sort.Slice(out.Shared, func(i, j int) bool { return out.Shared[i].Path < out.Shared[j].Path })

	// QE-173: orphan image files — on disk but referenced by nothing.
	for _, file := range f.diskFiles {
		if !referenced[normPath(file)] {
			out.Orphans = append(out.Orphans, file)
		}
	}
	sort.Strings(out.Orphans)

	// Per-disk rows + QE-191 totals. Compaction-candidate heuristic:
	// qcow2 (the only compactable format here), actual allocation over
	// 256 MiB and at least half the virtual size — past growth that
	// compact can shrink back. Documented as an ESTIMATE: qcow2 does
	// not expose which allocated clusters the guest still uses, so
	// the true figure needs the conversion itself.
	for path, info := range f.infos {
		row := diskRow{Path: path, Format: info.Format, Virtual: info.VirtualSize, Actual: info.ActualSize}
		if refs := f.refs[path]; len(refs) > 0 {
			seen := map[string]bool{}
			for _, r := range refs {
				seen[r.VM] = true
			}
			row.VMs = len(seen)
		}
		if chainFiles[path] && row.VMs == 0 {
			row.VMs = 1 // backing-only member: belongs to its chain's vm
		}
		if info.Format == "qcow2" && info.ActualSize > 256*1024*1024 &&
			info.VirtualSize > 0 && info.ActualSize >= info.VirtualSize/2 {
			row.Candidate = true
		}
		out.Disks = append(out.Disks, row)
		out.TotalVirtual += info.VirtualSize
		out.TotalActual += info.ActualSize
	}
	for path, msg := range f.infoErrs {
		out.Disks = append(out.Disks, diskRow{Path: path, Error: msg})
	}
	sort.Slice(out.Disks, func(i, j int) bool { return out.Disks[i].Path < out.Disks[j].Path })
	return out
}

// --- probing (the impure shell, isolated behind seams) ---

var qemuImgInfoProbe = func(path string) (qemuImgInfo, error) {
	out, err := execCommand("qemu-img", "info", "--output=json", path).Output()
	if err != nil {
		return qemuImgInfo{}, err
	}
	var info qemuImgInfo
	if err := json.Unmarshal(out, &info); err != nil {
		return qemuImgInfo{}, err
	}
	return info, nil
}

// confDiskRefs extracts the file-backed disk references of one conf —
// disk_img plus extra_disks entries (stripping :format suffixes).
// Remote URIs (iscsi/rbd/nbd) are not files and never audit.
func confDiskRefs(vmName string, conf map[string]string) []diskRef {
	var out []diskRef
	local := func(p string) bool {
		return p != "" && !strings.Contains(p, "://") && !strings.HasPrefix(p, "rbd:")
	}
	if d := conf["disk_img"]; local(d) {
		out = append(out, diskRef{VM: vmName, Path: normPath(d)})
	}
	for _, ed := range strings.Fields(conf["extra_disks"]) {
		if i := strings.LastIndex(ed, ":"); i > 1 && !strings.Contains(ed[i+1:], "/") {
			ed = ed[:i] // strip :format suffix
		}
		if local(ed) {
			out = append(out, diskRef{VM: vmName, Path: normPath(ed)})
		}
	}
	return out
}

var diskImageExts = map[string]bool{
	".qcow2": true, ".raw": true, ".vmdk": true, ".vdi": true, ".img": true, ".qed": true, ".vhdx": true,
}

// collectAuditFacts scans the inventory (same discovery as
// --list-vms: *.conf and */*.conf from cwd) and probes every
// referenced disk. Best-effort throughout — one unreadable image
// must not sink the audit.
func collectAuditFacts() auditFacts {
	f := auditFacts{
		refs:     map[string][]diskRef{},
		infos:    map[string]qemuImgInfo{},
		infoErrs: map[string]string{},
	}
	seenConf := map[string]bool{}
	for _, pat := range []string{"*.conf", "*/*.conf"} {
		for _, cf := range glob(pat) {
			name := strings.TrimSuffix(filepath.Base(cf), ".conf")
			if seenConf[name] {
				continue
			}
			seenConf[name] = true
			b, err := os.ReadFile(cf)
			if err != nil {
				continue
			}
			for _, ref := range confDiskRefs(name, parseConfLines(string(b))) {
				f.refs[ref.Path] = append(f.refs[ref.Path], ref)
			}
		}
	}
	// Probe conf-referenced disks, then chase backing members until
	// the chain ends or breaks — backing files need their own probe
	// row (the chain walk reads infos, so probe depth-first here).
	queue := []string{}
	for path := range f.refs {
		queue = append(queue, path)
	}
	probed := map[string]bool{}
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		np := normPath(path)
		if probed[np] {
			continue
		}
		probed[np] = true
		info, err := qemuImgInfoProbe(np)
		if err != nil {
			f.infoErrs[np] = "qemu-img: " + err.Error()
			continue
		}
		f.infos[np] = info
		if info.BackingFname != "" {
			b := info.BackingFname
			if !filepath.IsAbs(b) {
				b = filepath.Join(filepath.Dir(np), b)
			}
			if !probed[normPath(b)] {
				queue = append(queue, b)
			}
		}
	}
	// Discover every image file on disk (same two-level layout).
	for _, pat := range []string{"*", "*/*"} {
		for _, file := range glob(pat) {
			if diskImageExts[strings.ToLower(filepath.Ext(file))] {
				if st, err := os.Stat(file); err == nil && !st.IsDir() {
					f.diskFiles = append(f.diskFiles, normPath(file))
				}
			}
		}
	}
	sort.Strings(f.diskFiles)
	return f
}

// actDiskAudit: `--disk-audit` — host-scope, read-only.
func actDiskAudit() int {
	findings := classifyDisks(collectAuditFacts())
	if cli.outFmt == "json" {
		emitOK("host.disk-audit", map[string]any{
			"brokenBacking": findings.BrokenBacking,
			"orphans":       findings.Orphans,
			"shared":        findings.Shared,
			"disks":         findings.Disks,
			"totals": map[string]any{
				"virtualSize": findings.TotalVirtual,
				"actualSize":  findings.TotalActual,
			},
		})
	} else {
		printDiskAudit(findings)
	}
	// rc reflects actionable damage: broken chains and probe errors
	// are integrity problems; orphans/sharing are information.
	if len(findings.BrokenBacking) > 0 {
		return 1
	}
	for _, d := range findings.Disks {
		if d.Error != "" {
			return 1
		}
	}
	return 0
}

func printDiskAudit(f auditFindings) {
	fmt.Println("Disk audit:")
	if len(f.Disks) == 0 {
		fmt.Println("  (no disk images referenced or found)")
	}
	for _, d := range f.Disks {
		if d.Error != "" {
			fmt.Printf("  ✗ %s — %s\n", d.Path, d.Error)
			continue
		}
		cand := ""
		if d.Candidate {
			cand = " — compaction candidate"
		}
		fmt.Printf("  · %s [%s] actual %s / virtual %s%s\n",
			d.Path, d.Format, humanBytes(d.Actual), humanBytes(d.Virtual), cand)
	}
	if len(f.BrokenBacking) > 0 {
		fmt.Println("Broken backing chains (QE-172):")
		for _, b := range f.BrokenBacking {
			fmt.Printf("  ✗ %s references missing %s (vm %s)\n", b.Image, b.Backing, b.VM)
		}
	}
	if len(f.Shared) > 0 {
		fmt.Println("Shared disks — resize/compact affects every consumer (QE-189):")
		for _, s := range f.Shared {
			fmt.Printf("  ! %s used by %s\n", s.Path, strings.Join(s.VMs, ", "))
		}
	}
	if len(f.Orphans) > 0 {
		fmt.Println("Orphan images — referenced by no conf or chain (QE-173):")
		for _, o := range f.Orphans {
			fmt.Printf("  ? %s\n", o)
		}
	}
	fmt.Printf("Totals: actual %s / virtual %s — compaction candidates are estimates (qcow2 cannot report guest-freed clusters)\n",
		humanBytes(f.TotalActual), humanBytes(f.TotalVirtual))
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fG", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fK", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}
