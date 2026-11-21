// catalog_tags_test.go — offline tests for catalog taxonomy
// propagation: quickgetc resolves artifact tags through
// `quickget-catalog tags` and makeVMConfig stamps them as
// catalog_tags= in the generated conf.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveCatalogTagsArgsAndFallback(t *testing.T) {
	old := execCommand
	defer func() { execCommand = old }()
	var calls [][]string
	execCommand = func(name string, args ...string) *exec.Cmd {
		calls = append(calls, append([]string{name}, args...))
		// First spelling misses (empty output), de-hyphenated hits.
		if args[1] == "ubuntu-cinnamon" {
			return exec.Command("true")
		}
		return exec.Command("echo", "cinnamon")
	}
	if got := resolveCatalogTags("/fake/catalog", "ubuntu-cinnamon", "26.10", ""); got != "cinnamon" {
		t.Fatalf("tags %q", got)
	}
	if len(calls) != 2 || calls[0][2] != "ubuntu-cinnamon" || calls[1][2] != "ubuntucinnamon" {
		t.Fatalf("calls %v", calls)
	}
	// Edition is appended only when non-empty.
	calls = nil
	resolveCatalogTags("/fake/catalog", "debian", "13", "xfce")
	if strings.Join(calls[0][1:], " ") != "tags debian 13 xfce" {
		t.Fatalf("args %v", calls[0])
	}
}

func TestResolveCatalogTagsNoFallbackWithoutHyphen(t *testing.T) {
	old := execCommand
	defer func() { execCommand = old }()
	calls := 0
	execCommand = func(name string, args ...string) *exec.Cmd {
		calls++
		return exec.Command("true")
	}
	if got := resolveCatalogTags("/fake/catalog", "alpine", "v3.24", ""); got != "" {
		t.Fatalf("tags %q", got)
	}
	if calls != 1 {
		t.Fatalf("hyphen-less name retried %d times", calls)
	}
}

func TestResolveCatalogTagsFailureIsEmpty(t *testing.T) {
	old := execCommand
	defer func() { execCommand = old }()
	execCommand = func(name string, args ...string) *exec.Cmd {
		return exec.Command("false")
	}
	if got := resolveCatalogTags("/fake/catalog", "tiny", "1.0", "virt"); got != "" {
		t.Fatalf("failure yielded tags %q", got)
	}
}

func TestMakeVMConfigWritesCatalogTags(t *testing.T) {
	dir := t.TempDir()
	cwd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)

	old := execCommand
	defer func() { execCommand = old }()
	// FindTool must resolve *something* — plant a fake quickget-catalog
	// on PATH; execCommand is stubbed so it never actually runs.
	fakebin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakebin, "quickget-catalog"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakebin+string(os.PathListSeparator)+os.Getenv("PATH"))
	execCommand = func(name string, args ...string) *exec.Cmd {
		return exec.Command("echo", "desktop,gnome")
	}

	e := &OSEntry{Name: "ubuntu", GuestOS: "linux"}
	entry := &Release{Release: "26.10", Arch: "x86_64",
		IMG: []Source{{FileName: "ubuntu.img"}}}
	vmPath := filepath.Join(dir, "tagvm")
	os.MkdirAll(vmPath, 0o755)
	images := map[string]string{"img": vmPath + "/ubuntu.img"}
	if rc := makeVMConfig(e, entry, vmPath, images); rc != 0 {
		t.Fatalf("makeVMConfig rc=%d", rc)
	}
	b, err := os.ReadFile(vmPath + ".conf")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "catalog_tags=\"desktop,gnome\"\n") {
		t.Fatalf("conf missing catalog_tags: %s", b)
	}
}
