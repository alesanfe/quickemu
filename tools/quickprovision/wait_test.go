package main

// wait_test.go — offline tests of wait.go: free-port probing,
// pid-file liveness, SSH wait timeout/cancel and the serial tail.

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- wait.go ------------------------------------------------------------------

func TestFreePort(t *testing.T) {
	p, err := freePort()
	if err != nil || p <= 0 {
		t.Fatalf("port %d %v", p, err)
	}
}

func TestWaitPIDGone(t *testing.T) {
	dir := t.TempDir()
	e := newEmitter("r", "", "", "", true)
	ctx := context.Background()
	// no pidfile → immediately gone.
	if err := waitPIDGone(ctx, e, dir, "vm", time.Second); err != nil {
		t.Fatal(err)
	}
	// dead pid → gone.
	os.WriteFile(filepath.Join(dir, "vm.pid"), []byte("99999999"), 0o600)
	if err := waitPIDGone(ctx, e, dir, "vm", time.Second); err != nil {
		t.Fatal(err)
	}
	// alive pid (self) → still running → times out.
	os.WriteFile(filepath.Join(dir, "vm.pid"), []byte(fmt.Sprint(os.Getpid())), 0o600)
	if err := waitPIDGone(ctx, e, dir, "vm", 100*time.Millisecond); err == nil {
		t.Fatal("alive pid must time out")
	}
	// cancel path.
	c2, cancel := context.WithCancel(ctx)
	cancel()
	if err := waitPIDGone(c2, e, dir, "vm", time.Minute); err != context.Canceled {
		t.Fatalf("cancel %v", err)
	}
}

func TestWaitSSHTimeoutAndCancel(t *testing.T) {
	e := newEmitter("r", "", "", "", true)
	k, _ := genKeypair("")
	port, _ := freePort() // closed port — dial refused instantly
	ctx := context.Background()
	if err := waitSSH(ctx, e, port, "u", k, 50*time.Millisecond); err == nil ||
		!strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("timeout %v", err)
	}
	c2, cancel := context.WithCancel(ctx)
	cancel()
	if err := waitSSH(c2, e, port, "u", k, time.Minute); err != context.Canceled {
		t.Fatalf("cancel %v", err)
	}
}

func TestTailSerial(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "s.sock")
	log := filepath.Join(dir, "serial.log")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix sockets")
	}
	defer l.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := newEmitter("r", "", "", "", true)
	done := make(chan struct{})
	go func() { tailSerial(ctx, sock, log, e, &serialTap{}); close(done) }()
	go func() {
		c, err := l.Accept()
		if err == nil {
			c.Write([]byte("serial-bytes"))
			c.Close()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(log); strings.Contains(string(b), "serial-bytes") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("serial bytes never logged")
}
