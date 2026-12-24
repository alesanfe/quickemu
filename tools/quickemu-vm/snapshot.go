package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// snapshotInfo: qemu-img info on the disk.
func snapshotInfo(dir string) int {
	disk := confDisk(dir)
	if disk == "" {
		die("NO_DISK", "no disk_img in "+dir)
	}
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		die("NO_QEMU_IMG", "qemu-img not found")
	}
	// -U (force-share): info is read-only — a running VM holds the
	// image lock but the snapshot table stays safe to inspect.
	cmd := execCommand(qi, "info", "-U", disk)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return exitCode(cmd.Run())
}

// internalSnapshots reads the qcow2's embedded snapshot table via
// qemu-img info. Snapshots made with `qemu-img snapshot -c` — e.g.
// quickprovision's seal step — carry no .snapshots/*.json sidecar but
// are real, appliable snapshots and must not be invisible to
// --snapshot-list.
func internalSnapshots(dir string) []map[string]any {
	disk := confDisk(dir)
	if disk == "" {
		return nil
	}
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		return nil
	}
	// -U so the internal snapshot table is readable while the VM runs;
	// without it qemu-img cannot take the lock and the list silently
	// comes back empty.
	out, err := execCommand(qi, "info", "-U", "--output=json", disk).Output()
	if err != nil {
		return nil
	}
	var j struct {
		Snapshots []map[string]any `json:"snapshots"`
	}
	if json.Unmarshal(out, &j) != nil {
		return nil
	}
	var norm []map[string]any
	aliases := snapAliasRead(dir)
	for _, s := range j.Snapshots {
		e := map[string]any{
			"id":            s["id"],
			"name":          s["name"],
			"tag":           s["name"],
			"date":          num(s["date-sec"]) + num(s["date-nsec"])/1e9,
			"vm-state-size": num(s["vm-state-size"]),
			"type":          "internal",
		}
		if n, _ := s["name"].(string); n != "" && aliases[n] != "" {
			e["alias"] = aliases[n]
		}
		norm = append(norm, e)
	}
	return norm
}

// snapshotListJSON: qemu-img info --output=json snapshot table
// (schemas/v1/vm-snapshots.schema.json shape).
func snapshotListJSON(dir, vmName string) int {
	snaps := "[]"
	if arr := internalSnapshots(dir); arr != nil {
		b, _ := json.Marshal(arr)
		snaps = string(b)
	}
	okMap(map[string]any{"vm": vmName, "snapshots": json.RawMessage(snaps)})
	return 0
}

type snapMeta struct {
	ID        string `json:"id"`
	Tag       string `json:"tag"`
	File      string `json:"file"`
	Parent    string `json:"parent"`
	Desc      string `json:"desc"`
	Type      string `json:"type"`
	CreatedAt string `json:"createdAt"`
}

func snapMetaFile(dir string) string { return filepath.Join(dir, "snapshots.json") }

func snapMetaRead(dir string) []snapMeta {
	b, err := os.ReadFile(snapMetaFile(dir))
	if err != nil {
		return nil
	}
	var arr []snapMeta
	if err := json.Unmarshal(b, &arr); err != nil {
		// Corrupt metadata must not silently reset the snapshot
		// registry — preserve the bytes for manual recovery. Dry-run is
		// strictly no-write, so the preservation copy is reported but not
		// created there.
		if dryRun {
			fmt.Fprintf(os.Stderr, "WARNING: snapshots.json corrupt (%v) — preservation copy not written in dry-run\n", err)
		} else {
			os.WriteFile(snapMetaFile(dir)+".corrupt", b, 0o600)
			fmt.Fprintf(os.Stderr, "WARNING: snapshots.json corrupt (%v) — saved to .corrupt\n", err)
		}
		return nil
	}
	return arr
}

