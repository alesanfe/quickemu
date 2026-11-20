package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// provider_answerfile_photon.go — Photon OS kickstart driver.

// --- Photon OS kickstart (photon-5.0 ISO) ------------------------------
//
// photonKickstart drives photon-os-installer: the ISO carries a full
// installer under /isolinux that reads a JSON kickstart from the ks=
// kernel parameter (documented upstream: ks=http://…/ks.json). The
// loader kernel+initrd are extracted from the ISO, the rendered
// ks.json is served over slirp's 10.0.2.2 HTTP and the stock
// root=/dev/ram0 + photon.media=cdrom args are inherited from the
// ISO's own isolinux.cfg so the installer initramfs still finds the
// install media. Completion is the postinstall webhook — the
// installer reboots rather than powers off, so a /done POST (with
// /dev/console and wget fallbacks) is the trustworthy signal.
type photonKickstart struct{}

func (p *photonKickstart) id() string            { return "photon-kickstart" }
func (p *photonKickstart) needsSecondBoot() bool { return true }
func (p *photonKickstart) interactive() bool     { return false }
func (p *photonKickstart) completion() completion {
	return completion{kind: completeWebhook}
}
func (p *photonKickstart) postInstallFiles() []string { return nil }
func (p *photonKickstart) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (p *photonKickstart) sshUser(pr *Profile) string { return pr.Identity.Username }

func (p *photonKickstart) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Photon ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractCandidates(iso, r.vmDir, [][]string{
		// GA media keeps the loader pair under /isolinux.
		{"isolinux", "vmlinuz", "initrd.img"},
		{"isolinux", "linux", "initrd.img"},
		{"boot", "vmlinuz", "initrd.img"},
	})
	if err != nil {
		return fmt.Errorf("photon boot files: %w", err)
	}
	// The ks.json must embed the seed URL — start the server before
	// rendering (prepareSeedBoot renders first and can't be reused
	// here; the postinstall webhook needs the port in the file).
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	ks := []byte(renderPhotonKS(r.p, hash, keys, port))
	if !seedPublicFiles["ks.json"] {
		return fmt.Errorf("answer file %q not in seed allowlist", "ks.json")
	}
	if err := os.WriteFile(filepath.Join(r.artDir, "ks.json"), ks, 0o644); err != nil {
		return err
	}
	r.e.progress("prepare",
		fmt.Sprintf("kickstart at http://10.0.2.2:%d/ks.json", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = firstOf(got, "vmlinuz", "linux")
	edits["initrd"] = got["initrd.img"]
	// Inherit the stock args the installer initramfs needs to locate
	// the cdrom media (photon.media=cdrom, root=/dev/ram0) from the
	// ISO's own isolinux.cfg, then point ks= at the seed server.
	var keep []string
	if args, ok := isoAppendArgs(iso); ok {
		for _, tok := range strings.Fields(args) {
			if strings.HasPrefix(tok, "root=") ||
				strings.HasPrefix(tok, "photon.") {
				keep = append(keep, tok)
			}
		}
	}
	if len(keep) == 0 {
		keep = []string{"root=/dev/ram0", "photon.media=cdrom"}
	}
	edits["boot_args"] = strings.Join(keep, " ") +
		fmt.Sprintf(" console=ttyS0 ks=http://10.0.2.2:%d/ks.json", port)
	return confSet(r.confPath, edits)
}
