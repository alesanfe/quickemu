package main

// wait_test.go — offline tests of wait.go: free-port probing,
// pid-file liveness, SSH wait timeout/cancel and the serial tail.

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

// --- boot-stall guard ---------------------------------------------------------

// fakeQMP serves the minimal QMP exchange qmpBlockActivity performs:
// greeting, then per-command replies — {"return":{}} for anything
// but query-blockstats, which reports the caller-controlled total.
func fakeQMPBlockStats(t *testing.T, activity *int64) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "qmp.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix sockets")
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				fmt.Fprintln(c, `{"QMP": {"version": {}}}`)
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if strings.Contains(line, "query-blockstats") {
						fmt.Fprintf(c,
							`{"return":[{"stats":{"rd_bytes":%d,"wr_bytes":0}}]}`+"\n",
							atomic.LoadInt64(activity))
						return
					}
					fmt.Fprintln(c, `{"return":{}}`)
				}
			}(c)
		}
	}()
	return sock
}

func TestQmpBlockActivity(t *testing.T) {
	var act int64 = 4096
	sock := fakeQMPBlockStats(t, &act)
	if got := qmpBlockActivity(context.Background(), sock); got != 4096 {
		t.Fatalf("activity=%d want 4096", got)
	}
	atomic.StoreInt64(&act, 8192)
	if got := qmpBlockActivity(context.Background(), sock); got != 8192 {
		t.Fatalf("activity=%d want 8192", got)
	}
	if got := qmpBlockActivity(context.Background(),
		filepath.Join(t.TempDir(), "missing.sock")); got != -1 {
		t.Fatalf("missing socket activity=%d want -1", got)
	}
}

func TestBootStallGuardArming(t *testing.T) {
	t.Setenv("QE_STALL_MINUTES", "")
	ctx := context.Background()
	if g := newBootStallGuard(ctx, t.TempDir(), "vm", 3*time.Minute); g != nil {
		t.Fatal("3-minute shutdown wait must not arm the stall guard")
	}
	if g := newBootStallGuard(ctx, t.TempDir(), "vm", 30*time.Minute); g == nil {
		t.Fatal("install-scale wait must arm the stall guard")
	}
	t.Setenv("QE_STALL_MINUTES", "0")
	if g := newBootStallGuard(ctx, t.TempDir(), "vm", 30*time.Minute); g != nil {
		t.Fatal("QE_STALL_MINUTES=0 must disable the guard")
	}
}

func TestBootStallGuardFiresOnFrozenDisk(t *testing.T) {
	var act int64 = 1024
	sock := fakeQMPBlockStats(t, &act)
	e := newEmitter("r", "", "", "", true)
	g := &bootStallGuard{
		ctx:     context.Background(),
		qmpPath: sock,
		last:    act,
		lastChg: time.Now().Add(-time.Hour),
		window:  time.Minute,
	}
	if err := g.check(e); err == nil ||
		!strings.Contains(err.Error(), "no disk activity") {
		t.Fatalf("frozen disk must fail the wait, got %v", err)
	}
}

func TestBootStallGuardQuietWhileActive(t *testing.T) {
	var act int64 = 1024
	sock := fakeQMPBlockStats(t, &act)
	e := newEmitter("r", "", "", "", true)
	g := &bootStallGuard{
		ctx:     context.Background(),
		qmpPath: sock,
		last:    -1, // first sample always counts as activity
		lastChg: time.Now().Add(-time.Hour),
		window:  time.Minute,
	}
	if err := g.check(e); err != nil {
		t.Fatalf("first sample must not stall: %v", err)
	}
	// Frozen for less than the window → still quiet.
	g.lastChg = time.Now()
	if err := g.check(e); err != nil {
		t.Fatalf("fresh activity must not stall: %v", err)
	}
	// Monitor unreachable → unknown, never a stall.
	g.qmpPath = filepath.Join(t.TempDir(), "missing.sock")
	g.lastChg = time.Now().Add(-time.Hour)
	if err := g.check(e); err != nil {
		t.Fatalf("unreachable monitor must disarm, got %v", err)
	}
}
