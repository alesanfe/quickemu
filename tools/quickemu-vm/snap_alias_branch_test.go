// snap_alias_branch_test.go — SNAP-01 alias layer + SNAP-04 branch ops:
// internal-rename→alias, alias resolution, orphan pruning, external
// fork/apply (branch switch) and graph verification.
package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// internalTableJSON makes the fake qemu-img answer an internal
// snapshot table for `info --output=json`.
const internalTableJSON = `{"snapshots":[{"id":"1","name":"snap1","date-sec":1,"date-nsec":0,"vm-state-size":0}]}`

// --- SNAP-01: rename on an internal snapshot writes an alias ---

func TestSnapshotRenameInternalWritesAlias(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	fakeQemuImg(t, internalTableJSON)
	dir, _, _ := mkVM3(t)

	if rc := snapshotRename(dir, "snap1", "clean-boot"); rc != 0 {
		t.Fatalf("rename internal rc=%d", rc)
	}
	if got := snapAliasRead(dir)["snap1"]; got != "clean-boot" {
		t.Fatalf("alias not written: %v", snapAliasRead(dir))
	}
	// JSON list annotates the alias next to the technical tag.
	snaps := internalSnapshots(dir)
	if len(snaps) != 1 || snaps[0]["alias"] != "clean-boot" || snaps[0]["tag"] != "snap1" {
		t.Fatalf("list annotation %+v", snaps)
	}
	// Unknown tag still errors.
	if rc := snapshotRename(dir, "ghost", "x"); rc != 1 {
		t.Fatalf("unknown tag rc=%d", rc)
	}
}

func TestSnapAliasResolution(t *testing.T) {
	dir := t.TempDir()
	snapAliasWrite(dir, map[string]string{"snap1": "visible-name"})
	if got := snapAliasResolve(dir, "visible-name"); got != "snap1" {
		t.Fatalf("alias resolve got %q", got)
	}
	if got := snapAliasResolve(dir, "snap1"); got != "snap1" {
		t.Fatalf("tag passthrough got %q", got)
	}
	if got := snapAliasResolve(dir, "unknown"); got != "unknown" {
		t.Fatalf("unknown passthrough got %q", got)
	}
}

func TestSnapshotVerifyPrunesOrphanAliases(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	fakeQemuImg(t, internalTableJSON)
	dir, _, _ := mkVM3(t)
	snapAliasWrite(dir, map[string]string{
		"snap1": "live-alias",
		"ghost": "orphan-alias",
	})
	if rc := snapshotVerify(dir); rc != 0 {
		t.Fatalf("verify rc=%d", rc)
	}
	m := snapAliasRead(dir)
	if m["snap1"] != "live-alias" {
		t.Fatalf("live alias pruned wrongly: %v", m)
	}
	if _, gone := m["ghost"]; gone {
		t.Fatalf("orphan alias not pruned: %v", m)
	}
}

// --- SNAP-04: fork + apply-external + graph verify ---

func TestSnapshotForkCreatesSiblingBranch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	fakeQemuImg(t, "image: x\nbacking file: \n")
	dir, conf, _ := mkVM3(t)

	if rc := snapshotCreateExternal(dir, "base", "", conf); rc != 0 {
		t.Fatalf("create rc=%d", rc)
	}
	if rc := snapshotFork(dir, "base", "branch-b", conf); rc != 0 {
		t.Fatalf("fork rc=%d", rc)
	}
	meta := snapMetaRead(dir)
	if len(meta) != 2 || meta[1].Tag != "branch-b" {
		t.Fatalf("meta %+v", meta)
	}
	// The fork backs onto base's overlay file — a real branch.
	baseFile := meta[0].File
	if meta[1].Parent != baseFile {
		t.Fatalf("fork parent %q, want %q", meta[1].Parent, baseFile)
	}
	// Conf switched onto the new branch.
	b, _ := os.ReadFile(conf)
	if !strings.Contains(string(b), meta[1].File) {
		t.Fatalf("conf not repointed to fork: %s", b)
	}
	// Fork a second sibling off the same parent → tree has 2 children.
	if rc := snapshotFork(dir, "base", "branch-c", conf); rc != 0 {
		t.Fatalf("fork2 rc=%d", rc)
	}
	meta = snapMetaRead(dir)
	kids := 0
	for _, m := range meta {
		if m.Parent == baseFile {
			kids++
		}
	}
	if kids != 2 {
		t.Fatalf("sibling branches=%d want 2: %+v", kids, meta)
	}
}

func TestSnapshotForkRejectsInternalParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	fakeQemuImg(t, internalTableJSON)
	dir, conf, _ := mkVM3(t)
	// 'snap1' only exists in the internal table — fork must refuse.
	if rc := snapshotFork(dir, "snap1", "b1", conf); rc != 1 {
		t.Fatalf("internal-parent fork rc=%d", rc)
	}
	if rc := snapshotFork(dir, "ghost", "b1", conf); rc != 1 {
		t.Fatalf("missing-parent fork rc=%d", rc)
	}
}

func TestSnapshotApplyExternalSwitchesBranch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	fakeQemuImg(t, "image: x\n")
	dir, conf, _ := mkVM3(t)
	if rc := snapshotCreateExternal(dir, "a", "", conf); rc != 0 {
		t.Fatalf("create rc=%d", rc)
	}
	if rc := snapshotFork(dir, "a", "b", conf); rc != 0 {
		t.Fatalf("fork rc=%d", rc)
	}
	// The fake qemu-img exits 0 without materialising the overlays —
	// apply stats the node file, so create them like a real run would.
	for _, m := range snapMetaRead(dir) {
		os.WriteFile(m.File, []byte("o"), 0o600)
	}
	// Now on branch 'b'; apply 'a' switches back — previous tip kept.
	if rc := snapshotApplyExternal(dir, "a", conf); rc != 0 {
		t.Fatalf("apply external rc=%d", rc)
	}
	b, _ := os.ReadFile(conf)
	want := snapMetaRead(dir)[0].File
	if !strings.Contains(string(b), want) {
		t.Fatalf("conf not switched to a's overlay: %s", b)
	}
	// Idempotent: applying the current branch is a noop, not an error.
	if rc := snapshotApplyExternal(dir, "a", conf); rc != 0 {
		t.Fatalf("apply current rc=%d", rc)
	}
	// Missing overlay → error, no repoint.
	os.Remove(want)
	if rc := snapshotApplyExternal(dir, "a", conf); rc != 1 {
		t.Fatalf("apply missing-overlay rc=%d", rc)
	}
}

func TestSnapshotVerifyGraphChecks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	fakeQemuImg(t, "image: x\n")
	dir, _, _ := mkVM3(t)
	f1 := filepath.Join(dir, "one.qcow2")
	f2 := filepath.Join(dir, "two.qcow2")
	os.WriteFile(f1, []byte("o"), 0o600)
	os.WriteFile(f2, []byte("o"), 0o600)

	// Shared overlay file → error.
	snapMetaWrite(dir, []snapMeta{
		{Tag: "s1", File: f1, Parent: ""},
		{Tag: "s2", File: f1, Parent: ""},
	})
	if rc := snapshotVerify(dir); rc != 1 {
		t.Fatalf("shared-file verify rc=%d", rc)
	}

	// Cycle: s1 backs onto s2's file, s2 backs onto s1's.
	snapMetaWrite(dir, []snapMeta{
		{Tag: "s1", File: f1, Parent: f2},
		{Tag: "s2", File: f2, Parent: f1},
	})
	if rc := snapshotVerify(dir); rc != 1 {
		t.Fatalf("cycle verify rc=%d", rc)
	}

	// Clean chain → pass.
	snapMetaWrite(dir, []snapMeta{
		{Tag: "s1", File: f1, Parent: f2},
		{Tag: "s2", File: f2, Parent: ""},
	})
	// s1's real backing must match recorded parent — fake prints no
	// 'backing file:' line → actual "" vs recorded f2 → mismatch.
	if rc := snapshotVerify(dir); rc != 1 {
		t.Fatalf("backing-mismatch verify rc=%d", rc)
	}
	snapMetaWrite(dir, []snapMeta{
		{Tag: "s1", File: f1, Parent: ""},
		{Tag: "s2", File: f2, Parent: ""},
	})
	if rc := snapshotVerify(dir); rc != 0 {
		t.Fatalf("clean verify rc=%d", rc)
	}
}

