// quickprovision_test.go — offline coverage of the quickprovision engine:
// conf helpers, profile loading/defaults, providers (user-data
// emission + conf edits), seed ISO build, ISO bootfile extraction,
// keypair/shell quoting, wait loops, the event emitter, and the
// CLI dispatch surface. Steps needing a live VM/SSH server
// (launch/provision/verify/run) are integration-only by design.
package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// --- helpers.go ---------------------------------------------------------

func TestTrimLine(t *testing.T) {
	if trimLine("  x \n") != "x" {
		t.Fatal("trim")
	}
}

func TestPidAlive(t *testing.T) {
	if pidAlive(0) || pidAlive(-1) {
		t.Fatal("non-positive pid must be dead")
	}
	if !pidAlive(os.Getpid()) {
		t.Fatal("self pid must be alive")
	}
}

func TestByteReader(t *testing.T) {
	r := NewBytesReader([]byte("abc"))
	b, err := io.ReadAll(r)
	if err != nil || string(b) != "abc" {
		t.Fatalf("read %q %v", b, err)
	}
	if n, err := r.Read(make([]byte, 4)); n != 0 || err != io.EOF {
		t.Fatal("exhausted reader must EOF")
	}
	if _, err := NewBytesReader(nil).Read(make([]byte, 4)); err != io.EOF {
		t.Fatal("empty reader must EOF")
	}
}

func TestConfSetGetDrop(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\nram=\"2G\"\niso=\"a.iso\"\n"), 0o600)

	if confGet(conf, "ram") != "2G" || confGet(conf, "missing") != "" {
		t.Fatal("confGet")
	}
	if confGet(filepath.Join(dir, "none.conf"), "x") != "" {
		t.Fatal("confGet unreadable must be empty")
	}

	if err := confSet(conf, map[string]string{
		"ram": "4G", "boot": "legacy", "iso": ""}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(conf)
	s := string(b)
	if !strings.Contains(s, `ram="4G"`) || !strings.Contains(s, `boot="legacy"`) {
		t.Fatalf("confSet %s", s)
	}
	// iso="" means delete — and the original iso line is replaced, not dup'd.
	if strings.Contains(s, "iso=") {
		t.Fatalf("iso must be dropped: %s", s)
	}
	if strings.Count(s, `ram=`) != 1 {
		t.Fatalf("ram duplicated: %s", s)
	}
	if confGet(conf, "iso") != "" || confGet(conf, "boot") != "legacy" {
		t.Fatal("post-set read")
	}

	if err := confDrop(conf, "boot", "guest_os"); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(conf)
	if strings.Contains(string(b), "boot=") || strings.Contains(string(b), "guest_os=") {
		t.Fatalf("confDrop %s", b)
	}
	if confSet(filepath.Join(dir, "none.conf"), map[string]string{"a": "b"}) == nil {
		t.Fatal("missing conf must fail")
	}
	if confDrop(filepath.Join(dir, "none.conf"), "a") == nil {
		t.Fatal("missing conf must fail")
	}
}

func TestDeriveVMDir(t *testing.T) {
	dir := t.TempDir()
	// disk_img points into a subdir → vmdir is where the disk lives.
	vmSub := filepath.Join(dir, "myvm")
	os.MkdirAll(vmSub, 0o755)
	conf := filepath.Join(dir, "myvm.conf")
	os.WriteFile(conf, []byte("disk_img=\"myvm/disk.qcow2\"\n"), 0o600)
	if got := deriveVMDir(conf); got != vmSub {
		t.Fatalf("disk_img dir %s want %s", got, vmSub)
	}
	// absolute disk path wins.
	conf2 := filepath.Join(dir, "abs.conf")
	os.WriteFile(conf2, []byte("disk_img=\"/elsewhere/d.qcow2\"\n"), 0o600)
	if got := deriveVMDir(conf2); got != "/elsewhere" {
		t.Fatalf("abs %s", got)
	}
	// no disk keys: existing <confdir>/<name> dir is the vmdir.
	conf3 := filepath.Join(dir, "myvm2.conf")
	os.MkdirAll(filepath.Join(dir, "myvm2"), 0o755)
	os.WriteFile(conf3, []byte("guest_os=\"linux\"\n"), 0o600)
	if got := deriveVMDir(conf3); got != filepath.Join(dir, "myvm2") {
		t.Fatalf("sibling dir %s", got)
	}
	// nothing at all → the conf's own dir.
	conf4 := filepath.Join(dir, "lone.conf")
	os.WriteFile(conf4, []byte("guest_os=\"linux\"\n"), 0o600)
	if got := deriveVMDir(conf4); got != dir {
		t.Fatalf("confdir %s", got)
	}
}

func TestResolveConfPath(t *testing.T) {
	if resolveConfPath("/d/v.conf", "/abs/x") != "/abs/x" {
		t.Fatal("abs passthrough")
	}
	if got := resolveConfPath("/d/v.conf", "sub/f.iso"); got != filepath.Join("/d", "sub", "f.iso") {
		t.Fatalf("rel %s", got)
	}
}

