package main

// ssh_helpers_test.go — boundary tests for ssh.go helpers that the
// round-trip tests don't reach: key (de)serialization edges, remote
// write failures, and quoting corner cases.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testKey mints a throwaway signer for the pubkey-only fake sshd.
func testKey(t *testing.T) *keypair {
	t.Helper()
	k, err := genKeypair("")
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestPubKeyBlob(t *testing.T) {
	if got := pubKeyBlob("ssh-ed25519 AAAA comment"); got != "AAAA" {
		t.Fatalf("blob = %q", got)
	}
	// Single-field line returns itself; empty returns empty.
	if got := pubKeyBlob("onlyfield"); got != "onlyfield" {
		t.Fatalf("single = %q", got)
	}
	if got := pubKeyBlob(""); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

func TestLoadKeypair(t *testing.T) {
	dir := t.TempDir()
	// Missing private key.
	if _, err := loadKeypair(dir); err == nil {
		t.Fatal("missing key should error")
	}
	// Garbage private key.
	os.WriteFile(filepath.Join(dir, "id_ed25519"), []byte("junk"), 0o600)
	if _, err := loadKeypair(dir); err == nil {
		t.Fatal("corrupt key should error")
	}
	// Valid keypair round-trip via genKeypair's file output.
	kp, err := genKeypair(dir)
	if err != nil {
		t.Fatal(err)
	}
	if kp.privPath == "" {
		t.Fatal("genKeypair(artDir) should write id_ed25519")
	}
	got, err := loadKeypair(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got.pub == "" || got.privPath == "" || got.signer == nil {
		t.Fatalf("keypair = %+v", got)
	}
	// .pub missing → error even with valid private key.
	dir2 := t.TempDir()
	if _, err := genKeypair(dir2); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(dir2, "id_ed25519.pub"))
	if _, err := loadKeypair(dir2); err == nil {
		t.Fatal("missing .pub should error")
	}
}

func TestPsq(t *testing.T) {
	if got := psq("a'b'c"); got != "a''b''c" {
		t.Fatalf("psq = %q", got)
	}
	if got := psq("plain"); got != "plain" {
		t.Fatalf("psq plain = %q", got)
	}
	if got := psq("'"); got != "''" {
		t.Fatalf("psq quote = %q", got)
	}
}

// sshWrite drops content via `sudo tee` — success and remote-failure
// paths against the in-process sshd.
func TestSSHWritePaths(t *testing.T) {
	var sawCmd string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		sawCmd = cmd
		return "", 0
	})
	c, err := sshDial(srv.port(), "u", testKey(t).signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := sshWrite(c, "/tmp/f.txt", "0644", []byte("data")); err != nil {
		t.Fatalf("sshWrite: %v", err)
	}
	for _, want := range []string{"sudo tee '/tmp/f.txt'", "sudo chmod '0644' '/tmp/f.txt'"} {
		if !strings.Contains(sawCmd, want) {
			t.Fatalf("cmd %q missing %q", sawCmd, want)
		}
	}
	// Remote failure propagates as error.
	srv2 := startSSHServer(t, func(string) (string, int) { return "denied", 1 })
	c2, err := sshDial(srv2.port(), "u", testKey(t).signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if err := sshWrite(c2, "/tmp/f", "0644", []byte("x")); err == nil {
		t.Fatal("rc!=0 should error")
	}
}

// sshWriteWin emits the base64 PowerShell write and surfaces rc!=0.
func TestSSHWriteWinPaths(t *testing.T) {
	var sawCmd string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		sawCmd = cmd
		return "", 0
	})
	c, err := sshDial(srv.port(), "u", testKey(t).signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := sshWriteWin(c, `C:\qp\f.txt`, []byte("hi")); err != nil {
		t.Fatalf("sshWriteWin: %v", err)
	}
	if !strings.Contains(sawCmd, "WriteAllBytes") ||
		!strings.Contains(sawCmd, "powershell") {
		t.Fatalf("cmd = %q", sawCmd)
	}
	// Path quote escaping flows through psq.
	srv2 := startSSHServer(t, func(cmd string) (string, int) {
		sawCmd = cmd
		return "boom", 3
	})
	c2, err := sshDial(srv2.port(), "u", testKey(t).signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if err := sshWriteWin(c2, "C:\\it's.txt", []byte("x")); err == nil {
		t.Fatal("rc!=0 should error")
	}
	if !strings.Contains(sawCmd, "it''s.txt") {
		t.Fatalf("psq escape missing in %q", sawCmd)
	}
}