func snapMetaWrite(dir string, arr []snapMeta) error {
	tmp := snapMetaFile(dir) + ".tmp"
	if arr == nil {
		arr = []snapMeta{}
	}
	b, _ := json.Marshal(arr)
	if err := os.WriteFile(tmp, append(b, '\n'), 0644); err != nil {
		return fmt.Errorf("could not write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, snapMetaFile(dir)); err != nil {
		return fmt.Errorf("could not update %s: %w", snapMetaFile(dir), err)
	}
	return nil
}

func snapshotCreateExternal(dir, tag, desc, confPath string) int {
	if tag == "" {
		fmt.Fprintln(os.Stderr, "ERROR! No snapshot tag.")
		return 1
	}
	disk := confDisk(dir)
	if _, err := os.Stat(disk); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s not found.\n", disk)
		return 1
	}
	// STO-05: an external snapshot needs a -b backing chain, which
	// qemu-img cannot open on an encrypted image. Internal snapshots
	// (QEMU savevm) write inside the encrypted file and stay usable.
	if luksImgArgs(disk) != nil {
		die("SNAPSHOT_LUKS", "external snapshots are not supported on LUKS-encrypted disks — use backup, or an internal snapshot while running")
	}
	for _, s := range snapMetaRead(dir) {
		if s.Tag == tag {
			die("SNAPSHOT_CONFLICT", "external snapshot '"+tag+"' already exists")
		}
	}
	name := filepath.Base(dir)
	if c := vmConfPath(dir); c != "" {
		name = strings.TrimSuffix(filepath.Base(c), ".conf")
	}
	// tag lands in the overlay filename AND inside the conf's
	// disk_img="..." — allowlist a filename-safe charset.
	if !snapTagRe.MatchString(tag) {
		die("INVALID_ARGS", "snapshot tag must match [A-Za-z0-9._-]+")
	}
	overlay := filepath.Join(dir, name+"-"+tag+".qcow2")
	if _, err := os.Stat(overlay); err == nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s already exists.\n", overlay)
		return 1
	}
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		die("NO_QEMU_IMG", "qemu-img not found")
	}
	fmt_ := "qcow2"
	if f := confGet(dir, "disk_format"); f != "" {
		fmt_ = f
	}
	if dryRun {
		data := map[string]any{
			"snapshot": tag, "file": overlay, "parent": disk,
			"format": fmt_, "type": "external",
		}
		if desc != "" {
			data["desc"] = desc
		}
		return dryOK(data,
			" - Would create external snapshot '"+tag+"' -> "+overlay+" backed by "+disk,
			" - would repoint disk_img in the conf at the overlay and register the snapshot",
			" - no overlay was created and the conf was not modified")
	}
	if execCommand(qi, "create", "-f", "qcow2", "-b", disk, "-F", fmt_, overlay).Run() != nil {
		fmt.Fprintf(os.Stderr, "ERROR! qemu-img failed to create %s.\n", overlay)
		return 1
	}
	// Registry BEFORE the conf repoint: an interruption between the
	// two leaves a registered overlay the conf does not use (simply
	// re-apply) instead of an unregistered active overlay (the state
	// snapshot-verify's recovery path exists for).
	arr := snapMetaRead(dir)
	arr = append(arr, snapMeta{
		ID:        fmt.Sprintf("snap-%s-%d", time.Now().UTC().Format("20060102150405"), os.Getpid()),
		Tag:       tag,
		File:      overlay,
		Parent:    disk,
		Desc:      desc,
		Type:      "external",
		CreatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	})
	if err := snapMetaWrite(dir, arr); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! snapshot registry: %v\n", err)
		return 1
	}
	// Repoint the conf's disk_img at the overlay. Bash replaces the raw
	// conf value (often a relative path), not the resolved absolute one.
	if err := repointDiskImg(dir, confPath, overlay); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! conf repoint failed: %v — the snapshot is registered; switch onto it with 'snapshot apply %s'.\n", err, tag)
		return 1
	}
	// qe_event "vm.snapshot-external"
	vmEvent(dir, name, "vm.snapshot-external", map[string]any{"tag": tag, "file": overlay})
	infof(" - External snapshot '%s' -> %s (parent %s)\n", tag, overlay, disk)
	okMap(map[string]any{"snapshot": tag, "file": overlay, "parent": disk})
	return 0
}

// snapMetaFind: registry node by tag (external overlays only —
// internal qcow2 table entries live in internalSnapshots()).
func snapMetaFind(dir, tag string) *snapMeta {
	arr := snapMetaRead(dir)
	for i := range arr {
		if arr[i].Tag == tag {
			return &arr[i]
		}
	}
	return nil
}

// repointDiskImg: write disk_img="<file>" into the conf, replacing
// the recorded raw value — shared by fork/apply-external/create-external.
// The write is atomic (tmp+fsync+rename): a kill mid-restore must never
// tear the conf — that was the interrupted-restore corruption mode.
// Returns nil when the conf now carries the new value (or nothing
// needed changing); callers verify post-state regardless.
func repointDiskImg(dir, confPath, file string) error {
	if confPath == "" {
		return fmt.Errorf("no conf path")
	}
	raw := confGet(dir, "disk_img")
	if raw == "" {
		return fmt.Errorf("no disk_img in conf")
	}
	b, err := os.ReadFile(confPath)
	if err != nil {
		return fmt.Errorf("conf repoint read: %w", err)
	}
	old := `disk_img="` + raw + `"`
	if !strings.Contains(string(b), old) {
		return fmt.Errorf("disk_img value not found verbatim in conf")
	}
	nc := strings.Replace(string(b), old, `disk_img="`+file+`"`, 1)
	if err := atomicWriteFile(confPath, []byte(nc), 0o644); err != nil {
		return fmt.Errorf("conf repoint write: %w", err)
	}
	return nil
}

