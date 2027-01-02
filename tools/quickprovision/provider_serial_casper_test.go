// provider_serial_casper_test.go — offline contract tests for the
// casper-clone install script: it must be syntactically valid, carry
// every hard FAIL marker the serial driver keys on, and pin the
// strict-boot contract (bootloader on $DISK, regenerated non-empty
// initramfs, live plumbing purged).
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestCasperScriptParses runs the rendered install script through
// `bash -n` — the chroot payloads assume a bash-capable live env.
func TestCasperScriptParses(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "u1"
	p.Identity.Hostname = "h1"
	p.Identity.Password = "pw"
	script := renderCasperInstall(p, "$6$x$deadbeef",
		[]string{"ssh-ed25519 AAAATEST run"})
	f := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(f, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("bash", "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("bash -n: %v\n%s", err, out)
	}
}

// TestCasperScriptInvariants pins the failure markers plus the strict
// boot contract: grub-install must target the detected $DISK (not a
// hardcoded vda) and fail loudly, and the initramfs must be rebuilt
// from scratch — a stale live ramdisk or a truncated regen output
// must never pass as a bootable install.
func TestCasperScriptInvariants(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "u1"
	p.Identity.Hostname = "h1"
	script := renderCasperInstall(p, "$6$x$deadbeef",
		[]string{"ssh-ed25519 AAAATEST run"})
	for _, want := range []string{
		"__CASPER_INSTALL_DONE__",
		"nosquashfs", "nokernel", "nobootloader", "noinitrd",
		"nogrubcfg", "nolinuxentry", "grubinstall",
		"grub-install --target=i386-pc \"$DISK\"",
		"rm -f \"/boot/initrd.img-$KVER\"",
		"update-initramfs -c -k \"$KVER\"",
		"[ -s \"/boot/initrd.img-$KVER\" ]",
		"live-boot|live-config|live-tools",
		// installer-prompt packages (kubuntu-installer-prompt) hard-depend
		// on the calamares settings — purging calamares without them breaks
		// the dependency tree and apt --fix-broken reinstalls the whole live
		// installer stack, which then autostarts its welcome window inside
		// the provisioned desktop session (kubuntu-24.04.5 evidence).
		"installer-prompt",
		"authorized_keys", "console=ttyS0",
		"qemu-guest-agent",
		// ESP chainload stubs: the embedded grub prefix can point at
		// the ESP itself when grub-probe mis-resolves inside the chroot
		// (kubuntu-24.04.5 dropped to the grub prompt with the rootfs
		// perfectly readable). Every location any boot-chain member
		// consults must carry a uuid-search chainload to the real
		// rootfs config.
		"/boot/efi/EFI/ubuntu/grub.cfg",
		"/boot/efi/EFI/BOOT/grub.cfg",
		"/boot/efi/boot/grub/grub.cfg",
		"search --no-floppy --fs-uuid --set=rootfs $ROOTUUID",
		"configfile (\\$rootfs)/boot/grub/grub.cfg",
		"export ROOTUUID",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("install script missing %q", want)
		}
	}
	// The BIOS grub-install must not be masked: the old
	// `... || true` let a missing-device install pass silently.
	if strings.Contains(script, "grub-install --target=i386-pc /dev/vda") {
		t.Fatal("BIOS grub-install must use $DISK, not hardcoded /dev/vda")
	}
}
