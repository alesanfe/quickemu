// clone_identity_test.go — QE-11 clone identity regeneration: an
// explicit macaddr/extra_macs must not survive the clone byte-identical,
// because two guests answering the same address on one network segment
// is the collision cloning exists to avoid.
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCloneRegeneratesExplicitMAC(t *testing.T) {
	parent, dir := mkVM(t, "macsrc")
	conf := filepath.Join(parent, "macsrc.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\ndisk_img=\"macsrc/disk.qcow2\"\n"+
		"macaddr=\"52:54:00:aa:bb:cc\"\n"), 0o600)
	env := []string{"QE_VMCONF=" + conf}
	o, rc := runTool(t, env, "clone", dir, "macdst")
	if rc != 0 {
		t.Fatalf("clone rc=%d %s", rc, o)
	}
	b, err := os.ReadFile(filepath.Join(parent, "macdst.conf"))
	if err != nil {
		t.Fatal("clone conf missing")
	}
	if strings.Contains(string(b), "aa:bb:cc") {
		t.Fatalf("clone inherited the source MAC verbatim:\n%s", b)
	}
	if !strings.Contains(string(b), "macaddr=\"52:54:00:") {
		t.Fatalf("clone conf carries no regenerated macaddr:\n%s", b)
	}
	// The source conf keeps its pinned identity — regeneration is a
	// property of the copy, never a mutation of the original.
	sb, _ := os.ReadFile(conf)
	if !strings.Contains(string(sb), "aa:bb:cc") {
		t.Fatal("source conf MAC was rewritten")
	}
}

func TestCloneRegeneratesExtraMacs(t *testing.T) {
	parent, dir := mkVM(t, "xmsrc")
	conf := filepath.Join(parent, "xmsrc.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\ndisk_img=\"xmsrc/disk.qcow2\"\n"+
		"extra_macs=\"52:54:00:01:01:01 52:54:00:02:02:02\"\n"), 0o600)
	env := []string{"QE_VMCONF=" + conf}
	o, rc := runTool(t, env, "clone", dir, "xmdst")
	if rc != 0 {
		t.Fatalf("clone rc=%d %s", rc, o)
	}
	b, err := os.ReadFile(filepath.Join(parent, "xmdst.conf"))
	if err != nil {
		t.Fatal("clone conf missing")
	}
	if strings.Contains(string(b), "01:01:01") || strings.Contains(string(b), "02:02:02") {
		t.Fatalf("clone inherited extra_macs verbatim:\n%s", b)
	}
	// Both entries regenerate — the list shape is preserved.
	if strings.Count(string(b), "52:54:00:") != 2 {
		t.Fatalf("extra_macs must regenerate every entry:\n%s", b)
	}
}

func TestCloneWithoutMACStaysClean(t *testing.T) {
	parent, dir := mkVM(t, "nomacsrc")
	conf := filepath.Join(parent, "nomacsrc.conf")
	// mkVM's conf carries no macaddr — the clone must not grow one.
	env := []string{"QE_VMCONF=" + conf}
	o, rc := runTool(t, env, "clone", dir, "nomacdst")
	if rc != 0 {
		t.Fatalf("clone rc=%d %s", rc, o)
	}
	b, err := os.ReadFile(filepath.Join(parent, "nomacdst.conf"))
	if err != nil {
		t.Fatal("clone conf missing")
	}
	if strings.Contains(string(b), "macaddr") || strings.Contains(string(b), "mac_addr") {
		t.Fatalf("clone grew a MAC the source never had:\n%s", b)
	}
}

func TestCloneDryPlanReportsMACRegeneration(t *testing.T) {
	parent, dir := mkVM(t, "dmacsrc")
	conf := filepath.Join(parent, "dmacsrc.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\ndisk_img=\"dmacsrc/disk.qcow2\"\n"+
		"macaddr=\"52:54:00:aa:bb:cc\"\n"), 0o600)
	out, rc := runTool(t, dryRunEnv(parent, "dmacsrc"), "clone", dir, "dmacdst", "--dry-run")
	if rc != 0 {
		t.Fatalf("dry clone rc=%d out=%s", rc, out)
	}
	data := decodeDryEnvelope(t, out)["data"].(map[string]any)
	if data["macRegenerated"] != true {
		t.Fatalf("plan must report the regeneration: %v", data)
	}
	if _, err := os.Stat(filepath.Join(parent, "dmacdst.conf")); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote the clone conf")
	}
}

func TestRegenCloneMACsUnit(t *testing.T) {
	in := "guest_os=\"linux\"\nmacaddr=\"52:54:00:aa:bb:cc\"\nextra_macs=\"52:54:00:01:01:01\"\n"
	out := regenCloneMACs(in)
	if strings.Contains(out, "aa:bb:cc") || strings.Contains(out, "01:01:01") {
		t.Fatalf("verbatim MACs survive:\n%s", out)
	}
	if !strings.Contains(out, "guest_os=\"linux\"") {
		t.Fatalf("unrelated keys mangled:\n%s", out)
	}
	// Two successive generations never collide.
	if newMAC() == newMAC() {
		t.Fatal("consecutive MACs collided")
	}
}