// snapshotApplyExternal: SNAP-04 branch switch — repoint disk_img at
// a registered external overlay so the VM resumes writing on that
// snapshot's state. The previous tip stays registered: nothing is
// destroyed, the branch is traversable both ways.
func snapshotApplyExternal(dir, tag, confPath string) int {
	node := snapMetaFind(dir, tag)
	if node == nil {
		fmt.Fprintf(os.Stderr, "ERROR! no snapshot '%s'.\n", tag)
		return 1
	}
	if _, err := os.Stat(node.File); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! snapshot overlay %s missing — run 'snapshot verify'.\n", node.File)
		return 1
	}
	cur := confGet(dir, "disk_img")
	if cur == node.File {
		infof(" - Already on snapshot '%s'.\n", tag)
		data := map[string]any{"applied": tag, "noop": true}
		if dryRun {
			data["dry"] = true
		}
		okMap(data)
		return 0
	}
	name := filepath.Base(dir)
	if c := vmConfPath(dir); c != "" {
		name = strings.TrimSuffix(filepath.Base(c), ".conf")
	}
	// Pre-verify: never switch the VM onto a broken chain — the user
	// would discover the corruption at next boot. The repair path is
	// snapshot-verify plus applying an intact branch.
	if brk := chainBreakReason(node.File); brk != "" {
		fmt.Fprintf(os.Stderr, "ERROR! snapshot '%s' chain broken: %s — run 'snapshot verify' and apply an intact branch.\n", tag, brk)
		return 1
	}
	if dryRun {
		return dryOK(map[string]any{
			"applied": tag, "file": node.File, "was": cur,
		},
			" - Would switch to branch '"+tag+"': disk_img "+cur+" -> "+node.File,
			" - the previous tip would stay registered; the conf was not modified")
	}
	if err := repointDiskImg(dir, confPath, node.File); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! conf repoint failed: %v — disk_img still points at the previous tip.\n", err)
		return 1
	}
	// Post-verify: the restore protocol does not trust the write —
	// re-read the conf and confirm the mutation actually landed.
	if got := confGet(dir, "disk_img"); got != node.File {
		fmt.Fprintf(os.Stderr, "ERROR! post-restore verification failed: conf disk_img reads %q, expected %q.\n", got, node.File)
		return 1
	}
	vmEvent(dir, name, "vm.snapshot-apply",
		map[string]any{"tag": tag, "file": node.File, "was": cur})
	infof(" - Switched to branch '%s' (%s); previous tip %s untouched.\n", tag, node.File, cur)
	okMap(map[string]any{"applied": tag, "file": node.File, "was": cur, "verified": true})
	return 0
}

// snapshotFork: SNAP-04 — branch a NEW overlay off any external
// snapshot node (not just the current disk tip) and switch onto it:
// qemu-img create -b <parent.file> + registry child + conf repoint.
// Internal-table snapshots cannot be fork parents — qcow2 exposes no
// backing pointer to a mid-table snapshot, so the honest route is
// apply→create rather than a hidden unsafe op.
func snapshotFork(dir, parentTag, newTag, confPath string) int {
	if !snapTagOk(newTag) {
		die("INVALID_ARGS", "snapshot tag must match [A-Za-z0-9._-]+ and not start with '-'")
	}
	name := filepath.Base(dir)
	if c := vmConfPath(dir); c != "" {
		name = strings.TrimSuffix(filepath.Base(c), ".conf")
	}
	if vmRunningDir(dir, name) {
		fmt.Fprintln(os.Stderr, " - ERROR! Stop "+name+" before forking snapshots.")
		return 1
	}
	node := snapMetaFind(dir, parentTag)
	if node == nil {
		for _, s := range internalSnapshots(dir) {
			if n, _ := s["name"].(string); n == parentTag {
				fmt.Fprintln(os.Stderr, "ERROR! cannot fork off an internal snapshot '"+parentTag+"' — apply it first, then 'snapshot create --external'.")
				return 1
			}
		}
		fmt.Fprintf(os.Stderr, "ERROR! no external snapshot '%s'.\n", parentTag)
		return 1
	}
	for _, s := range snapMetaRead(dir) {
		if s.Tag == newTag {
			die("SNAPSHOT_CONFLICT", "external snapshot '"+newTag+"' already exists")
		}
	}
	overlay := filepath.Join(dir, name+"-"+newTag+".qcow2")
	if _, err := os.Stat(overlay); err == nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s already exists.\n", overlay)
		return 1
	}
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		die("NO_QEMU_IMG", "qemu-img not found")
	}
	if dryRun {
		return dryOK(map[string]any{
			"snapshot": newTag, "parent": parentTag, "file": overlay, "parentFile": node.File,
		},
			" - Would fork branch '"+newTag+"' off '"+parentTag+"' -> "+overlay,
			" - would repoint disk_img at the fork and register it; nothing was created")
	}
	if execCommand(qi, "create", "-f", "qcow2", "-b", node.File, "-F", "qcow2", overlay).Run() != nil {
		fmt.Fprintf(os.Stderr, "ERROR! qemu-img failed to fork %s off %s.\n", overlay, node.File)
		return 1
	}
	arr := snapMetaRead(dir)
	arr = append(arr, snapMeta{
		ID:        fmt.Sprintf("snap-%s-%d", time.Now().UTC().Format("20060102150405"), os.Getpid()),
		Tag:       newTag,
		File:      overlay,
		Parent:    node.File,
		Type:      "external",
		CreatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	})
	if err := snapMetaWrite(dir, arr); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! snapshot registry: %v\n", err)
		return 1
	}
	if err := repointDiskImg(dir, confPath, overlay); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! conf repoint failed: %v — the fork is registered; switch onto it with 'snapshot apply %s'.\n", err, newTag)
		return 1
	}
	vmEvent(dir, name, "vm.snapshot-fork",
		map[string]any{"tag": newTag, "parent": parentTag, "file": overlay})
	infof(" - Forked branch '%s' off '%s' -> %s (now active).\n", newTag, parentTag, overlay)
	okMap(map[string]any{"snapshot": newTag, "parent": parentTag, "file": overlay})
	return 0
}