func TestFindVMConf(t *testing.T) {
	dir := t.TempDir()
	if _, _, _, err := findVMConf(dir); err == nil {
		t.Fatal("empty dir must fail")
	}
	// flat layout: <dir>/os-rel.conf — vmdir falls back to confdir.
	conf := filepath.Join(dir, "cirros-0.6.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o600)
	cp, vd, vn, err := findVMConf(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cp != conf || vn != "cirros-0.6" || vd != dir {
		t.Fatalf("flat %s %s %s", cp, vd, vn)
	}
	// nested layout wins when newer: <dir>/<name>/<name>.conf.
	nested := filepath.Join(dir, "nested-1")
	os.MkdirAll(nested, 0o755)
	nc := filepath.Join(nested, "nested-1.conf")
	os.WriteFile(nc, []byte("disk_img=\"disk.qcow2\"\n"), 0o600)
	os.Chtimes(nc, time.Now(), time.Now().Add(time.Hour))
	cp, vd, vn, err = findVMConf(dir)
	if err != nil || cp != nc || vn != "nested-1" || vd != nested {
		t.Fatalf("nested %s %s %s %v", cp, vd, vn, err)
	}
}

// --- profile.go -----------------------------------------------------------

func writeProfile(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), "p.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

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
	os.WriteFile(filepath.Join(cat, "catalog.json"), []byte(
		`{"entries":[{"os":"fakeos","image_type":"img"},{"os":"other","image_type":"iso"}]}`), 0o600)
	t.Setenv("QUICKEMU_DATA_DIR", dir)
	if catalogImageType("fakeos") != "img" {
		t.Fatal("catalog lookup")
	}
	if catalogImageType("absent") != "" {
		t.Fatal("absent os must be empty")
	}
	// provider inference rides on the same catalog.
	var p Profile
	p.System.OS = "ubuntu-server"
	if inferProvider(&p) != "ubuntu-autoinstall" {
		t.Fatal("ubuntu-server is always autoinstall")
	}
	p.System.OS = "fakeos-cloud"
	if inferProvider(&p) != "nocloud-image" {
		t.Fatal("*-cloud name → nocloud-image")
	}
	p.System.OS = "fakeos"
	if inferProvider(&p) != "visual" {
		t.Fatal("img type without cloud-init → visual (not nocloud)")
	}
	p.System.OS = "other"
	if inferProvider(&p) != "visual" {
		t.Fatal("iso type → visual")
	}
	t.Setenv("QUICKEMU_DATA_DIR", filepath.Join(dir, "empty"))
	p.System.OS = "x"
	if catalogImageType("fakeos") != "" || inferProvider(&p) != "visual" {
		t.Fatal("unreadable catalog → empty/visual")
	}
}

// --- provider.go ----------------------------------------------------------

func TestPickProvider(t *testing.T) {
	var p Profile
	p.Automation.Provider = "ubuntu-autoinstall"
	if prov, err := pickProvider(&p); err != nil || prov.id() != "ubuntu-autoinstall" {
		t.Fatal("autoinstall")
	}
	p.Automation.Provider = "nocloud-image"
	if prov, err := pickProvider(&p); err != nil || prov.id() != "nocloud-image" {
		t.Fatal("nocloud")
	}
	p.Automation.Provider = "manual"
	if _, err := pickProvider(&p); err == nil {
		t.Fatal("manual must fail")
	}
	p.Automation.Provider = "bogus"
	if _, err := pickProvider(&p); err == nil {
		t.Fatal("unknown must fail")
	}
}

func TestYamlQ(t *testing.T) {
	if yamlQ(`a"b\c`) != `"a\"b\\c"` {
		t.Fatal("yaml quoting")
	}
}

func TestCryptSaltPwHash(t *testing.T) {
	s := qelib.CryptSalt(8)
	if len(s) != 8 {
		t.Fatalf("salt len %d", len(s))
	}
	var p Profile
	p.Identity.Password = "secret"
	h, err := pwHash(&p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$6$") {
		t.Fatalf("sha512-crypt %s", h)
	}
	// empty password → random-secret locked hash, still valid crypt.
	p.Identity.Password = ""
	if h, err = pwHash(&p); err != nil || !strings.HasPrefix(h, "$6$") {
		t.Fatalf("empty pw %s %v", h, err)
	}
}

func testRunCtx(t *testing.T) (*runCtx, string) {
	dir := t.TempDir()
	kp, err := genKeypair(filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	var p Profile
	p.Identity.Hostname = "h1"
	p.Identity.Username = "u1"
	p.Machine.RAM = "4G"
	p.Machine.CPUs = 2
	p.Automation.InstallTimeoutMin = 1
	p.Automation.SSHTimeoutMin = 1
	conf := filepath.Join(dir, "vm.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o600)
	r := &runCtx{p: &p, prov: &noCloudImage{}, kp: kp, confPath: conf,
		vmDir: dir, vmName: "vm", runID: "run-1", sshPort: 2222}
	return r, dir
}

func TestBaseMetaData(t *testing.T) {
	r, _ := testRunCtx(t)
	md := baseMetaData(r.p, r)
	for _, want := range []string{`"instance-id":"run-1"`, `"local-hostname":"h1"`, `"public-keys"`, "ssh-ed25519"} {
		if !strings.Contains(md, want) {
			t.Fatalf("meta-data missing %s:\n%s", want, md)
		}
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(md), &parsed); err != nil {
		t.Fatalf("meta-data must be JSON for cirros-init: %v", err)
	}
}

func TestAuthKeysYAML(t *testing.T) {
	r, _ := testRunCtx(t)
	r.p.Identity.SSHAuthorizedKeys = []string{"ssh-ed25519 PROFILE"}
	y := authKeysYAML(r.p, r.kp)
	if !strings.Contains(y, "ssh-ed25519 PROFILE") || !strings.Contains(y, "ssh-ed25519") {
		t.Fatalf("keys %q", y)
	}
	if strings.Count(y, "- ssh-") != 2 {
		t.Fatalf("two keys expected: %q", y)
	}
}

func TestCommonConfEdits(t *testing.T) {
	r, dir := testRunCtx(t)
	m := commonConfEdits(r)
	// vnc_listen is a probed free display now (127.0.0.1:N), not a
	// pinned :0 — assert the host:display shape, not a fixed port.
	if m["display"] != "vnc" ||
		!strings.HasPrefix(m["vnc_listen"], "127.0.0.1:") ||
		m["monitor"] != "socket" ||
		m["serial"] != "socket" || m["ram"] != "4G" ||
		m["cpu_cores"] != "2" || m["port_forwards"] != "2222:22" ||
		m["seed"] != filepath.Join(dir, "seed.iso") {
		t.Fatalf("edits %v", m)
	}
	if _, ok := m["boot"]; ok {
		t.Fatal("empty boot must not be written")
	}
	r.p.Machine.Boot = "efi"
	if commonConfEdits(r)["boot"] != "efi" {
		t.Fatal("boot override")
	}
}

func TestFreeVNCDisplay(t *testing.T) {
	// Squat on the port of the display the probe would pick, then it
	// must skip to a different (higher) display. Works whatever the
	// host's baseline occupancy is — e.g. another VM already on :0.
	first := freeVNCDisplay()
	var disp int
	if _, err := fmt.Sscanf(first, "127.0.0.1:%d", &disp); err != nil {
		t.Fatalf("bad vnc_listen %q: %v", first, err)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", 5900+disp))
	if err != nil {
		t.Skipf("cannot bind probe port: %v", err)
	}
	defer ln.Close()
	second := freeVNCDisplay()
	var disp2 int
	if _, err := fmt.Sscanf(second, "127.0.0.1:%d", &disp2); err != nil {
		t.Fatalf("bad vnc_listen %q: %v", second, err)
	}
	if disp2 <= disp {
		t.Fatalf("probe returned %q after squatting %q — did not skip busy port",
			second, first)
	}
}

func TestProviderMeta(t *testing.T) {
	u := &ubuntuAutoinstall{}
	if u.id() != "ubuntu-autoinstall" || !u.needsSecondBoot() {
		t.Fatal("ubuntu provider meta")
	}
	if got := u.dropConfKeys(); len(got) != 6 || got[0] != "kernel" {
		t.Fatalf("drop keys %v", got)
	}
	var p Profile
	p.Identity.Username = "u"
	if u.sshUser(&p) != "u" {
		t.Fatal("sshUser")
	}
	n := &noCloudImage{}
	if n.id() != "nocloud-image" || n.needsSecondBoot() ||
		len(n.dropConfKeys()) != 1 || n.dropConfKeys()[0] != "seed" ||
		n.sshUser(&p) != "u" {
		t.Fatal("nocloud provider meta")
	}
}

// The serial/live providers' contract: second boot restores the stock
// conf (ISO/kernel/initrd/boot_args dropped), poweroff completes the
// run, and sshUser matches what the installer actually creates.
func TestProviderMetaSerialLive(t *testing.T) {
	var p Profile
	p.Identity.Username = "dev"

	h := &hardenedBSDShell{}
	if h.id() != "hardenedbsd-shell" || !h.needsSecondBoot() || h.interactive() {
		t.Fatal("hardenedbsd-shell meta")
	}
	if h.completion().kind != completePoweroff {
		t.Fatal("hardenedbsd-shell completion")
	}
	if got := h.dropConfKeys(); len(got) != 2 ||
		got[0] != "iso" || got[1] != "fixed_iso" {
		t.Fatalf("hbsd drop keys %v", got)
	}
	if h.sshUser(&p) != "root" {
		t.Fatal("hardenedbsd installs root-only — no sudo on base sets")
	}

	u := &ultramarineLive{}
	if u.id() != "ultramarine-live" || !u.needsSecondBoot() || u.interactive() {
		t.Fatal("ultramarine-live meta")
	}
	if u.completion().kind != completePoweroff {
		t.Fatal("ultramarine-live completion")
	}
	want := []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
	if got := u.dropConfKeys(); !slices.Equal(got, want) {
		t.Fatalf("ultramarine drop keys %v", got)
	}
	if u.sshUser(&p) != "dev" {
		t.Fatal("ultramarine sshUser must be the profile user")
	}
}

// --- seed.go + iso.go -------------------------------------------------------

func TestBuildSeed(t *testing.T) {
	dir := t.TempDir()
	seed, err := buildSeed(dir, "#cloud-config\nhostname: h", "instance-id: i", "vend")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(seed) != "seed.iso" {
		t.Fatalf("seed %s", seed)
	}
	st, err := os.Stat(seed)
	if err != nil || st.Size() == 0 {
		t.Fatal("seed.iso not written")
	}
	for _, f := range []string{"user-data", "meta-data", "vendor-data"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("%s missing", f)
		}
	}
	// rebuild over an existing seed must not fail (diskfs refuses overwrite).
	if _, err := buildSeed(dir, "x", "y", ""); err != nil {
		t.Fatalf("rebuild %v", err)
	}
	// vendor-data omitted on the second build — only user/meta required.
}

// makeTestISO builds a real ISO9660 image with the given files via
// the same diskfs path writeSeedISO uses.
func makeTestISO(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	mapped := map[string]string{}
	for inIso, content := range files {
		src := filepath.Join(dir, "src"+strings.ReplaceAll(inIso, "/", "_"))
		if err := os.WriteFile(src, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		mapped[inIso] = src
	}
	out := filepath.Join(dir, "test.iso")
	if err := writeSeedISO(out, mapped); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWriteSeedISOMissingSrc(t *testing.T) {
	dir := t.TempDir()
	// A missing source file aborts the build with the read error.
	out := filepath.Join(dir, "s.iso")
	if err := writeSeedISO(out, map[string]string{
		"/user-data": filepath.Join(dir, "ghost")}); err == nil {
		t.Fatal("missing source must fail")
	}
}

func TestExtractBootfiles(t *testing.T) {
	iso := makeTestISO(t, map[string]string{
		"/casper/vmlinuz": "kernel-bytes",
		"/casper/initrd":  "initrd-bytes",
		"/casper/other":   "skip-me",
	})
	out := t.TempDir()
	got, err := extractBootfiles(iso, "casper", out, []string{"vmlinuz", "initrd"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("extracted %v", got)
	}
	b, _ := os.ReadFile(got["vmlinuz"])
	if string(b) != "kernel-bytes" {
		t.Fatalf("vmlinuz %q", b)
	}
	if _, err := os.Stat(filepath.Join(out, "other")); !os.IsNotExist(err) {
		t.Fatal("unwanted file must not be extracted")
	}
	// missing wanted file → error naming it.
	if _, err := extractBootfiles(iso, "casper", out, []string{"vmlinuz", "nope"}); err == nil ||
		!strings.Contains(err.Error(), "nope") {
		t.Fatalf("missing want %v", err)
	}
	// bad ISO path / non-ISO content.
	if _, err := extractBootfiles(iso+".none", "casper", out, nil); err == nil {
		t.Fatal("missing iso must fail")
	}
	junk := filepath.Join(t.TempDir(), "junk.iso")
	os.WriteFile(junk, []byte("not an iso"), 0o600)
	if _, err := extractBootfiles(junk, "casper", out, nil); err == nil {
		t.Fatal("bad image must fail")
	}
}

// isoVolumeID reads the ISO9660 primary volume descriptor — the label
// dracut's root=live:CDLABEL= matches against. writeFilesISO stamps a
// real PVD, so the fixtures exercise the true on-disk layout.
func TestIsoVolumeID(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "f")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(dir, "v.iso")
	if err := writeFilesISO(iso, "ULT-LIVE-40", map[string]string{
		"/a": src,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := isoVolumeID(iso)
	if err != nil {
		t.Fatal(err)
	}
	if got != "ULT-LIVE-40" {
		t.Fatalf("volume id %q", got)
	}
	// cidata seed ISOs report their label through the same path.
	seed := makeTestISO(t, map[string]string{"/user-data": src})
	if got, err := isoVolumeID(seed); err != nil || got != "cidata" {
		t.Fatalf("cidata volid %q err=%v", got, err)
	}
	// Missing file, non-ISO content and truncated images all fail.
	if _, err := isoVolumeID(iso + ".none"); err == nil {
		t.Fatal("missing iso must fail")
	}
	junk := filepath.Join(dir, "junk.iso")
	if err := os.WriteFile(junk, []byte("not an iso"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := isoVolumeID(junk); err == nil {
		t.Fatal("non-ISO content must fail")
	}
	short := filepath.Join(dir, "short.iso")
	if err := os.WriteFile(short, make([]byte, 100), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := isoVolumeID(short); err == nil {
		t.Fatal("truncated image must fail")
	}
}

// ultramarineLive.prepare: the -live-anaconda ISO keeps its loader
// pair under boot/ (not images/pxeboot) and its volume label must land
// in root=live:CDLABEL=. The fixture needs Rock Ridge names —
// initramfs.img has a 9-char stem that diskfs ISOs truncate — so the
// image is built with genisoimage when available (same tool class the
// e2e lane uses for real media); without it the case skips honestly.
func TestUltramarineLivePrepare(t *testing.T) {
	u := &ultramarineLive{}
	// missing iso key → descriptive error (no ISO needed).
	r2, _ := testRunCtx(t)
	if err := u.prepare(r2); err == nil || !strings.Contains(err.Error(), "iso=") {
		t.Fatalf("no-iso %v", err)
	}
	geniso, err := exec.LookPath("genisoimage")
	if err != nil {
		t.Skip("genisoimage not installed — Rock Ridge ISO names required")
	}

	r, dir := testRunCtx(t)
	r.artDir = dir
	r.e = newEmitter("r", "vm", dir, dir, true)
	// The no-cdrom kickstart branch keys on System.OS — a real
	// ultramarine profile carries it from the catalog.
	r.p.System.OS = "ultramarine"
	t.Cleanup(func() {
		if r.seedSrv != nil {
			r.seedSrv.Close()
		}
	})
	srcDir := filepath.Join(dir, "isoroot")
	if err := os.MkdirAll(filepath.Join(srcDir, "boot"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"vmlinuz":       "kernel",
		"initramfs.img": "initrd",
	} {
		if err := os.WriteFile(filepath.Join(srcDir, "boot", name),
			[]byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	iso := filepath.Join(dir, "ultra.iso")
	if out, err := exec.Command(geniso, "-o", iso, "-V", "ULT-40",
		"-r", "-J", "-quiet", srcDir).CombinedOutput(); err != nil {
		t.Fatalf("genisoimage: %v\n%s", err, out)
	}
	if err := confSet(r.confPath, map[string]string{"iso": iso}); err != nil {
		t.Fatal(err)
	}
	if err := u.prepare(r); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(r.confPath)
	s := string(b)
	for _, want := range []string{
		`kernel="`, `initrd="`,
		`boot_args="root=live:CDLABEL=ULT-40 rd.live.image console=ttyS0"`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("conf missing %s:\n%s", want, s)
		}
	}
	// The answer file is rendered and the seed ISO edit is dropped —
	// the live image needs no cidata, only the served ks.cfg.
	if strings.Contains(s, "seed=") {
		t.Fatalf("seed= must be removed for live-anaconda:\n%s", s)
	}
	ks, err := os.ReadFile(filepath.Join(dir, "ks.cfg"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rootpw --lock", "sshkey", "poweroff"} {
		if !strings.Contains(string(ks), want) {
			t.Fatalf("ks.cfg missing %s:\n%s", want, ks)
		}
	}
	// ultramarine is a netinst-class OS → no cdrom source line.
	if strings.Contains(string(ks), "\ncdrom\n") {
		t.Fatal("ultramarine ks must not source packages from cdrom")
	}
	// install.sh is rendered after the seed server binds so it can
	// embed the dynamic port — driveInstall curls it back over
	// 10.0.2.2 and the guest powers off itself on __UM_INSTALL_DONE__.
	inst, err := os.ReadFile(filepath.Join(dir, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("PORT=%d", r.artPort),
		"anaconda -T -C",
		"rpm --root",
		"__UM_INSTALL_D''ONE__",
		// Fedora-live hybrids with a loop-mounted LiveOS/rootfs.img
		// (risios) take the clone path: dd the image, static grub.cfg,
		// offline wants-symlinks instead of systemctl enable (which
		// would write into the live overlay via the bind-mounted /run).
		"rootfs.img",
		"__UM_MODE__",
		"linkunit sshd.service",
		"linkunit serial-getty@ttyS0.service",
	} {
		if !strings.Contains(string(inst), want) {
			t.Fatalf("install.sh missing %s", want)
		}
	}
}

// prepareSeedBoot's alts fallback: layouts are tried in order —
// primary first, then each alt until extractBootfiles succeeds. The
// synthetic spec uses 8.3-safe names because diskfs fixtures cannot
// represent stems >8 chars (a real live-anaconda ISO's initramfs.img
// needs Rock Ridge — the genisoimage-gated TestUltramarineLivePrepare
// covers the real provider path).
func TestPrepareSeedBootAltLayouts(t *testing.T) {
	mkRun := func(t *testing.T, files map[string]string) *runCtx {
		r, dir := testRunCtx(t)
		r.artDir = dir
		r.e = newEmitter("r", "vm", dir, dir, true)
		t.Cleanup(func() {
			if r.seedSrv != nil {
				r.seedSrv.Close()
			}
		})
		mapped := map[string]string{}
		for inIso, body := range files {
			src := filepath.Join(dir, "src"+strings.ReplaceAll(inIso, "/", "_"))
			if err := os.WriteFile(src, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			mapped[inIso] = src
		}
		iso := filepath.Join(dir, "dvd.iso")
		if err := writeFilesISO(iso, "DVD", mapped); err != nil {
			t.Fatal(err)
		}
		if err := confSet(r.confPath, map[string]string{"iso": iso}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	spec := seedBootSpec{
		noISO:   "test iso?",
		isoDir:  "images/pxeboot",
		kernel:  "vmlinuz",
		initrd:  "initrd.img",
		alts:    []seedBootLayout{{isoDir: "boot", kernel: "vmlinuz", initrd: "initrd.img"}},
		bootErr: "test boot files",
		answer:  "answer.txt",
		label:   "test",
		render:  func(p *Profile, hash string, keys []string) string { return "ANSWER" },
		bootArgs: func(url string) string {
			return "url=" + url
		},
	}

	// Alt-only ISO: images/pxeboot absent → boot/ layout wins.
	r := mkRun(t, map[string]string{
		"/boot/vmlinuz":    "ak",
		"/boot/initrd.img": "ai",
	})
	if err := prepareSeedBoot(r, spec); err != nil {
		t.Fatalf("alt layout: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(r.vmDir, "initrd.img"))
	if string(b) != "ai" {
		t.Fatalf("alt initrd content %q", b)
	}
	cb, _ := os.ReadFile(r.confPath)
	if !strings.Contains(string(cb), "url=http://10.0.2.2:") {
		t.Fatalf("boot_args lacks answer url:\n%s", cb)
	}
	if _, err := os.Stat(filepath.Join(r.artDir, "answer.txt")); err != nil {
		t.Fatal("answer file not rendered")
	}

	// Both layouts present → primary images/pxeboot wins; alts are
	// fallback only, never an override.
	r2 := mkRun(t, map[string]string{
		"/images/pxeboot/vmlinuz":    "pk",
		"/images/pxeboot/initrd.img": "pi",
		"/boot/vmlinuz":              "ak",
		"/boot/initrd.img":           "ai",
	})
	if err := prepareSeedBoot(r2, spec); err != nil {
		t.Fatalf("primary layout: %v", err)
	}
	b2, _ := os.ReadFile(filepath.Join(r2.vmDir, "initrd.img"))
	if string(b2) != "pi" {
		t.Fatalf("primary initrd content %q — alt shadowed it", b2)
	}

	// Neither layout → the spec's bootErr surfaces, not a raw extract error.
	r3 := mkRun(t, map[string]string{"/other/vmlinuz": "x"})
	if err := prepareSeedBoot(r3, spec); err == nil ||
		!strings.Contains(err.Error(), "test boot files") {
		t.Fatalf("missing layouts: %v", err)
	}
}

// hardenedBSDShell.prepare: only the conf's iso= key matters (the ISO
// stays attached as boot media AND /usr/freebsd-dist source); the
// rendered install.sh and the headless conf edits are the contract.
func TestHardenedBSDShellPrepare(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = dir
	r.e = newEmitter("r", "vm", dir, dir, true)
	t.Cleanup(func() {
		if r.seedSrv != nil {
			r.seedSrv.Close()
		}
	})
	if err := confSet(r.confPath, map[string]string{"iso": "/x/hbsd.iso"}); err != nil {
		t.Fatal(err)
	}
	h := &hardenedBSDShell{}
	if err := h.prepare(r); err != nil {
		t.Fatal(err)
	}
	sh, err := os.ReadFile(filepath.Join(dir, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(sh)
	for _, want := range []string{
		"__HBSD_INSTALL_DONE__", "__HBSD_INSTALL_FAIL__",
		"gpart", "freebsd-dist", "authorized_keys", "sshd_enable",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("install.sh missing %s", want)
		}
	}
	// The run key + profile keys must be baked into authorized_keys.
	if !strings.Contains(s, strings.TrimSpace(r.kp.pub)) {
		t.Fatal("install.sh lacks the run public key")
	}
	b, _ := os.ReadFile(r.confPath)
	cs := string(b)
	if strings.Contains(cs, "seed=") {
		t.Fatalf("seed= must be removed — install.sh is fetched, not cidata:\n%s", cs)
	}
	if !strings.Contains(cs, `iso="`) {
		t.Fatalf("iso must stay for first boot:\n%s", cs)
	}
	if h.sshUser(r.p) != "root" {
		t.Fatal("hardenedbsd shell installs as root — no sudo exists")
	}
	// missing iso key → descriptive error.
	r2, _ := testRunCtx(t)
	if err := h.prepare(r2); err == nil || !strings.Contains(err.Error(), "iso=") {
		t.Fatalf("no-iso %v", err)
	}
}

// pickAlpineFlavor must discover the kernel suffix the image ships —
// alpine-virt carries vmlinuz-virt (the e2e failure that motivated
// this), standard/extended carry vmlinuz-lts. Feeds the exact names
// the ISO reader returns; diskfs test images cannot represent the
// '-' filenames (8.3 base name truncates them to VMLINUZ_).
func TestPickAlpineFlavor(t *testing.T) {
	if f, ok := pickAlpineFlavor(
		[]string{"vmlinuz-virt", "initramfs-virt", "modloop-virt"},
		"alpine-virt-3.22.7-x86_64.iso"); !ok || f != "virt" {
		t.Fatalf("virt iso -> %q %v", f, ok)
	}
	if f, ok := pickAlpineFlavor(
		[]string{"vmlinuz-lts", "initramfs-lts"},
		"alpine-standard-3.22.7-x86_64.iso"); !ok || f != "lts" {
		t.Fatalf("lts iso -> %q %v", f, ok)
	}
	// Mangled base renderings still pair by normalised suffix.
	if f, ok := pickAlpineFlavor(
		[]string{"vmlinuz_virt", "initramfs_virt"},
		"x.iso"); !ok || f != "virt" {
		t.Fatalf("mangled -> %q %v", f, ok)
	}
	// Kernel without its initramfs is not a usable pair.
	if _, ok := pickAlpineFlavor([]string{"vmlinuz-virt"}, "x.iso"); ok {
		t.Fatal("unpaired kernel must fail")
	}
}

// --- ssh.go -----------------------------------------------------------------

func TestGenKeypair(t *testing.T) {
	k, err := genKeypair("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(k.pub, "ssh-ed25519") || k.signer == nil ||
		k.privPath != "" {
		t.Fatalf("keypair %+v", k)
	}
	art := t.TempDir()
	k2, err := genKeypair(art)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"id_ed25519", "id_ed25519.pub"} {
		st, err := os.Stat(filepath.Join(art, f))
		if err != nil || st.Size() == 0 {
			t.Fatalf("%s missing", f)
		}
	}
	b, _ := os.ReadFile(k2.privPath)
	if !strings.Contains(string(b), "PRIVATE KEY") {
		t.Fatal("pem not written")
	}
	if k.pub == k2.pub {
		t.Fatal("keypairs must be unique")
	}
}

func TestShellQ(t *testing.T) {
	if shellQ("abc") != "'abc'" {
		t.Fatal("plain")
	}
	if shellQ("a'b") != `'a'\''b'` {
		t.Fatalf("quote %s", shellQ("a'b"))
	}
	if shellQ("") != "''" {
		t.Fatal("empty")
	}
}

func TestSSHDialRefused(t *testing.T) {
	k, _ := genKeypair("")
	port, _ := freePort()
	if _, err := sshDial(port, "u", k.signer); err == nil {
		t.Fatal("closed port must fail")
	}
}

// --- wait.go ------------------------------------------------------------------

func TestFreePort(t *testing.T) {
	p, err := freePort()
	if err != nil || p <= 0 {
		t.Fatalf("port %d %v", p, err)
	}
}

func TestWaitPIDGone(t *testing.T) {
	dir := t.TempDir()
	e := newEmitter("r", "", "", "", true)
	ctx := context.Background()
	// no pidfile → immediately gone.
	if err := waitPIDGone(ctx, e, dir, "vm", time.Second); err != nil {
		t.Fatal(err)
	}
	// dead pid → gone.
	os.WriteFile(filepath.Join(dir, "vm.pid"), []byte("99999999"), 0o600)
	if err := waitPIDGone(ctx, e, dir, "vm", time.Second); err != nil {
		t.Fatal(err)
	}
	// alive pid (self) → still running → times out.
	os.WriteFile(filepath.Join(dir, "vm.pid"), []byte(fmt.Sprint(os.Getpid())), 0o600)
	if err := waitPIDGone(ctx, e, dir, "vm", 100*time.Millisecond); err == nil {
		t.Fatal("alive pid must time out")
	}
	// cancel path.
	c2, cancel := context.WithCancel(ctx)
	cancel()
	if err := waitPIDGone(c2, e, dir, "vm", time.Minute); err != context.Canceled {
		t.Fatalf("cancel %v", err)
	}
}

func TestWaitSSHTimeoutAndCancel(t *testing.T) {
	e := newEmitter("r", "", "", "", true)
	k, _ := genKeypair("")
	port, _ := freePort() // closed port — dial refused instantly
	ctx := context.Background()
	if err := waitSSH(ctx, e, port, "u", k, 50*time.Millisecond); err == nil ||
		!strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("timeout %v", err)
	}
	c2, cancel := context.WithCancel(ctx)
	cancel()
	if err := waitSSH(c2, e, port, "u", k, time.Minute); err != context.Canceled {
		t.Fatalf("cancel %v", err)
	}
}

func TestTailSerial(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "s.sock")
	log := filepath.Join(dir, "serial.log")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix sockets")
	}
	defer l.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := newEmitter("r", "", "", "", true)
	done := make(chan struct{})
	go func() { tailSerial(ctx, sock, log, e, &serialTap{}); close(done) }()
	go func() {
		c, err := l.Accept()
		if err == nil {
			c.Write([]byte("serial-bytes"))
			c.Close()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(log); strings.Contains(string(b), "serial-bytes") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("serial bytes never logged")
}

// --- events.go ------------------------------------------------------------------

func TestEmitter(t *testing.T) {
	dir := t.TempDir()
	art := filepath.Join(dir, "art")
	os.MkdirAll(art, 0o755)
	e := newEmitter("run-1", "vm1", dir, art, true)
	e.emit("run.started", map[string]any{"k": 1})
	e.progress("s", "msg")
	if err := e.step("s1", 1, 2, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := e.step("s2", 2, 2, func() error { return fmt.Errorf("boom") }); err == nil {
		t.Fatal("failed step must return error")
	}
	e.close()
	b, err := os.ReadFile(filepath.Join(art, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	// AUT-CON-001: seq 0 is the protocol handshake, run events start at 1.
	if len(lines) != 7 {
		t.Fatalf("events %v", lines)
	}
	var proto, first, last map[string]any
	json.Unmarshal([]byte(lines[0]), &proto)
	json.Unmarshal([]byte(lines[1]), &first)
	json.Unmarshal([]byte(lines[6]), &last)
	if proto["event"] != "protocol" || proto["seq"].(float64) != 0 {
		t.Fatalf("protocol rec %v", proto)
	}
	pd, _ := proto["data"].(map[string]any)
	if pd["name"] != "quickprovision-jsonl" || pd["version"].(float64) != 1 {
		t.Fatalf("protocol data %v", pd)
	}
	if first["seq"].(float64) != 1 || first["event"] != "run.started" || first["run"] != "run-1" {
		t.Fatalf("rec %v", first)
	}
	if last["event"] != "step.failed" || last["seq"].(float64) != 6 {
		t.Fatalf("last %v", last)
	}
	// mirrored into the VM event log too.
	if b, _ := os.ReadFile(filepath.Join(dir, "vm1.events.jsonl")); !strings.Contains(string(b), "run.started") {
		t.Fatal("vm event log not mirrored")
	}
	// quiet emitter drops stdout, keeps artifact.
	e2 := newEmitter("r2", "vm2", dir, art, true)
	e2.emit("x", nil)
	e2.close()
}

// AUT-CMD-005/AUT-SEC: the resolved profile secret must never cross
// into the event stream — outputs that echo it get masked; short or
// absent secrets leave text untouched.
func TestRunCtxRedact(t *testing.T) {
	r := &runCtx{p: &Profile{}}
	r.p.Identity.Password = "s3cr3t-passw0rd"
	in := "user s3cr3t-passw0rd logged in\nok"
	got := r.redact(in)
	if strings.Contains(got, "s3cr3t-passw0rd") || !strings.Contains(got, "«redacted»") {
		t.Fatalf("secret leaked: %q", got)
	}
	// No password / too short → passthrough (masking 'a' would shred output).
	r.p.Identity.Password = ""
	if r.redact(in) != in {
		t.Fatal("empty password must not alter output")
	}
	r.p.Identity.Password = "abc"
	if r.redact("abc abc") != "abc abc" {
		t.Fatal("short password must not be masked")
	}
}

// AUT-FRM-002: allow_visual_install swaps a failed unattended
// install for prepare+launch on the visual provider; every other
// case keeps the normal failure path.
func TestTryVisualFallback(t *testing.T) {
	newCtx := func(allow bool, prov provider, conf string) *runCtx {
		p := &Profile{}
		p.Automation.AllowVisualInstall = allow
		r := &runCtx{
			p:        p,
			prov:     prov,
			confPath: conf,
			vmDir:    t.TempDir(),
			vmName:   "vm",
			kp:       &keypair{},
			e:        newEmitter("r", "vm", t.TempDir(), t.TempDir(), true),
		}
		return r
	}
	confWith := func(t *testing.T, body string) string {
		f := filepath.Join(t.TempDir(), "vm.conf")
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return f
	}
	err := errors.New("installer died")

	// Happy path: unattended provider + flag on + install step →
	// visual provider, stale boot keys dropped, tail = prepare+launch.
	conf := confWith(t, "iso=\"x.iso\"\nkernel=\"vmlinuz\"\nboot_args=\"ks.cfg\"\nram=\"1G\"\n")
	r := newCtx(true, providerCtors["debian-preseed"](), conf)
	tail, ok := r.tryVisualFallback("launch-install", err)
	if !ok || len(tail) != 2 || tail[0] != "prepare" || tail[1] != "launch" {
		t.Fatalf("fallback tail = %v ok=%v", tail, ok)
	}
	if !r.prov.interactive() {
		t.Fatal("provider not swapped to visual")
	}
	got, _ := os.ReadFile(conf)
	if strings.Contains(string(got), "kernel=") || strings.Contains(string(got), "boot_args=") {
		t.Fatalf("stale installer keys survived:\n%s", got)
	}
	if !strings.Contains(string(got), "iso=") || !strings.Contains(string(got), "ram=") {
		t.Fatalf("unrelated keys lost:\n%s", got)
	}
	// dropConfKeys also carries iso/fixed_iso (post-install media
	// detach) — iso= above proves it survives: the visual install
	// boots FROM the attached ISO.

	// Flag off → no fallback.
	if _, ok := newCtx(false, providerCtors["debian-preseed"](), conf).tryVisualFallback("launch-install", err); ok {
		t.Fatal("fallback without allow_visual_install")
	}
	// Already-visual provider → no fallback (would loop forever).
	if _, ok := newCtx(true, &visualProvider{}, conf).tryVisualFallback("launch-install", err); ok {
		t.Fatal("fallback on interactive provider")
	}
	// Outside the install phase → no fallback (resolve/prepare/
	// wait-ssh/seal failures keep the normal path).
	for _, step := range []string{"resolve", "prepare", "launch", "await-install-x", "wait-ssh", "seal"} {
		if _, ok := newCtx(true, providerCtors["debian-preseed"](), conf).tryVisualFallback(step, err); ok {
			t.Fatalf("fallback on step %q", step)
		}
	}
	// await-install is in scope too.
	if _, ok := newCtx(true, providerCtors["debian-preseed"](), conf).tryVisualFallback("await-install", err); !ok {
		t.Fatal("await-install should fall back")
	}
}

// AUT-FILE-004: provision file sources are fingerprinted at run
// start; a source swapped before transfer emits SOURCE_CHANGED.
func TestProvisionSourceFingerprint(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(src, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	art := t.TempDir()
	r := &runCtx{
		p:          &Profile{},
		profileDir: dir,
		artDir:     art,
		e:          newEmitter("r", "vm", t.TempDir(), art, true),
	}
	r.p.Provision.Files = append(r.p.Provision.Files, struct {
		Source      string `toml:"source"`
		Destination string `toml:"destination"`
		Mode        string `toml:"mode"`
		Owner       string `toml:"owner"`
	}{Source: "hello.txt", Destination: "/etc/hello.txt"})
	r.snapshotProvisionSources()
	if _, ok := r.srcHash["/etc/hello.txt"]; !ok {
		t.Fatal("snapshot missed the source")
	}
	// Unchanged content → no warning.
	r.warnSourceChanged("/etc/hello.txt", []byte("v1"))
	// Swapped content → SOURCE_CHANGED warning lands in events.jsonl.
	r.warnSourceChanged("/etc/hello.txt", []byte("v2-longer"))
	b, err := os.ReadFile(filepath.Join(art, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "SOURCE_CHANGED") {
		t.Fatalf("no SOURCE_CHANGED in events:\n%s", b)
	}
	if strings.Count(string(b), "SOURCE_CHANGED") != 1 {
		t.Fatal("warning fired for unchanged content too")
	}
}

func TestOpCancelled(t *testing.T) {
	dir := t.TempDir()
	if opCancelled(dir, "nope") {
		t.Fatal("missing entry must not cancel")
	}
	ops := filepath.Join(dir, "ops")
	os.MkdirAll(ops, 0o755)
	os.WriteFile(filepath.Join(ops, "o1.json"), []byte(`{"state":"running"}`), 0o600)
	if opCancelled(dir, "o1") {
		t.Fatal("running must not cancel")
	}
	for _, st := range []string{"cancelRequested", "cancelled"} {
		os.WriteFile(filepath.Join(ops, "o2.json"), []byte(`{"state":"`+st+`"}`), 0o600)
		if !opCancelled(dir, "o2") {
			t.Fatalf("%s must cancel", st)
		}
	}
	os.WriteFile(filepath.Join(ops, "o3.json"), []byte("not json"), 0o600)
	if opCancelled(dir, "o3") {
		t.Fatal("bad json must not cancel")
	}
}

func TestNewRunID(t *testing.T) {
	id := newRunID()
	if len(id) != 15+1+8 {
		t.Fatalf("run id %q", id)
	}
}

// --- runner.go pure surface ------------------------------------------------

func TestPlanSteps(t *testing.T) {
	if got := planSteps(&ubuntuAutoinstall{}, &Profile{}); len(got) != 12 ||
		got[3] != "launch-install" || got[11] != "seal" {
		t.Fatalf("two-boot steps %v", got)
	}
	if got := planSteps(&noCloudImage{}, &Profile{}); len(got) != 9 || got[3] != "launch" {
		t.Fatalf("one-boot steps %v", got)
	}
}

func TestPkgInstallCmd(t *testing.T) {
	for pm, want := range map[string]string{
		"apt":    "install -y",
		"apk":    "apk add",
		"dnf":    "dnf install -y",
		"zypper": "zypper --non-interactive install",
		"pacman": "pacman -S --noconfirm",
	} {
		cmd, err := pkgInstallCmd(pm, "htop", "sudo ")
		if err != nil || !strings.Contains(cmd, want) || !strings.Contains(cmd, "'htop'") {
			t.Fatalf("%s → %s %v", pm, cmd, err)
		}
	}
	cmd, _ := pkgInstallCmd("apt", "htop", "sudo ")
	if !strings.Contains(cmd, "DPkg::Lock::Timeout") {
		t.Fatalf("apt cmd should wait on the dpkg lock: %s", cmd)
	}
	// root login (alpine unattended): no privilege prefix.
	if cmd, _ = pkgInstallCmd("apk", "htop", ""); strings.HasPrefix(cmd, "sudo") {
		t.Fatalf("root priv must drop sudo: %s", cmd)
	}
	if _, err := pkgInstallCmd("yum", "x", "sudo "); err == nil {
		t.Fatal("unsupported pm must fail")
	}
}

func TestTailLines(t *testing.T) {
	if tailLines("a\nb\nc", 2) != "b\nc" {
		t.Fatal("tail")
	}
	if tailLines("a\nb", 5) != "a\nb" {
		t.Fatal("short")
	}
}

func TestMoveFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a")
	os.WriteFile(src, []byte("x"), 0o600)
	dst := filepath.Join(dir, "b")
	moveFile(src, dst)
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("src must be removed")
	}
	if b, _ := os.ReadFile(dst); string(b) != "x" {
		t.Fatal("content lost")
	}
	moveFile(src, dst) // missing src → silent no-op
}

func TestDispatchStepUnknown(t *testing.T) {
	r, _ := testRunCtx(t)
	if err := r.dispatch(context.Background(), "bogus"); err == nil ||
		!strings.Contains(err.Error(), "bogus") {
		t.Fatalf("unknown step %v", err)
	}
}

func TestFailRun(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	if rc := r.failRun("X", fmt.Errorf("bad")); rc != 1 {
		t.Fatal("failRun must return 1")
	}
	b, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(b), "run.failed") {
		t.Fatal("run.failed not emitted")
	}
}

func TestSeal(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	confSet(r.confPath, map[string]string{"disk_img": "disk.qcow2"})
	if err := r.seal(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(r.artDir, "manifest.json"))
	var m map[string]any
	json.Unmarshal(b, &m)
	if m["runId"] != "run-1" || m["provider"] == nil || m["vm"] != "vm" {
		t.Fatalf("manifest %s", b)
	}
	// qcow2 declared but file absent → qemu-img attempt fails →
	// snapshotError recorded, snapshot stays empty (honest manifest).
	r2, dir2 := testRunCtx(t)
	r2.artDir = filepath.Join(dir2, "art")
	os.MkdirAll(r2.artDir, 0o755)
	confSet(r2.confPath, map[string]string{
		"disk_img": "d.qcow2", "disk_format": "qcow2"})
	r2.p.Finalize.Snapshot = "s1"
	if err := r2.seal(); err != nil {
		t.Fatal(err)
	}
	b2, _ := os.ReadFile(filepath.Join(r2.artDir, "manifest.json"))
	var m2 map[string]any
	json.Unmarshal(b2, &m2)
	if m2["snapshot"] != "" && m2["snapshotError"] == nil {
		t.Fatalf("qcow2 snap should error or succeed, got %s", b2)
	}
	// QFI-magic file named .img → sniffed as qcow2 → qemu-img attempt.
	r3, dir3 := testRunCtx(t)
	r3.artDir = filepath.Join(dir3, "art")
	os.MkdirAll(r3.artDir, 0o755)
	os.WriteFile(filepath.Join(dir3, "d.img"),
		[]byte{'Q', 'F', 'I', 0xfb}, 0o600)
	confSet(r3.confPath, map[string]string{"disk_img": "d.img"})
	r3.p.Finalize.Snapshot = "s1"
	if err := r3.seal(); err != nil {
		t.Fatal(err)
	}
	b3, _ := os.ReadFile(filepath.Join(r3.artDir, "manifest.json"))
	var m3 map[string]any
	json.Unmarshal(b3, &m3)
	if m3["snapshotError"] != nil &&
		strings.Contains(fmt.Sprint(m3["snapshotError"]), "cannot hold") {
		t.Fatalf("QFI .img should be treated as qcow2: %s", b3)
	}
	// declared raw disk: snapshot skipped with the reason recorded.
	r4, dir4 := testRunCtx(t)
	r4.artDir = filepath.Join(dir4, "art")
	os.MkdirAll(r4.artDir, 0o755)
	confSet(r4.confPath, map[string]string{
		"disk_img": "d.raw", "disk_format": "raw"})
	r4.p.Finalize.Snapshot = "s1"
	if err := r4.seal(); err != nil {
		t.Fatal(err)
	}
	b4, _ := os.ReadFile(filepath.Join(r4.artDir, "manifest.json"))
	var m4 map[string]any
	json.Unmarshal(b4, &m4)
	if m4["snapshot"] != "" ||
		!strings.Contains(fmt.Sprint(m4["snapshotError"]), "cannot hold") {
		t.Fatalf("raw snap should be skipped: %s", b4)
	}
}

func TestShutdownVMNoVM(t *testing.T) {
	// No VM: closed ssh port refused instantly, no pidfile → fast no-op.
	r, _ := testRunCtx(t)
	if r.kp == nil {
		t.Fatal("kp")
	}
	done := make(chan struct{})
	go func() { r.shutdownVM(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("shutdownVM hung without a VM")
	}
}

// --- providers' prepare (real conf + seed ISO) ------------------------------

func TestNoCloudPrepare(t *testing.T) {
	r, dir := testRunCtx(t)
	n := &noCloudImage{}
	if err := n.prepare(r); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(r.confPath)
	s := string(b)
	for _, want := range []string{
		`display="vnc"`, `vnc_listen="127.0.0.1:`, `seed="`, `port_forwards="2222:22"`, `ram="4G"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("conf missing %s:\n%s", want, s)
		}
	}
	ud, _ := os.ReadFile(filepath.Join(dir, "user-data"))
	for _, want := range []string{"#cloud-config", "hostname: h1", "name: u1",
		"ssh_authorized_keys", "passwd:",
		// portability: no /bin/bash (Alpine lacks it), sudo installed
		// via cloud-init so provision never races its absence —
		// qemu-guest-agent rides along for clean host shutdown.
		"shell: /bin/sh", "packages: [sudo, qemu-guest-agent]"} {
		if !strings.Contains(string(ud), want) {
			t.Fatalf("user-data missing %s:\n%s", want, ud)
		}
	}
	md, _ := os.ReadFile(filepath.Join(dir, "meta-data"))
	if !strings.Contains(string(md), `"instance-id":"run-1"`) {
		t.Fatalf("meta-data %s", md)
	}
	if st, _ := os.Stat(filepath.Join(dir, "seed.iso")); st == nil {
		t.Fatal("seed.iso missing")
	}
	// locale fields render when set.
	r2, dir2 := testRunCtx(t)
	r2.p.Locale.Timezone = "UTC"
	r2.p.Locale.Lang = "en_US.UTF-8"
	r2.p.Identity.AllowPwAuth = true
	if err := n.prepare(r2); err != nil {
		t.Fatal(err)
	}
	ud2, _ := os.ReadFile(filepath.Join(dir2, "user-data"))
	if !strings.Contains(string(ud2), "timezone: UTC") ||
		!strings.Contains(string(ud2), "ssh_pwauth: true") {
		t.Fatalf("locale/pwauth:\n%s", ud2)
	}
}

func TestUbuntuPrepare(t *testing.T) {
	r, dir := testRunCtx(t)
	// casper ISO fixture so extractBootfiles succeeds.
	iso := makeTestISO(t, map[string]string{
		"/casper/vmlinuz": "k", "/casper/initrd": "i"})
	confSet(r.confPath, map[string]string{"iso": iso})
	u := &ubuntuAutoinstall{}
	if err := u.prepare(r); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(r.confPath)
	s := string(b)
	for _, want := range []string{`kernel="`, `initrd="`, `boot_args="autoinstall`, `seed="`} {
		if !strings.Contains(s, want) {
			t.Fatalf("conf missing %s:\n%s", want, s)
		}
	}
	ud, _ := os.ReadFile(filepath.Join(dir, "user-data"))
	for _, want := range []string{"autoinstall:", "shutdown: poweroff",
		"username: u1", "install-server: true", "authorized-keys"} {
		if !strings.Contains(string(ud), want) {
			t.Fatalf("user-data missing %s:\n%s", want, ud)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "vmlinuz")); err != nil {
		t.Fatal("kernel not extracted")
	}
	// missing iso key → descriptive error.
	r2, _ := testRunCtx(t)
	if err := u.prepare(r2); err == nil || !strings.Contains(err.Error(), "iso=") {
		t.Fatalf("no-iso %v", err)
	}
	// locale + pwauth branches.
	r3, dir3 := testRunCtx(t)
	confSet(r3.confPath, map[string]string{"iso": iso})
	r3.p.Locale.Lang = "es_ES.UTF-8"
	r3.p.Locale.Keyboard = "es"
	r3.p.Locale.Timezone = "Europe/Madrid"
	r3.p.Identity.Password = "pw"
	if err := u.prepare(r3); err != nil {
		t.Fatal(err)
	}
	ud3, _ := os.ReadFile(filepath.Join(dir3, "user-data"))
	for _, want := range []string{"locale: es_ES.UTF-8", "layout: es",
		"timezone: Europe/Madrid", "allow-pw: true"} {
		if !strings.Contains(string(ud3), want) {
			t.Fatalf("user-data missing %s:\n%s", want, ud3)
		}
	}
}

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
