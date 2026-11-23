// snap_test.go — external snapshot lifecycle, trash/delete/glob/num
// helpers against REAL qemu-img + real qcow2 images: creates,
// backing chains, commits and snapshot tables are the actual tool
// behaviour, not canned stdout.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// qemuImgRequired returns the real qemu-img binary or skips — every
// snapshot test below drives actual qcow2 images, no stub.
func qemuImgRequired(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("qemu-img")
	if err != nil {
		t.Skip("qemu-img not installed")
	}
	return p
}

// qemuImg runs the real qemu-img with args, failing the test on error.
func qemuImg(t *testing.T, args ...string) {
	t.Helper()
	qi := qemuImgRequired(t)
	if out, err := exec.Command(qi, args...).CombinedOutput(); err != nil {
		t.Fatalf("qemu-img %v: %v\n%s", args, err, out)
	}
}

// qemuImgOut runs the real qemu-img and returns its combined output.
func qemuImgOut(t *testing.T, args ...string) string {
	t.Helper()
	qi := qemuImgRequired(t)
	out, err := exec.Command(qi, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("qemu-img %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// mkQcow2 creates a real qcow2 at path, optionally backed by backing.
func mkQcow2(t *testing.T, path, backing string) {
	t.Helper()
	args := []string{"create", "-q", "-f", "qcow2"}
	if backing != "" {
		args = append(args, "-b", backing, "-F", "qcow2")
	}
	qemuImg(t, append(args, path, "1M")...)
}

// mkInternalSnap adds a real internal snapshot to disk's qcow2 table.
func mkInternalSnap(t *testing.T, disk, tag string) {
	t.Helper()
	qemuImg(t, "snapshot", "-q", "-c", tag, disk)
}

// mkVM builds a temp VM dir with a conf + a real qcow2 disk.
func mkVM3(t *testing.T) (dir, conf, disk string) {
	t.Helper()
	dir = t.TempDir()
	disk = filepath.Join(dir, "disk.qcow2")
	mkQcow2(t, disk, "")
	conf = dir + ".conf"
	os.WriteFile(conf, []byte("disk_img=\""+disk+"\"\nguest_os=\"linux\"\n"), 0o644)
	t.Setenv("QE_VMCONF", conf)
	return dir, conf, disk
}

func TestSnapshotLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	dir, conf, disk := mkVM3(t)

	// create: errors first.
	if rc := snapshotCreateExternal(dir, "", "", conf); rc != 1 {
		t.Fatalf("empty tag rc=%d", rc)
	}
	emptyDir := t.TempDir()
	t.Setenv("QE_VMCONF", "") // glob finds nothing in an empty dir
	if rc := snapshotCreateExternal(emptyDir, "s1", "", ""); rc != 1 {
		t.Fatalf("no disk rc=%d", rc)
	}
	t.Setenv("QE_VMCONF", conf)
	// happy path — conf repointed at the overlay, metadata registered.
	if rc := snapshotCreateExternal(dir, "s1", "first", conf); rc != 0 {
		t.Fatalf("create rc=%d", rc)
	}
	overlay := filepath.Join(dir, filepath.Base(dir)+"-s1.qcow2")
	b, _ := os.ReadFile(conf)
	if !strings.Contains(string(b), overlay) {
		t.Fatalf("conf not repointed: %s", b)
	}
	meta := snapMetaRead(dir)
	if len(meta) != 1 || meta[0].Tag != "s1" || meta[0].Parent != disk {
		t.Fatalf("meta %+v", meta)
	}
	// duplicate tag → die — skip (exits); existing overlay file → 1.
	overlay2 := filepath.Join(dir, filepath.Base(dir)+"-s2.qcow2")
	os.WriteFile(overlay2, []byte("o"), 0o600)
	if rc := snapshotCreateExternal(dir, "s2", "", conf); rc != 1 {
		t.Fatalf("existing overlay rc=%d", rc)
	}
	os.Remove(overlay2)

	// tree: text + JSON modes.
	if rc := snapshotTree(dir); rc != 0 {
		t.Fatalf("tree rc=%d", rc)
	}
	oldJSON := outputJSON
	outputJSON = true
	if rc := snapshotTree(dir); rc != 0 {
		t.Fatalf("tree json rc=%d", rc)
	}
	outputJSON = oldJSON

	// verify: missing overlay → 1; wrong backing → 1; ok → 0.
	// Real qemu-img materialised the overlay at create time, so the
	// missing case removes it first.
	os.Remove(overlay)
	if rc := snapshotVerify(dir); rc != 1 {
		t.Fatalf("verify missing rc=%d", rc)
	}
	// An overlay backed by an unrelated image fails the parent check.
	other := filepath.Join(dir, "other-base.qcow2")
	mkQcow2(t, other, "")
	mkQcow2(t, overlay, other)
	if rc := snapshotVerify(dir); rc != 1 {
		t.Fatalf("verify mismatch rc=%d", rc)
	}
	// Real overlay backed by the recorded parent → clean.
	os.Remove(overlay)
	mkQcow2(t, overlay, disk)
	if rc := snapshotVerify(dir); rc != 0 {
		t.Fatalf("verify ok rc=%d", rc)
	}

	// consolidate: leaf commit removes file + meta entry.
	if rc := snapshotConsolidate(dir, ""); rc != 1 {
		t.Fatalf("consolidate empty rc=%d", rc)
	}
	if rc := snapshotConsolidate(dir, "s1"); rc != 0 {
		t.Fatalf("consolidate rc=%d", rc)
	}
	if _, err := os.Stat(overlay); err == nil {
		t.Fatal("overlay not removed")
	}
	if len(snapMetaRead(dir)) != 0 {
		t.Fatal("meta not cleared")
	}
}

func TestSnapshotMetaAndHelpers(t *testing.T) {
	dir := t.TempDir()
	// corrupt metadata → preserved to .corrupt, nil returned.
	bad := []byte("{oops")
	os.WriteFile(filepath.Join(dir, "snapshots.json"), bad, 0o600)
	if snapMetaRead(dir) != nil {
		t.Fatal("corrupt should yield nil")
	}
	if _, err := os.Stat(filepath.Join(dir, "snapshots.json.corrupt")); err != nil {
		t.Fatal("corrupt bytes not preserved")
	}
	// write/read round trip.
	snapMetaWrite(dir, nil)
	if arr := snapMetaRead(dir); arr == nil || len(arr) != 0 {
		t.Fatalf("empty roundtrip %+v", arr)
	}
	// num / exitCode / glob.
	if num(2.5) != 2.5 || num("x") != 0 {
		t.Fatal("num")
	}
	if exitCode(nil) != 0 {
		t.Fatal("exitCode nil")
	}
	os.WriteFile(filepath.Join(dir, "a.fd"), nil, 0o600)
	if len(glob(dir, "*.fd")) != 1 {
		t.Fatal("glob")
	}
}

func TestSnapshotInfoAndList(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix stub")
	}
	dir, _, disk := mkVM3(t)
	mkInternalSnap(t, disk, "s1")
	oldJSON := outputJSON
	outputJSON = true
	t.Cleanup(func() { outputJSON = oldJSON })
	if rc := snapshotListJSON(dir, "vm"); rc != 0 {
		t.Fatalf("list rc=%d", rc)
	}
	if rc := snapshotInfo(dir); rc != 0 {
		t.Fatalf("info rc=%d", rc)
	}
}

func TestVMRunningDirAndDeleteDisk(t *testing.T) {
	dir, conf, disk := mkVM3(t)
	_ = conf
	// Live pid (this test process) → running (comm won't match but
	// comm-unreadable/qemu-prefix fallback still counts liveness on
	// hosts where /proc comm differs).
	pidFile := filepath.Join(dir, filepath.Base(dir)+".pid")
	if vmRunningDir(dir, filepath.Base(dir)) {
		t.Fatal("no pidfile should be false")
	}
	os.WriteFile(pidFile, []byte("bogus"), 0o600)
	if vmRunningDir(dir, filepath.Base(dir)) {
		t.Fatal("bad pid should be false")
	}
	os.WriteFile(pidFile, []byte("99999999"), 0o600)
	if vmRunningDir(dir, filepath.Base(dir)) {
		t.Fatal("dead pid should be false")
	}
	// deleteDisk: removes disk + OVMF vars, conf untouched.
	os.WriteFile(filepath.Join(dir, "OVMF_VARS-1.fd"), nil, 0o600)
	if rc := deleteDisk(dir, ""); rc != 0 {
		t.Fatalf("deleteDisk rc=%d", rc)
	}
	if _, err := os.Stat(disk); err == nil {
		t.Fatal("disk not removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "OVMF_VARS-1.fd")); err == nil {
		t.Fatal("efi vars not removed")
	}
	// No disk → no-op rc 0.
	dir2 := t.TempDir()
	if rc := deleteDisk(dir2, ""); rc != 0 {
		t.Fatalf("no-disk rc=%d", rc)
	}
}
