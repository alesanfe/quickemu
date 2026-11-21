package main

// main_dispatch_test.go — offline tests of main.go dispatch:
// flag parsing helpers, meta commands, plan/validate/run dispatch,
// failure paths, cloud profile loading, the alpine apkovl writer
// and profile owner-as validation.

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// --- main.go dispatch --------------------------------------------------------

func TestFlagHelpers(t *testing.T) {
	args := []string{"--profile", "p.toml", "--keep"}
	if flag(args, "--profile", "d") != "p.toml" {
		t.Fatal("flag")
	}
	if flag(args, "--none", "d") != "d" {
		t.Fatal("default")
	}
	if flag([]string{"--profile"}, "--profile", "d") != "d" {
		t.Fatal("trailing flag")
	}
	if !hasFlag(args, "--keep") || hasFlag(args, "--nope") {
		t.Fatal("hasFlag")
	}
}

func TestDispatchMeta(t *testing.T) {
	if rc := dispatch([]string{"quickprovision"}); rc != 2 {
		t.Fatalf("no args rc=%d", rc)
	}
	if rc := dispatch([]string{"quickprovision", "--version"}); rc != 0 {
		t.Fatalf("version rc=%d", rc)
	}
	if rc := dispatch([]string{"quickprovision", "version"}); rc != 0 {
		t.Fatalf("version rc=%d", rc)
	}
	for _, h := range []string{"--help", "help", "-h"} {
		if rc := dispatch([]string{"quickprovision", h}); rc != 0 {
			t.Fatalf("%s rc=%d", h, rc)
		}
	}
	if rc := dispatch([]string{"quickprovision", "bogus"}); rc != 2 {
		t.Fatalf("unknown rc=%d", rc)
	}
}

// cmdPlan with a valid profile emits the v1 envelope (stdout) and
// returns 0 — no exit paths involved.
func TestCmdPlan(t *testing.T) {
	pf := writeProfile(t, "[system]\nos=\"cirros\"\nrelease=\"0.6\"\n")
	if rc := cmdPlan([]string{"--profile", pf}); rc != 0 {
		t.Fatalf("plan rc=%d", rc)
	}
	if rc := cmdPlan([]string{"--profile", pf, "--format", "json"}); rc != 0 {
		t.Fatalf("plan json rc=%d", rc)
	}
}

// Error paths that end in qelib.Fail → os.Exit(1) run via self-reexec.
func TestDispatchFailPaths(t *testing.T) {
	if os.Getenv("QE_QT_HELPER") != "" {
		switch os.Getenv("QE_QT_HELPER") {
		case "plan-noprofile":
			os.Exit(dispatch([]string{"quickprovision", "plan"}))
		case "plan-badprofile":
			os.Exit(dispatch([]string{"quickprovision", "plan", "--profile", "/none/x.toml"}))
		case "run-noprofile":
			os.Exit(dispatch([]string{"quickprovision", "run"}))
		case "run-badprofile":
			os.Exit(dispatch([]string{"quickprovision", "run", "--profile", "/none/x.toml"}))
		case "status-noargs":
			os.Exit(dispatch([]string{"quickprovision", "status"}))
		case "cancel-noargs":
			os.Exit(dispatch([]string{"quickprovision", "cancel"}))
		}
		return
	}
	for _, c := range []string{
		"plan-noprofile", "plan-badprofile", "run-noprofile",
		"run-badprofile", "status-noargs", "cancel-noargs"} {
		cmd := exec.Command(os.Args[0], "-test.run=TestDispatchFailPaths")
		cmd.Env = append(os.Environ(), "QE_QT_HELPER="+c)
		out, err := cmd.CombinedOutput()
		ee, ok := err.(*exec.ExitError)
		if !ok || ee.ExitCode() != 1 {
			t.Fatalf("%s rc=%v out=%s", c, err, out)
		}
		var env map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(string(out))), &env) != nil {
			t.Fatalf("%s out=%s", c, out)
		}
		if env["success"] != false {
			t.Fatalf("%s envelope %s", c, out)
		}
	}
}

// The shipped cloud-dev profiles must parse and resolve the nocloud
// provider — they are the E2E entry points for alpine/debian/fedora.
func TestLoadProfileCloudProfiles(t *testing.T) {
	for _, f := range []string{
		"alpine-cloud-dev.toml", "debian-cloud-dev.toml",
		"fedora-cloud-dev.toml", "ubuntu-cloud-dev.toml"} {
		p, err := loadProfile(filepath.Join("testdata", f))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if p.Automation.Provider != "nocloud-image" {
			t.Fatalf("%s provider=%q", f, p.Automation.Provider)
		}
		if len(p.Provision.Packages) == 0 || len(p.Verify) == 0 {
			t.Fatalf("%s provision/verify empty", f)
		}
	}
}

