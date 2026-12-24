package main

// diskaudit_test.go — QE-172/173/189/191: the classification matrix
// is pure (auditFacts in, findings out); probing is seam-stubbed.

import (
	"path/filepath"
	"strings"
	"testing"
)

func auditTestFacts() auditFacts {
	return auditFacts{
		refs:     map[string][]diskRef{},
		infos:    map[string]qemuImgInfo{},
		infoErrs: map[string]string{},
	}
}

func TestBackingChainWalk(t *testing.T) {
	dir := t.TempDir()
	child := normPath(filepath.Join(dir, "child.qcow2"))
	base := normPath(filepath.Join(dir, "base.qcow2"))
	infos := map[string]qemuImgInfo{
		child: {Filename: child, BackingFname: "base.qcow2"},
		base:  {Filename: base},
	}
	chain, missing := backingChain(infos, child)
	if missing != "" {
		t.Fatalf("intact chain must not report missing: %s", missing)
	}
	if len(chain) != 1 || chain[0] != base {
		t.Errorf("chain: %v", chain)
	}
}

func TestBackingChainBroken(t *testing.T) {
	dir := t.TempDir()
	child := normPath(filepath.Join(dir, "child.qcow2"))
	infos := map[string]qemuImgInfo{
		child: {Filename: child, BackingFname: "gone.qcow2"},
	}
	_, missing := backingChain(infos, child)
	if !strings.HasSuffix(missing, "gone.qcow2") {
		t.Errorf("missing backing must resolve against the image dir: %s", missing)
	}
}

func TestClassifyBrokenBacking(t *testing.T) {
	f := auditTestFacts()
	dir := t.TempDir()
	child := normPath(filepath.Join(dir, "child.qcow2"))
	f.refs[child] = []diskRef{{VM: "vm1", Path: child}}
	f.infos[child] = qemuImgInfo{Filename: child, Format: "qcow2", BackingFname: "gone.qcow2"}
	out := classifyDisks(f)
	if len(out.BrokenBacking) != 1 || out.BrokenBacking[0].VM != "vm1" {
		t.Fatalf("broken backing: %+v", out.BrokenBacking)
	}
}

func TestClassifyOrphans(t *testing.T) {
	f := auditTestFacts()
	dir := t.TempDir()
	used := normPath(filepath.Join(dir, "used.qcow2"))
	orphan := normPath(filepath.Join(dir, "orphan.qcow2"))
	f.refs[used] = []diskRef{{VM: "vm1", Path: used}}
	f.infos[used] = qemuImgInfo{Filename: used, Format: "qcow2"}
	f.diskFiles = []string{used, orphan}
	out := classifyDisks(f)
	if len(out.Orphans) != 1 || out.Orphans[0] != orphan {
		t.Errorf("orphans: %v", out.Orphans)
	}
	// backing-chain members must NOT be orphans
	f2 := auditTestFacts()
	child := normPath(filepath.Join(dir, "child.qcow2"))
	base := normPath(filepath.Join(dir, "base.qcow2"))
	f2.refs[child] = []diskRef{{VM: "vm1", Path: child}}
	f2.infos[child] = qemuImgInfo{Filename: child, BackingFname: "base.qcow2"}
	f2.infos[base] = qemuImgInfo{Filename: base}
	f2.diskFiles = []string{child, base}
	out2 := classifyDisks(f2)
	if len(out2.Orphans) != 0 {
		t.Errorf("backing files are referenced, never orphans: %v", out2.Orphans)
	}
}

func TestClassifyShared(t *testing.T) {
	f := auditTestFacts()
	dir := t.TempDir()
	shared := normPath(filepath.Join(dir, "base.qcow2"))
	f.refs[shared] = []diskRef{{VM: "vm1", Path: shared}, {VM: "vm2", Path: shared}}
	f.infos[shared] = qemuImgInfo{Filename: shared, Format: "qcow2"}
	out := classifyDisks(f)
	if len(out.Shared) != 1 || len(out.Shared[0].VMs) != 2 {
		t.Fatalf("shared: %+v", out.Shared)
	}
	// single-vm usage is not sharing
	f2 := auditTestFacts()
	f2.refs[shared] = []diskRef{{VM: "vm1", Path: shared}}
	f2.infos[shared] = qemuImgInfo{Filename: shared, Format: "qcow2"}
	if out2 := classifyDisks(f2); len(out2.Shared) != 0 {
		t.Errorf("single vm: %+v", out2.Shared)
	}
	// sharing through backing chains counts too
	f3 := auditTestFacts()
	childA := normPath(filepath.Join(dir, "a.qcow2"))
	childB := normPath(filepath.Join(dir, "b.qcow2"))
	f3.refs[childA] = []diskRef{{VM: "vm-a", Path: childA}}
	f3.refs[childB] = []diskRef{{VM: "vm-b", Path: childB}}
	f3.infos[childA] = qemuImgInfo{Filename: childA, BackingFname: "base.qcow2"}
	f3.infos[childB] = qemuImgInfo{Filename: childB, BackingFname: "base.qcow2"}
	f3.infos[shared] = qemuImgInfo{Filename: shared}
	out3 := classifyDisks(f3)
	found := false
	for _, s := range out3.Shared {
		if s.Path == shared && len(s.VMs) == 2 {
			found = true
		}
	}
	if !found {
		t.Errorf("backing-base shared by two chains must be detected: %+v", out3.Shared)
	}
}

func TestClassifyCompactionCandidate(t *testing.T) {
	f := auditTestFacts()
	dir := t.TempDir()
	big := normPath(filepath.Join(dir, "big.qcow2"))
	f.refs[big] = []diskRef{{VM: "vm1", Path: big}}
	f.infos[big] = qemuImgInfo{Filename: big, Format: "qcow2",
		VirtualSize: 10 << 30, ActualSize: 6 << 30} // 60% of virtual, over 256M
	out := classifyDisks(f)
	if !out.Disks[0].Candidate {
		t.Error("fat qcow2 should be a compaction candidate")
	}
	if out.TotalActual != 6<<30 {
		t.Errorf("totals: %d", out.TotalActual)
	}
	// raw images are never candidates (not compactable)
	f2 := auditTestFacts()
	rawp := normPath(filepath.Join(dir, "raw.img"))
	f2.refs[rawp] = []diskRef{{VM: "vm1", Path: rawp}}
	f2.infos[rawp] = qemuImgInfo{Filename: rawp, Format: "raw",
		VirtualSize: 10 << 30, ActualSize: 6 << 30}
	if out2 := classifyDisks(f2); out2.Disks[0].Candidate {
		t.Error("raw images cannot compact")
	}
}

func TestConfDiskRefs(t *testing.T) {
	refs := confDiskRefs("vm1", map[string]string{
		"disk_img":    "vm1/disk.qcow2",
		"extra_disks": "vm1/data.qcow2:qcow2 iscsi://nas/iqn rbd:vms/x",
	})
	if len(refs) != 2 {
		t.Fatalf("local refs only: %v", refs)
	}
	if !strings.HasSuffix(refs[1].Path, filepath.Join("vm1", "data.qcow2")) {
		t.Errorf("format suffix must strip: %s", refs[1].Path)
	}
}
