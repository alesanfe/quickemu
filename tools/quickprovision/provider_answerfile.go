package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// --- Windows / Windows Server autounattend --------------------------

// windowsAutounattend: the unattended.iso the launcher auto-attaches
// (cdrom index=2) plus the virtio-win driver CD. The answer file ends
// with `shutdown /s` after sshd is installed, so the qemu exit is the
// install-complete signal and the second boot serves OpenSSH.
type windowsAutounattend struct{}

func (w *windowsAutounattend) id() string                 { return "windows-autounattend" }
func (w *windowsAutounattend) needsSecondBoot() bool      { return true }
func (w *windowsAutounattend) interactive() bool          { return false }
func (w *windowsAutounattend) completion() completion     { return completion{kind: completePoweroff} }
func (w *windowsAutounattend) postInstallFiles() []string { return []string{"unattended.iso"} }
func (w *windowsAutounattend) dropConfKeys() []string {
	return []string{"iso", "fixed_iso"}
}
func (w *windowsAutounattend) sshUser(p *Profile) string { return p.Identity.Username }

func (w *windowsAutounattend) prepare(r *runCtx) error {
	if confGet(r.confPath, "iso") == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Windows ISO VM?", r.confPath)
	}
	virtio := filepath.Join(r.vmDir, "virtio-win.iso")
	if _, err := os.Stat(virtio); err != nil {
		r.e.progress("prepare", "downloading virtio-win.iso")
		if err := fetchFile(
			"https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso",
			virtio); err != nil {
			return fmt.Errorf("virtio-win.iso: %w", err)
		}
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	xml := renderAutounattend(r.p, strings.Join(keys, "\n"))
	ans := filepath.Join(r.artDir, "autounattend.xml")
	if err := os.WriteFile(ans, []byte(xml), 0o644); err != nil {
		return err
	}
	// The launcher auto-attaches any unattended.iso in the VM dir as
	// cdrom index=2 — no conf key needed, and postInstallFiles drops
	// it after install.
	iso := filepath.Join(r.vmDir, "unattended.iso")
	if err := writeFilesISO(iso, "unattended",
		map[string]string{"/autounattend.xml": ans}); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	edits["fixed_iso"] = virtio
	return confSet(r.confPath, edits)
}

// --- debian-installer preseed (debian, kali) -------------------------

// debianPreseed drives d-i: kernel/initrd pulled off the netinst ISO,
// a preseed.cfg served to the guest over slirp by an embedded HTTP
// server bound to loopback (guests reach it at 10.0.2.2), and
// debian-installer/exit/poweroff for the completion signal.
type debianPreseed struct {
	bootDirs []string // candidate ISO dirs for d-i kernel+initrd
}

func (d *debianPreseed) id() string                 { return "debian-preseed" }
func (d *debianPreseed) needsSecondBoot() bool      { return true }
func (d *debianPreseed) interactive() bool          { return false }
func (d *debianPreseed) completion() completion     { return completion{kind: completePoweroff} }
func (d *debianPreseed) postInstallFiles() []string { return nil }
func (d *debianPreseed) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (d *debianPreseed) sshUser(p *Profile) string { return p.Identity.Username }

