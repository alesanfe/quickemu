package qelib

// profiles_user_test.go — QE-05 user-defined profile resolution:
// storage shape, shadowing contract, validation, round-trips.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// useProfileHome points XDG_CONFIG_HOME at a throwaway tree so tests
// never touch the real user config.
func useProfileHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	return home
}

func TestProfileNameValidation(t *testing.T) {
	for _, ok := range []string{"gaming", "my-profile", "a", "x1"} {
		if !ProfileNameValid(ok) {
			t.Fatalf("%q must be valid", ok)
		}
	}
	for _, bad := range []string{"", "-lead", "UPPER", "a/b", "..", "a b", strings.Repeat("x", 65)} {
		if ProfileNameValid(bad) {
			t.Fatalf("%q must be invalid", bad)
		}
	}
}

func TestSaveResolveRoundTrip(t *testing.T) {
	useProfileHome(t)
	keys := map[string]string{"ram": "16G", "cpu_cores": "8", "video": "virtio-vga-gl"}
	if err := SaveProfile("gaming", keys); err != nil {
		t.Fatal(err)
	}
	m, user, ok := ProfileResolve("gaming")
	if !ok || !user {
		t.Fatal("saved profile must resolve as user-defined")
	}
	if m["ram"] != "16G" || m["cpu_cores"] != "8" {
		t.Fatalf("round-trip mangled keys: %v", m)
	}
	// The file is plain key=value conf syntax.
	b, _ := os.ReadFile(filepath.Join(ProfileDir(), "gaming.conf"))
	if !strings.Contains(string(b), `ram="16G"`) {
		t.Fatalf("unexpected profile file shape:\n%s", b)
	}
}

func TestUserProfileShadowsBuiltin(t *testing.T) {
	useProfileHome(t)
	// "minimal" is a built-in — a user file of the same name must win.
	if err := SaveProfile("minimal", map[string]string{"ram": "256M"}); err != nil {
		t.Fatal(err)
	}
	m, user, ok := ProfileResolve("minimal")
	if !ok || !user {
		t.Fatal("user profile must shadow the built-in")
	}
	if m["ram"] != "256M" {
		t.Fatalf("built-in won over user profile: %v", m)
	}
	// And the listing shows exactly one "minimal", marked user-defined.
	count := 0
	for _, e := range ProfileList() {
		if e.Name == "minimal" {
			count++
			if !e.UserDefined {
				t.Fatal("listing must mark the shadowing profile as user-defined")
			}
		}
	}
	if count != 1 {
		t.Fatalf("listing must not duplicate a shadowed built-in (got %d)", count)
	}
}

func TestBuiltinResolveUntouched(t *testing.T) {
	useProfileHome(t)
	m, user, ok := ProfileResolve("server")
	if !ok || user {
		t.Fatal("built-in must resolve as built-in")
	}
	if m["display"] != "none" {
		t.Fatalf("built-in content drifted: %v", m)
	}
}

