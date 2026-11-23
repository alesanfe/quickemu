package main

import (
	"os"
	"strings"
	"testing"
)

// provider_answerfile_k3os_test.go pins the documented k3os.install.*
// unattended contract and the nonstandard ISO extraction (GRUB boots
// kernel.squashfs via loopback — there is no plain vmlinuz).

func TestK3osConfigContract(t *testing.T) {
	p := &Profile{}
	p.Identity.Hostname = "k3os.test"
	out := renderK3osConfig(p, []string{"ssh-ed25519 AAAA run"})
	if !strings.Contains(out, "hostname: k3os.test\n") {
		t.Fatalf("hostname missing:\n%s", out)
	}
	if !strings.Contains(out, "    - ssh-ed25519 AAAA run\n") {
		t.Fatalf("authorized_keys missing:\n%s", out)
	}
	// The installed config must not carry installer plumbing.
	for _, bad := range []string{"k3os.mode", "install.silent", "config_url"} {
		if strings.Contains(out, bad) {
			t.Fatalf("installed config leaks installer arg %q:\n%s", bad, out)
		}
	}
}

func TestK3osBootArgsContract(t *testing.T) {
	args := renderK3osBootArgs("k3os.test", 8080)
	for _, want := range []string{
		"k3os.mode=install",
		"k3os.install.silent=true",
		"k3os.install.power_off=true",
		"k3os.install.device=/dev/vda",
		"k3os.install.config_url=http://10.0.2.2:8080/config.yaml",
		"k3os.hostname=k3os.test",
		"console=ttyS0",
	} {
		if !strings.Contains(args, want) {
			t.Fatalf("boot_args missing %q:\n%s", want, args)
		}
	}
}

// TestK3osExtractReal extracts the kernel.squashfs + initrd pair and
// recovers vmlinuz from the real K3OS ISO layout
// (/k3os/system/kernel/<ver>/). Skips when the ISO is absent.
func TestK3osExtractReal(t *testing.T) {
	iso := os.Getenv("K3OS_TEST_ISO")
	if iso == "" {
		iso = "/home/alesanfe/kx-e2e/k3os-amd64.iso"
	}
	if _, err := os.Stat(iso); err != nil {
		t.Skip("no k3os ISO")
	}
	got, err := extractK3osBoot(iso, t.TempDir())
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	for _, k := range []string{"kernel", "initrd", "kernelsquashfs"} {
		st, err := os.Stat(got[k])
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if st.Size() < 1_000_000 {
			t.Fatalf("%s suspiciously small: %d", k, st.Size())
		}
	}
	// vmlinuz is a bzImage: x86 boot signature MZ at offset 0.
	b, err := os.ReadFile(got["kernel"])
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 2 || b[0] != 'M' || b[1] != 'Z' {
		t.Fatalf("vmlinuz lacks MZ boot signature: % x", b[:4])
	}
}

func TestK3osInfer(t *testing.T) {
	p := &Profile{}
	p.System.OS = "k3os"
	if got := inferProvider(p); got != "k3os-configurl" {
		t.Fatalf("inferProvider(k3os) = %q, want k3os-configurl", got)
	}
}
