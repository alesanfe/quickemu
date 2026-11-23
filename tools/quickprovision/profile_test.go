package main

// profile_test.go — offline tests of profile.go: TOML loading,
// defaults, required-field validation, hostname/locale sanitising and
// catalog image-type detection.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadProfileDefaults(t *testing.T) {
	p, err := loadProfile(writeProfile(t, `
[system]
os = "cirros"
release = "0.6"
`))
	if err != nil {
		t.Fatal(err)
	}
	if p.System.Arch != "amd64" || p.Profile.Name != "cirros-0.6" ||
		p.Identity.Username != "quickemu" || p.Machine.CPUs != 2 ||
		p.Machine.RAM != "4G" || p.Automation.InstallTimeoutMin != 45 ||
		p.Automation.SSHTimeoutMin != 15 {
		t.Fatalf("defaults %+v", p)
	}
	if p.Identity.Hostname != "cirros-0-6" {
		t.Fatalf("hostname %q", p.Identity.Hostname)
	}
}

func TestLoadProfilePasswordEnv(t *testing.T) {
	t.Setenv("QP_TEST_SECRET", "hunter2")
	p, err := loadProfile(writeProfile(t, `
[system]
os = "cirros"
release = "0.6"
[identity]
password_env = "QP_TEST_SECRET"
`))
	if err != nil {
		t.Fatal(err)
	}
	if p.Identity.Password != "hunter2" {
		t.Fatalf("password_env did not resolve: %q", p.Identity.Password)
	}
	// A literal password always wins over the env indirection.
	p2, err := loadProfile(writeProfile(t, `
[system]
os = "cirros"
release = "0.6"
[identity]
password = "literal"
password_env = "QP_TEST_SECRET"
`))
	if err != nil {
		t.Fatal(err)
	}
	if p2.Identity.Password != "literal" {
		t.Fatalf("literal password should win, got %q", p2.Identity.Password)
	}
}

// AUT-TOML-004: semantic validation lives in the engine — the GUI's
// raw-TOML mode relies on these errors being precise.
func TestValidateProfile(t *testing.T) {
	base := `[system]
os = "x"
release = "1"
`
	cases := []struct {
		name string
		toml string
		want string
	}{
		{"boot-ok", base + "[machine]\nboot = \"legacy\"\n", ""},
		{"boot-bad", base + "[machine]\nboot = \"ovmf\"\n", "machine.boot"},
		{"port-high", base + "[machine]\nssh_port = 70000\n", "ssh_port"},
		{"port-neg", base + "[machine]\nssh_port = -1\n", "ssh_port"},
		{"pwenv-bad", base + "[identity]\npassword_env = \"1BAD-NAME\"\n", "password_env"},
		{"pwenv-ok", base + "[identity]\npassword_env = \"MY_VAR_1\"\n", ""},
		{"file-rel-dest", base + "[[provision.files]]\nsource = \"a\"\ndestination = \"etc/x\"\n", "absolute"},
		{"file-root", base + "[[provision.files]]\nsource = \"a\"\ndestination = \"/\"\n", "target /"},
		{"file-mode", base + "[[provision.files]]\nsource = \"a\"\ndestination = \"/etc/x\"\nmode = \"abc\"\n", "octal"},
		{"file-dup", base + "[[provision.files]]\nsource = \"a\"\ndestination = \"/etc/x\"\n[[provision.files]]\nsource = \"b\"\ndestination = \"/etc/x\"\n", "twice"},
		{"cmd-noname", base + "[[provision.commands]]\nrun = \"id\"\n", "name"},
		{"cmd-empty", base + "[[provision.commands]]\nname = \"x\"\nrun = \"  \"\n", "empty run"},
		{"cmd-dup", base + "[[provision.commands]]\nname = \"x\"\nrun = \"a\"\n[[provision.commands]]\nname = \"x\"\nrun = \"b\"\n", "twice"},
		{"verify-noname", base + "[[verify]]\nrun = \"true\"\n", "name"},
		{"verify-empty", base + "[[verify]]\nname = \"v\"\nrun = \"\"\n", "empty run"},
	}
	for _, c := range cases {
		_, err := loadProfile(writeProfile(t, c.toml))
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: unexpected error %v", c.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want error containing %q, got %v", c.name, c.want, err)
		}
	}
}