// TestSnapshotOpArgvContract pins the argv convention that bit once
// already: op handlers receive the full argv, op-specific args live
// at args[2:].
func TestSnapshotOpArgvContract(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	fakeQemuImg(t, "image: x\n")
	dir, conf, _ := mkVM3(t)
	if rc := snapshotCreateExternal(dir, "p", "", conf); rc != 0 {
		t.Fatalf("create rc=%d", rc)
	}
	argv := []string{"snapshot-fork", dir, "p", "q"}
	h := vmOps["snapshot-fork"]
	if rc := h(dir, argv); rc != 0 {
		t.Fatalf("fork via op table rc=%d", rc)
	}
	if meta := snapMetaRead(dir); len(meta) != 2 || meta[1].Tag != "q" {
		t.Fatalf("fork via argv %+v", meta)
	}
}

func TestSnapMetaFindAndRepoint(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	fakeQemuImg(t, "image: x\n")
	dir, conf, disk := mkVM3(t)
	if rc := snapshotCreateExternal(dir, "x1", "", conf); rc != 0 {
		t.Fatalf("create rc=%d", rc)
	}
	n := snapMetaFind(dir, "x1")
	if n == nil || n.Tag != "x1" {
		t.Fatalf("find %+v", n)
	}
	if snapMetaFind(dir, "nope") != nil {
		t.Fatal("find ghost should be nil")
	}
	// repointDiskImg replaces the raw conf value.
	repointDiskImg(dir, conf, disk)
	b, _ := os.ReadFile(conf)
	if !strings.Contains(string(b), `disk_img="`+disk+`"`) {
		t.Fatalf("repoint: %s", b)
	}
}

// TestQemuImgReadPathsUseForceShare: the -U regression guard — the
// read paths (info/snapshot -l) must pass force-share so a running
// VM's disk stays readable. The fake fails unless -U is present.
func TestQemuImgReadPathsUseForceShare(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	stub := t.TempDir()
	os.WriteFile(filepath.Join(stub, "qemu-img"), []byte(`#!/bin/sh
case "$*" in
  *-U*) ;;
  *) echo "missing -U: $*" >&2; exit 1 ;;
esac
if [ "$1" = "info" ]; then
  printf '%s' "$QIMG_INFO"
elif [ "$1" = "snapshot" ]; then
  printf 'ID        TAG\n1         s1\n'
fi
exit 0
`), 0o755)
	t.Setenv("PATH", stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("QIMG_INFO", `{"snapshots":[{"id":"1","name":"s1","date-sec":1,"date-nsec":0,"vm-state-size":0}]}`)

	dir, _, disk := mkVM3(t)
	if snaps := internalSnapshots(dir); len(snaps) != 1 {
		t.Fatalf("internalSnapshots without -U returned %v", snaps)
	}
	if !snapTagExists(disk, "s1") {
		t.Fatal("snapTagExists must pass -U to `snapshot -l`")
	}
}

// TestSnapshotOpAliasWiring: runSnapshotOp resolves the visible alias
// to the technical tag before qemu-img sees it — the fake records
// every `snapshot -d` argv to prove the table name is what QEMU gets.
func TestSnapshotOpAliasWiring(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	stub := t.TempDir()
	os.WriteFile(filepath.Join(stub, "qemu-img"), []byte(`#!/bin/sh
case "$*" in
  "info -U --output=json"*) printf '%s' "$QIMG_INFO" ;;
  "snapshot -l -U"*) printf 'ID        TAG\n1         snap1\n' ;;
  "snapshot -q -d "*) echo "$*" >> "$QIMG_LOG" ;;
esac
exit 0
`), 0o755)
	t.Setenv("PATH", stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("QIMG_INFO", `{"snapshots":[{"id":"1","name":"snap1","date-sec":1,"date-nsec":0,"vm-state-size":0}]}`)
	log := filepath.Join(t.TempDir(), "qimg.log")
	t.Setenv("QIMG_LOG", log)

	dir, _, _ := mkVM3(t)
	snapAliasWrite(dir, map[string]string{"snap1": "visible-name"})
	if got := snapAliasResolve(dir, "visible-name"); got != "snap1" {
		t.Fatalf("resolve got %q", got)
	}
	// Delete by alias → qemu-img must receive the technical tag.
	if rc := runSnapshotOp("snapshot-delete", dir,
		[]string{"snapshot-delete", dir, "visible-name"}); rc != 0 {
		t.Fatalf("alias delete rc=%d", rc)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "-d snap1") {
		t.Fatalf("qemu-img did not get technical tag: %s", b)
	}
	if strings.Contains(string(b), "visible-name") {
		t.Fatalf("alias leaked into qemu-img argv: %s", b)
	}
}
