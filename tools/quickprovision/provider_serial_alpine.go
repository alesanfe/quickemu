package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// provider_serial_alpine.go — serial-console installer driver.

// --- Alpine ISO unattended setup-alpine --------------------------------
//
// alpineUnattended drives the canonical apkovl flow: the overlay is
// injected into the initramfs (alpine-virt's initrd has no DHCP, so a
// URL can't be fetched) and `apkovl=<path>` resolves it locally. The
// overlay enables networking + a local.d hook running
// `setup-alpine -ef /etc/answers`, which sys-installs to /dev/vda and
// powers off. The earlier `unattended ssh_key=` cmdline only fed the
// firstboot service — it never ran the installer and firstboot raced
// networking, so the guest landed on a login prompt.
type alpineUnattended struct{}

func (a *alpineUnattended) id() string            { return "alpine-unattended" }
func (a *alpineUnattended) needsSecondBoot() bool { return true }
func (a *alpineUnattended) interactive() bool     { return false }

// completion is serial, not poweroff: the guest script echoes
// __ALPINE_SETUP_DONE__ only when setup-alpine exits 0, then powers
// off either way. A bare poweroff cannot distinguish "installed and
// shut down" from "installer failed and shut down" — the real KVM
// run proved it (rc=1, powered off, empty 196KB disk reported as a
// completed install). The marker makes success explicit; on failure
// the guest still powers off and waitSerialMatch reports "guest
// exited before serial marker" with the serial tail attached.
func (a *alpineUnattended) completion() completion {
	return completion{kind: completeSerial, serialRegex: "__ALPINE_SETUP_DONE__"}
}
func (a *alpineUnattended) postInstallFiles() []string { return nil }
func (a *alpineUnattended) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (a *alpineUnattended) sshUser(p *Profile) string { return "root" }

func (a *alpineUnattended) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this an Alpine ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	// Alpine ships per-image kernel flavours — alpine-virt carries
	// vmlinuz-virt, standard/extended carry vmlinuz-lts — so the
	// suffix is discovered, not assumed.
	flav, err := alpineKernelFlavor(iso)
	if err != nil {
		return fmt.Errorf("alpine boot files: %w", err)
	}
	kernel, initrd := "vmlinuz-"+flav, "initramfs-"+flav
	got, err := extractBootfiles(iso, "boot", r.vmDir,
		[]string{kernel, initrd})
	if err != nil {
		return fmt.Errorf("alpine boot files: %w", err)
	}
	var keys strings.Builder
	for _, k := range append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...) {
		keys.WriteString(strings.TrimSpace(k) + "\n")
	}
	ovlPath := filepath.Join(r.artDir, "setup.apkovl")
	if err := writeAlpineApkovl(ovlPath, r.p, keys.String(),
		alpineRelease(iso)); err != nil {
		return fmt.Errorf("alpine apkovl: %w", err)
	}
	ovl, err := os.ReadFile(ovlPath)
	if err != nil {
		return err
	}
	// The alpine-virt initramfs has no DHCP built in, so an apkovl
	// URL can never be fetched. Inject the overlay into the initrd
	// and pass a literal path instead — prepare_apkovl() resolves
	// bare paths with no networking at all.
	if err := injectInitramfsFile(got[initrd],
		"setup.apkovl.tar.gz", ovl, 0o644); err != nil {
		return fmt.Errorf("alpine apkovl inject: %w", err)
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got[kernel]
	edits["initrd"] = got[initrd]
	edits["boot_args"] =
		"console=ttyS0 modules=loop,squashfs,sd-mod,usb-storage " +
			"alpine_dev=cdrom:iso9660 apkovl=/setup.apkovl.tar.gz"
	return confSet(r.confPath, edits)
}
