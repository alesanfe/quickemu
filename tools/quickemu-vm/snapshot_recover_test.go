package main

// Tests for the interrupted-restore recovery and post-restore
// verification protocol: pure classifiers, atomic write semantics,
// and the verify-path detection rows using real qcow2 images.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseBackingFile(t *testing.T) {
	out := "image: disk.qcow2\nfile format: qcow2\nvirtual size: 1 GiB\nbacking file: base.qcow2\nbacking file format: qcow2\n"
	if got := parseBackingFile(out); got != "base.qcow2" {
		t.Fatalf("backing = %q", got)
	}
	none := "image: disk.qcow2\nfile format: qcow2\nvirtual size: 1 GiB\n"
	if got := parseBackingFile(none); got != "" {
		t.Fatalf("no-backing = %q", got)
	}
	// The backing path may carry spaces — only the prefix is stripped.
	spaced := "backing file: /vm dir/my base.qcow2\n"
	if got := parseBackingFile(spaced); got != "/vm dir/my base.qcow2" {
		t.Fatalf("spaced backing = %q", got)
	}
}

func TestClassifyOrphanImages(t *testing.T) {
	present := []string{"/vm/a.qcow2", "/vm/b.qcow2", "/vm/c.qcow2"}
	ref := map[string]bool{"/vm/a.qcow2": true}
	got := classifyOrphanImages(present, ref)
	if len(got) != 2 || got[0] != "/vm/b.qcow2" || got[1] != "/vm/c.qcow2" {
		t.Fatalf("orphans = %v", got)
	}
	if got := classifyOrphanImages(nil, ref); len(got) != 0 {
		t.Fatalf("empty present must yield no orphans: %v", got)
	}
	// Everything referenced → no orphans.
	refAll := map[string]bool{"/vm/a.qcow2": true, "/vm/b.qcow2": true, "/vm/c.qcow2": true}
	if got := classifyOrphanImages(present, refAll); len(got) != 0 {
		t.Fatalf("full coverage must yield no orphans: %v", got)
	}
}

func TestClassifyTip(t *testing.T) {
	cases := []struct {
		exists, parseable bool
		chainBreak        string
		registered        bool
		want              tipState
	}{
		{false, false, "", false, tipMissing},
		{true, false, "", false, tipUnreadable},
		{true, true, "x missing", true, tipBrokenChain},
		{true, true, "", false, tipUnregistered},
		{true, true, "", true, tipOK},
	}
	for _, c := range cases {
		if got := classifyTip(c.exists, c.parseable, c.chainBreak, c.registered); got != c.want {
			t.Fatalf("classifyTip(%v,%v,%q,%v) = %d, want %d",
				c.exists, c.parseable, c.chainBreak, c.registered, got, c.want)
		}
	}
}

func TestTipRegistrationNeeded(t *testing.T) {
	arr := []snapMeta{{Tag: "a", File: "/vm/x-a.qcow2"}}
	// Backing-less image = base disk — no registration needed.
	if tipRegistrationNeeded(arr, "/vm/disk.qcow2", "") {
		t.Fatal("base disk must not need registration")
	}
	// Registered overlay — covered.
	if tipRegistrationNeeded(arr, "/vm/x-a.qcow2", "/vm/disk.qcow2") {
		t.Fatal("registered overlay must not need registration")
	}
	// Has backing + unknown to registry — needs it.
	if !tipRegistrationNeeded(arr, "/vm/x-b.qcow2", "/vm/disk.qcow2") {
		t.Fatal("unregistered overlay must need registration")
	}
}

func TestAtomicWriteFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.conf")
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteFile(p, []byte("new"), 0o644); err != nil {
		t.Fatalf("atomic write: %v", err)
	}
	b, _ := os.ReadFile(p)
	if string(b) != "new" {
		t.Fatalf("content = %q", b)
	}
	// No temp litter survives a successful write.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestRepointDiskImgAtomicAndVerified(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	dir, conf, _ := mkVM3(t)
	target := filepath.Join(dir, "vm1-x.qcow2")
	mkQcow2(t, target, "")
	raw := confGet(dir, "disk_img")
	if raw == "" {
		t.Skip("fixture has no disk_img")
	}
	if err := repointDiskImg(dir, conf, target); err != nil {
		t.Fatalf("repoint: %v", err)
	}
	if got := confGet(dir, "disk_img"); got != target {
		t.Fatalf("conf disk_img = %q, want %q", got, target)
	}
	// Repointing at the current value is a no-op success, not an error.
	if err := repointDiskImg(dir, conf, target); err != nil {
		t.Fatalf("idempotent repoint: %v", err)
	}
}
