package main

// helpers_misc_test.go — helpers.go misc: workdirFree, tailBuf, groupKill, tool wrappers, jsonUnmarshal.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ---- helpers without prior tests ----------------------------------------

func TestWorkdirFree(t *testing.T) {
	if got := workdirFree(t.TempDir()); got <= 0 {
		t.Fatalf("tempdir free=%d", got)
	}
	if got := workdirFree(filepath.Join(t.TempDir(), "nope")); got != -1 {
		t.Fatalf("missing dir free=%d want -1", got)
	}
}

// tailBuf keeps only the trailing 4KiB — hour-long progress spam must
// not grow memory, and Write must report len(p) per io.Writer.
func TestTailBufWrite(t *testing.T) {
	var tb tailBuf
	n, err := tb.Write([]byte("hello"))
	if n != 5 || err != nil {
		t.Fatalf("Write=%d,%v", n, err)
	}
	if tb.String() != "hello" {
		t.Fatalf("buf=%q", tb.String())
	}
	big := make([]byte, 5000)
	for i := range big {
		big[i] = 'x'
	}
	n, err = tb.Write(big)
	if n != 5000 || err != nil {
		t.Fatalf("big Write=%d,%v", n, err)
	}
	if len(tb.b) != 4096 || tb.String() != string(big[904:]) {
		t.Fatalf("cap len=%d", len(tb.b))
	}
}

// runAttach's pre-flight: an unresolvable target must fail through the
// emitErr seam before any run machinery spins up.
func TestRunAttachBadTarget(t *testing.T) {
	recs := stubEmitErr(t)
	var p Profile
	rc := runAttach(&p, t.TempDir(), t.TempDir(),
		filepath.Join(t.TempDir(), "missing.conf"), false)
	if rc != 1 {
		t.Fatalf("rc=%d", rc)
	}
	if e := lastErr(recs); e.code != "BAD_ATTACH" {
		t.Fatalf("err=%+v", e)
	}
}

// hostSnapshot drives real qemu-img against a temp qcow2 — the same
// binary the runner shells out to in production.
func TestHostSnapshotMatrix(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not on PATH")
	}
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	disk := filepath.Join(dir, "disk.qcow2")
	run := func(args ...string) {
		if out, err := exec.Command("qemu-img", args...).CombinedOutput(); err != nil {
			t.Fatalf("qemu-img %v: %v %s", args, err, out)
		}
	}
	run("create", "-f", "qcow2", disk, "8M")

	writeConf := func(body string) {
		os.WriteFile(conf, []byte(body), 0o644)
	}
	mkRun := func() *runCtx {
		return &runCtx{confPath: conf, artDir: dir,
			e: newEmitter("r", "vm", dir, dir, true), p: &Profile{}}
	}

	// No disk keys at all → named skip, not an error.
	writeConf("name=\"vm\"\n")
	out, rc, err := mkRun().hostSnapshot(VerifyCheck{})
	if err != nil || rc != 1 || out != "no disk in conf" {
		t.Fatalf("no-disk: %q %d %v", out, rc, err)
	}

	// Disk present but qemu-img cannot read it → tool error surfaced.
	writeConf("disk_img=\"missing.qcow2\"\n")
	out, rc, err = mkRun().hostSnapshot(VerifyCheck{})
	if err != nil || rc != 1 || !strings.HasPrefix(out, "qemu-img:") {
		t.Fatalf("bad-disk: %q %d %v", out, rc, err)
	}

	// Valid disk, zero snapshots → "no snapshots".
	writeConf("disk_img=\"disk.qcow2\"\n")
	out, rc, err = mkRun().hostSnapshot(VerifyCheck{})
	if err != nil || rc != 1 || out != "no snapshots" {
		t.Fatalf("empty: %q %d %v", out, rc, err)
	}

	// A named snapshot → pass; Expect short-circuits to the raw list.
	run("snapshot", "-c", "golden", disk)
	out, rc, err = mkRun().hostSnapshot(VerifyCheck{Expect: "golden"})
	if err != nil || rc != 0 || !strings.Contains(out, "golden") {
		t.Fatalf("expect: %q %d %v", out, rc, err)
	}
	out, rc, err = mkRun().hostSnapshot(VerifyCheck{})
	if err != nil || rc != 0 || !strings.Contains(out, "golden") {
		t.Fatalf("any: %q %d %v", out, rc, err)
	}
}

func TestGroupKill(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "sleep", "30")
	groupKill(cmd)
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatal("Setpgid not armed")
	}
	// Cancel before Start: no Process → nil, no panic.
	if err := cmd.Cancel(); err != nil {
		t.Fatalf("pre-start cancel: %v", err)
	}
	// After Start the group kill must reap the sleeper.
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	if err := cmd.Cancel(); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("sleeper survived group kill")
	}
}

// sshDialPassword must complete both auth methods it offers — plain
// password against the password server, and the keyboard-interactive
// challenge callback against the KI-only server (the cocoon-macos
// bootstrap path).

func TestToolWrappersErrors(t *testing.T) {
	if _, err := toolOut(context.Background(), "qp-no-such-tool-xyz"); err == nil {
		t.Fatal("missing tool must error")
	}
	if err := toolRunEnv(context.Background(), t.TempDir(),
		"qp-no-such-tool-xyz", nil, nil); err == nil {
		t.Fatal("missing toolRunEnv tool must error")
	}
	// A real binary that exits nonzero → wrapped exit status + tail.
	out, err := toolOut(context.Background(), "ls", "/qp-definitely-missing-dir")
	if err == nil {
		t.Fatalf("failing ls out=%q", out)
	}
	if !strings.Contains(err.Error(), "exit status") {
		t.Fatalf("err lacks exit status: %v", err)
	}
	if out != "" {
		t.Fatalf("stdout should stay empty, got %q", out)
	}
}

// Windows unattend helpers: password fallback, driver-path matrix
// (w10 gets qxldod), and the product-key gate that exempts Server.

func TestJSONUnmarshalError(t *testing.T) {
	var v map[string]any
	if err := jsonUnmarshal([]byte("{bad"), &v); err == nil {
		t.Fatal("malformed JSON must error")
	}
	if err := jsonUnmarshal([]byte(`{"a":1}`), &v); err != nil || v["a"] != float64(1) {
		t.Fatalf("valid JSON: %v %v", err, v)
	}
}

// Desktop dependency tables: package candidates per pkg-manager,
// service groups per init, optional services and the enable command
// builder — all pure lookups.
