// ops_snapshot_mem_test.go — QE-021 registry ops + QE-022 policy
// engine: parse, status, plan, create/prune against REAL qemu-img
// internal snapshot tables (only the corrupt-output parser test
// keeps a stub).
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSnapAutoParse(t *testing.T) {
	// off/empty → no periods, no error.
	for _, spec := range []string{"", "off", "  off  "} {
		ps, err := snapAutoParse(spec)
		if err != nil || len(ps) != 0 {
			t.Fatalf("spec %q: ps=%v err=%v", spec, ps, err)
		}
	}
	// Bare names keep the default retention.
	ps, err := snapAutoParse("hourly,daily,weekly")
	if err != nil || len(ps) != 3 {
		t.Fatalf("bare: %v %v", ps, err)
	}
	if ps[0].Name != "hourly" || ps[0].Keep != 4 {
		t.Fatalf("hourly default %+v", ps[0])
	}
	// Custom retention wins.
	ps, err = snapAutoParse("daily:3")
	if err != nil || len(ps) != 1 || ps[0].Keep != 3 {
		t.Fatalf("custom keep: %v %v", ps, err)
	}
	// Bad retention / unknown period / out-of-range → error.
	for _, spec := range []string{"daily:x", "daily:0", "daily:100",
		"minutely", "daily:2:3"} {
		if _, err := snapAutoParse(spec); err == nil {
			t.Fatalf("spec %q should fail", spec)
		}
	}
}

func TestSnapshotRegisterUnregister(t *testing.T) {
	dir := t.TempDir()
	if rc := snapshotRegister(dir, "boot-ok", "vmstate", "post-install"); rc != 0 {
		t.Fatalf("register rc=%d", rc)
	}
	arr := snapMetaRead(dir)
	if len(arr) != 1 || arr[0].Tag != "boot-ok" || arr[0].Type != "vmstate" ||
		arr[0].Desc != "post-install" {
		t.Fatalf("meta %+v", arr)
	}
	// Unregister: removes the entry; unknown tag is a no-op.
	if rc := snapshotUnregister(dir, "boot-ok"); rc != 0 {
		t.Fatalf("unregister rc=%d", rc)
	}
	if len(snapMetaRead(dir)) != 0 {
		t.Fatal("entry not removed")
	}
	if rc := snapshotUnregister(dir, "never-existed"); rc != 0 {
		t.Fatalf("unregister unknown rc=%d", rc)
	}
}

