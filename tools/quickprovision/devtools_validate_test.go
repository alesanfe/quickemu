package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Declarative users/sysctl + preset + host-side types must survive a
// full loadProfile+validateProfile round trip — the schema, not just
// the helpers.
func TestProfileUsersSysctlPreset(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "profile.toml")
	src := `
[system]
os = "lubuntu"
release = "24.04"
[machine]
ram = "4G"
[identity]
hostname = "t"
username = "u"
password = "x"
[provision]
[[provision.users]]
name = "agent"
shell = "/bin/bash"
groups = ["docker"]
sudo = true
key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa test"
[provision.sysctl]
"fs.inotify.max_user_watches" = "524288"
[[verify]]
name = "basic"
type = "preset"
`
	if err := os.WriteFile(f, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := loadProfile(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Provision.Users) != 1 || p.Provision.Users[0].Name != "agent" {
		t.Fatal("users not loaded")
	}
	if p.Provision.Sysctl["fs.inotify.max_user_watches"] != "524288" {
		t.Fatal("sysctl not loaded")
	}
	seen := map[string]bool{}
	for _, v := range p.Verify {
		seen[v.Name] = true
	}
	for _, want := range []string{"vm-running", "ssh-port-open",
		"ssh-alive", "guest-agent-alive"} {
		if !seen[want] {
			t.Fatalf("preset did not produce %s", want)
		}
	}
}

// Bad inputs must be rejected at validation time, not mid-run.
func TestProfileUsersSysctlInvalid(t *testing.T) {
	for _, tc := range []struct{ name, frag string }{
		{"bad user", `[[provision.users]]
name = "bad;name"`},
		{"relative shell", `[[provision.users]]
name = "ok"
shell = "bash"`},
		{"bad sysctl key", `[provision.sysctl]
"not a key" = "1"`},
		{"newline value", `[provision.sysctl]
"net.ipv4.ip_forward" = "1\ndrop"`},
	} {
		dir := t.TempDir()
		f := filepath.Join(dir, "profile.toml")
		src := `
[system]
os = "lubuntu"
release = "24.04"
[identity]
hostname = "t"
username = "u"
password = "x"
[provision]
` + tc.frag + "\n"
		if err := os.WriteFile(f, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := loadProfile(f); err == nil {
			t.Fatalf("%s: expected validation error", tc.name)
		}
	}
}
