package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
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
	// fixed_iso=virtio-win.iso stays attached — quickget's normal
	// Windows confs keep the driver CD mounted permanently, and the
	// second boot's FirstLogonCommands need it to find the QEMU guest
	// agent MSI (dropping it left qemu-ga uninstallable → dead
	// virtio-serial channel, verified on the Server 2019 e2e).
	return []string{"iso", "unattended_iso"}
}
func (w *windowsAutounattend) sshUser(p *Profile) string { return p.Identity.Username }

// windowsEvalISO reports whether the ISO basename belongs to
// evaluation media — pre-licensed images whose unattend must drop
// every product key or setup aborts on the channel/edition mismatch.
// Matched against the separator-stripped uppercase basename: client
// eval ISOs spell CLIENTENTERPRISEEVAL, server eval ISOs spell
// SERVER_EVAL (rs5_release_svc_refresh_SERVER_EVAL_x64FRE,
// ge_release_svc_refresh_SERVER_EVAL_x64FRE). The naive
// ENTERPRISEEVAL-only probe silently missed every server eval image,
// re-arming the GVLK the omission exists to drop.
func windowsEvalISO(base string) bool {
	up := strings.ToUpper(base)
	compact := make([]rune, 0, len(up))
	for _, ch := range up {
		if ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' {
			compact = append(compact, ch)
		}
	}
	// Any EVAL marker in the normalized name is evaluation media —
	// client spellings (CLIENTENTERPRISEEVAL), server spellings
	// (SERVER_EVAL) and eval-center suffixes (…_x64_dvd_eval) alike.
	// No retail or volume ISO family carries the substring.
	return strings.Contains(string(compact), "EVAL")
}

func (w *windowsAutounattend) prepare(r *runCtx) error {
	if confGet(r.confPath, "iso") == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Windows ISO VM?", r.confPath)
	}
	r.p.System.WindowsEval = windowsEvalISO(filepath.Base(confGet(r.confPath, "iso")))
	virtio := filepath.Join(r.vmDir, "virtio-win.iso")
	if _, err := os.Stat(virtio); err != nil {
		r.e.progress("prepare", "downloading virtio-win.iso")
		if err := fetchFile(
			"https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso",
			virtio); err != nil {
			return fmt.Errorf("virtio-win.iso: %w", err)
		}
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	pub := strings.Join(keys, "\n")
	bios := w.needsBIOSFirmware(r)
	xml := renderAutounattend(r.p, pub)
	if bios {
		xml = renderAutounattendBIOS(r.p, pub)
	}
	ans := filepath.Join(r.artDir, "autounattend.xml")
	if err := os.WriteFile(ans, []byte(xml), 0o644); err != nil {
		return err
	}
	// The launcher auto-attaches any unattended.iso in the VM dir as
	// cdrom index=2 — no conf key needed, and postInstallFiles drops
	// it after install.
	chain := filepath.Join(r.artDir, "provision-chain.ps1")
	// Windows PowerShell 5.1 reads BOM-less .ps1 files as ANSI, not
	// UTF-8 — any non-ASCII byte then mangles into smart-quote
	// characters the lexer accepts as string delimiters, corrupting
	// the parse into valid-but-different code that runs silently
	// wrong (the server-2019 e2e failure: the loop iterated 15min
	// doing nothing). The BOM forces the correct UTF-8 read; the
	// template itself stays pure ASCII as a second line of defense.
	chainContent := append([]byte("\xef\xbb\xbf"), winProvisionChainScript(r.p, pub)...)
	if err := os.WriteFile(chain, chainContent, 0o644); err != nil {
		return err
	}
	iso := filepath.Join(r.vmDir, "unattended.iso")
	if err := writeFilesISO(iso, "unattended",
		map[string]string{
			"/autounattend.xml":    ans,
			"/provision-chain.ps1": chain,
		}); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	edits["fixed_iso"] = virtio
	// unattended_iso= names the answer media explicitly — the launcher
	// attaches it by conf key instead of stat-probing _vmdir/conf-dir,
	// which missed whenever the conf's disk dir didn't match the run's
	// vmDir and left Setup interactive for the whole install timeout.
	edits["unattended_iso"] = iso
	if bios {
		// SeaBIOS for the install boot — OVMF's optical boot times
		// out under TCG (documented QEMU+OVMF bug), and the MBR
		// answer file matches the firmware the guest will boot.
		edits["boot"] = "bios"
		r.e.progress("prepare",
			"emulated guest — SeaBIOS + MBR answer file (OVMF optical timeout under TCG)")
	}
	return confSet(r.confPath, edits)
}