func (d *debianPreseed) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a netinst ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	dirs := d.bootDirs
	if len(dirs) == 0 {
		dirs = []string{"install.amd", "install", ".install", "install/gtk"}
	}
	var got map[string]string
	var err error
	names := []string{"vmlinuz", "initrd.gz"}
	for _, dir := range dirs {
		got, err = extractBootfiles(iso, dir, r.vmDir, names)
		if err == nil {
			break
		}
	}
	if err != nil {
		// isolinux-layout d-i media (devuan netinstall) names the
		// kernel "linux", not "vmlinuz", under boot/isolinux/.
		names = []string{"linux", "initrd.gz"}
		dirs = append([]string{"boot/isolinux", "isolinux"}, dirs...)
		for _, dir := range dirs {
			got, err = extractBootfiles(iso, dir, r.vmDir, names)
			if err == nil {
				break
			}
		}
	}
	if err != nil {
		return fmt.Errorf("d-i boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	cfg := renderPreseed(r.p, hash, keys)
	if err := os.WriteFile(filepath.Join(r.artDir, "preseed.cfg"),
		[]byte(cfg), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.e.progress("prepare",
		fmt.Sprintf("preseed served at http://10.0.2.2:%d/preseed.cfg", port))
	edits := commonConfEdits(r)
	delete(edits, "seed") // preseed travels over HTTP, not a cidata ISO
	edits["kernel"] = got[names[0]]
	edits["initrd"] = got[names[1]]
	// The hostname must ride on the cmdline: auto=true fetches the
	// preseed only after netcfg, so a get_hostname in the file lands
	// too late and slirp's DHCP hostname (the VM name) wins instead.
	// Emit the explicit debconf keys — env2debconf registers them as
	// seen before DHCP runs — plus the documented hostname=/domain=
	// shorthands for belt and braces.
	edits["boot_args"] = fmt.Sprintf(
		"auto=true priority=critical preseed/url=http://10.0.2.2:%d/preseed.cfg "+
			"netcfg/get_hostname=%s netcfg/get_domain=local "+
			"hostname=%s domain=local interface=auto console=ttyS0 net.ifnames=0",
		port, r.p.Identity.Hostname, r.p.Identity.Hostname)
	return confSet(r.confPath, edits)
}

// --- Anaconda kickstart (RHEL family: fedora Server, alma, rocky,
// centos-stream, oraclelinux, tencentos) -------------------------------

// anacondaKickstart drives the Red-Hat installer: the pxeboot kernel
// + initrd pulled off the DVD ISO, a kickstart file served over slirp
// by the same embedded HTTP server the preseed path uses, and the
// kickstart `poweroff` directive as the completion signal. Works for
// any anaconda distro — the renderer is distro-agnostic (@core +
// openssh-server exist everywhere).
type anacondaKickstart struct{}

func (a *anacondaKickstart) id() string            { return "anaconda-kickstart" }
func (a *anacondaKickstart) needsSecondBoot() bool { return true }
func (a *anacondaKickstart) interactive() bool     { return false }
func (a *anacondaKickstart) completion() completion {
	return completion{
		kind: completePoweroff,
		// Anaconda's non-interactive abort ends with these banners
		// and then powers off — indistinguishable from a finished
		// install by exit status alone. Springdale hit exactly
		// this: failed source spoke → poweroff → false success →
		// launch-installed on an empty disk 30min later.
		failRegex: `mandatory spokes are not completed` +
			`|installation was stopped due to an error` +
			`|Non interactive installation failed` +
			`|The installer will now terminate`,
	}
}
func (a *anacondaKickstart) postInstallFiles() []string { return nil }
func (a *anacondaKickstart) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (a *anacondaKickstart) sshUser(p *Profile) string { return p.Identity.Username }

func (a *anacondaKickstart) prepare(r *runCtx) error {
	// The ISO basename decides netinst vs full-media for profiles
	// that carry no edition (springdale's catalog ISO hardcodes
	// "netinst"; rocky/alma "minimal" media lack some packages).
	// prepareSeedBoot resolves the same conf keys the same way.
	isoBase := filepath.Base(resolveConfPath(r.confPath,
		confGet(r.confPath, "iso")))
	return prepareSeedBoot(r, seedBootSpec{
		noISO:  "is this a DVD/netinst ISO VM?",
		isoDir: "images/pxeboot",
		kernel: "vmlinuz",
		initrd: "initrd.img",
		// live-anaconda ISOs (ultramarine) keep the loader pair under
		// boot/ with an initramfs.img name instead of images/pxeboot.
		alts: []seedBootLayout{
			{isoDir: "boot", kernel: "vmlinuz", initrd: "initramfs.img"},
		},
		bootErr: "anaconda boot files",
		answer:  "ks.cfg",
		label:   "kickstart",
		render: func(p *Profile, hash string, keys []string) string {
			return renderKickstartISO(p, hash, keys, isoBase)
		},
		// inst.stage2=cdrom: the DVD carries LiveOS/squashfs so anaconda
		// finds it on the install media itself; `cdrom` in the ks file
		// then makes the same media the package source. inst.cmdline
		// answers every prompt from the cmdline alone — without it
		// anaconda stops at the interactive VNC/text display-mode
		// question on serial-only guests (qubes hit this live).
		bootArgs: func(url string) string {
			// ip=dhcp: the dracut ks fetch needs the net BEFORE anaconda
			// starts — media without anaconda's auto-net hook (oVirt,
			// springdale) otherwise never fetches ks.cfg and aborts on
			// empty mandatory spokes.
			return "ip=dhcp inst.ks=" + url + " inst.cmdline inst.stage2=cdrom console=ttyS0"
		},
	})
}

// --- Mageia drakx auto_inst (mageia DVD) --------------------------------
//
// mageiaAutoinst drives drakx's automatic mode: the loader kernel +
// all.rdz extracted from the DVD ISO boot with `automatic=met:cdrom`
// (packages from the media) + `netw:dhcp`. drakx stage1 never brings
// up networking for a cdrom method — it only networks for
// http/nfs/ftp methods or `netauto` — so a kickstart=http://… fetch
// dies with ENETUNREACH before stage2's own network step runs
// (verified on the Mageia 9 DVD, real KVM). The answer file is
// therefore injected into all.rdz itself and kickstart points at the
// in-guest path; drakx's loadO_ stats it locally, no network needed.
// rd.driver.pre preloads the virtio transport+disk+net drivers:
// stage2's ethernet_categories() omits network/virtual, so
// virtio_net would otherwise never bind for the installed system's
// early network bring-up either. The cfg ends in a `postInstall`
// poweroff for an observable completion.
type mageiaAutoinst struct{}

func (m *mageiaAutoinst) id() string                 { return "mageia-autoinst" }
func (m *mageiaAutoinst) needsSecondBoot() bool      { return true }
func (m *mageiaAutoinst) interactive() bool          { return false }
func (m *mageiaAutoinst) completion() completion     { return completion{kind: completePoweroff} }
func (m *mageiaAutoinst) postInstallFiles() []string { return nil }
func (m *mageiaAutoinst) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (m *mageiaAutoinst) sshUser(p *Profile) string { return p.Identity.Username }

func (m *mageiaAutoinst) prepare(r *runCtx) error {
	return prepareSeedBoot(r, seedBootSpec{
		noISO:   "is this the mageia DVD VM?",
		isoDir:  "isolinux/x86_64",
		kernel:  "vmlinuz",
		initrd:  "all.rdz",
		bootErr: "drakx boot files",
		answer:  "auto_inst.cfg.pl",
		label:   "auto_inst",
		render: func(p *Profile, hash string, keys []string) string {
			return renderAutoInst(p, hash, keys)
		},
		embedAnswerInInitrd: "auto_inst.cfg.pl",
		// drakx auto_allocate on UEFI demands an ESP mounted at
		// /boot/EFI and the unattended path does not produce one
		// reliably (real KVM: "You must have a ESP FAT32 partition
		// mounted in /boot/EFI"). BIOS installs are drakx's
		// classic path — default to legacy unless the profile
		// explicitly asks for efi.
		defaultBoot: "legacy",
		bootArgs: func(_ string) string {
			// method:cdrom matches the ISO's own grub entry
			// (automatic=method:cdrom) — it makes stage1 set METHOD
			// so stage2 resolves drakx://media to the attached DVD.
			// The old met:/int:/netw: keys are ignored by Mageia 9's
			// stage1 and left $o->{method} unset, which surfaced as
			// "no choosen media" at Choosing packages.
			return "automatic=method:cdrom " +
				"kickstart=/auto_inst.cfg.pl console=ttyS0,115200 net.ifnames=0 " +
				"rd.driver.pre=virtio_pci,virtio_blk,virtio_net"
		},
	})
}

// --- openSUSE AutoYaST (leap/tumbleweed/slowroll) --------------------
//
// opensuseAutoyast drives YaST's unattended mode: loader kernel +
// initrd pulled off the DVD ISO, an autoinst.xml served over slirp by
// the same embedded HTTP server the preseed/kickstart paths use, and
// the profile's <final_halt> flag as the poweroff completion signal.
// install=cdrom tells linuxrc to source packages from the attached
// media (DVD ISOs); net ISOs are not covered here.
type opensuseAutoyast struct{}

func (o *opensuseAutoyast) id() string                 { return "opensuse-autoyast" }
func (o *opensuseAutoyast) needsSecondBoot() bool      { return true }
func (o *opensuseAutoyast) interactive() bool          { return false }
func (o *opensuseAutoyast) completion() completion     { return completion{kind: completePoweroff} }
func (o *opensuseAutoyast) postInstallFiles() []string { return nil }
func (o *opensuseAutoyast) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (o *opensuseAutoyast) sshUser(p *Profile) string { return p.Identity.Username }

func (o *opensuseAutoyast) prepare(r *runCtx) error {
	return prepareSeedBoot(r, seedBootSpec{
		noISO:   "is this an openSUSE DVD VM?",
		isoDir:  "boot/x86_64/loader",
		kernel:  "linux",
		initrd:  "initrd",
		bootErr: "autoyast boot files",
		answer:  "autoinst.xml",
		label:   "autoyast",
		render:  renderAutoyast,
		bootArgs: func(url string) string {
			return "autoyast=" + url + " install=cdrom console=ttyS0"
		},
	})
}

// --- Kairos cidata datasource -----------------------------------------
//
// kairosConfigURL feeds kairos its cloud config via a cidata seed —
// the live system scans datasource-labeled media and applies the
// user-data, and the agent's install dispatcher runs AutoInstall
// first when install.auto is set. `install.poweroff` gives the same
// completion contract as the answer-file providers; grub_options
// carries the serial console into the installed system. (config_url
// was tried first and never applied — hadron's agent ignores it on
// the ISO path; cidata needs no network ordering at all.)
type kairosConfigURL struct{}

func (k *kairosConfigURL) id() string                 { return "kairos-configurl" }
func (k *kairosConfigURL) needsSecondBoot() bool      { return true }
func (k *kairosConfigURL) interactive() bool          { return false }
func (k *kairosConfigURL) completion() completion     { return completion{kind: completePoweroff} }
func (k *kairosConfigURL) postInstallFiles() []string { return nil }
func (k *kairosConfigURL) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso", "seed"}
}
func (k *kairosConfigURL) sshUser(p *Profile) string { return p.Identity.Username }

func (k *kairosConfigURL) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a kairos ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractBootfiles(iso, "boot", r.vmDir,
		[]string{"kernel", "initrd"})
	if err != nil {
		return fmt.Errorf("kairos boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	ud := renderKairosConfig(r.p, hash, keys)
	// Dual datasource — the agent picks whichever it sees first:
	//  * CIDATA volume on a real cdrom (/dev/sr*): hadron's scanner
	//    only looks at sr devices, and compares against the
	//    uppercase volume id — buildSeed's lowercase "cidata" on
	//    virtio-blk /dev/vdb is never found. fixed_iso rides the
	//    IDE cdrom index=1 path instead of the `seed` conf key.
	//  * kairos.config_url= over slirp HTTP: documented hadron
	//    flag (the bare config_url= form is ignored) fetched by
	//    the agent once networkd has an address.
	udPath := filepath.Join(r.vmDir, "user-data")
	mdPath := filepath.Join(r.vmDir, "meta-data")
	if err := os.WriteFile(udPath, []byte(ud), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(mdPath, []byte(baseMetaData(r.p, r)), 0o644); err != nil {
		return err
	}
	seed := filepath.Join(r.vmDir, "seed.iso")
	if err := writeFilesISO(seed, "CIDATA", map[string]string{
		"/user-data": udPath, "/userdata": udPath,
		"/meta-data": mdPath, "/metadata": mdPath,
	}); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(r.artDir, "config.yaml"),
		[]byte(ud), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	url := fmt.Sprintf("http://10.0.2.2:%d/config.yaml", port)
	r.e.progress("prepare", fmt.Sprintf("kairos config served at %s", url))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["fixed_iso"] = seed
	edits["kernel"] = got["kernel"]
	edits["initrd"] = got["initrd"]
	// install-mode selects the plain kairos-agent install service —
	// it installs straight from the merged config and, unlike the
	// interactive dispatcher, fails loudly on serial when no
	// datasource landed (better evidence than a silent TUI).
	edits["boot_args"] = "cdroot root=live:CDLABEL=COS_LIVE rd.live.dir=/ " +
		"rd.live.squashimg=rootfs.squashfs net.ifnames=1 console=ttyS0 " +
		"rd.cos.disable nomodeset install-mode selinux=0 " +
		"ip=dhcp rd.live.overlay.overlayfs " +
		"kairos.config_url=" + url
	return confSet(r.confPath, edits)
}

// --- Harvester config_url ---------------------------------------------
//
// harvesterConfigURL rides the same elemental datasource chain as
// kairos: harvester.install.automatic + harvester.install.config_url
// on the cmdline make the installer fetch a YAML over slirp. Mode
// `install` writes just the hypervisor — no VIP/rancherd cluster
// setup — which is all this E2E needs; the installer reboots at the
// end, so completion watches the kernel shutdown lines.
type harvesterConfigURL struct{}

func (h *harvesterConfigURL) id() string            { return "harvester-configurl" }
func (h *harvesterConfigURL) needsSecondBoot() bool { return true }
func (h *harvesterConfigURL) interactive() bool     { return false }

// install.poweroff in the rendered config makes the guest power off
// when done — deterministic completion, no serial scraping needed.
func (h *harvesterConfigURL) completion() completion {
	return completion{kind: completePoweroff}
}
func (h *harvesterConfigURL) postInstallFiles() []string { return nil }
func (h *harvesterConfigURL) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (h *harvesterConfigURL) sshUser(p *Profile) string { return "root" }

func (h *harvesterConfigURL) prepare(r *runCtx) error {
	return prepareSeedBoot(r, seedBootSpec{
		noISO:   "is this a harvester ISO VM?",
		isoDir:  "boot/x86_64/loader",
		kernel:  "linux",
		initrd:  "initrd",
		bootErr: "harvester boot files",
		answer:  "config.yaml",
		label:   "harvester config",
		render:  renderHarvesterConfig,
		bootArgs: func(url string) string {
			// ip=dhcp works on >=v1.3 initramfs (dracut network module);
			// v1.2.x boots a wicked-managed live env that ignores it —
			// there the NIC comes from harvester.install.management_*
			// kernel params instead. Passing both covers every release.
			return "ip=dhcp rd.neednet=1 cdroot root=live:CDLABEL=COS_LIVE rd.live.dir=/ " +
				"rd.live.squashimg=rootfs.squashfs console=ttyS0 " +
				"rd.cos.disable net.ifnames=1 " +
				"harvester.install.automatic=true " +
				"harvester.install.skipchecks=true " +
				`harvester.install.management_interface.interfaces="name:enp0s9" ` +
				"harvester.install.management_interface.method=dhcp " +
				"harvester.install.config_url=" + url
		},
	})
}

// --- Ubiquity preseed (linuxmint, zorin, xubuntu, ubuntu-mate) -------
//
// ubiquityPreseed rides ubiquity's own unattended mode: casper boots
// the live session with `automatic-ubiquity`, which runs the installer
// with the answers of a d-i-style preseed fetched over slirp.
// `ubiquity/poweroff boolean true` makes it end in a shutdown — the
// same completion contract as the answer-file providers.
type ubiquityPreseed struct{}

func (u *ubiquityPreseed) id() string                 { return "ubiquity-preseed" }
func (u *ubiquityPreseed) needsSecondBoot() bool      { return true }
func (u *ubiquityPreseed) interactive() bool          { return false }
func (u *ubiquityPreseed) completion() completion     { return completion{kind: completePoweroff} }
func (u *ubiquityPreseed) postInstallFiles() []string { return nil }
func (u *ubiquityPreseed) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (u *ubiquityPreseed) sshUser(p *Profile) string { return p.Identity.Username }

func (u *ubiquityPreseed) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a ubiquity ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractCandidates(iso, r.vmDir, [][]string{
		{"casper", "vmlinuz", "initrd"},
		{"casper", "vmlinuz", "initrd.gz"},
		{"casper", "vmlinuz", "initrd.lz"},
	})
	if err != nil {
		// Respins rename the pair (Zorin 17 ships neither initrd*
		// spelling above) — take whatever vmlinuz*/initrd* the
		// casper dir actually carries.
		names, lerr := listISODir(iso, "casper")
		if lerr != nil {
			return fmt.Errorf("casper boot files: %w", err)
		}
		var kern, init string
		for _, n := range names {
			if kern == "" && strings.HasPrefix(n, "vmlinuz") {
				kern = n
			}
			if init == "" && strings.HasPrefix(n, "initrd") {
				init = n
			}
		}
		if kern == "" || init == "" {
			return fmt.Errorf("casper boot files: %w", err)
		}
		if got, err = extractBootfiles(iso, "casper", r.vmDir,
			[]string{kern, init}); err != nil {
			return fmt.Errorf("casper boot files: %w", err)
		}
		got = map[string]string{"vmlinuz": got[kern], "initrd": got[init]}
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "preseed.cfg"),
		[]byte(renderUbiquityPreseed(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	r.e.progress("prepare",
		fmt.Sprintf("preseed at http://10.0.2.2:%d/preseed.cfg", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = firstOf(got, "vmlinuz")
	edits["initrd"] = firstOf(got, "initrd", "initrd.gz", "initrd.lz")
	edits["boot_args"] = fmt.Sprintf(
		"boot=casper automatic-ubiquity only-ubiquity noprompt console=ttyS0 "+
			"hostname=%s url=http://10.0.2.2:%d/preseed.cfg",
		r.p.Identity.Hostname, port)
	return confSet(r.confPath, edits)
}