// snapshotExport: SNAP-07 — materialise a snapshot as a standalone VM.
// External (registry) snapshots flatten the whole backing chain via
// `qemu-img convert`; internal qcow2 table snapshots use `convert -l`.
// The target dir gets a fresh disk.qcow2 + a copy of the conf with
// disk_img repointed. The VM must be stopped — converting a live
// chain reads half-written data.
//
// SNAP-06: --linked keeps the external snapshot file as the qcow2
// backing instead of flattening — cheap, but the new VM depends on
// the source snapshot file staying put. Internal snapshots live in
// the source disk's own table: there is no file to back onto, so
// linked is refused rather than silently flattening.
func snapshotExport(dir, tag, destDir string, linked bool) int {
	if tag == "" || destDir == "" {
		die("INVALID_ARGS", "snapshot-export needs a tag and a target directory")
	}
	name := filepath.Base(dir)
	if c := vmConfPath(dir); c != "" {
		name = strings.TrimSuffix(filepath.Base(c), ".conf")
	}
	if vmRunningDir(dir, name) {
		fmt.Fprintln(os.Stderr, " - ERROR! Stop "+name+" before exporting snapshots.")
		return 1
	}
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		die("NO_QEMU_IMG", "qemu-img not found")
	}
	absDest, _ := filepath.Abs(destDir)
	if fi, err := os.Stat(absDest); err == nil && fi.IsDir() {
		if ents, _ := os.ReadDir(absDest); len(ents) > 0 {
			die("SNAPSHOT_CONFLICT", "target directory '"+absDest+"' is not empty")
		}
	}
	// Resolve the source: external registry first, then the internal
	// qcow2 snapshot table.
	var conv *exec.Cmd
	src := ""
	for _, s := range snapMetaRead(dir) {
		if s.Tag == tag {
			if _, err := os.Stat(s.File); err != nil {
				die("NOT_FOUND", "snapshot overlay '"+s.File+"' is missing")
			}
			src = s.File
			if linked {
				conv = execCommand(qi, "create", "-f", "qcow2",
					"-b", s.File, "-F", "qcow2", "")
			} else {
				conv = execCommand(qi, "convert", "-O", "qcow2", s.File, "")
			}
			break
		}
	}
	if src == "" {
		found := false
		for _, s := range internalSnapshots(dir) {
			if n, _ := s["name"].(string); n == tag {
				found = true
				break
			}
		}
		if !found {
			die("NOT_FOUND", "no snapshot '"+tag+"' (external or internal)")
		}
		if linked {
			die("INVALID_ARGS",
				"--linked needs an external (file) snapshot — '"+tag+"' lives inside the disk's snapshot table; export it fully or use snapshot-fork")
		}
		disk := confDisk(dir)
		if disk == "" {
			die("NO_DISK", "no disk_img in "+dir)
		}
		src = disk + " (internal snapshot " + tag + ")"
		conv = execCommand(qi, "convert", "-O", "qcow2", "-l", tag, disk, "")
	}
	dstDisk := filepath.Join(absDest, name+"-"+tag+".qcow2")
	if dryRun {
		mode := "flattened"
		if linked {
			mode = "linked"
		}
		data := map[string]any{
			"exported": tag, "dest": absDest, "source": src,
			"linked": linked, "mode": mode, "targetDisk": dstDisk,
		}
		lines := []string{
			" - Would export snapshot '" + tag + "' from " + src + " -> " + dstDisk + " (" + mode + ")",
		}
		if _, err := os.Stat(absDest); err != nil {
			data["createDir"] = absDest
			lines = append(lines, " - target directory "+absDest+" would be created")
		}
		lines = append(lines,
			" - would copy the conf with disk_img repointed; nothing was converted or written")
		return dryOK(data, lines...)
	}
	if err := os.MkdirAll(absDest, 0o755); err != nil {
		die("EXPORT_FAILED", "cannot create "+absDest+": "+err.Error())
	}
	conv.Args[len(conv.Args)-1] = dstDisk
	fmt.Printf(" - Exporting '%s' from %s -> %s\n", tag, src, dstDisk)
	conv.Stdout, conv.Stderr = os.Stdout, os.Stderr
	if err := conv.Run(); err != nil {
		os.RemoveAll(absDest)
		die("EXPORT_FAILED", "qemu-img convert failed")
	}
	// Conf copy: same VM identity, disk_img repointed, no iso/shortcuts.
	if cp := vmConfPath(dir); cp != "" {
		if b, err := os.ReadFile(cp); err == nil {
			nc := strings.Replace(
				string(b),
				`disk_img="`+confGet(dir, "disk_img")+`"`,
				`disk_img="`+dstDisk+`"`,
				1,
			)
			dstConf := filepath.Join(absDest, filepath.Base(absDest)+".conf")
			if err := os.WriteFile(dstConf, []byte(nc), 0o644); err != nil {
				fmt.Fprintf(os.Stderr, "WARNING: conf copy failed: %v\n", err)
			}
		}
	}
	vmEvent(dir, name, "vm.snapshot-export", map[string]any{"tag": tag, "dest": absDest})
	infof(" - Snapshot '%s' exported to %s\n", tag, absDest)
	okMap(map[string]any{"exported": tag, "dest": absDest})
	return 0
}

