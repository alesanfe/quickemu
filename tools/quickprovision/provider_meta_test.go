package main

// provider_meta_test.go — offline tests of provider.go meta
// surface: provider selection, YAML quoting, crypt password hashing,
// user-data/meta-data emission, conf edits, VNC display picking and
// the per-provider capability metadata.

import (
	"encoding/json"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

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
	if got, want := strings.Count(y, "- ssh-"), len(r.kp.pubLines())+1; got != want {
		t.Fatalf("%d keys expected, got %d: %q", want, got, y)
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

func TestFixupSerialConsole(t *testing.T) {
	r, _ := testRunCtx(t)
	write := func(args string) {
		if err := confSet(r.confPath, map[string]string{"boot_args": args}); err != nil {
			t.Fatal(err)
		}
	}
	// amd64 is untouched.
	write("console=ttyS0 quiet")
	r.p.System.Arch = "amd64"
	if err := r.fixupSerialConsole(); err != nil {
		t.Fatal(err)
	}
	if got := confGet(r.confPath, "boot_args"); got != "console=ttyS0 quiet" {
		t.Fatalf("amd64 args changed: %q", got)
	}
	// aarch64 retargets every ttyS0 — incl. the ,115200 spelling.
	write("console=ttyS0 console=ttyS0,115200 net.ifnames=0")
	r.p.System.Arch = "aarch64"
	if err := r.fixupSerialConsole(); err != nil {
		t.Fatal(err)
	}
	want := "console=ttyAMA0 console=ttyAMA0,115200 net.ifnames=0"
	if got := confGet(r.confPath, "boot_args"); got != want {
		t.Fatalf("aarch64 args: %q want %q", got, want)
	}
	// No console arg → no conf write at all.
	write("root=/dev/ram0")
	if err := r.fixupSerialConsole(); err != nil {
		t.Fatal(err)
	}
	if got := confGet(r.confPath, "boot_args"); got != "root=/dev/ram0" {
		t.Fatalf("console-less args changed: %q", got)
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