func TestMalformedProfileLinesSkipped(t *testing.T) {
	useProfileHome(t)
	if err := os.MkdirAll(ProfileDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "# hand-edited\nram=\"8G\"\nbroken line\n=nokey\nempty=\"\"\ncpu_cores='4'\n"
	if err := os.WriteFile(filepath.Join(ProfileDir(), "handmade.conf"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	m, ok := UserProfile("handmade")
	if !ok {
		t.Fatal("profile with some valid lines must still load")
	}
	if m["ram"] != "8G" || m["cpu_cores"] != "4" {
		t.Fatalf("valid lines lost: %v", m)
	}
	if _, bad := m["empty"]; bad {
		t.Fatal("empty values must not enter the profile")
	}
}

func TestDeleteProfileSemantics(t *testing.T) {
	useProfileHome(t)
	if err := SaveProfile("temp", map[string]string{"ram": "1G"}); err != nil {
		t.Fatal(err)
	}
	exists, err := DeleteProfile("temp")
	if err != nil || !exists {
		t.Fatalf("delete of existing: exists=%v err=%v", exists, err)
	}
	exists, err = DeleteProfile("temp")
	if err != nil || exists {
		t.Fatalf("second delete: exists=%v err=%v", exists, err)
	}
	// Invalid names are an error, never a filesystem touch.
	if _, err := DeleteProfile("../evil"); err == nil {
		t.Fatal("traversal name must error")
	}
}

func TestSaveRejectsInvalidAndEmpty(t *testing.T) {
	useProfileHome(t)
	if err := SaveProfile("../evil", map[string]string{"ram": "1G"}); err == nil {
		t.Fatal("traversal name must be refused")
	}
	if err := SaveProfile("empty", map[string]string{}); err == nil {
		t.Fatal("empty profile must be refused")
	}
	if ents, _ := os.ReadDir(ProfileDir()); len(ents) > 0 {
		t.Fatalf("refused saves left files behind: %v", ents)
	}
}

// QE-108: profile validation matrix — strictly-typed keys reject
// malformed values at write time, unknown keys are refused outright,
// free-string keys reject control characters.
func TestProfileValidate(t *testing.T) {
	cases := []struct {
		name    string
		keys    map[string]string
		wantErr bool
	}{
		{"valid full", map[string]string{"ram": "4G", "cpu_cores": "4", "tpm": "true", "secureboot": "false", "balloon": "true", "cpu-pinning": "0-3,8", "guest_os": "linux", "display": "spice"}, false},
		{"bad ram", map[string]string{"ram": "lots"}, true},
		{"zero ram", map[string]string{"ram": "0G"}, true},
		{"bad cpu_cores", map[string]string{"cpu_cores": "many"}, true},
		{"cpu_cores range", map[string]string{"cpu_cores": "9999"}, true},
		{"bad bool", map[string]string{"tpm": "yes"}, true},
		{"unknown key", map[string]string{"disk_img": "/x.qcow2"}, true},
		{"control chars", map[string]string{"display": "spice\x07evil"}, true},
		{"bad pinning", map[string]string{"cpu-pinning": "abc"}, true},
		{"good pinning", map[string]string{"cpu-pinning": "0,2,4-6"}, false},
	}
	for _, c := range cases {
		issues := ProfileValidate(c.keys)
		if c.wantErr && len(issues) == 0 {
			t.Errorf("%s: expected validation issues, got none", c.name)
		}
		if !c.wantErr && len(issues) > 0 {
			t.Errorf("%s: unexpected issues %v", c.name, issues)
		}
	}
}

// QE-108: SaveProfile refuses invalid keysets — nothing reaches disk.
func TestSaveProfileRejectsInvalid(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := SaveProfile("bad-prof", map[string]string{"ram": "notasize"}); err == nil {
		t.Fatal("invalid profile must be refused at save time")
	}
	if _, err := os.Stat(ProfileDir() + "/bad-prof.conf"); !os.IsNotExist(err) {
		t.Error("invalid profile must not reach disk")
	}
}

// QE-105: export round-trips through import — body out, parse in,
// same keyset. Built-in profiles export as templates too.
func TestProfileExportImportRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	keys := map[string]string{"ram": "8G", "cpu_cores": "6", "display": "spice"}
	if err := SaveProfile("roundtrip", keys); err != nil {
		t.Fatal(err)
	}
	body, ok := ProfileExport("roundtrip")
	if !ok {
		t.Fatal("export must resolve a saved profile")
	}
	// re-import under a different name
	if err := ProfileImport("roundtrip-copy", []byte(body)); err != nil {
		t.Fatalf("reimport: %v", err)
	}
	got, userDefined, ok := ProfileResolve("roundtrip-copy")
	if !ok || !userDefined {
		t.Fatal("imported copy must resolve as user profile")
	}
	for k, v := range keys {
		if got[k] != v {
			t.Errorf("key %s: got %q want %q", k, got[k], v)
		}
	}
}

// QE-105: built-in profiles export even without a user file —
// they are the customization templates.
func TestProfileExportBuiltin(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	body, ok := ProfileExport("server")
	if !ok {
		t.Fatal("built-in profile server must resolve")
	}
	if body == "" {
		t.Error("built-in export must not be empty")
	}
}