// fakeQemuImgPolicy: stub answering `info`/`snapshot -l` with
// $QIMG_SNAPLIST — kept ONLY for parser edge cases (malformed JSON)
// that a real qcow2 cannot produce. Everything else uses real
// qemu-img via mkInternalSnap/snapInternalList.
func fakeQemuImgPolicy(t *testing.T, list string) (logFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	dir := t.TempDir()
	logFile = filepath.Join(dir, "calls.log")
	sh := filepath.Join(dir, "qemu-img")
	os.WriteFile(sh, []byte(`#!/bin/sh
if [ "$1" = snapshot ]; then
  shift
  if [ "$1" = "-l" ]; then
    printf '%s' "$QIMG_SNAPLIST"
    exit 0
  fi
  echo "$@" >> "$QIMG_LOG"
  exit 0
fi
if [ "$1" = info ]; then
  printf '{"snapshots":%s}' "$QIMG_SNAPLIST"
  exit 0
fi
exit 0
`), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("QIMG_SNAPLIST", list)
	t.Setenv("QIMG_LOG", logFile)
	return logFile
}

// mkVMPolicy: mkVM3 plus a snapshot_auto conf line.
func mkVMPolicy(t *testing.T, spec string) (dir, disk string) {
	t.Helper()
	dir, conf, disk := mkVM3(t)
	b, _ := os.ReadFile(conf)
	os.WriteFile(conf, append(b, []byte("snapshot_auto=\""+spec+"\"\n")...), 0o644)
	return dir, disk
}

func TestSnapshotPolicyStatus(t *testing.T) {
	dir, _ := mkVMPolicy(t, "off")
	if rc := snapshotPolicy(dir, "status", false); rc != 0 {
		t.Fatalf("status off rc=%d", rc)
	}
	// Enabled policy: report counts per period — real internal snaps
	// in the qcow2 table (manual-tag matches no auto-<period>- prefix).
	dir2, disk2 := mkVMPolicy(t, "hourly:2,daily:3")
	for _, n := range []string{
		"auto-hourly-2026010100", "auto-hourly-2026010101",
		"auto-daily-20260101", "manual-tag",
	} {
		mkInternalSnap(t, disk2, n)
	}
	if rc := snapshotPolicy(dir2, "status", false); rc != 0 {
		t.Fatalf("status rc=%d", rc)
	}
	oldJSON := outputJSON
	outputJSON = true
	defer func() { outputJSON = oldJSON }()
	if rc := snapshotPolicy(dir2, "status", false); rc != 0 {
		t.Fatalf("status json rc=%d", rc)
	}
}

func TestSnapshotPolicyUnitsAndRun(t *testing.T) {
	dir, disk := mkVMPolicy(t, "hourly:2")
	if rc := snapshotPolicy(dir, "units", false); rc != 0 {
		t.Fatalf("units rc=%d", rc)
	}

	// Three old hourly snapshots in the real qcow2 table.
	old := map[string]bool{
		"auto-hourly-2020010100": true,
		"auto-hourly-2020010101": true,
		"auto-hourly-2020010102": true,
	}
	for n := range old {
		mkInternalSnap(t, disk, n)
	}

	// Dry run: plan only — the snapshot table must not change.
	if rc := snapshotPolicy(dir, "run", true); rc != 0 {
		t.Fatalf("dry run rc=%d", rc)
	}
	if got := len(snapInternalList(disk)); got != 3 {
		t.Fatalf("dry run mutated the table: %d snaps", got)
	}

	// Real run: creates the current stamp + prunes to keep=2 —
	// verified against the real qcow2 snapshot table.
	if rc := snapshotPolicy(dir, "run", false); rc != 0 {
		t.Fatalf("run rc=%d", rc)
	}
	names := map[string]bool{}
	for _, s := range snapInternalList(disk) {
		names[s.Name] = true
	}
	if len(names) != 2 {
		t.Fatalf("want 2 snaps left, got %v", names)
	}
	if !names["auto-hourly-2020010102"] {
		t.Fatalf("newest old snap pruned wrongly: %v", names)
	}
	fresh := 0
	for n := range names {
		if old[n] {
			if n != "auto-hourly-2020010102" {
				t.Fatalf("old snap %q should have been pruned: %v", n, names)
			}
			continue
		}
		fresh++
		if !strings.HasPrefix(n, "auto-hourly-") {
			t.Fatalf("fresh snap bad name %q", n)
		}
	}
	if fresh != 1 {
		t.Fatalf("want 1 fresh current-stamp snap, got %v", names)
	}
}

func TestSnapshotPolicyOff(t *testing.T) {
	dir, _ := mkVMPolicy(t, "off")
	if rc := snapshotPolicy(dir, "run", false); rc != 0 {
		t.Fatalf("run off rc=%d", rc)
	}
	oldJSON := outputJSON
	outputJSON = true
	defer func() { outputJSON = oldJSON }()
	if rc := snapshotPolicy(dir, "run", false); rc != 0 {
		t.Fatalf("run off json rc=%d", rc)
	}
}

// snapInternalList: corrupt/absent qemu-img output → nil, not a crash.
func TestSnapInternalListBad(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	fakeQemuImgPolicy(t, "{not json")
	if got := snapInternalList("x"); got != nil {
		t.Fatalf("bad json → %v", got)
	}
	// Empty list parses to zero entries.
	fakeQemuImgPolicy(t, "[]")
	if got := snapInternalList("x"); len(got) != 0 {
		t.Fatalf("empty → %v", got)
	}
	// Round trip through the register: a registered vmstate entry
	// surfaces with its type for status consumers.
	dir := t.TempDir()
	if rc := snapshotRegister(dir, "m1", "vmstate", ""); rc != 0 {
		t.Fatalf("register rc=%d", rc)
	}
	arr := snapMetaRead(dir)
	b, _ := json.Marshal(arr)
	if !strings.Contains(string(b), "vmstate") {
		t.Fatalf("meta missing type: %s", b)
	}
}

func TestSnapshotRename(t *testing.T) {
	dir := t.TempDir()
	vm := filepath.Base(dir)
	// Two-entry chain of REAL qcow2 images: child's backing file is
	// parent's path — rename must rebase it, verifiable via info.
	parent := filepath.Join(dir, vm+"-base.qcow2")
	child := filepath.Join(dir, vm+"-child.qcow2")
	mkQcow2(t, parent, "")
	mkQcow2(t, child, parent)
	snapMetaWrite(dir, []snapMeta{
		{ID: "1", Tag: "base", File: parent, Parent: "disk.qcow2", Type: "external"},
		{ID: "2", Tag: "child", File: child, Parent: parent, Type: "external"},
	})
	if rc := snapshotRename(dir, "base", "golden"); rc != 0 {
		t.Fatalf("rename rc=%d", rc)
	}
	newPath := filepath.Join(dir, vm+"-golden.qcow2")
	if _, err := os.Stat(newPath); err != nil {
		t.Fatal("overlay not moved")
	}
	arr := snapMetaRead(dir)
	if arr[0].Tag != "golden" || arr[0].File != newPath {
		t.Fatalf("meta %+v", arr[0])
	}
	if arr[1].Parent != newPath {
		t.Fatalf("child parent not rebased: %+v", arr[1])
	}
	// The child's REAL qcow2 backing pointer must follow the rename.
	if out := qemuImgOut(t, "info", child); !strings.Contains(out, "backing file: "+newPath) {
		t.Fatalf("child backing not rebased:\n%s", out)
	}
	// Unknown tag → error; duplicate target → error.
	if rc := snapshotRename(dir, "ghost", "other"); rc == 0 {
		t.Fatal("unknown tag should fail")
	}
	if rc := snapshotRename(dir, "child", "golden"); rc == 0 {
		t.Fatal("duplicate target should fail")
	}
	// Bad new tag → die() exits via log.Fatal? no — die() os.Exit(2);
	// tested via the INVALID_ARGS path in e2e, skip here.
}
