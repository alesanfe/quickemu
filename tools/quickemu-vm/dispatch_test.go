// dispatch_test.go — run() op coverage via the QE_HELPER harness:
// backup roundtrip, trash lifecycle, snapshot dispatch, delete paths,
// resize/compact with fake qemu-img, usage and unknown ops.
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDispatchUsageAndUnknown(t *testing.T) {
	if out, rc := runTool(t, nil); rc != 2 {
		t.Fatalf("usage rc=%d %s", rc, out)
	}
	if out, rc := runTool(t, nil, "bogus", t.TempDir()); rc != 2 {
		t.Fatalf("unknown rc=%d %s", rc, out)
	}
}

func TestDispatchBackupTrash(t *testing.T) {
	xdg := t.TempDir()
	env := []string{"XDG_DATA_HOME=" + xdg, "QE_VMCONF="}
	parent, dir := mkVM(t, "btvm")
	_ = parent
	conf := dir + ".conf"
	env = append(env, "QE_VMCONF="+conf)
	os.WriteFile(filepath.Join(dir, "disk.qcow2"), []byte("d"), 0o600)

	// backup → list → verify → restore → prune.
	if out, rc := runTool(t, env, "backup", dir); rc != 0 {
		t.Fatalf("backup rc=%d %s", rc, out)
	}
	out, rc := runTool(t, env, "backup-list", dir)
	if rc != 0 || !strings.Contains(out, ".tar.gz") {
		t.Fatalf("backup-list rc=%d %s", rc, out)
	}
	var backup string
	if m, _ := filepath.Glob(filepath.Join(dir, "backups", "*.tar.gz")); len(m) > 0 {
		backup = m[0]
	}
	if backup == "" {
		t.Fatal("no backup produced")
	}
	if out, rc := runTool(t, env, "backup-verify", dir, backup); rc != 0 {
		t.Fatalf("verify rc=%d %s", rc, out)
	}
	dest := t.TempDir()
	if out, rc := runTool(t, append(env, "HOME="+dest), "backup-restore", dir, backup, dest); rc != 0 {
		t.Fatalf("restore rc=%d %s", rc, out)
	}
	if out, rc := runTool(t, env, "backup-prune", dir, "1"); rc != 0 {
		t.Fatalf("prune rc=%d %s", rc, out)
	}
	// verify failure path.
	bad := filepath.Join(t.TempDir(), "b.tar.gz")
	os.WriteFile(bad, []byte("junk"), 0o600)
	if _, rc := runTool(t, env, "backup-verify", dir, bad); rc == 0 {
		t.Fatal("corrupt backup should fail")
	}
	if _, rc := runTool(t, env, "backup-verify", dir); rc == 0 {
		t.Fatal("missing arg should die")
	}

	// trash: slot "<ts>-<name>" with vm/ payload; restore needs origin dir.
	slot := filepath.Join(xdg, "quickemu", "trash", "1-x")
	vdir := filepath.Join(slot, "vm", "x")
	os.MkdirAll(vdir, 0o755)
	os.WriteFile(filepath.Join(slot, "vm", "x.conf"), []byte("guest_os=\"linux\"\n"), 0o600)
	destDir := t.TempDir()
	os.WriteFile(filepath.Join(slot, "trash-meta.json"),
		[]byte(`{"vm":"x","originConfDir":"`+destDir+`"}`), 0o600)
	if out, rc := runTool(t, env, "trash-list", dir); rc != 0 || !strings.Contains(out, "1-x") {
		t.Fatalf("trash-list rc=%d %s", rc, out)
	}
	if out, rc := runTool(t, env, "trash-restore", dir, "x"); rc != 0 {
		t.Fatalf("trash-restore rc=%d %s", rc, out)
	}
	if _, err := os.Stat(filepath.Join(destDir, "x.conf")); err != nil {
		t.Fatal("conf not restored")
	}
	if _, rc := runTool(t, env, "trash-restore", dir, "ghost"); rc == 0 {
		t.Fatal("missing slot should fail")
	}
	if _, rc := runTool(t, env, "trash-empty", dir); rc != 0 {
		t.Fatalf("trash-empty rc=%d", rc)
	}
	if _, err := os.Stat(filepath.Join(xdg, "quickemu", "trash")); err == nil {
		t.Fatal("trash not emptied")
	}
	if _, rc := runTool(t, env, "trash-empty", dir); rc != 0 {
		t.Fatalf("empty-again rc=%d", rc)
	}
}

