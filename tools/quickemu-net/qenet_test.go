package main

// Live smoke over real userns+netns — skipped where the kernel
// forbids unprivileged userns (the honest environment gate).

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Build the real binary once — unshare re-execs it inside the netns
// and AppArmor denies /tmp/go-build paths on Ubuntu hosts.
var builtExe string

func TestMain(m *testing.M) {
	exe := filepath.Join(os.TempDir(), "qenet-testbin")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		os.Stderr.Write(out)
		os.Exit(1)
	}
	builtExe = exe
	os.Setenv("QENET_EXE", exe)
	code := m.Run()
	os.Remove(exe)
	os.Exit(code)
}

func TestNetLifecycle(t *testing.T) {
	if rc := cmdCreate([]string{"tnet", "--no-dhcp"}); rc != 0 {
		t.Skip("userns netns unavailable on this host")
	}
	t.Cleanup(func() {
		run([]string{"qenet", "destroy", "tnet"})
	})
	s, err := readState("tnet")
	if err != nil {
		t.Fatal(err)
	}
	if s.Gateway == "" || s.Bridge == "" {
		t.Fatalf("bad state %+v", s)
	}
	// tap fd arrives usable
	rep, fd, err := ask("tnet", "tap")
	if err != nil || fd < 0 || rep != "ok" {
		t.Fatalf("tap: rep=%q fd=%d err=%v", rep, fd, err)
	}
	// exec inside the netns
	rep, _, err = ask("tnet", "exec ip -o link show")
	if err != nil || !strings.Contains(rep, s.Bridge) {
		t.Fatalf("exec: %q %v", rep, err)
	}
	// second net coexists
	if rc := cmdCreate([]string{"tnet2", "--subnet", "10.98.0.0/24", "--no-dhcp"}); rc != 0 {
		t.Fatal("second net failed")
	}
	defer func() { run([]string{"qenet", "destroy", "tnet2"}) }()
	if len(listNets()) < 2 {
		t.Fatal("ls lost nets")
	}
	// stale row: dead pid self-prunes
	s.Pid = 99999999
	writeState(s)
	if _, err := readState("tnet"); err == nil {
		t.Fatal("dead holder must prune the row")
	}
}

// Regression for the live bug: a blocking `exec` must not wedge the
// control loop — status/tap/die must keep being served while a slow
// command is still running.
func TestExecDoesNotWedgeControlLoop(t *testing.T) {
	if rc := cmdCreate([]string{"wedge", "--subnet", "10.97.0.0/24", "--no-dhcp"}); rc != 0 {
		t.Skip("userns netns unavailable on this host")
	}
	t.Cleanup(func() { run([]string{"qenet", "destroy", "wedge"}) })

	// Fire a long-running exec in the background — it must not block
	// the handler for the requests below.
	done := make(chan struct{})
	go func() {
		defer close(done)
		ask("wedge", "exec sleep 8")
	}()
	// Let the agent pick it up, then prove the loop stays responsive.
	time.Sleep(300 * time.Millisecond)
	deadline := time.Now().Add(4 * time.Second)
	for i := 0; i < 20 && time.Now().Before(deadline); i++ {
		rep, _, err := ask("wedge", "status")
		if err != nil || !strings.HasPrefix(rep, "ok") {
			t.Fatalf("control loop wedged by exec: rep=%q err=%v", rep, err)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// create must refuse a subnet already owned by a live net and a
// malformed CIDR — silent collisions would twin the gateway IP.
func TestCreateRejectsSubnetCollision(t *testing.T) {
	if rc := cmdCreate([]string{"col", "--subnet", "10.96.0.0/24", "--no-dhcp"}); rc != 0 {
		t.Skip("userns netns unavailable on this host")
	}
	t.Cleanup(func() { run([]string{"qenet", "destroy", "col"}) })
	if rc := cmdCreate([]string{"col2", "--subnet", "10.96.0.0/24", "--no-dhcp"}); rc == 0 {
		t.Fatal("duplicate subnet accepted")
	}
	if rc := cmdCreate([]string{"bad", "--subnet", "10.96.0.0/33", "--no-dhcp"}); rc == 0 {
		t.Fatal("invalid CIDR accepted")
	}
}
