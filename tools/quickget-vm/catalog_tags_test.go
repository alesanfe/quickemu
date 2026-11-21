// catalog_tags_test.go — offline tests for catalog taxonomy
// propagation: quickget-vm resolves artifact tags through
// `quickget-catalog tags` and mkconf stamps them as catalog_tags=
// in the generated conf, distinct from user-managed tags=.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMkconfWritesCatalogTags(t *testing.T) {
	base := t.TempDir()
	cwd, _ := os.Getwd()
	if err := os.Chdir(base); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	if rc := mkconf("linux", "24.04", "", "", "", "tag-vm", "amd64", "desktop,gnome,installer"); rc != 0 {
		t.Fatal("mkconf rejected catalog tags")
	}
	b, err := os.ReadFile(filepath.Join(base, "tag-vm.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "catalog_tags=\"desktop,gnome,installer\"\n") {
		t.Fatalf("conf missing catalog_tags: %s", b)
	}
	// No tags → no key at all.
	if rc := mkconf("linux", "24.04", "", "", "", "plain-vm", "amd64", ""); rc != 0 {
		t.Fatal("mkconf failed without tags")
	}
	b, _ = os.ReadFile(filepath.Join(base, "plain-vm.conf"))
	if strings.Contains(string(b), "catalog_tags") {
		t.Fatalf("conf gained unexpected catalog_tags: %s", b)
	}
}

func TestMkconfRejectsUnsafeCatalogTags(t *testing.T) {
	base := t.TempDir()
	cwd, _ := os.Getwd()
	if err := os.Chdir(base); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	for _, tags := range []string{"bad\"tag", "two\nlines", "cr\ret"} {
		if rc := mkconf("linux", "24.04", "", "", "", "v", "amd64", tags); rc == 0 {
			t.Fatalf("mkconf accepted unsafe catalog_tags %q", tags)
		}
	}
}

func TestResolveArtifactTagsArgsAndOutput(t *testing.T) {
	old := execCommand
	defer func() { execCommand = old }()
	var gotName string
	var gotArgs []string
	execCommand = func(name string, args ...string) *exec.Cmd {
		gotName = name
		gotArgs = append([]string{}, args...)
		return exec.Command("echo", "desktop,xfce")
	}
	if got := resolveArtifactTags("/fake/catalog", "tiny", "1.0", "virt"); got != "desktop,xfce" {
		t.Fatalf("tags %q", got)
	}
	if gotName != "/fake/catalog" {
		t.Fatalf("catalog tool %q", gotName)
	}
	want := []string{"tags", "tiny", "1.0", "virt"}
	if strings.Join(gotArgs, " ") != strings.Join(want, " ") {
		t.Fatalf("args %v want %v", gotArgs, want)
	}
	// Empty release/edition are omitted, not passed as empty operands.
	resolveArtifactTags("/fake/catalog", "tiny", "", "")
	if strings.Join(gotArgs, " ") != "tags tiny" {
		t.Fatalf("bare args %v", gotArgs)
	}
}

func TestResolveArtifactTagsFailureIsEmpty(t *testing.T) {
	old := execCommand
	defer func() { execCommand = old }()
	execCommand = func(name string, args ...string) *exec.Cmd {
		return exec.Command("false")
	}
	if got := resolveArtifactTags("/fake/catalog", "tiny", "1.0", ""); got != "" {
		t.Fatalf("failure yielded tags %q", got)
	}
}