func TestDispatchSnapshotAndDisk(t *testing.T) {
	dir := t.TempDir()
	conf := dir + ".conf"
	disk := filepath.Join(dir, "d.qcow2")
	os.WriteFile(disk, []byte("d"), 0o600)
	os.WriteFile(conf, []byte("disk_img=\""+disk+"\"\n"), 0o644)
	env := []string{"QE_VMCONF=" + conf}

	// fake qemu-img in PATH for resize/compact/snapshot-info.
	stub := t.TempDir()
	os.WriteFile(filepath.Join(stub, "qemu-img"),
		[]byte("#!/bin/sh\nif [ \"$1\" = convert ]; then eval \"touch \\${$#}\"; fi\nexit 0\n"), 0o755)
	env = append(env, "PATH="+stub+string(os.PathListSeparator)+os.Getenv("PATH"))

	if _, rc := runTool(t, env, "snapshot-list-json", dir); rc != 0 {
		t.Fatalf("snapshot-list-json rc=%d", rc)
	}
	if _, rc := runTool(t, env, "snapshot-info", dir); rc != 0 {
		t.Fatalf("snapshot-info rc=%d", rc)
	}
	if _, rc := runTool(t, env, "resize", dir); rc != 1 {
		t.Fatalf("resize no-size rc=%d", rc)
	}
	if _, rc := runTool(t, env, "resize", dir, "32G"); rc != 0 {
		t.Fatalf("resize rc=%d", rc)
	}
	if _, rc := runTool(t, env, "compact", dir); rc != 0 {
		t.Fatalf("compact rc=%d", rc)
	}
	// delete-plan: json + text.
	if out, rc := runTool(t, append(env, "OUTPUT_FORMAT=json"), "delete-plan", dir); rc != 0 || !strings.Contains(out, "planId") {
		t.Fatalf("delete-plan rc=%d %s", rc, out)
	}
	if out, rc := runTool(t, env, "delete-plan", dir); rc != 0 || !strings.Contains(out, "Plan id") {
		t.Fatalf("delete-plan text rc=%d %s", rc, out)
	}
	if _, rc := runTool(t, env, "vfio-scan", dir); rc != 0 {
		t.Fatalf("vfio-scan rc=%d", rc)
	}
}

func TestDispatchCloneDelete(t *testing.T) {
	xdg := t.TempDir()
	parent, dir := mkVM(t, "clvm")
	conf := dir + ".conf"
	// Fake qemu-img: create/convert "produce" their last arg so the
	// shared-backing clone path runs end-to-end.
	stub := t.TempDir()
	os.WriteFile(filepath.Join(stub, "qemu-img"),
		[]byte("#!/bin/sh\ncase \"$1\" in create|convert) eval \"touch \\${$#}\";; esac\nexit 0\n"), 0o755)
	env := []string{"QE_VMCONF=" + conf, "XDG_DATA_HOME=" + xdg, "HOME=" + parent,
		"PATH=" + stub + string(os.PathListSeparator) + os.Getenv("PATH")}

	// clone copies the disk via qemu-img (shared backing).
	if out, rc := runTool(t, env, "clone", dir, "clvm2"); rc != 0 {
		t.Fatalf("clone rc=%d %s", rc, out)
	}
	if _, err := os.Stat(filepath.Join(parent, "clvm2.conf")); err != nil {
		t.Fatalf("clone conf missing: %v", err)
	}
	// delete --trash moves conf+dir into a trash slot.
	if out, rc := runTool(t, env, "delete", dir, "--trash"); rc != 0 {
		t.Fatalf("delete --trash rc=%d %s", rc, out)
	}
	slots, _ := filepath.Glob(filepath.Join(xdg, "quickemu", "trash", "*-clvm"))
	if len(slots) == 0 {
		t.Fatal("no trash slot created")
	}
	// plan-id mismatch dies.
	_, dir3 := mkVM(t, "pvm")
	env3 := []string{"QE_VMCONF=" + dir3 + ".conf", "XDG_DATA_HOME=" + xdg}
	if _, rc := runTool(t, env3, "delete", dir3, "--plan-id=sha256:wrong"); rc != -1 {
		t.Fatalf("plan mismatch rc=%d", rc)
	}
}

