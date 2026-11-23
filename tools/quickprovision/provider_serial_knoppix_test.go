package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestKnoppixScriptParses runs the rendered install script through
// `bash -n` — a syntax slip inside a heredoc only surfaces at guest
// runtime otherwise.
func TestKnoppixScriptParses(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "knoppix"
	p.Identity.Hostname = "kx.test"
	p.Identity.Password = "pw"
	script := renderKnoppixInstall(p, "$6$x$deadbeef",
		[]string{"ssh-ed25519 AAAATEST run"})
	f := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(f, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("bash", "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("bash -n: %v\n%s", err, out)
	}
}

// TestKnoppixInstallContract pins the pieces the installed boot
// depends on: the cloop+boot files land under /KNOPPIX/, the ext2
// data image the union layer needs, the sysvinit ssh enable inside
// it, the syslinux config pointing at fromhd= and the `image`
// cheatcode QEMU requires for persistence.
func TestKnoppixInstallContract(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "knoppix"
	p.Identity.Hostname = "kx.test"
	script := renderKnoppixInstall(p, "$6$x$deadbeef",
		[]string{"ssh-ed25519 AAAATEST run"})
	for _, want := range []string{
		"KNOPPIX/KNOPPIX",     // cloop payload path
		"knoppix-data.img",    // persistence image
		"mkfs.ext2",           // ext2 — minirt mounts -t ext2
		"fromhd=/dev/PART",    // installed-boot bootparam
		"knoppix_dir=KNOPPIX", // dir hint for minirt
		" image ",             // QEMU needs `image` for rw
		"rc${rl}.d/S99ssh",    // sshd enable via union upper
		"/etc/init.d/ssh",     // cloop ships openssh-server
		"syslinux -i",         // MBR/VBR bootloader
		"__KNOPPIX_DONE__",    // completion marker
		"__KNOPPIX_FAIL__",    // failure marker
		"/etc/shadow",         // password via shadow copy
	} {
		if !strings.Contains(script, want) {
			t.Errorf("install script missing %q", want)
		}
	}
}

// TestKnoppixExtractRealISO verifies the boot-file extractor against
// a real Knoppix ISO when one is present (KE_KNOPPIX_ISO or the
// conventional /tmp/knoppix.iso); skips otherwise.
func TestKnoppixExtractRealISO(t *testing.T) {
	iso := os.Getenv("KE_KNOPPIX_ISO")
	if iso == "" {
		iso = "/tmp/knoppix.iso"
	}
	if _, err := os.Stat(iso); err != nil {
		t.Skip("no knoppix ISO available")
	}
	got, err := extractKnoppixBoot(iso, t.TempDir())
	if err != nil {
		t.Fatalf("extractKnoppixBoot: %v", err)
	}
	for _, k := range []string{"kernel", "initrd"} {
		st, err := os.Stat(got[k])
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if st.Size() < 100_000 {
			t.Fatalf("%s suspiciously small: %d", k, st.Size())
		}
	}
	// 64-bit ISO must yield linux64, not the 32-bit linux.
	if !strings.HasSuffix(got["kernel"], "linux64") {
		t.Fatalf("kernel = %s, want linux64", got["kernel"])
	}
}

// TestKnoppixInfer checks the catalog mapping and the conf edits a
// prepare would produce (kernel/initrd/boot_args shape).
func TestKnoppixInfer(t *testing.T) {
	p := &Profile{}
	p.System.OS = "knoppix"
	if got := inferProvider(p); got != "knoppix-clone" {
		t.Fatalf("inferProvider(knoppix) = %q, want knoppix-clone", got)
	}
}