// snapshotTree: render the overlay chain from metadata.
func snapshotTree(dir string) int {
	arr := snapMetaRead(dir)
	disk := confDisk(dir)
	if outputJSON {
		b, _ := json.Marshal(arr)
		okMap(map[string]any{"active": disk, "snapshots": json.RawMessage(b)})
		return 0
	}
	name := filepath.Base(dir)
	if c := vmConfPath(dir); c != "" {
		name = strings.TrimSuffix(filepath.Base(c), ".conf")
	}
	infof("Snapshot chain for %s (active: %s):\n", name, disk)
	for _, s := range arr {
		infof(" - %s\n   %s <- %s\n", s.Tag, s.File, s.Parent)
	}
	if len(arr) == 0 {
		info(" - (no external snapshots)")
	}
	return 0
}

// snapshotVerify: every registered overlay must exist and its
// qemu-img backing must match the recorded parent.
func snapshotVerify(dir string) int {
	rc := 0
	arr := snapMetaRead(dir)
	// SNAP-04 graph checks: two nodes must never share one overlay
	// file (a rebase would silently corrupt both), and no backing
	// chain may loop back on itself.
	seen := map[string]string{}
	for _, s := range arr {
		if prev, dup := seen[s.File]; dup {
			fmt.Fprintf(os.Stderr, "ERROR! snapshots '%s' and '%s' share overlay %s.\n", prev, s.Tag, s.File)
			rc = 1
		}
		seen[s.File] = s.Tag
	}
	for _, s := range arr {
		if _, err := os.Stat(s.File); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR! Snapshot overlay %s missing.\n", s.File)
			rc = 1
			continue
		}
		if s.Parent != "" {
			out, err := execCommand("qemu-img", "info", "-U", s.File).Output()
			actual := ""
			if err == nil {
				for _, l := range strings.Split(string(out), "\n") {
					if strings.HasPrefix(l, "backing file: ") {
						actual = strings.TrimPrefix(l, "backing file: ")
					}
				}
			}
			if actual != s.Parent {
				fmt.Fprintf(os.Stderr, "ERROR! %s backs %s, expected %s.\n", s.File, actual, s.Parent)
				rc = 1
			}
		}
		// Cycle walk: follow recorded Parent links; a node that
		// reaches itself means the graph is corrupt, not just stale.
		visited := map[string]bool{s.Tag: true}
		cur := s
		for cur.Parent != "" {
			pn := ""
			for _, o := range arr {
				if o.File == cur.Parent {
					pn = o.Tag
					break
				}
			}
			if pn == "" {
				break // parent is the base disk or unregistered — chain end
			}
			if visited[pn] {
				fmt.Fprintf(os.Stderr, "ERROR! snapshot graph cycle: '%s' reaches '%s' again.\n", s.Tag, pn)
				rc = 1
				break
			}
			visited[pn] = true
			for i := range arr {
				if arr[i].Tag == pn {
					cur = arr[i]
				}
			}
		}
	}
	// SNAP-01: alias records pointing at internal snapshots that no
	// longer exist (deleted via qemu-img, image replaced) are orphan
	// metadata — detect and prune them here.
	live := map[string]bool{}
	for _, s := range internalSnapshots(dir) {
		if n, _ := s["name"].(string); n != "" {
			live[n] = true
		}
	}
	wouldPrune := []string{}
	if m := snapAliasRead(dir); m != nil {
		var orphans []string
		for tag, alias := range m {
			if !live[tag] {
				orphans = append(orphans, fmt.Sprintf("%s→%s", tag, alias))
				if !dryRun {
					delete(m, tag)
				}
			}
		}
		if len(orphans) > 0 {
			sort.Strings(orphans)
			if dryRun {
				wouldPrune = orphans
			} else {
				if err := snapAliasWrite(dir, m); err != nil {
					fmt.Fprintf(os.Stderr, "WARNING: could not write snapshot aliases: %v\n", err)
				}
				fmt.Fprintf(os.Stderr, " - NOTE! Pruned %d orphan snapshot alias(es): %s\n",
					len(orphans), strings.Join(orphans, ", "))
			}
		}
	}
	// Interrupted-restore detection: where does the conf tip point
	// right now? A restore killed mid-flight leaves the tip missing,
	// unreadable, on a broken chain, or on an overlay the registry
	// never recorded (create-external killed before registration in
	// older versions). Each state has a distinct recovery.
	confTip := confDisk(dir)
	var tipRecovery []string
	if confTip != "" {
		_, statErr := os.Stat(confTip)
		backing, parseErr := backingOf(confTip)
		chainBrk := ""
		parseable := parseErr == nil
		if parseable {
			chainBrk = chainBreakReason(confTip)
		}
		registered := !tipRegistrationNeeded(arr, confTip, backing)
		state := classifyTip(statErr == nil, parseable, chainBrk, registered)
		switch state {
		case tipMissing:
			fmt.Fprintf(os.Stderr, "ERROR! conf disk_img %s does not exist — interrupted restore or manual deletion.\n", confTip)
			rc = 1
		case tipUnreadable:
			fmt.Fprintf(os.Stderr, "ERROR! conf disk_img %s is unreadable — qemu-img cannot parse it; corruption suspected.\n", confTip)
			rc = 1
		case tipBrokenChain:
			fmt.Fprintf(os.Stderr, "ERROR! conf disk_img chain broken: %s.\n", chainBrk)
			rc = 1
		case tipUnregistered:
			// Recoverable: the qcow2 header carries the parent — the
			// registration is fully reconstructable, same spirit as
			// the orphan-alias prune above.
			parent := resolveBacking(confTip, backing)
			tag := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(confTip), filepath.Base(dir)+"-"), ".qcow2")
			if tag == "" || tag == filepath.Base(confTip) {
				tag = "recovered-" + strings.TrimSuffix(filepath.Base(confTip), ".qcow2")
			}
			if snapMetaFind(dir, tag) != nil {
				tag = tag + "-recovered"
			}
			if dryRun {
				fmt.Fprintf(os.Stderr, " - NOTE! active overlay %s is unregistered — would recover registration as '%s' (parent %s).\n", confTip, tag, parent)
				tipRecovery = append(tipRecovery, tag)
			} else {
				arr = append(arr, snapMeta{
					ID:        fmt.Sprintf("snap-recovered-%d", os.Getpid()),
					Tag:       tag,
					File:      confTip,
					Parent:    parent,
					Desc:      "recovered by snapshot verify — active overlay was unregistered",
					Type:      "external",
					CreatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
				})
				if err := snapMetaWrite(dir, arr); err != nil {
					fmt.Fprintf(os.Stderr, "ERROR! could not write recovered registration: %v\n", err)
					rc = 1
				} else {
					fmt.Fprintf(os.Stderr, " - NOTE! recovered registration of active overlay %s as '%s' (parent %s).\n", confTip, tag, parent)
				}
			}
		}
		if state == tipMissing || state == tipUnreadable || state == tipBrokenChain {
			// Recovery guidance: list registered branches whose chain
			// is intact — applying any of them is the supported repair.
			var intact []string
			for _, s := range arr {
				if chainBreakReason(s.File) == "" {
					intact = append(intact, s.Tag)
				}
			}
			if len(intact) > 0 {
				sort.Strings(intact)
				fmt.Fprintf(os.Stderr, " - Recovery: apply an intact branch — quickemu --vm <conf> --snapshot-apply <%s>\n", strings.Join(intact, "|"))
			} else {
				fmt.Fprintf(os.Stderr, " - Recovery: no intact registered branch — restore the disk from backup.\n")
			}
		}
	}
	// Orphan scan: image files no conf, registry entry or backing
	// chain references — dead weight from interrupted creates or
	// manual surgery. Informational: deletion is the user's call.
	var orphanImgs []string
	if confTip != "" {
		ref := referencedImageSet(dir, arr, confTip)
		var present []string
		for _, p := range dirImageFiles(dir) {
			if abs, err := filepath.Abs(p); err == nil {
				present = append(present, abs)
			}
		}
		refAbs := map[string]bool{}
		for k := range ref {
			if abs, err := filepath.Abs(k); err == nil {
				refAbs[abs] = true
			}
		}
		orphanImgs = classifyOrphanImages(present, refAbs)
		for _, o := range orphanImgs {
			fmt.Fprintf(os.Stderr, " - NOTE! orphan image %s — referenced by no conf, registry entry or chain; inspect with qemu-img info and delete manually if unwanted.\n", o)
		}
	}
	if rc == 0 {
		data := map[string]any{"verified": true}
		lines := []string{" - Snapshot chain verified."}
		if len(wouldPrune) > 0 {
			data["wouldPruneAliases"] = wouldPrune
			lines = append(lines, fmt.Sprintf(" - NOTE! Would prune %d orphan snapshot alias(es): %s",
				len(wouldPrune), strings.Join(wouldPrune, ", ")))
		}
		if len(tipRecovery) > 0 {
			data["wouldRecoverTip"] = tipRecovery
		}
		if len(orphanImgs) > 0 {
			data["orphanImages"] = orphanImgs
		}
		if dryRun {
			return dryOK(data, lines...)
		}
		info(" - Snapshot chain verified.")
		okMap(data)
	}
	return rc
}

