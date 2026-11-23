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
	if rc := mkconf("linux", "24.04", "", "", "", "tag-vm", "amd64", "desktop,gnome,installer", vomFacts{}); rc != 0 {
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
	if rc := mkconf("linux", "24.04", "", "", "", "plain-vm", "amd64", "", vomFacts{}); rc != 0 {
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
		if rc := mkconf("linux", "24.04", "", "", "", "v", "amd64", tags, vomFacts{}); rc == 0 {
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

func TestMkconfWritesVomAddress(t *testing.T) {
	base := t.TempDir()
	cwd, _ := os.Getwd()
	if err := os.Chdir(base); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	if rc := mkconf("vom", "latest", "plan9-4e", "", "", "vom-vm", "amd64", "", vomFacts{Addr: "ip:172.16.0.9"}); rc != 0 {
		t.Fatal("mkconf rejected vom address")
	}
	b, err := os.ReadFile(filepath.Join(base, "vom-vm.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "# museum guest address: ip:172.16.0.9\n") {
		t.Fatalf("conf missing museum address comment: %s", b)
	}
	// No documented address → no comment line.
	if rc := mkconf("vom", "latest", "plan9-4e", "", "", "vom-plain", "amd64", "", vomFacts{}); rc != 0 {
		t.Fatal("mkconf failed without address")
	}
	b, _ = os.ReadFile(filepath.Join(base, "vom-plain.conf"))
	if strings.Contains(string(b), "museum guest address") {
		t.Fatalf("conf gained unexpected address comment: %s", b)
	}
	// A hostile address cannot smuggle conf lines through the comment.
	if rc := mkconf("vom", "latest", "x", "", "", "vom-bad", "amd64", "", vomFacts{Addr: "ip:1\nram=\"99G\""}); rc == 0 {
		t.Fatal("mkconf accepted unsafe vom address")
	}
}

func TestResolveVomFacts(t *testing.T) {
	old := execCommand
	defer func() { execCommand = old }()
	var gotArgs []string
	execCommand = func(name string, args ...string) *exec.Cmd {
		gotArgs = append([]string{}, args...)
		return exec.Command("echo", `{"network_addresses":"ip:172.16.0.9","boot_script":"qemu_cd","name":"Plan 9"}`)
	}
	if got := resolveVomFacts("/fake/catalog", "plan9-4e"); got.Addr != "ip:172.16.0.9" || got.BootScript != "qemu_cd" {
		t.Fatalf("facts %+v", got)
	}
	if strings.Join(gotArgs, " ") != "machine-info plan9-4e" {
		t.Fatalf("args %v", gotArgs)
	}
	// Empty edition never shells out; failures and missing fields yield zero value.
	if got := resolveVomFacts("/fake/catalog", ""); got != (vomFacts{}) {
		t.Fatalf("empty edition yielded %+v", got)
	}
	execCommand = func(name string, args ...string) *exec.Cmd {
		return exec.Command("echo", `{"name":"NoNet"}`)
	}
	if got := resolveVomFacts("/fake/catalog", "nonet-1"); got != (vomFacts{}) {
		t.Fatalf("missing fields yielded %+v", got)
	}
	execCommand = func(name string, args ...string) *exec.Cmd {
		return exec.Command("false")
	}
	if got := resolveVomFacts("/fake/catalog", "x-1"); got != (vomFacts{}) {
		t.Fatalf("failure yielded %+v", got)
	}
}

// The museum's Boot-Script names the first-boot device for QEMU
// launchers — qemu_fd/h/d map onto -boot order letters; generic and
// non-QEMU scripts carry no honourable device intent.
func TestVomFactsBootOrder(t *testing.T) {
	cases := map[string]string{
		"qemu_fd":      "a",
		"qemu_hd":      "c",
		"qemu_cd":      "d",
		"qemu_generic": "",
		"86box":        "",
		"pcem_linux":   "",
		"":             "",
	}
	for bs, want := range cases {
		if got := (vomFacts{BootScript: bs}).bootOrder(); got != want {
			t.Fatalf("bootOrder(%q) = %q, want %q", bs, got, want)
		}
	}
}

// mkconf stamps boot_order= for vom machines whose -info boot script
// names a boot device — multi-media guests then boot the curator's
// choice instead of the firmware default.
func TestMkconfWritesVomBootOrder(t *testing.T) {
	base := t.TempDir()
	cwd, _ := os.Getwd()
	if err := os.Chdir(base); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	if rc := mkconf("vom", "latest", "cd-boot-1", "", "", "vom-cd", "amd64", "", vomFacts{BootScript: "qemu_cd"}); rc != 0 {
		t.Fatal("mkconf failed")
	}
	b, err := os.ReadFile(filepath.Join(base, "vom-cd.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "boot_order=\"d\"\n") {
		t.Fatalf("conf missing boot_order: %s", b)
	}
	// No boot script / unmapped script → no boot_order line.
	if rc := mkconf("vom", "latest", "x", "", "", "vom-plain2", "amd64", "", vomFacts{}); rc != 0 {
		t.Fatal("mkconf failed")
	}
	b, _ = os.ReadFile(filepath.Join(base, "vom-plain2.conf"))
	if strings.Contains(string(b), "boot_order") {
		t.Fatalf("conf gained unexpected boot_order: %s", b)
	}
}

// Non-QEMU boot scripts (86box/bochs/…) map to nothing in
// vomFacts.bootOrder — mkconf falls back to the .vom-boot marker
// extraction wrote from the package's own emulator config, so a
// floppy-only 86box machine still boots its floppy under QEMU.
func TestMkconfWritesVomBootMarker(t *testing.T) {
	base := t.TempDir()
	cwd, _ := os.Getwd()
	if err := os.Chdir(base); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	// Marker-only machine: extraction recorded floppy-first order.
	if err := os.MkdirAll("vom-86", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("vom-86/.vom-boot", []byte("a\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if rc := mkconf("vom", "latest", "dcp-3.2", "", "", "vom-86", "amd64", "",
		vomFacts{BootScript: "86box"}); rc != 0 {
		t.Fatal("mkconf failed")
	}
	b, err := os.ReadFile(filepath.Join(base, "vom-86.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "boot_order=\"a\"\n") {
		t.Fatalf("conf missing marker boot_order: %s", b)
	}
	// The -info boot_script still wins over the marker when both exist.
	if err := os.MkdirAll("vom-both", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("vom-both/.vom-boot", []byte("a\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if rc := mkconf("vom", "latest", "x", "", "", "vom-both", "amd64", "",
		vomFacts{BootScript: "qemu_cd"}); rc != 0 {
		t.Fatal("mkconf failed")
	}
	b, _ = os.ReadFile(filepath.Join(base, "vom-both.conf"))
	if !strings.Contains(string(b), "boot_order=\"d\"\n") ||
		strings.Contains(string(b), "boot_order=\"a\"") {
		t.Fatalf("boot_script must outrank marker: %s", b)
	}
}
