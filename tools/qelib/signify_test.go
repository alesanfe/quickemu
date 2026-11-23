package qelib

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func signifyPubFile(pub ed25519.PublicKey, keynum []byte) string {
	blob := append([]byte("Ed"), keynum...)
	blob = append(blob, pub...)
	return "untrusted comment: test key\n" + base64.StdEncoding.EncodeToString(blob) + "\n"
}

func signifySigFile(msg []byte, priv ed25519.PrivateKey, keynum []byte) string {
	sig := ed25519.Sign(priv, msg)
	blob := append([]byte("Ed"), keynum...)
	blob = append(blob, sig...)
	return "untrusted comment: test sig\n" + base64.StdEncoding.EncodeToString(blob) + "\n"
}

func TestVerifySignify(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	kn := []byte("KEYNUM01")
	msg := []byte("SHA256 (install80.iso) = deadbeef\n")
	pubF := signifyPubFile(pub, kn)
	sigF := signifySigFile(msg, priv, kn)
	if err := VerifySignify(msg, []byte(sigF), []byte(pubF)); err != nil {
		t.Fatalf("valid signify rejected: %v", err)
	}
	// Tampered message fails.
	if err := VerifySignify([]byte("SHA256 (install80.iso) = cafe\n"), []byte(sigF), []byte(pubF)); err == nil {
		t.Fatal("tampered message accepted")
	}
	// Keynum mismatch fails.
	other := signifySigFile(msg, priv, []byte("OTHERNUM"))
	if err := VerifySignify(msg, []byte(other), []byte(pubF)); err == nil {
		t.Fatal("keynum mismatch accepted")
	}
	// Wrong key fails.
	pub2, _, _ := ed25519.GenerateKey(rand.Reader)
	if err := VerifySignify(msg, []byte(sigF), []byte(signifyPubFile(pub2, kn))); err == nil {
		t.Fatal("wrong key accepted")
	}
}