// clone/rename join the new name into a sibling path — traversal or
// separator-bearing names must die before any mkdir/rename runs.
func TestDispatchNameTraversal(t *testing.T) {
	parent, dir := mkVM(t, "tvm")
	conf := dir + ".conf"
	env := []string{"QE_VMCONF=" + conf, "HOME=" + parent, "XDG_DATA_HOME=" + t.TempDir()}
	outside := filepath.Join(filepath.Dir(parent), "escape")

	for _, bad := range []string{"../escape", "a/b", "..", ".", "-x"} {
		if out, rc := runTool(t, env, "clone", dir, bad); rc == 0 {
			t.Fatalf("clone accepted name %q: %s", bad, out)
		}
		if out, rc := runTool(t, env, "rename", dir, bad); rc == 0 {
			t.Fatalf("rename accepted name %q: %s", bad, out)
		}
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatal("a name arg escaped the VM parent dir")
	}
	if _, err := os.Stat(filepath.Join(parent, "a")); !os.IsNotExist(err) {
		t.Fatal("clone created a nested dir from a separator name")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("a rejected rename still moved the VM")
	}
}

func TestDispatchRenameMoveMisc(t *testing.T) {
	parent, dir := mkVM(t, "rmvm")
	conf := dir + ".conf"
	env := []string{"QE_VMCONF=" + conf, "HOME=" + parent, "XDG_DATA_HOME=" + t.TempDir()}

	if out, rc := runTool(t, env, "rename", dir, "rmvm2"); rc != 0 {
		t.Fatalf("rename rc=%d %s", rc, out)
	}
	dir2 := filepath.Join(parent, "rmvm2")
	if _, err := os.Stat(dir2); err != nil {
		t.Fatal("dir not renamed")
	}
	// rename_vm: the sibling conf is renamed too (mv VM → <new>.conf)
	// with <old>/ → <new>/ rewritten inside it.
	if _, err := os.Stat(filepath.Join(parent, "rmvm2.conf")); err != nil {
		t.Fatal("conf not renamed to rmvm2.conf")
	}
	if _, err := os.Stat(conf); !os.IsNotExist(err) {
		t.Fatal("old conf left behind after rename")
	}
	if b, _ := os.ReadFile(filepath.Join(parent, "rmvm2.conf")); !strings.Contains(string(b), `disk_img="rmvm2/disk.qcow2"`) {
		t.Fatalf("conf path component not rewritten: %s", b)
	}
	// move_vm: DEST must exist; the VM lands at DEST/<base> +
	// DEST/<name>.conf — QE_VMCONF now points at the renamed conf.
	dst := t.TempDir()
	env[0] = "QE_VMCONF=" + filepath.Join(parent, "rmvm2.conf")
	if out, rc := runTool(t, env, "move", dir2, dst); rc != 0 {
		t.Fatalf("move rc=%d %s", rc, out)
	}
	if _, err := os.Stat(filepath.Join(dst, "rmvm2")); err != nil {
		t.Fatal("VM dir not moved under DEST")
	}
	if _, err := os.Stat(filepath.Join(dst, "rmvm2.conf")); err != nil {
		t.Fatal("VM conf not moved under DEST")
	}
	if _, err := os.Stat(dir2); !os.IsNotExist(err) {
		t.Fatal("source dir left behind after move")
	}
	// A nonexistent DEST refuses (Bash: [ -d "${DEST}" ]).
	if _, rc := runTool(t, env, "move", filepath.Join(dst, "rmvm2"),
		filepath.Join(dst, "gone")); rc == 0 {
		t.Fatal("move to a nonexistent DEST must fail")
	}
	// mv semantics: subsequent ops run against the moved location.
	dir2 = filepath.Join(dst, "rmvm2")
	env[0] = "QE_VMCONF=" + filepath.Join(dst, "rmvm2.conf")
	if out, rc := runTool(t, env, "profile", dir2, "windows-gaming"); rc != 0 {
		t.Fatalf("profile rc=%d %s", rc, out)
	}
	if _, rc := runTool(t, env, "profile", dir2, "bogus"); rc != -1 {
		t.Fatalf("bad profile rc=%d", rc)
	}
	if _, rc := runTool(t, env, "network-preset", dir2); rc != -1 {
		t.Fatalf("no preset arg rc=%d", rc)
	}
	if out, rc := runTool(t, env, "network-preset", dir2, "isolated"); rc != 0 {
		t.Fatalf("preset rc=%d %s", rc, out)
	}
	stub := t.TempDir()
	// Stateful fake: records `snapshot -c` tags, drops `-d` ones, lists
	// them for `snapshot -l` (snapshot_tag_exists parity gate), creates
	// the output file on create/convert, and reports the recorded
	// `-b` backing on `info` (snapshotVerify parses `backing file:`).
	state := filepath.Join(stub, "snaps")
	backs := filepath.Join(stub, "backs")
	os.WriteFile(state, nil, 0o600)
	os.WriteFile(backs, nil, 0o600)
	os.WriteFile(filepath.Join(stub, "qemu-img"), []byte(`#!/bin/sh
st="${FAKEIMG_STATE:?}"
bk="${FAKEIMG_BACKS:?}"
# Drop -U (force-share) — read-only flag the stub ignores.
na=""
for a in "$@"; do [ "$a" = "-U" ] || na="$na '$a'"; done
eval "set -- $na"
if [ "$1" = "snapshot" ] && [ "$2" = "-l" ]; then cat "$st" 2>/dev/null; exit 0; fi
if [ "$1" = "snapshot" ] && [ "$2" = "-q" ]; then
	case "$3" in
	-c) echo "$4" >> "$st" ;;
	-d) grep -vx -- "$4" "$st" > "$st.t" 2>/dev/null; mv "$st.t" "$st" ;;
	esac
	exit 0
fi
if [ "$1" = "info" ]; then
	f="$2"; [ "$f" = "--output=json" ] && f="$3"
	grep -F "$f|" "$bk" 2>/dev/null | tail -1 | cut -d'|' -f2- | sed 's/^/backing file: /'
	exit 0
fi
case "$1" in
create|convert)
	eval "out=\${$#}"
	touch "$out"
	prev=""
	for a in "$@"; do
		[ "$prev" = "-b" ] && echo "$out|$a" >> "$bk"
		prev="$a"
	done
	;;
esac
exit 0
`), 0o755)
	// Fresh backing array — append(env, ...) would alias env's spare
	// capacity and let later appends trample env2's tail.
	env2 := append(append([]string{}, env...), "PATH="+stub+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAKEIMG_STATE="+state, "FAKEIMG_BACKS="+backs)
	src := filepath.Join(t.TempDir(), "a.qcow2")
	os.WriteFile(src, []byte("img"), 0o600)
	if _, rc := runTool(t, env2, "linked-clone", dir2, src, filepath.Join(t.TempDir(), "b.qcow2")); rc != 0 {
		t.Fatalf("linked-clone rc=%d", rc)
	}
	// A missing source is refused before qemu-img ([ -f SRC ]).
	if _, rc := runTool(t, env2, "linked-clone", dir2, filepath.Join(dir2, "gone.qcow2"), "x.qcow2"); rc != 1 {
		t.Fatalf("linked-clone missing-src rc=%d", rc)
	}
	if _, rc := runTool(t, env2, "linked-clone", dir2); rc != -1 {
		t.Fatalf("linked-clone short rc=%d", rc)
	}
	if _, rc := runTool(t, env2, "autostart", dir2); rc != 0 {
		t.Fatalf("autostart rc=%d", rc)
	}
	if _, rc := runTool(t, env2, "shortcut", dir2); rc != 0 {
		t.Fatalf("shortcut rc=%d", rc)
	}
	if _, rc := runTool(t, env2, "shortcut-delete", dir2); rc != 0 {
		t.Fatalf("shortcut-delete rc=%d", rc)
	}
	if _, rc := runTool(t, env2, "snapshot-create", dir2, "snap1"); rc != 0 {
		t.Fatalf("snapshot-create rc=%d", rc)
	}
	// --external on a present disk creates the qcow2 overlay and
	// repoints disk_img at it (the fake qemu-img touches the file).
	if _, rc := runTool(t, env2, "snapshot-create", dir2, "ext1", "--external"); rc != 0 {
		t.Fatalf("external rc=%d", rc)
	}
	if _, rc := runTool(t, env2, "snapshot-apply", dir2, "snap1"); rc != 0 {
		t.Fatalf("snapshot-apply rc=%d", rc)
	}
	if _, rc := runTool(t, env2, "snapshot-delete", dir2, "snap1"); rc != 0 {
		t.Fatalf("snapshot-delete rc=%d", rc)
	}
	if _, rc := runTool(t, env2, "snapshot-tree", dir2); rc != 0 {
		t.Fatalf("snapshot-tree rc=%d", rc)
	}
	if _, rc := runTool(t, env2, "snapshot-verify", dir2); rc != 0 {
		t.Fatalf("snapshot-verify rc=%d", rc)
	}
	if _, rc := runTool(t, env2, "snapshot-consolidate", dir2); rc != -1 {
		t.Fatalf("consolidate rc=%d", rc)
	}
	os.MkdirAll(filepath.Join(dir2, ".snapshots"), 0o755)
	os.WriteFile(filepath.Join(dir2, ".snapshots", "a.json"), []byte(`{"tag":"a"}`), 0o600)
	if out, rc := runTool(t, append(env2, "OUTPUT_FORMAT=json"), "snapshot-list", dir2); rc != 0 || !strings.Contains(out, "a") {
		t.Fatalf("snapshot-list rc=%d %s", rc, out)
	}
	// export writes <name>.quickvm.tar.gz to the helper's cwd — run it
	// in a temp workdir so nothing lands in the module dir.
	work := t.TempDir()
	if out, rc := runToolIn(t, env2, work, "export", dir2); rc != 0 {
		t.Fatalf("export rc=%d %s", rc, out)
	}
	exps, _ := filepath.Glob(filepath.Join(work, "*.quickvm.tar.gz"))
	if len(exps) == 0 {
		t.Fatal("no export produced")
	}
	// clone --full copies the whole dir.
	if _, rc := runTool(t, env2, "clone", dir2, "rmvm3", "--full"); rc != 0 {
		t.Fatalf("clone --full rc=%d", rc)
	}
	// import dispatch (importVm's happy path is covered by unit tests;
	// here the missing-file error branch).
	if _, rc := runTool(t, env2, "import", dir2, filepath.Join(t.TempDir(), "none.tar.gz")); rc != 1 {
		t.Fatalf("import missing rc=%d", rc)
	}
}

// SNAP-06: --snapshot export --linked backs the exported qcow2 onto
// the external snapshot file; an internal-table snapshot cannot be
// linked (no file to back onto) and must be refused, not flattened.
func TestSnapshotExportLinked(t *testing.T) {
	parent, dir := mkVM(t, "sxvm")
	xdg := t.TempDir()
	stub := t.TempDir()
	state := filepath.Join(stub, "state")
	os.WriteFile(state, nil, 0o600)
	os.WriteFile(filepath.Join(stub, "qemu-img"), []byte(`#!/bin/sh
st="${FAKEIMG_STATE:?}"
na=""
for a in "$@"; do [ "$a" = "-U" ] || na="$na '$a'"; done
eval "set -- $na"
if [ "$1" = "info" ]; then
	echo '{"snapshots":[{"name":"intsnap"}]}'
	exit 0
fi
case "$1" in create|convert) eval "touch \${$#}";; esac
exit 0
`), 0o755)
	env := []string{
		"QE_VMCONF=" + dir + ".conf",
		"XDG_DATA_HOME=" + xdg,
		"HOME=" + parent,
		"PATH=" + stub + string(os.PathListSeparator) + os.Getenv("PATH"),
		"FAKEIMG_STATE=" + state,
	}

	// External snapshot registered in snapshots.json.
	ext := filepath.Join(dir, "extsnap.qcow2")
	os.WriteFile(ext, []byte("snap"), 0o600)
	os.WriteFile(filepath.Join(dir, "snapshots.json"),
		[]byte(`[{"id":"1","tag":"extsnap","file":"`+ext+`"}]`), 0o600)

	outDir := filepath.Join(t.TempDir(), "ext")
	if o, rc := runTool(t, env, "snapshot-export", dir, "extsnap", outDir, "--linked"); rc != 0 {
		t.Fatalf("linked export rc=%d %s", rc, o)
	}
	if ents, _ := os.ReadDir(outDir); len(ents) == 0 {
		t.Fatal("linked export produced no files")
	}
	if _, err := os.Stat(filepath.Join(outDir, "sxvm-extsnap.qcow2")); err != nil {
		t.Fatalf("linked disk missing: %v", err)
	}

	// Internal snapshot + --linked must refuse (nothing to back onto)
	// — die() exits before the helper records rc, surfacing as -1.
	if _, rc := runTool(t, env, "snapshot-export", dir, "intsnap",
		filepath.Join(t.TempDir(), "int"), "--linked"); rc == 0 {
		t.Fatalf("internal linked export should refuse, got rc=0")
	}

	// Full export of the same external snapshot still flattens.
	if o, rc := runTool(t, env, "snapshot-export", dir, "extsnap",
		filepath.Join(t.TempDir(), "full")); rc != 0 {
		t.Fatalf("full export rc=%d %s", rc, o)
	}
}