func TestWriteAlpineApkovl(t *testing.T) {
	p := &Profile{}
	p.Identity.Hostname = "qp-alpine"
	p.Identity.Username = "dev"
	keys := "ssh-ed25519 AAAAqp qp@test\n"
	path := filepath.Join(t.TempDir(), "setup.apkovl")
	if err := writeAlpineApkovl(path, p, keys, "v3.22"); err != nil {
		t.Fatalf("writeAlpineApkovl: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	tr := tar.NewReader(gz)
	files := map[string]string{}
	links := map[string]string{}
	modes := map[string]int64{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		modes[h.Name] = h.Mode
		switch h.Typeflag {
		case tar.TypeReg:
			b, _ := io.ReadAll(tr)
			files[h.Name] = string(b)
		case tar.TypeSymlink:
			links[h.Name] = h.Linkname
		}
	}
	answers, ok := files["etc/answers"]
	if !ok {
		t.Fatal("etc/answers missing from overlay")
	}
	for _, want := range []string{
		"HOSTNAMEOPTS=qp-alpine",
		`DISKOPTS="-m sys /dev/vda"`,
		`ROOTSSHKEY="ssh-ed25519 AAAAqp qp@test`,
		"SSHDOPTS=openssh",
	} {
		if !strings.Contains(answers, want) {
			t.Errorf("answers missing %q:\n%s", want, answers)
		}
	}
	script, ok := files["etc/local.d/auto-provision.start"]
	if !ok {
		t.Fatal("auto-provision.start missing")
	}
	if modes["etc/local.d/auto-provision.start"] != 0o755 {
		t.Errorf("start script mode = %o, want 755", modes["etc/local.d/auto-provision.start"])
	}
	for _, want := range []string{
		"setup-alpine -ef /etc/answers", "poweroff", "ERASE_DISKS",
		// completion marker gated on rc==0 — an unconditional
		// poweroff reported failed installs as successful.
		"__ALPINE_SETUP_DONE__", `"$rc" -eq 0`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("start script missing %q", want)
		}
	}
	if links["etc/runlevels/default/local"] != "/etc/init.d/local" {
		t.Errorf("local runlevel link = %q", links["etc/runlevels/default/local"])
	}
	if links["etc/runlevels/boot/networking"] != "/etc/init.d/networking" {
		t.Errorf("networking runlevel link = %q", links["etc/runlevels/boot/networking"])
	}
	if !strings.Contains(files["etc/network/interfaces"], "iface eth0 inet dhcp") {
		t.Error("interfaces lacks eth0 dhcp")
	}
	if files["root/.ssh/authorized_keys"] != keys {
		t.Error("authorized_keys mismatch")
	}
	repos, ok := files["etc/apk/repositories"]
	if !ok {
		t.Fatal("etc/apk/repositories missing")
	}
	for _, want := range []string{
		"http://dl-cdn.alpinelinux.org/alpine/v3.22/main",
		"http://dl-cdn.alpinelinux.org/alpine/v3.22/community",
	} {
		if !strings.Contains(repos, want) {
			t.Errorf("repositories missing %q:\n%s", want, repos)
		}
	}
	// alpine-virt ships no /media/cdrom/apks — the local repo path
	// must stay out (dead repo spammed warnings on the real run).
	if strings.Contains(repos, "/media/cdrom") {
		t.Errorf("repositories must not reference absent ISO apks path:\n%s", repos)
	}
}

// AUT-TOML-004: semantic validation rejects malformed owner/as
// before any guest command is built — they land inside shell
// quoting on the host side of an SSH exec.
func TestValidateProfileOwnerAs(t *testing.T) {
	base := `
[system]
os = "cirros"
release = "0.6"
[[provision.files]]
source = "f.txt"
destination = "/etc/f.txt"
owner = "QUICKEMU_USER"
[[provision.commands]]
name = "c1"
run = "true"
as = "quickemu"
`
	if _, err := loadProfile(writeProfile(t, base)); err != nil {
		t.Fatalf("valid owner/as rejected: %v", err)
	}
	for _, bad := range []string{
		`owner = "root; rm -rf /"`,
		`owner = "$(id)"`,
		`owner = "a b"`,
		`owner = "u:$(x)"`,
	} {
		body := strings.Replace(base, `owner = "QUICKEMU_USER"`, bad, 1)
		if _, err := loadProfile(writeProfile(t, body)); err == nil {
			t.Fatalf("hostile owner accepted: %s", bad)
		}
	}
	for _, bad := range []string{
		`as = "root --help"`,
		`as = "$(id)"`,
		`as = "a;b"`,
	} {
		body := strings.Replace(base, `as = "quickemu"`, bad, 1)
		if _, err := loadProfile(writeProfile(t, body)); err == nil {
			t.Fatalf("hostile as accepted: %s", bad)
		}
	}
}
