package main

// testkit_test.go — shared offline fixtures for the whole package:
// the canonical runCtx (profile + keypair + conf), the profile
// writer, and the NewTest* builders that replaced ad-hoc fixtures.
// Everything here is hermetic — no network, no real VM.

import (
	"bytes"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeProfile(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), "p.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func testRunCtx(t *testing.T) (*runCtx, string) {
	dir := t.TempDir()
	kp, err := genKeypair(filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	var p Profile
	p.Identity.Hostname = "h1"
	p.Identity.Username = "u1"
	p.Machine.RAM = "4G"
	p.Machine.CPUs = 2
	p.Automation.InstallTimeoutMin = 1
	p.Automation.SSHTimeoutMin = 1
	conf := filepath.Join(dir, "vm.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o600)
	r := &runCtx{p: &p, prov: &noCloudImage{}, kp: kp, confPath: conf,
		vmDir: dir, vmName: "vm", runID: "run-1", sshPort: 2222}
	return r, dir
}

// NewTestISO builds a real ISO9660 image with the given files via
// the same diskfs path writeSeedISO uses.
func NewTestISO(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	mapped := map[string]string{}
	for inIso, content := range files {
		src := filepath.Join(dir, "src"+strings.ReplaceAll(inIso, "/", "_"))
		if err := os.WriteFile(src, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		mapped[inIso] = src
	}
	out := filepath.Join(dir, "test.iso")
	if err := writeSeedISO(out, mapped); err != nil {
		t.Fatal(err)
	}
	return out
}

// NewTestInitramfs writes a minimal valid newc cpio (one init entry
// + trailer) re-encoded under codec and returns its path plus the
// raw bytes — enough for initramfsMagic/decode/inject consumers.
func NewTestInitramfs(t *testing.T, codec initramfsCodec) (string, []byte) {
	t.Helper()
	var cpio bytes.Buffer
	writeNewcEntry(&cpio, "init", []byte("#!/bin/sh\nexit 0\n"), 0o755)
	writeNewcEntry(&cpio, "TRAILER!!!", nil, 0)
	padTo(&cpio, 512)
	path := filepath.Join(t.TempDir(), "initrd")
	if err := encodeInitramfs(path, codec, cpio.Bytes()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, raw
}

// NewTestProvider resolves a registered provider token to a fresh
// instance — the single lookup point tests use instead of repeating
// providerCtors["…"]() everywhere.
func NewTestProvider(t *testing.T, token string) provider {
	t.Helper()
	ctor, ok := providerCtors[token]
	if !ok {
		t.Fatalf("unknown provider token %q", token)
	}
	return ctor()
}

// commandLines extracts every <CommandLine>…</CommandLine> body from a
// rendered answer file and returns the XML-unescaped text — the semantic
// layer tests should assert against once FirstLogonCommands hide
// plaintext tokens ("qemu-ga", "OpenSSH-Win64") inside whatever shell
// wrapper is used (powershell -Command, cmd.exe builtins, …).
func commandLines(t *testing.T, doc string) []string {
	t.Helper()
	var out []string
	dec := xml.NewDecoder(strings.NewReader(doc))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("bad XML in commandLines: %v", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "CommandLine" {
			continue
		}
		var buf strings.Builder
		depth := 1
		for depth > 0 {
			tok, err = dec.Token()
			if err != nil {
				t.Fatalf("unterminated CommandLine: %v", err)
			}
			switch t2 := tok.(type) {
			case xml.StartElement:
				depth++
			case xml.EndElement:
				depth--
			case xml.CharData:
				if depth == 1 {
					buf.Write(t2)
				}
			}
		}
		out = append(out, buf.String())
	}
	if len(out) == 0 {
		t.Fatal("no CommandLine elements found")
	}
	return out
}