// snapshotConsolidate: commit a leaf overlay into its parent and
// remove the metadata node (snapshot_consolidate parity).
func snapshotConsolidate(dir, tag string) int {
	if tag == "" {
		fmt.Fprintln(os.Stderr, "ERROR! 'snapshot consolidate' needs a tag.")
		return 1
	}
	arr := snapMetaRead(dir)
	var node *snapMeta
	for i := range arr {
		if arr[i].Tag == tag {
			node = &arr[i]
		}
	}
	if node == nil {
		die("SNAPSHOT_CONFLICT", "external snapshot '"+tag+"' not found")
	}
	// The registry records the backing FILE in Parent, not the parent
	// tag — the leaf check must compare against node.File or it never
	// bites, and committing a mid-chain overlay orphans its children.
	for i := range arr {
		if arr[i].Tag != tag && arr[i].Parent == node.File {
			die("SNAPSHOT_CONFLICT", "'"+tag+"' has children — consolidate leaves only")
		}
	}
	// snapshots.json is untrusted content: the recorded file reaches
	// qemu-img commit and os.Remove — it must stay inside the VM dir.
	absDir, _ := filepath.Abs(dir)
	abs, aerr := filepath.Abs(node.File)
	if aerr != nil || abs != filepath.Join(absDir, filepath.Base(abs)) {
		die("SNAPSHOT_CONFLICT", "external snapshot '"+tag+"' points outside the VM dir")
	}
	// qemu-img commit on a live chain corrupts the backing file —
	// same guard as the internal snapshot ops.
	vmStoppedOrDie(dir, "consolidating snapshots")
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		die("NO_QEMU_IMG", "qemu-img not found")
	}
	if dryRun {
		return dryOK(map[string]any{
			"consolidated": tag, "into": node.Parent, "file": node.File,
		},
			" - Would commit overlay "+node.File+" into "+node.Parent+" and remove it",
			" - the snapshot registry would drop '"+tag+"'; nothing was committed or removed")
	}
	if execCommand(qi, "commit", node.File).Run() != nil {
		die("CONSOLIDATE_FAILED", "qemu-img commit failed")
	}
	os.Remove(node.File)
	var rest []snapMeta
	for _, s := range arr {
		if s.Tag != tag {
			rest = append(rest, s)
		}
	}
	if err := snapMetaWrite(dir, rest); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! snapshot registry: %v\n", err)
		return 1
	}
	// qe_event "vm.snapshot-consolidate" {tag, into}
	cname := filepath.Base(dir)
	if c := vmConfPath(dir); c != "" {
		cname = strings.TrimSuffix(filepath.Base(c), ".conf")
	}
	vmEvent(dir, cname, "vm.snapshot-consolidate",
		map[string]any{"tag": tag, "into": node.Parent})
	infof(" - Consolidated '%s' into %s.\n", tag, node.Parent)
	okMap(map[string]any{"consolidated": tag, "into": node.Parent})
	return 0
}

