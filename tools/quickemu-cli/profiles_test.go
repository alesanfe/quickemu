package main

// profiles_test.go — QE-05 profile verbs end-to-end through the real
// CLI parse/dispatch path: save captures the hardware whitelist only,
// list inventories both origins, delete refuses built-ins, and the
// name-validation contract is enforced before any filesystem touch.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib"
)

func TestProfileSaveListDeleteRoundTrip(t *testing.T) {
	stubTools(t)
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := t.TempDir()
	conf := filepath.Join(dir, "p1.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\nram=\"16G\"\ncpu_cores=\"8\"\n"+
		"disk_img=\"p1/disk.qcow2\"\niso=\"/secret/path.iso\"\nvideo=\"virtio-vga-gl\"\n"), 0o644)

	out, rc := runMain(t, "--vm", conf, "--profile-save", "gaming")
	if rc != 0 {
		t.Fatalf("save rc=%d out=%s", rc, out)
	}
	// The profile file holds hardware keys only — disk/iso paths are data.
	b, err := os.ReadFile(filepath.Join(qelib.ProfileDir(), "gaming.conf"))
	if err != nil {
		t.Fatal("profile file missing after save")
	}
	for _, want := range []string{`ram="16G"`, `cpu_cores="8"`, `video="virtio-vga-gl"`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("profile file missing %s:\n%s", want, b)
		}
	}
	for _, banned := range []string{"disk_img", "iso"} {
		if strings.Contains(string(b), banned) {
			t.Fatalf("data key %s leaked into the hardware profile:\n%s", banned, b)
		}
	}

	out, rc = runMain(t, "--profile-list")
	if rc != 0 || !strings.Contains(out, "gaming") || !strings.Contains(out, "(user)") {
		t.Fatalf("list rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "server") || !strings.Contains(out, "(built-in)") {
		t.Fatalf("built-ins missing from list: %s", out)
	}

	out, rc = runMain(t, "--profile-delete", "gaming")
	if rc != 0 {
		t.Fatalf("delete rc=%d out=%s", rc, out)
	}
	if _, err := os.Stat(filepath.Join(qelib.ProfileDir(), "gaming.conf")); !os.IsNotExist(err) {
		t.Fatal("profile file survived delete")
	}
}

func TestProfileDeleteBuiltinRefused(t *testing.T) {
	stubTools(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	out, rc := runMain(t, "--profile-delete", "server")
	if rc == 0 {
		t.Fatalf("built-in delete succeeded: %s", out)
	}
	if !strings.Contains(out, "built-in") {
		t.Fatalf("refusal must explain the shadowing escape hatch: %s", out)
	}
}

func TestProfileNamesValidated(t *testing.T) {
	stubTools(t)
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := t.TempDir()
	conf := filepath.Join(dir, "p2.conf")
	os.WriteFile(conf, []byte("ram=\"4G\"\n"), 0o644)
	for _, bad := range []string{"../evil", "UPPER", "a b", "-lead"} {
		out, rc := runMain(t, "--vm", conf, "--profile-save", bad)
		if rc == 0 {
			t.Fatalf("save %q succeeded: %s", bad, out)
		}
	}
	// No filesystem touch for any of them.
	if _, err := os.Stat(filepath.Join(cfg, "quickemu")); !os.IsNotExist(err) {
		t.Fatal("invalid saves created the profile tree")
	}
}

func TestProfileListJSONShape(t *testing.T) {
	stubTools(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	out, rc := runMain(t, "--profile-list", "--format", "json")
	if rc != 0 {
		t.Fatalf("list rc=%d out=%s", rc, out)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
		t.Fatalf("list output is not one envelope: %v — %s", err, out)
	}
	if env["success"] != true {
		t.Fatalf("envelope not successful: %v", env)
	}
	data := env["data"].(map[string]any)
	if _, ok := data["profiles"].([]any); !ok {
		t.Fatalf("profiles row missing: %v", data)
	}
}

func TestProfileSaveEmptyRefused(t *testing.T) {
	stubTools(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	conf := filepath.Join(dir, "p3.conf")
	// Only data keys — nothing the hardware whitelist captures.
	os.WriteFile(conf, []byte("disk_img=\"p3/disk.qcow2\"\n"), 0o644)
	out, rc := runMain(t, "--vm", conf, "--profile-save", "emptyprof")
	if rc == 0 {
		t.Fatalf("empty profile save succeeded: %s", out)
	}
	if !strings.Contains(out, "hardware") {
		t.Fatalf("refusal must name the cause: %s", out)
	}
}

// QE-105: export prints the conf-format body; import validates and
// installs it under a different name — full circle through the real
// CLI dispatch.
func TestProfileExportImportRoundTrip(t *testing.T) {
	stubTools(t)
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := t.TempDir()
	conf := filepath.Join(dir, "p1.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\nram=\"8G\"\ncpu_cores=\"6\"\n"), 0o644)

	if out, rc := runMain(t, "--vm", conf, "--profile-save", "base-prof"); rc != 0 {
		t.Fatalf("save rc=%d out=%s", rc, out)
	}
	out, rc := runMain(t, "--profile-export", "base-prof")
	if rc != 0 {
		t.Fatalf("export rc=%d", rc)
	}
	if !strings.Contains(out, `ram="8G"`) {
		t.Fatalf("export body missing ram: %q", out)
	}
	// write the body as an importable file — name derives from filename
	src := filepath.Join(dir, "copy-prof.conf")
	os.WriteFile(src, []byte(out), 0o644)
	if out, rc := runMain(t, "--profile-import", src); rc != 0 {
		t.Fatalf("import rc=%d out=%s", rc, out)
	}
	keys, userDefined, ok := qelib.ProfileResolve("copy-prof")
	if !ok || !userDefined {
		t.Fatal("imported profile must resolve as user-defined")
	}
	if keys["ram"] != "8G" || keys["cpu_cores"] != "6" {
		t.Errorf("roundtrip mismatch: %v", keys)
	}
}

// QE-108: importing an invalid profile fails closed — nothing written.
func TestProfileImportInvalidRefused(t *testing.T) {
	stubTools(t)
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := t.TempDir()
	src := filepath.Join(dir, "badprof.conf")
	os.WriteFile(src, []byte("ram=\"notasize\"\n"), 0o644)
	out, rc := runMain(t, "--profile-import", src)
	if rc == 0 {
		t.Fatalf("invalid import must fail: %s", out)
	}
	if _, ok := qelib.UserProfile("badprof"); ok {
		t.Error("invalid profile must not reach disk")
	}
}

// QE-105: exporting a built-in yields a customization template.
func TestProfileExportBuiltinTemplate(t *testing.T) {
	stubTools(t)
	out, rc := runMain(t, "--profile-export", "server")
	if rc != 0 {
		t.Fatalf("builtin export rc=%d", rc)
	}
	if !strings.Contains(out, "ram=") {
		t.Errorf("builtin template missing keys: %q", out)
	}
}
