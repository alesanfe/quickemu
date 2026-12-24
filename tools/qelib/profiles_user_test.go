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
