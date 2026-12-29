package main

// ssh_dial_retry_test.go — regression coverage for dialSSHWait: the
// phase-entry dial must survive transient handshake failure on a
// freshly booted guest instead of killing the run on its first
// timeout (the windows-server-2025 sweep run died this way after
// 61 minutes of install work — wait-ssh passed, provision passed,
// one slow verify handshake ended the run).

import (
	"context"
	"net"
	"testing"
	"time"
)

// reservePort grabs a free port and releases it — nothing listens on
// it afterwards, so dials fail fast with connection-refused.
func reservePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return p
}

// The retry proof: connection-refused returns in milliseconds, so a
// single-shot dial would fail almost instantly — if the call is
// still inside the window after several seconds, the loop retried.
func TestDialSSHWaitRetriesWithinWindow(t *testing.T) {
	r, _ := testRunCtx(t)
	r.sshPort = reservePort(t)

	start := time.Now()
	c, err := r.dialSSHWait(context.Background(), 7*time.Second)
	if c != nil {
		c.Close()
		t.Fatal("no listener — no client")
	}
	if err == nil {
		t.Fatal("expected dial failure")
	}
	elapsed := time.Since(start)
	if elapsed < 3*time.Second {
		t.Fatalf("gave up after %s — single-shot behaviour, no retry", elapsed)
	}
	if elapsed > 12*time.Second {
		t.Fatalf("window not bounded: %s", elapsed)
	}
}

// A healthy sshd must dial clean on the first attempt — the retry
// loop adds no latency to the steady-state path.
func TestDialSSHWaitSucceedsFirstTry(t *testing.T) {
	srv := startSSHServer(t, func(string) (string, int) { return "", 0 })
	r, _ := testRunCtx(t)
	r.sshPort = srv.port()

	start := time.Now()
	c, err := r.dialSSHWait(context.Background(), 10*time.Second)
	if err != nil {
		t.Fatalf("healthy sshd must dial clean: %v", err)
	}
	c.Close()
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("first-try dial too slow: %s", elapsed)
	}
}

// A cancelled context aborts the wait promptly instead of running
// the window out.
func TestDialSSHWaitHonoursCancel(t *testing.T) {
	r, _ := testRunCtx(t)
	r.sshPort = reservePort(t)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(500 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	c, err := r.dialSSHWait(ctx, 30*time.Second)
	if c != nil {
		c.Close()
		t.Fatal("no listener — no client")
	}
	if err == nil {
		t.Fatal("expected error")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("cancel ignored: %s", elapsed)
	}
}