// SNAP-01 alias store lives in qelib (shared with quickemu-cli's
// live delvm/loadvm paths) — thin local delegates keep call sites
// readable. The technical tag stays authoritative everywhere
// qemu-img/QMP is invoked; the alias is display+lookup sugar.
func snapAliasRead(dir string) map[string]string { return qelib.SnapAliasRead(dir) }

func snapAliasWrite(dir string, m map[string]string) error {
	return qelib.SnapAliasWrite(dir, m)
}

func snapAliasResolve(dir, tagOrAlias string) string {
	return qelib.SnapAliasResolve(dir, tagOrAlias)
}

// snapshotRename renames an external (registry) snapshot: the tag
// lands in the overlay filename (<vm>-<tag>.qcow2), so a rename is
// file move + metadata update + rebase of any child overlay that
// backed onto the old name + conf repoint if the renamed overlay is
// the active disk_img. Internal qcow2 snapshots carry their name in
// the snapshot table — qemu-img cannot rename them, so the rename
// is recorded as a visible alias (SNAP-01) instead of refusing.
func snapshotRename(dir, tag, newTag string) int {
	if !snapTagOk(newTag) {
		die("INVALID_ARGS", "snapshot tag must match [A-Za-z0-9._-]+ and not start with '-'")
	}
	name := filepath.Base(dir)
	if c := vmConfPath(dir); c != "" {
		name = strings.TrimSuffix(filepath.Base(c), ".conf")
	}
	if vmRunningDir(dir, name) {
		fmt.Fprintln(os.Stderr, " - ERROR! Stop "+name+" before renaming snapshots.")
		return 1
	}
	arr := snapMetaRead(dir)
	idx := -1
	for i, s := range arr {
		if s.Tag == tag {
			idx = i
		}
		if s.Tag == newTag {
			fmt.Fprintf(os.Stderr, "ERROR! snapshot '%s' already exists.\n", newTag)
			return 1
		}
	}
	if idx < 0 {
		// Internal-table snapshots: qcow2 cannot rename the stored
		// tag, so record a visible alias instead (SNAP-01). The alias
		// also guards against colliding with an existing tag/alias.
		for _, s := range internalSnapshots(dir) {
			if n, _ := s["name"].(string); n == tag {
				for at, al := range snapAliasRead(dir) {
					if at != tag && (at == newTag || al == newTag) {
						fmt.Fprintf(os.Stderr, "ERROR! snapshot '%s' already exists.\n", newTag)
						return 1
					}
				}
				if dryRun {
					return dryOK(map[string]any{
						"tag": tag, "alias": newTag, "internal": true,
					},
						" - Would record alias '"+newTag+"' for internal snapshot '"+tag+"' (qcow2 table tags cannot be renamed)",
						" - no alias file was written")
				}
				m := snapAliasRead(dir)
				if m == nil {
					m = map[string]string{}
				}
				m[tag] = newTag
				if err := snapAliasWrite(dir, m); err != nil {
					fmt.Fprintf(os.Stderr, "WARNING: could not write snapshot aliases: %v\n", err)
				}
				vmEvent(dir, name, "vm.snapshot-alias",
					map[string]any{"tag": tag, "alias": newTag})
				infof(" - Snapshot '%s' visible as '%s' (internal tag unchanged)\n", tag, newTag)
				okMap(map[string]any{"tag": tag, "alias": newTag})
				return 0
			}
		}
		fmt.Fprintf(os.Stderr, "ERROR! no snapshot '%s'.\n", tag)
		return 1
	}
	old := arr[idx]
	newFile := filepath.Join(dir, name+"-"+newTag+".qcow2")
	if _, err := os.Stat(newFile); err == nil {
		fmt.Fprintf(os.Stderr, "ERROR! %s already exists.\n", newFile)
		return 1
	}
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		die("NO_QEMU_IMG", "qemu-img not found")
	}
	if dryRun {
		var children []string
		for _, s := range arr {
			if s.Parent == old.File {
				children = append(children, s.Tag)
			}
		}
		if children == nil {
			children = []string{}
		}
		data := map[string]any{
			"renamed": tag, "to": newTag, "file": old.File, "targetFile": newFile,
			"rebaseChildren": children,
		}
		lines := []string{
			" - Would rename snapshot '" + tag + "' -> '" + newTag + "'",
			" - would move " + old.File + " -> " + newFile,
		}
		for _, c := range children {
			lines = append(lines, " - would rebase child '"+c+"' onto the new name")
		}
		lines = append(lines, " - no overlay was moved or rebased")
		return dryOK(data, lines...)
	}
	// Rebase children first — while the parent still has its old name.
	for i, s := range arr {
		if s.Parent != old.File {
			continue
		}
		if execCommand(qi, "rebase", "-u", "-b", newFile, "-F", "qcow2", s.File).Run() != nil {
			fmt.Fprintf(os.Stderr, "ERROR! could not rebase child %s.\n", s.File)
			return 1
		}
		arr[i].Parent = newFile
	}
	if err := os.Rename(old.File, newFile); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! could not rename %s: %v.\n", old.File, err)
		return 1
	}
	arr[idx].Tag = newTag
	arr[idx].File = newFile
	// Conf repoint when the renamed overlay is the active disk.
	if cp := vmConfPath(dir); cp != "" {
		if raw := confGet(dir, "disk_img"); raw == old.File || raw == filepath.Base(old.File) {
			if b, err := os.ReadFile(cp); err == nil {
				nc := strings.Replace(string(b), `disk_img="`+raw+`"`, `disk_img="`+newFile+`"`, 1)
				if err := os.WriteFile(cp, []byte(nc), 0644); err != nil {
					fmt.Fprintf(os.Stderr, "WARNING: conf repoint failed: %v\n", err)
				}
			}
		}
	}
	if err := snapMetaWrite(dir, arr); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR! snapshot registry: %v\n", err)
		return 1
	}
	vmEvent(dir, name, "vm.snapshot-rename", map[string]any{"from": tag, "to": newTag})
	infof(" - Renamed snapshot '%s' -> '%s'\n", tag, newTag)
	okMap(map[string]any{"renamed": tag, "to": newTag, "file": newFile})
	return 0
}