// needsBIOSFirmware reports whether this run must boot SeaBIOS and
// carry the MBR answer file. An explicit boot= conf value always
// wins — the auto path only fires for windows-server under
// emulation: Windows Server installs on BIOS officially, while
// Windows 11 requires UEFI and stays on the OVMF path.
func (w *windowsAutounattend) needsBIOSFirmware(r *runCtx) bool {
	if b := strings.ToLower(confGet(r.confPath, "boot")); b != "" {
		return b == "bios"
	}
	if !strings.EqualFold(r.p.System.OS, "windows-server") {
		return false
	}
	// Server 2016 media (build 14393) ships a malformed El Torito UEFI
	// boot image — the documented era defect: OVMF finds nothing
	// bootable and drops the VM into the UEFI interactive shell, where
	// the install watchdog burns its whole budget on a black screen.
	// Probe-verified on the sweep run: screendump shows the shell
	// mapping table with the install ISO attached and never mounted.
	// The BIOS boot path on the same media is well-formed, so 2016
	// installs take the MBR autounattend even under KVM.
	if r.p.System.Release == "2016" {
		return true
	}
	return guestEmulates(r.confPath)
}

// guestEmulates mirrors quickemu-launch's accel resolution closely
// enough for firmware selection: an explicit qemu_accel conf key or
// QEMU_ACCEL env wins; otherwise the guest emulates whenever KVM
// can't be opened (Linux) — macOS always has HVF.
func guestEmulates(confPath string) bool {
	for _, v := range []string{
		confGet(confPath, "qemu_accel"), os.Getenv("QEMU_ACCEL")} {
		if v != "" {
			return strings.EqualFold(v, "tcg")
		}
	}
	if runtime.GOOS == "darwin" {
		return false
	}
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return true
	}
	_ = f.Close()
	return false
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
	// Respins rebase d-i onto a newer Debian without a version bump
	// (OMV 8.3.1's ISO is trixie; earlier 8.x were bookworm) — the
	// catalog release can't express that, but the ISO's own /dists/
	// tree can. The detected suite wins over renderPreseed's static
	// pins; "" leaves them untouched.
	if s := isoDebianSuite(iso); s != "" {
		r.p.System.DebianSuite = s
	}
	// The system disk's guest device name follows the conf's
	// storage= key (quickemu-launch storage.go): default virtio-blk
	// enumerates as /dev/vdX, ide/sata/scsi as /dev/sdX, nvme as
	// /dev/nvme0n1. d-i needs the concrete node for partman-auto/disk
	// and grub-installer/bootdev or it stops on interactive prompts.
	switch confGet(r.confPath, "storage") {
	case "ide", "sata", "scsi":
		r.p.System.DebianDiskDev = "/dev/sda"
	case "nvme":
		r.p.System.DebianDiskDev = "/dev/nvme0n1"
	default:
		r.p.System.DebianDiskDev = "/dev/vda"
	}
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
		// kernel "linux", not "vmlinuz", under boot/isolinux/;
		// trisquel 12 flattens the pair to ISO root. "" is the
		// whole-disc fallback — tried last so a stray same-named
		// file deeper in a standard layout never shadows it.
		names = []string{"linux", "initrd.gz"}
		dirs = append(append([]string{"boot/isolinux", "isolinux"}, dirs...), "")
		for _, dir := range dirs {
			got, err = extractBootfiles(iso, dir, r.vmDir, names)
			if err == nil {
				break
			}
		}
	}
	if err != nil {
		// Respins rename or nest the pair (SNGDEB/FAI media ships
		// neither spelling above) — scan each candidate dir for
		// kernel/initrd-looking basenames and retry with those.
		for _, dir := range dirs {
			listing, lerr := listISODir(iso, dir)
			if lerr != nil {
				continue
			}
			kern, init := pickDIBootnames(listing)
			if kern == "" || init == "" {
				continue
			}
			if got, err = extractBootfiles(iso, dir, r.vmDir,
				[]string{kern, init}); err == nil {
				names = []string{kern, init}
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
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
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

// anaconda-esp.img is installer media, not guest state — reconfigure
// removes it alongside the conf key so a re-provision rebuilds fresh.
func (a *anacondaKickstart) postInstallFiles() []string {
	return []string{"anaconda-esp.img"}
}
func (a *anacondaKickstart) dropConfKeys() []string {
	// boot_esp: the generated mini-ESP boots the INSTALLER only — the
	// installed disk carries its own real ESP, so post-install the
	// firmware must not see the stale bootindex=0 media again.
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso", "boot_esp"}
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
		// boot/ with an initramfs.img name instead of images/pxeboot;
		// ROSA 13 flattens the pair to ISO root with a 0 suffix.
		alts: []seedBootLayout{
			{isoDir: "boot", kernel: "vmlinuz", initrd: "initramfs.img"},
			{isoDir: "", kernel: "vmlinuz0", initrd: "initrd0.img"},
		},
		bootErr: "anaconda boot files",
		answer:  "ks.cfg",
		label:   "kickstart",
		// TCG anaconda dies on the private bus's 10min
		// service_start_timeout — arm64 cases hit it on every run;
		// updates.img carries the drop-in raising it.
		tcgUpdates: true,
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
			ours := "ip=dhcp inst.ks=" + url +
				" inst.cmdline inst.stage2=cdrom console=ttyS0"
			// Live-anaconda media (nobara, risios) boot the pxeboot
			// pair as a dracut live image — with no root= it dies in
			// dracut-emergency before anaconda ever starts (real KVM:
			// "Can't mount root filesystem"). Inherit the ISO's own
			// bootloader args, keeping only the dracut root/live
			// tokens — inst.*/quiet/splash from the stock line would
			// collide with ours.
			isoPath := resolveConfPath(r.confPath, confGet(r.confPath, "iso"))
			if args, ok := isoAppendArgs(isoPath); ok {
				var keep []string
				for _, tok := range strings.Fields(args) {
					if strings.HasPrefix(tok, "root=") ||
						strings.HasPrefix(tok, "rd.live") ||
						strings.HasPrefix(tok, "rd.neednet") {
						keep = append(keep, tok)
					}
				}
				if len(keep) > 0 {
					return strings.Join(keep, " ") + " " + ours
				}
			}
			return ours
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
		noISO:  "is this the mageia DVD VM?",
		isoDir: "isolinux/x86_64",
		kernel: "vmlinuz",
		initrd: "all.rdz",
		// Mageia 10 dropped isolinux entirely — grub2-only media
		// keeps the same drakx loader pair under /boot/ (verified on
		// the 10.0 DVD: /boot/vmlinuz + /boot/all.rdz, grub entry
		// boots them with the same automatic=method:cdrom args).
		alts: []seedBootLayout{
			{isoDir: "boot", kernel: "vmlinuz", initrd: "all.rdz"},
		},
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
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso", "extra_args"}
}
func (o *opensuseAutoyast) sshUser(p *Profile) string { return p.Identity.Username }

func (o *opensuseAutoyast) prepare(r *runCtx) error {
	err := prepareSeedBoot(r, seedBootSpec{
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
	if err != nil {
		return err
	}
	// Leap ignores <final_halt> (verified: stage-1 ends in a reboot and
	// a -kernel-booted VM re-enters the installer, looping the whole
	// profile). QEMU's -no-reboot turns that handoff reboot into a
	// process exit — indistinguishable from a poweroff for
	// wait-poweroff — and dropConfKeys removes it so the installed
	// system may reboot normally.
	return confSet(r.confPath, map[string]string{"extra_args": "-no-reboot"})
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

func (k *kairosConfigURL) id() string            { return "kairos-configurl" }
func (k *kairosConfigURL) needsSecondBoot() bool { return true }
func (k *kairosConfigURL) interactive() bool     { return false }
func (k *kairosConfigURL) completion() completion {
	// Same fast-install shape as k3os-configurl: squashfs copy +
	// power_off can land under the global 30s dwell floor.
	return completion{kind: completePoweroff, minDwell: 15 * time.Second}
}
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
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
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
	got, err := extractCasperBootfiles(iso, r.vmDir)
	if err != nil {
		return fmt.Errorf("casper boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	if err := os.WriteFile(filepath.Join(r.artDir, "preseed.cfg"),
		[]byte(renderUbiquityPreseed(r.p, hash, keys, port)), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(r.artDir, "qp-plant.sh"),
		[]byte(renderUbiquityPlant(r.p, keys)), 0o755); err != nil {
		return err
	}
	r.e.progress("prepare",
		fmt.Sprintf("preseed at http://10.0.2.2:%d/preseed.cfg", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = firstOf(got, "vmlinuz")
	edits["initrd"] = firstOf(got, "initrd", "initrd.gz", "initrd.lz")
	// automatic-ubiquity only launches ubiquity — without debconf's
	// auto=true + priority=critical it still prompts for every
	// unanswered question and hangs forever on a serial-only guest
	// (the "Ubuntu live CD installer" start job that never ends).
	// noshell keeps casper from dropping to a busybox prompt instead
	// of running the installer. preseed/url= is the d-i spelling the
	// installer debconf actually fetches; url= alone only feeds
	// casper's live-session preseed, not the installer's. url= goes
	// FIRST: zorin's casper picks the first *url=* cmdline match and
	// preseed/url= sat earlier — it then fetched the literal token
	// ("wget: not an http or ftp url: preseed/url=http://…") and the
	// preseed never loaded, leaving the install stock (no sshd).
	// ip=dhcp is load-bearing for zorin-family media: their casper
	// start_network chroots into the live rootfs and runs dhclient,
	// which zorin 18 dropped in favour of dhcpcd — so the interface
	// never comes up and the preseed fetch fails even with the url
	// spelled right. Kernel-level ip=dhcp makes the initramfs klibc
	// ipconfig lease the address before casper-bottom runs; the
	// interface state survives pivot_root, so wget in the chroot
	// reaches 10.0.2.2 despite the missing dhclient (probe-verified:
	// without it wget never even attempts the connection; with it
	// the fetch reaches the host). Harmless where dhclient exists —
	// the lease is simply already in place.
	edits["boot_args"] = fmt.Sprintf(
		"boot=casper automatic-ubiquity only-ubiquity noprompt noshell "+
			"auto=true priority=critical ip=dhcp "+
			"console=ttyS0 hostname=%s "+
			"url=http://10.0.2.2:%d/preseed.cfg "+
			"preseed/url=http://10.0.2.2:%d/preseed.cfg",
		r.p.Identity.Hostname, port, port)
	return confSet(r.confPath, edits)
}

// pickDIBootnames chooses the kernel and initrd basenames from a
// directory listing for d-i media whose pair doesn't use the stock
// vmlinuz/initrd.gz spellings (SNGDEB/FAI respins). Exact stock names
// win; versioned/suffixed variants rank below them; unrelated files
// (firmware blobs, docs) never match the patterns.
func pickDIBootnames(names []string) (kern, init string) {
	// Scores rank exact (0..3) above prefixed (4+) — the sentinel
	// must exceed the WORST rank, not len(names): a 4-entry boot dir
	// listing "vmlinuz-6.1" scored 4 and lost to a sentinel of 5
	// only by accident; with ≤4 names it lost outright and the
	// provider shipped an ISO with no kernel picked.
	kernScore, initScore := 1<<30, 1<<30
	score := func(n string, exact, prefs []string) int {
		for i, p := range exact {
			if n == p {
				return i
			}
		}
		for i, p := range prefs {
			if strings.HasPrefix(n, p) {
				return len(exact) + i
			}
		}
		return -1
	}
	for _, n := range names {
		if s := score(n,
			[]string{"vmlinuz", "linux", "kernel", "bzimage"},
			[]string{"vmlinuz-", "vmlinuz.", "linux-", "linux.",
				"kernel-", "kernel.", "bzimage-"}); s >= 0 && s < kernScore {
			kernScore, kern = s, n
		}
		if s := score(n,
			[]string{"initrd.gz", "initrd", "initramfs.img",
				"initramfs", "initrd.img"},
			[]string{"initrd-", "initrd.", "initramfs-",
				"initramfs."}); s >= 0 && s < initScore {
			initScore, init = s, n
		}
	}
	return kern, init
}
