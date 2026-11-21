package main

// ssh_test.go — offline tests of ssh.go: ephemeral keypair
// generation, shell quoting and the dial-refused path.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- ssh.go -----------------------------------------------------------------

func TestGenKeypair(t *testing.T) {
	k, err := genKeypair("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(k.pub, "ssh-ed25519") || k.signer == nil ||
		k.privPath != "" {
		t.Fatalf("keypair %+v", k)
	}
	art := t.TempDir()
	k2, err := genKeypair(art)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"id_ed25519", "id_ed25519.pub"} {
		st, err := os.Stat(filepath.Join(art, f))
		if err != nil || st.Size() == 0 {
			t.Fatalf("%s missing", f)
		}
	}
	b, _ := os.ReadFile(k2.privPath)
	if !strings.Contains(string(b), "PRIVATE KEY") {
		t.Fatal("pem not written")
	}
	if k.pub == k2.pub {
		t.Fatal("keypairs must be unique")
	}
}

func TestShellQ(t *testing.T) {
	if shellQ("abc") != "'abc'" {
		t.Fatal("plain")
	}
	if shellQ("a'b") != `'a'\''b'` {
		t.Fatalf("quote %s", shellQ("a'b"))
	}
	if shellQ("") != "''" {
		t.Fatal("empty")
	}
}

func TestSSHDialRefused(t *testing.T) {
	k, _ := genKeypair("")
	port, _ := freePort()
	if _, err := sshDial(port, "u", k.signer); err == nil {
		t.Fatal("closed port must fail")
	}
}