func TestLoadProfileRequired(t *testing.T) {
	if _, err := loadProfile(writeProfile(t, `[system]
release = "1"`)); err == nil || !strings.Contains(err.Error(), "system.os") {
		t.Fatalf("os required %v", err)
	}
	if _, err := loadProfile(writeProfile(t, `[system]
os = "x"`)); err == nil || !strings.Contains(err.Error(), "release") {
		t.Fatalf("release required %v", err)
	}
	if _, err := loadProfile(filepath.Join(t.TempDir(), "none.toml")); err == nil {
		t.Fatal("missing file must fail")
	}
	if _, err := loadProfile(writeProfile(t, "not toml [[[")); err == nil {
		t.Fatal("bad toml must fail")
	}
}

func TestLoadProfileExplicit(t *testing.T) {
	p, err := loadProfile(writeProfile(t, `
[profile]
name = "My Run"
[system]
os = "ubuntu-server"
release = "24.04"
arch = "arm64"
[machine]
cpus = 4
ram = "8G"
ssh_port = 2222
boot = "efi"
[identity]
hostname = "h1"
username = "me"
password = "pw"
ssh_authorized_keys = ["ssh-ed25519 AAAA k1"]
allow_pw_auth = true
[locale]
lang = "en_US.UTF-8"
keyboard = "us"
timezone = "UTC"
[automation]
provider = "ubuntu-autoinstall"
install_timeout_min = 60
ssh_timeout_min = 30
[provision]
packages = ["htop"]
services = ["nginx"]
[[provision.files]]
source = "f.txt"
destination = "/etc/f.txt"
[[provision.commands]]
name = "c1"
run = "true"
as = "root"
[[verify]]
name = "v1"
run = "uname"
expect = "Linux"
[finalize]
shutdown = true
snapshot = "snap1"
`))
	if err != nil {
		t.Fatal(err)
	}
	if p.Profile.Name != "My Run" || p.System.Arch != "arm64" ||
		p.Machine.CPUs != 4 || p.Machine.SSHPort != 2222 ||
		p.Identity.Hostname != "h1" || p.Automation.Provider != "ubuntu-autoinstall" ||
		p.Automation.InstallTimeoutMin != 60 ||
		len(p.Provision.Packages) != 1 || len(p.Provision.Files) != 1 ||
		len(p.Provision.Commands) != 1 || len(p.Verify) != 1 ||
		!p.Finalize.Shutdown || p.Finalize.Snapshot != "snap1" {
		t.Fatalf("explicit %+v", p)
	}
}

func TestSafeHostname(t *testing.T) {
	cases := map[string]string{
		"My_VM Name": "my-vm-name",
		"..dot..":    "dot",
		"A_1 b":      "a-1-b",
		"--x--":      "x",
	}
	for in, want := range cases {
		if got := safeHostname(in); got != want {
			t.Fatalf("safeHostname(%q)=%q want %q", in, got, want)
		}
	}
}

func TestCatalogImageType(t *testing.T) {
	dir := t.TempDir()
	cat := filepath.Join(dir, "catalog", "data")
	os.MkdirAll(cat, 0o755)
	// Entries mirror real catalog rows (os + image_type pairs as
	// shipped in catalog/data/catalog.json) so inference is exercised
	// against the same shapes production sees.
	os.WriteFile(filepath.Join(cat, "catalog.json"), []byte(
		`{"entries":[{"os":"crux","image_type":"iso"},`+
			`{"os":"dragora","image_type":"iso"},`+
			`{"os":"dietpi","image_type":"raw"}]}`), 0o600)
	t.Setenv("QUICKEMU_DATA_DIR", dir)
	if catalogImageType("crux") != "iso" {
		t.Fatal("catalog lookup")
	}
	if catalogImageType("alpine") != "" {
		t.Fatal("absent os must be empty")
	}
	// provider inference rides on the same catalog.
	var p Profile
	p.System.OS = "ubuntu-server"
	if inferProvider(&p) != "ubuntu-autoinstall" {
		t.Fatal("ubuntu-server is always autoinstall")
	}
	p.System.OS = "ubuntu-cloud"
	if inferProvider(&p) != "nocloud-image" {
		t.Fatal("*-cloud name → nocloud-image")
	}
	p.System.OS = "crux"
	if inferProvider(&p) != "visual" {
		t.Fatal("iso type without cloud-init → visual (not nocloud)")
	}
	p.System.OS = "dietpi"
	if inferProvider(&p) != "appliance-image" {
		t.Fatal("raw type → appliance-image")
	}
	p.System.OS = "dragora"
	if inferProvider(&p) != "visual" {
		t.Fatal("iso type → visual")
	}
	t.Setenv("QUICKEMU_DATA_DIR", filepath.Join(dir, "empty"))
	p.System.OS = "crux"
	if catalogImageType("crux") != "" || inferProvider(&p) != "visual" {
		t.Fatal("unreadable catalog → empty/visual")
	}
}
