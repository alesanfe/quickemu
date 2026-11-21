package main

// testssh_test.go — focused tests of the ssh.go client surface
// (ssh.go) against the shared in-process sshd from flow_test.go:
// exec/stdin/deadline round-trips, password auth and the
// waitSSHAuth retry matrix.

import (
	"context"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestSSHExecRoundTrip(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		switch {
		case strings.Contains(cmd, "uname"):
			return "guest1\n", 0
		case strings.Contains(cmd, "false"):
			return "no\n", 1
		}
		return "", 0
	})
	k, err := genKeypair("")
	if err != nil {
		t.Fatal(err)
	}
	c, err := sshDial(srv.port(), "dev", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	out, rc, err := sshExec(c, "uname -n")
	if err != nil || rc != 0 || out != "guest1\n" {
		t.Fatalf("exec = %q rc=%d err=%v", out, rc, err)
	}
	out, rc, err = sshExec(c, "false")
	if err != nil || rc != 1 || !strings.Contains(out, "no") {
		t.Fatalf("rc!=0 exec = %q rc=%d err=%v", out, rc, err)
	}
}

func TestSSHRunStdinPayload(t *testing.T) {
	var got string
	srv := startSSHServerIO(t, func(cmd string, stdin []byte) (string, int) {
		if strings.HasPrefix(cmd, "cat ") {
			got = string(stdin)
			return got, 0
		}
		return "", 0
	}, "")
	k, _ := genKeypair("")
	c, err := sshDial(srv.port(), "dev", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	out, rc, err := sshRunStdin(c, "cat /tmp/x", []byte("payload-123"))
	if err != nil || rc != 0 || out != "payload-123" {
		t.Fatalf("runStdin = %q rc=%d err=%v", out, rc, err)
	}
	if got != "payload-123" {
		t.Fatalf("server saw stdin %q", got)
	}
	// sshWrite pipes content through the same stdin channel — the
	// handler sees the tee payload (command line carries the path).
	var writeStdin string
	srv.handlerIO = func(cmd string, stdin []byte) (string, int) {
		writeStdin = string(stdin)
		return "", 0
	}
	if err := sshWrite(c, "/tmp/dst", "0644", []byte("filedata")); err != nil {
		t.Fatalf("sshWrite: %v", err)
	}
	if writeStdin != "filedata" {
		t.Fatalf("sshWrite stdin = %q", writeStdin)
	}
}

func TestSSHExecDeadline(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "sleep") {
			time.Sleep(10 * time.Second)
		}
		return "done", 0
	})
	k, _ := genKeypair("")
	c, err := sshDial(srv.port(), "dev", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	_, _, err = sshExecDeadline(c, "sleep 60", 300*time.Millisecond)
	if err != errSSHDeadline {
		t.Fatalf("deadline err = %v", err)
	}
	out, rc, err := sshExecDeadline(c, "echo hi", time.Second)
	if err != nil || rc != 0 || out != "done" {
		t.Fatalf("fast exec = %q rc=%d err=%v", out, rc, err)
	}
}

func TestSSHPasswordAuth(t *testing.T) {
	srv := startSSHServerPassword(t, func(string) (string, int) { return "", 0 })
	c, err := sshDialPassword(srv.port(), "dev", "secret")
	if err != nil {
		t.Fatalf("password dial: %v", err)
	}
	c.Close()
}

func TestWaitSSHAuthMatrix(t *testing.T) {
	k, _ := genKeypair("")
	e := newEmitter("r", "vm", t.TempDir(), t.TempDir(), true)

	// Server already up → first dial succeeds.
	srv := startSSHServer(t, func(string) (string, int) { return "", 0 })
	if err := waitSSHAuth(context.Background(), e, srv.port(), "dev",
		30*time.Second, ssh.PublicKeys(k.signer)); err != nil {
		t.Fatalf("waitSSHAuth live: %v", err)
	}
	if srv.conns.Load() < 1 {
		t.Fatal("server saw no connection")
	}
	// Closed port → timeout with last-error text.
	port, _ := freePort()
	start := time.Now()
	err := waitSSHAuth(context.Background(), e, port, "dev",
		5*time.Second, ssh.PublicKeys(k.signer))
	if err == nil || !strings.Contains(err.Error(), "ssh not reachable") {
		t.Fatalf("waitSSHAuth closed: %v", err)
	}
	if time.Since(start) < 4*time.Second {
		t.Fatal("waitSSHAuth returned before first retry sleep")
	}
	// ctx cancel mid-wait.
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	if err := waitSSHAuth(ctx, e, port, "dev", time.Minute,
		ssh.PublicKeys(k.signer)); err != context.Canceled {
		t.Fatalf("waitSSHAuth cancel: %v", err)
	}
}
