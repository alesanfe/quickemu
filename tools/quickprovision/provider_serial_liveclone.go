package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// provider_serial_liveclone.go — generic live-ISO -> installed system
// clone, driven entirely over the serial console.
//
// Most desktop Linux media (calamares/mkarchiso/kiwi/custom installers)
// have no unattended mode, but the live rootfs IS the installed system.
// The provider generalises the casper/solus/turnkey/parrot clone lanes:
// extract kernel+initrd, boot a serial root shell, clone the merged
// live filesystem (or the squashfs when the boot left an initramfs
// shell) onto a fresh MBR/ext4 disk, de-live it, and install
// i386-pc grub — legacy boot everywhere so no EFI-module payload is
// needed inside the image.
//
// Boot-entry modes:
//   - debian-live / dracut dmsquash: init=/bin/sh hands a PID1 shell
//     inside the live rootfs after live-boot/dracut mounted it — the
//     clone source is "/" itself or the squashfs under the live mounts.
//   - archiso-family (manjaro/garuda/cachyos/…): init=/bin/sh would
//     skip the airootfs overlay setup entirely, so the provider boots
//     the medium normally — archiso auto-logins root on every
//     console= device, serial included. The merged root at "/" is
//     cloned directly, which also sidesteps manjaro's multi-layer
//     .sfs layout (rootfs.sfs + desktopfs.sfs + driverfs).
type liveClone struct{}

func (p *liveClone) id() string                 { return "live-clone" }
func (p *liveClone) needsSecondBoot() bool      { return true }
func (p *liveClone) interactive() bool          { return false }
func (p *liveClone) completion() completion     { return completion{kind: completePoweroff} }
func (p *liveClone) postInstallFiles() []string { return nil }
func (p *liveClone) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (p *liveClone) sshUser(pf *Profile) string { return pf.Identity.Username }

// liveBoot describes how one family's media reaches a usable root
// shell: the kernel-args for the install boot plus the serial prompt
// regex of the ready shell. mergedAtRoot marks boots whose live root
// is the merged running system (normal archiso boot) — the install
// script then clones "/" directly instead of hunting the squashfs.
type liveBoot struct {
	args   string
	merged bool
}

// liveBootCands orders the boot-file layouts by how distinctive they
// are: the archiso/miso dir names are unambiguous, live/casper say
// debian-family, everything else gets the dracut-style PID1 default
// (root=live:CDLABEL when the volume label is readable).
var liveBootCands = []struct {
	fam  string
	sets [][]string
}{
	{"archiso", [][]string{
		{"arch/boot/x86_64", "vmlinuz-linux", "initramfs-linux.img"},
		{"arch/boot/x86_64", "vmlinuz", "initramfs.img"},
		{"miso/boot/x86_64", "vmlinuz-linux", "initramfs-linux.img"},
		{"manjaro/boot/x86_64", "vmlinuz-linux", "initramfs-linux.img"},
		// sysresccd names its initrd after the basedir, not
		// initramfs-*; the ucode images are optional early cpios.
		{"sysresccd/boot/x86_64", "vmlinuz", "sysresccd.img"},
		{"boot", "vmlinuz-linux", "initramfs-linux.img"},
		// Garuda's miso fork names the pair after the arch:
		// /boot/vmlinuz-x86_64 + initramfs-x86_64.img (ISO9660
		// mangles the hyphens to underscores — both spellings).
		{"boot", "vmlinuz-x86_64", "initramfs-x86_64.img"},
		{"boot", "vmlinuz_x86_64", "initramfs_x86_64.img"},
	}},
	{"debianlive", [][]string{
		{"live", "vmlinuz", "initrd.img"},
		{"live", "vmlinuz0", "initrd0.img"},
		{"live", "vmlinuz", "initrd"},
		{"live", "vmlinuz", "initrd.gz"},
		// LMDE 4-7 (Debian live-build) ships /live/vmlinuz +
		// /live/initrd.lz — lz4-compressed, no .img/.gz spelling.
		{"live", "vmlinuz", "initrd.lz"},
		{"d-live", "vmlinuz", "initrd.img"},
		// Redo Rescue keeps the pair at ISO root (vmlinuz.+initrd.)
		// with only the squashfs under /live — verified ISO9660 probe.
		{"", "vmlinuz", "initrd"},
		// Rescatux (antiX respin on live-build): amd64 pair is
		// /live/vmlinuz1+initrd1.img — vmlinuz2/initrd2 are the
		// i386 siblings, so the numbered names stay unambiguous.
		{"live", "vmlinuz1", "initrd1.img"},
	}},
	{"casper", [][]string{
		{"casper", "vmlinuz", "initrd"},
		{"casper", "vmlinuz", "initrd.img"},
		{"casper", "vmlinuz", "initrd.lz"},
		// MoLinux/Zoraida ships casper/vmlinuz + casper/initrd.gz —
		// gzip-compressed initramfs, RR-verified names (probe 2026-12).
		{"casper", "vmlinuz", "initrd.gz"},
		// Netrunner/Nitrux ship kernel+initramfs under /boot named
		// kernel./initramfs. — the casper squashfs still lives in
		// /casper, so boot=casper finds it (probe-verified).
		{"boot", "kernel", "initramfs"},
	}},
	{"modular", [][]string{
		// slax/porteus/minios stack .sb/.xzm modules; antiX keeps a
		// single linuxfs squashfs — all keep kernel+initrd beside it
		// on the ISO, outside the merged rootfs.
		{"slax/boot", "vmlinuz", "initrfs.img"},
		{"boot/syslinux", "vmlinuz", "initrd.xz"},
		{"boot", "vmlinuz", "initrd.xz"},
		{"antiX", "vmlinuz", "initrd.gz"},
		{"linux/boot", "vmlinuz", "initrfs.img"}, // amogos (antiX respin)
		{"minios/boot", "vmlinuz", "initrfs.img"},
		{"minios/boot", "vmlinuz", "initrd.img"},
	}},
	// MyLiveCD media (PCLinuxOS): old-style ext2 initrd with
	// /linuxrc + isolinux/vmlinuz+initrd.gz; the payload is a
	// root-level livecd.sqfs assembled by the initrd scripts.
	{"mylivecd", [][]string{
		{"isolinux", "vmlinuz", "initrd.gz"},
	}},
	// Pisi Linux live media: RR names kernel+initrd under /pisi/boot
	// beside pisi.sqfs; the custom initramfs honors init= and
	// switch_roots into the squashfs root (probe-verified).
	{"pisilive", [][]string{
		{"pisi/boot", "kernel", "initrd"},
	}},
	// Gentoo livegui/minimal media: classic initrd scheme — the kernel
	// is /boot/gentoo and the initramfs /boot/gentoo.igz beside the
	// root-level image.squashfs (probe-verified RR names).
	{"gentoo", [][]string{
		{"boot", "gentoo", "gentoo.igz"},
	}},
	{"generic", [][]string{
		{"boot", "vmlinuz", "initrd.img"},
		{"boot", "vmlinuz", "initrd.gz"},
		{"boot", "vmlinuz", "initrd"},
		{"boot", "kernel", "initrd.img"},
		{"boot", "vmlinuz64", "initrd64"},
		{"boot", "vmlinuz-lts", "initramfs-lts"},
		{"isolinux", "vmlinuz", "initrd.img"},
		{"boot/isolinux", "vmlinuz", "initrd.img"},
		{"boot", "bzimage", "initrd"},
		{"isolinux", "kernel", "initrd.img"},
		{"kernels", "vmlinuz", "initrd.img"},
		{"", "vmlinuz", "initrd.img"},
		// ROSA.FRESH server media keeps the dracut pair at ISO root
		// named vmlinuz0/initrd0.img (ISO9660 VMLINUZ0./INITRD0.IMG).
		{"", "vmlinuz0", "initrd0.img"},
		// OpenMandriva Lx (Fedora-style live layout): dracut pair
		// under /boot as vmlinuz0+liveinitrd.img with the payload at
		// /LiveOS/squashfs.img — probe-verified RR names.
		{"boot", "vmlinuz0", "liveinitrd.img"},
		// Adelie inst ISO: RR names kernel-x86_64/initrd-x86_64 at
		// root beside X86_64.SQU — dracut live args per its GRUB.CFG.
		{"", "kernel-x86_64", "initrd-x86_64"},
		// openSUSE-kiwi live media (regataos, geckolinux, kamarada,
		// vicibox): dracut pair at /boot/x86_64/loader/linux+initrd
		// beside /LiveOS/squashfs.img — Joliet preserves the case,
		// ISO9660 wants are matched case-insensitively anyway.
		{"boot/x86_64/loader", "linux", "initrd"},
	}},
}

// liveBootSpec picks the kernel args + clone mode for the family the
// ISO matched. archiso needs its own device hint or the initramfs
// drops to an emergency shell before airootfs mounts; manjaro's miso
// fork reads its own miso_* params, so both are passed — each
// initramfs ignores the other's.
func liveBootSpec(fam string, miso bool, label, host, basedir string) liveBoot {
	switch {
	case fam == "archiso" || fam == "modular":
		// Normal boot into the merged live root — archiso autologins
		// root on console=; the modular stack (slax/porteus/minios)
		// and antiX land on a getty the login table answers. Their
		// own initramfs must run to assemble the rootfs — init=/bin/sh
		// would strand us in a tool-less shell.
		args := "console=ttyS0"
		if fam == "archiso" {
			args += " archisodevice=/dev/sr0"
			if basedir != "" && basedir != "arch" {
				// Respin basedirs (blackarch, instos, sysresccd)
				// must be named or the initramfs looks for /arch/.
				args += " archisobasedir=" + basedir
			}
			if miso {
				bd := basedir
				if bd == "" || bd == "arch" {
					// Stock /arch/ layout is archiso — miso media
					// always carry their own basedir; manjaro is
					// the historical default when detection failed.
					bd = "manjaro"
				}
				if bd == "garuda" && label != "" {
					// The vendor grub line uses root=miso:LABEL=
					// (garuda KERNELS.CFG), not misodevice=.
					args += " misobasedir=" + bd +
						" root=miso:LABEL=" + label
				} else {
					args += " misobasedir=" + bd + " misodevice=/dev/sr0"
					if label != "" {
						// Vendor miso cfg names the volume by label —
						// passing both keeps the search hooked if the
						// hook prefers one over the other.
						args += " misolabel=" + label
					}
				}
			}
		}
		return liveBoot{args: args, merged: true}
	case fam == "debianlive":
		return liveBoot{args: "boot=live components hostname=" + host +
			" console=ttyS0 net.ifnames=0 init=/bin/sh"}
	case fam == "casper":
		return liveBoot{args: "boot=casper hostname=" + host +
			" console=ttyS0 net.ifnames=0 init=/bin/sh"}
	case fam == "mylivecd":
		// MyLiveCD boots merged: /linuxrc assembles livecd.sqfs
		// into the ramfs root and the kernel fallback runs the
		// live /sbin/init — init=/bin/sh would die in the
		// tool-less initrd. The media ship no serial getty
		// (inittab covers tty1-6 only), so boot=livecd=initrd
		// trips rc.sysinit's testing execshell — the token
		// contains "livecd=initrd" for the grep yet misses the
		// livecd=* parser, keeping BASEIMG=livecd.
		return liveBoot{args: "livecd=livecd console=ttyS0 " +
			"boot=livecd=initrd", merged: true}
	case fam == "gentoo":
		// Gentoo livecd initramfs: /linuxrc inside gentoo.igz finds
		// the media by cdroot and loops the root-level squashfs —
		// init=/bin/sh would strand in a tool-less ramfs, so the
		// merged path runs the real init like mylivecd/modular.
		return liveBoot{args: "root=/dev/ram0 init=/linuxrc " +
			"loop=/image.squashfs looptype=squashfs cdroot " +
			"console=ttyS0", merged: true}
	case fam == "pisilive":
		// Pisi's initramfs parses mudur=livecd (find the sqfs on the
		// CD) and init= (switch_root target) — init=/bin/sh lands a
		// root shell inside the squashfs root where /etc/os-release
		// already exists, so the clone reads SRC=/ directly.
		return liveBoot{args: "mudur=livecd hostname=" + host +
			" console=ttyS0 net.ifnames=0 init=/bin/sh"}
	default:
		args := "console=ttyS0 init=/bin/sh"
		if label != "" {
			// dracut/kiwi dmsquash: rd.retry keeps the medium poll
			// alive through slow cdrom enumeration.
			args = "root=live:CDLABEL=" + label +
				" ro rd.luks=0 rd.md=0 rd.live.overlay.overlayfs=1 rd.retry=90 " +
				args + " --"
		}
		return liveBoot{args: args}
	}
}

func (p *liveClone) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	reattachISO := ""
	if iso == "" {
		if ents, e := os.ReadDir(r.vmDir); e == nil {
			for _, en := range ents {
				if strings.HasSuffix(strings.ToLower(en.Name()), ".iso") {
					reattachISO = filepath.Join(r.vmDir, en.Name())
					break
				}
			}
		}
		if reattachISO == "" {
			return fmt.Errorf("conf %s has no iso= — is this a live ISO VM?", r.confPath)
		}
		iso = reattachISO
	} else {
		iso = resolveConfPath(r.confPath, iso)
	}
	var got map[string]string
	fam := ""
	var ferr error
	for _, t := range liveBootCands {
		got, ferr = extractCandidates(iso, r.vmDir, t.sets)
		if ferr == nil {
			fam = t.fam
			break
		}
		if t.fam == "archiso" {
			// Flavoured archiso kernels (vmlinuz-linux-zen,
			// initramfs-linux-t2.img — omarchy, ultimate edition,
			// athenaos) can't be named by exact wants; a dir with
			// exactly one linux-named kernel+initrd pair is
			// unambiguous, anything else stays honest.
			if got, ferr = extractLivePair(iso, r.vmDir); ferr == nil {
				fam = "archiso"
				break
			}
		}
		if t.fam == "debianlive" {
			// Versioned pairs the exact wants can't spell —
			// predator-os ships live/vmlinuz-6.6.15-amd64 +
			// initrd.img-6.6.15-amd64 beside filesystem.squashfs.
			// extractDirPair demands exactly 1+1 real files, so
			// wrong dirs fail honestly.
			if got, ferr = extractDirPair(iso, "live", r.vmDir); ferr == nil {
				fam = "debianlive"
				break
			}
		}
		if t.fam == "modular" {
			// Versioned pairs the exact sets can't spell — minios
			// ships /minios/boot/vmlinuz-<kver> + initrfs-<kver>.img
			// while the bare names are Rock Ridge symlinks the
			// walker skips. extractDirPair demands exactly 1+1 real
			// files, so wrong dirs fail honestly.
			for _, d := range []string{
				"minios/boot", "slax/boot", "porteus/boot", "boot",
			} {
				if got, ferr = extractDirPair(iso, d, r.vmDir); ferr == nil {
					fam = "modular"
					break
				}
			}
			if fam == "modular" {
				break
			}
		}
	}
	if ferr != nil {
		return fmt.Errorf("live boot files: %w", ferr)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	seedURL := fmt.Sprintf("http://10.0.2.2:%d/install.sh", port)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderLiveCloneInstall(r.p, hash, keys, fam, seedURL)), 0o644); err != nil {
		return err
	}
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	label, _ := isoLabel(iso)
	miso, _ := isoHasTopDir(iso, "miso", "manjaro", "garuda")
	basedir, _ := isoLiveBasedir(iso)
	spec := liveBootSpec(fam, miso, label, r.p.Identity.Hostname, basedir)
	if liveCloneInitSh[r.p.System.OS] {
		// Slackware-live initrd (slackel/slax/wifislax/porteus):
		// sysvinit inittab covers tty1-3 only and securetty lacks
		// ttyS0 — no serial getty is possible. rdinit=/bin/sh
		// replaces the initramfs /init (init= would only apply
		// after switch_root, too late) and drops into a busybox
		// shell where install.sh assembles the module union and
		// re-enters the real userland via chroot.
		spec.args = "console=ttyS0 rdinit=/bin/sh"
	}
	if liveCloneDebugShell[r.p.System.OS] {
		// debug_shell drops a passwordless root shell on ttyS0
		// during early boot — for lives whose only console is a
		// graphical target (no serial getty) this is the only
		// way driveSerialScript reaches a prompt. Both spellings
		// cover pre/post-v230 systemd; non-systemd inits ignore
		// the tokens.
		spec.args += " systemd.debug_shell=ttyS0 systemd.debug-shell=ttyS0"
	}
	if r.p.System.OS == "mxlinux" {
		// sysvinit is MX live's default init and ignores the
		// systemd.* tokens outright — the vendor grub ships a
		// systemd entry (probe-verified in 25.4's grub.cfg), so
		// ride it: with systemd as PID1 the debug shell above
		// actually spawns. But systemd ALSO instantiates
		// serial-getty@ttyS0 for the console= device — the getty
		// and the debug shell then split typed input between
		// them (tty echo stays coherent either way, so a clean
		// echo proves nothing): one run fetched+partitioned fine,
		// the next ate the whole fetch line with zero output.
		// Masking the getty gives the debug shell exclusive
		// ownership of ttyS0.
		spec.args += " init=/lib/systemd/systemd systemd.mask=serial-getty@ttyS0.service"
	}
	if r.p.System.OS == "adelie" && label != "" {
		// Vendor GRUB.CFG names the payload explicitly — dracut's
		// default *.squashfs scan can't see X86_64.SQU otherwise.
		spec.args = strings.Replace(spec.args,
			"rd.retry=90",
			"rd.retry=90 rd.live.dir=/ rd.live.squashimg=x86_64.squashfs",
			1)
	}
	r.e.progress("prepare", fmt.Sprintf("live family %s (merged=%v)", fam, spec.merged))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = firstOf(got, "vmlinuz-linux", "vmlinuz", "vmlinuz0", "vmlinuz64", "vmlinuz-lts", "kernel", "bzimage", "linux")
	edits["initrd"] = firstOf(got, "initramfs-linux.img", "initramfs.img", "initramfs-lts", "initrd.img", "initrd0.img", "liveinitrd.img", "initrfs.img", "initrd", "initrd.gz", "initrd.lz", "initrd.xz", "initrd64", "sysresccd.img")
	// Flavoured want-strings (garuda's vmlinuz_x86_64, manjaro's
	// vmlinuz-<kver>) aren't in the fixed list — fall back to any
	// extracted key carrying the right prefix rather than wiring
	// empty conf values that boot the ISO blind.
	pickPrefixed := func(prefixes ...string) string {
		keys := slices.Sorted(maps.Keys(got))
		for _, k := range keys {
			for _, p := range prefixes {
				if strings.HasPrefix(k, p) {
					return got[k]
				}
			}
		}
		return ""
	}
	if edits["kernel"] == "" {
		edits["kernel"] = pickPrefixed("vmlinuz", "kernel", "bzimage", "linux")
	}
	if edits["initrd"] == "" {
		edits["initrd"] = pickPrefixed("initramfs", "initrd", "initrfs")
	}
	edits["boot_args"] = spec.args
	// keep_media: retried installs over a half-written disk still need
	// the live medium attached — same failure class as solus-clone.
	edits["keep_media"] = "on"
	if reattachISO != "" {
		edits["iso"] = reattachISO
	}
	// i386-pc grub everywhere — legacy boot needs no EFI module payload.
	if r.p.Machine.Boot == "" {
		edits["boot"] = "legacy"
	}
	return confSet(r.confPath, edits)
}

// liveCloneLogin overrides the login sequence for media that boot
// merged but sit at a getty instead of auto-logging in — the
// slax/porteus/minios modular stack and antiX prompt for credentials.
// Values are "user\npassword\n" pairs sent verbatim.
var liveCloneLogin = map[string]string{
	"slax":    "root\ntoor\n",
	"porteus": "root\ntoor\n",
	"minios":  "root\ntoor\n",
	"antix":   "root\nroot\n",
	// mxlinux carries no login reply: its live boots graphical-only
	// (no serial getty at all), so the debug-shell route is the sole
	// way in — and that shell is already root, a typed "root" line
	// would be junk noise (siduction precedent).
	"pentoo":   "root\n",
	"finnix":   "root\n",
	"grml":     "root\n",
	"altlinux": "root\n",
	// antiX-family live root takes an EMPTY password — "root\nroot\n"
	// burns the 60s login timeout waiting on a Password: that never
	// accepts (seen live on amogos: linux login: root → Password: →
	// timed out twice).
	"amogos": "root\n\n",
	// EndeavourOS's live env sits at a ttyS0 getty: the passwordless
	// liveuser logs straight in, then sudo -i roots the shell.
	"endeavouros": "liveuser\n",
	// Garuda/Manjaro dropped the archiso root autologin on serial —
	// the getty asks for the live user and its password (both printed
	// on the login banner). The reply must NOT carry the password line: agetty flushes
	// pending input at the login->password transition and a user+pass
	// blob loses the password wholesale (probe-verified on garuda-xfce:
	// user echoed, Password: printed, login timed out twice). The
	// password goes via liveClonePassword exactly like nyarch/void.
	"garuda":  "garuda\n",
	"manjaro": "manjaro\n",
	// Canaima 9.0 is Fedora live media — no serial autologin, the
	// getty wants the liveuser credentials (passwordless account).
	"canaima": "liveuser\n",
	// Crystal's archiso getty asks root for a Password: — the account
	// takes an empty one, so the reply carries a bare newline (same
	// trick as calculate-linux's "root\n\n").
	"crystal-linux": "root\n\n",
	// Nyarch's archiso autologin names the live user "live" (tty1
	// only); ttyS0's getty wants live/live — the password goes via
	// liveClonePassword so agetty's login→password input flush
	// can't eat it (same split as void-live's root/voidlinux).
	"nyarch": "live\n",
	// PCLinuxOS grafts a ttyS0 mingetty (driveLiveCDSerialPatch);
	// the live root/guest accounts carry EMPTY passwords and pam_tcb
	// runs nullok, so root logs straight in — the blank password
	// line covers gettys that still prompt.
	"pclinuxos": "root\n",
}

// liveClonePassword carries the password line for live media whose
// getty flushes pending input at the login→password transition —
// the username-only loginReply above pairs with passwordReply here
// (serialPrompt.passwordHint/passwordReply).
var liveClonePassword = map[string]string{
	"nyarch":  "live\n",
	"garuda":  "garuda\n",
	"manjaro": "manjaro\n",
	// Empty password — a bare newline answers Password: when the
	// getty asks; skipped entirely when nullok lets root straight in.
	"pclinuxos": "\n",
}

// liveCloneDebugShell lists live-clone OSes whose live image boots a
// graphical target with NO serial getty — the serial console stays
// silent and await-install can only time out. systemd.debug_shell
// gives driveSerialScript a passwordless root prompt on ttyS0
// instead. Opt-in per OS: a live that already answers on serial
// would see two readers fighting over the same tty.
var liveCloneDebugShell = map[string]bool{
	// siduction FLL: sddm on graphical.target, getty.target.wants
	// holds only getty@tty1 (probe of the 2026.1.0 squashfs).
	"siduction": true,
	// MX Linux live boots sysvinit straight into X (autologin demo
	// session) — the serial console shows the antiX live-init chatter
	// then clears and stays mute forever (probe-verified on 25.4:
	// await-install timed out at 15m with a blank serial). The vendor
	// grub ships a systemd entry (init=/lib/systemd/systemd), so the
	// debug-shell route applies once systemd is PID1.
	"mxlinux": true,
}

// liveCloneInitSh lists Slackware-live media (build-slackware-live.sh
// by Eric Hameleers): the initrd is BusyBox ash + sysvinit whose
// inittab spawns gettys on tty1-3 only, autologin happens solely on
// the graphical runlevel, and /etc/securetty lacks ttyS0 — serial
// can never host the session. rdinit=/bin/sh replaces the initramfs
// /init and drops into a busybox shell; install.sh then assembles
// the module union and re-enters the real userland via chroot (see
// the sfdisk guard in the script).
var liveCloneInitSh = map[string]bool{
	"slackel":  true,
	"slax":     true,
	"wifislax": true,
	"porteus":  true,
	"minios":   true,
}

// liveCloneElevate lists media whose live login lands UNPRIVILEGED —
// the entry is typed once the user shell prompt appears (passwordless
// sudo on the live media) before the fetch line can run as root.
var liveCloneElevate = map[string]string{
	"endeavouros": "sudo -i\n",
	// sudo may or may not want the live password on these — either way a
	// bare echo-pipe is broken: the pipe EOFs right after the password line
	// and the freshly-minted root shell dies on EOF before the install line
	// ever arrives (probe-verified on garuda-xfce: sudo opened the root
	// session, the shell exited instantly, the driver timed out; on NOPASSWD
	// media the uneaten password line also executes in the root shell as a
	// bogus command). The cat keeps the pipe open forever, forwarding the
	// tty into the root shell whichever sudo variant answers.
	"garuda":  "{ echo garuda; printf 'echo QP%s\\n' ROOTREADY; cat; } | sudo -S -i\n",
	"manjaro": "{ echo manjaro; printf 'echo QP%s\\n' ROOTREADY; cat; } | sudo -S -i\n",
	// Fedora live's liveuser has passwordless sudo — plain -i.
	"canaima": "sudo -i\n",
	// Nyarch's live user has NOPASSWD sudo (etc/sudoers in the
	// archiso overlay) — plain -i, no password echo needed.
	"nyarch": "sudo -i\n",
}

// driveLiveCDSerialPatch uses MyLiveCD's built-in testing shell —
// reached via the boot=livecd=initrd cmdline token — to graft a
// serial getty onto the merged live root before /sbin/init runs.
// PCLinuxOS's inittab spawns mingetty on tty1-6 only and securetty
// lacks ttyS0, so without the graft the serial console stays silent
// forever. /etc resolves through the union overlay, so the appends
// copy-up into the RAM upperdir and persist into the live system.
func (p *liveClone) driveLiveCDSerialPatch(ctx context.Context, r *runCtx) error {
	// Resume past the handoff: a getty login: in the log means the
	// live init already took over — re-sending shell commands would
	// just type garbage at the login prompt.
	if b, err := os.ReadFile(filepath.Join(r.artDir, "serial.log")); err == nil &&
		strings.Contains(string(b), "login:") {
		return nil
	}
	if err := r.waitSerialPattern(ctx, `to continue booting`,
		20*time.Minute); err != nil {
		return err
	}
	// Let the exec $SHELL land before typing — the tty input queue
	// would hold the line anyway, but a prompt-settled write is
	// cheaper to reason about. The grep guards keep a resumed run
	// from stacking duplicate inittab ids.
	time.Sleep(2 * time.Second)
	cmd := "grep -q ttyS0 /etc/inittab 2>/dev/null || " +
		"echo s0:2345:respawn:/sbin/mingetty ttyS0 >> /etc/inittab; " +
		"grep -q '^ttyS0' /etc/securetty 2>/dev/null || " +
		"echo ttyS0 >> /etc/securetty; exit\n"
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial live patch: %w", err)
	}
	r.e.progress("await-install",
		"serial getty grafted onto live root — boot continuing")
	return nil
}

// driveInstall waits for the root shell and hands install.sh to the
// shared serial driver: PID1 shells and archiso autologin both
// present a root prompt; a stray getty gets the OS's known login.
func (p *liveClone) driveInstall(ctx context.Context, r *runCtx) error {
	if r.p.System.OS == "pclinuxos" {
		if err := p.driveLiveCDSerialPatch(ctx, r); err != nil {
			return err
		}
	}
	login := liveCloneLogin[r.p.System.OS]
	if login == "" {
		login = "root\n"
	}
	sp := serialPrompt{
		loginHint:  `login:`,
		loginReply: login,
		// / # covers busybox ash's default PS1 (\w #) — slackware-
		// live rdinit=/bin/sh lands there with no PS1 override.
		prompt: `sh-[0-9.]+# |(^|\n)# |/ # |root.{0,60}@.{0,60}#|]# |[a-zA-Z0-9][a-zA-Z0-9._-]{0,40}# `,
		// Minimal live media ship no curl (gparted-live, gnulinex):
		// the default fetch chain (driveSerialScript) falls back
		// through wget/busybox before declaring no route.
		pre: "export PATH=/usr/sbin:/usr/bin:/sbin:/bin; " +
			"ip link; command -v curl; " + slirpLinkUp +
			"ip addr add 10.0.2.15/24 dev $q 2>/dev/null; " +
			"ip route add default via 10.0.2.2 dev $q 2>/dev/null; " +
			"ip addr show $q | tail -3; " +
			"rm -f /etc/resolv.conf; " +
			"echo nameserver 10.0.2.3 > /etc/resolv.conf",
		doneMarker: `__LIVECLONE_DONE__`,
		failMarker: `__LIVECLONE_FAIL__`,
	}
	if pw := liveClonePassword[r.p.System.OS]; pw != "" {
		sp.passwordHint = `[Pp]assword:`
		sp.passwordReply = pw
	}
	if el := liveCloneElevate[r.p.System.OS]; el != "" {
		// The user shell's [user@host ~]$ must count as a prompt or
		// the post-login wait times out before elevate can run.
		sp.elevate = el
		sp.prompt += `|\]\$ `
		// QPROOTREADY leads: the pipe-fed elevate shell is
		// non-interactive and prints no prompt at all — the marker
		// echo injected into the elevate line is the only reliable
		// readiness signal on garuda/manjaro; the classic prompt
		// shapes stay for plain sudo -i media (canaima/nyarch
		// NOPASSWD keep tty stdin, hence interactive prompts).
		sp.rootPrompt = `QPROOTREADY|root.{0,60}@.{0,60}#|]# |(^|\n)# |[a-zA-Z0-9][a-zA-Z0-9._-]{0,40}# `
	}
	return driveSerialScript(ctx, r, sp)
}

// renderLiveCloneInstall emits the install script run inside the live
// rootfs. Family-agnostic: the clone source is the merged "/" when it
// is a real rootfs, else the squashfs under the live mounts (plus the
// Fedora LiveOS/rootfs.img nesting). All profile values are
// interpolated host-side; the script carries no secrets beyond the
// already-hashed password.
func renderLiveCloneInstall(p *Profile, hash string, keys []string, fam string, seedURL string) string {
	u := p.Identity.Username
	var b strings.Builder
	emitLiveCloneBase(&b, p, u, seedURL)
	emitLiveCloneIdentity(&b, u, hash, keys)
	emitLiveCloneServices(&b, p.System.OS, fam)
	return strings.NewReplacer("SEEDURL_HERE", seedURL, "OSNAME_HERE", p.System.OS).Replace(b.String())
}

// emitLiveCloneBase writes the shebang, hostname and the de-live pass —
// installer autostarts, live autologin and live-session users are
// stripped before the chroot section starts.
func emitLiveCloneBase(b *strings.Builder, p *Profile, u, seedURL string) {
	b.WriteString(`#!/bin/sh
# generic live rootfs -> installed system clone (provider_serial_liveclone.go).
# set -e + explicit fail marker: a half-written disk must fail the run.
set -ex
TM="__LIVECLONE_"
OSNAME="OSNAME_HERE"
trap 'rc=$?; [ $rc -ne 0 ] && echo "${TM}FAIL__ rc=$rc"' EXIT
mount -t proc proc /proc 2>/dev/null || true
mount -t sysfs sysfs /sys 2>/dev/null || true
mount -t devtmpfs devtmpfs /dev 2>/dev/null || true
mount -t devpts devpts /dev/pts 2>/dev/null || true
mkdir -p /dev/shm 2>/dev/null || true

# --- clone source: merged "/" or the squashfs ------------------------
# A boot that left us in a real live rootfs (/etc/os-release present)
# is cloned directly — covers archiso multi-layer .sfs stacks whose
# individual layers never carry the merged result. An initramfs-only
# shell falls back to the squashfs under the live mounts.
SRC=
if [ -f /etc/os-release ] && [ -d /usr/bin ]; then
  SRC=/
else
  SQ=""
  for c in /run/initramfs/live/LiveOS/squashfs.img \
           /run/initramfs/squashfs/LiveOS/squashfs.img \
           /run/live/medium/LiveOS/squashfs.img \
           /cdrom/LiveOS/squashfs.img \
           /run/live/medium/live/filesystem.squashfs \
           /lib/live/mount/medium/live/filesystem.squashfs \
           /cdrom/live/filesystem.squashfs \
           /cdrom/casper/filesystem.squashfs \
           /run/casper/medium/casper/filesystem.squashfs \
           /run/live/medium/casper/filesystem.squashfs \
           /lib/live/mount/medium/casper/filesystem.squashfs \
           /run/archiso/bootmnt/arch/x86_64/airootfs.sfs \
           /run/miso/bootmnt/miso/x86_64/rootfs.sfs \
           /antiX/linuxfs /run/live/medium/antiX/linuxfs \
           /pisi/pisi.sqfs /boot/pisi.sqfs; do
    [ -f "$c" ] && SQ="$c" && break
  done
  if [ -z "$SQ" ]; then
    mkdir -p /mnt/iso
    mount -o ro /dev/sr0 /mnt/iso 2>/dev/null || mount -o ro /dev/cdrom /mnt/iso || true
    for c in /mnt/iso/LiveOS/squashfs.img /mnt/iso/live/filesystem.squashfs \
             /mnt/iso/casper/filesystem.squashfs \
             /mnt/iso/antiX/linuxfs /mnt/iso/KNOPPIX/KNOPPIX \
             /mnt/iso/pisi/pisi.sqfs /mnt/iso/boot/pisi.sqfs; do
      [ -f "$c" ] && SQ="$c" && break
    done
    # Kiwi/openSUSE install ISOs drop the system image at the ISO
    # root with an arbitrary name (ViciBox_V12.raw.squashfs) — no
    # fixed path covers it, so take the shallowest *.squashfs.
    [ -z "$SQ" ] && SQ=$(find /mnt/iso -maxdepth 2 -name '*.squashfs' 2>/dev/null | sort | head -1)
  fi
  # Modular live stacks (slax .sb, porteus .xzm, minios .sb): no single
  # squashfs carries the rootfs — overlay-mount the sorted module set.
  if [ -z "$SQ" ]; then
    # optional//components hold porteus add-ons (games, alt drivers)
    # that would shadow base files in the overlay — base/always/
    # changes are the boot set.
    MODS=$(find /mnt/iso -maxdepth 4 \( -name '*.sb' -o -name '*.xzm' -o -name '*.slm' \) 2>/dev/null | grep -vE '/(optional|components)/' | sort)
    if [ -n "$MODS" ]; then
      LOWER=""
      LOWER_RO=""
      i=0
      for m in $MODS; do
        i=$((i+1)); mkdir -p /mnt/mod$i
        mount -o loop,ro "$m" /mnt/mod$i 2>/dev/null && {
          LOWER="${LOWER:+$LOWER:}/mnt/mod$i"
          LOWER_RO="${LOWER_RO:+$LOWER_RO:}/mnt/mod$i=ro"
        }
      done
      if [ -n "$LOWER" ]; then
        mkdir -p /mnt/src /mnt/up /mnt/work
        # upperdir+workdir on the tmpfs rootfs: lowerdir-only mounts
        # read-only and the chroot de-live pass could not write.
        # overlayfs first; older live kernels ship aufs only (slax
        # pre-overlay, some porteus builds) — dirs= takes upper,
        # workdir, then the read-only lowers in order.
        mount -t overlay -o "lowerdir=$LOWER,upperdir=/mnt/up,workdir=/mnt/work" overlay /mnt/src 2>/dev/null || \
          mount -t aufs -o "dirs=/mnt/up=rw:/mnt/work=rw:$LOWER_RO" none /mnt/src 2>/dev/null || true
        grep -q ' /mnt/src ' /proc/mounts && SQ=overlay || true
      fi
    fi
  fi
  echo "SQ=$SQ"
  if [ "$SQ" != overlay ]; then
    [ -n "$SQ" ] && [ -f "$SQ" ] || { echo "${TM}FAIL__ nosquashfs"; exit 1; }
    mkdir -p /mnt/src /mnt/root
    mount -o loop,ro "$SQ" /mnt/src || { echo "${TM}FAIL__ sqmount"; exit 1; }
  fi
  SRC=/mnt/src
  if [ -f /mnt/src/LiveOS/rootfs.img ]; then
    mount -o loop,ro /mnt/src/LiveOS/rootfs.img /mnt/root || { echo "${TM}FAIL__ rootfsmount"; exit 1; }
    SRC=/mnt/root
  fi
fi
echo "SRC=$SRC"

# Initramfs shells on module-stack lives (slackel .slm, antiX
# linuxfs) ship a busybox without sfdisk/mkfs.ext4 — re-enter through
# the assembled rootfs so the clone runs with the distro's real
# userland. Guarded: only when sfdisk is absent AND the source rootfs
# carries a real init; fat initramfs (casper/dracut) pass through.
if ! command -v sfdisk >/dev/null 2>&1 && [ -n "$SRC" ] && [ "$SRC" != / ] && [ -x "$SRC/sbin/init" ] && [ -x "$SRC/bin/sh" ]; then
  echo "nameserver 10.0.2.3" > "$SRC/etc/resolv.conf" 2>/dev/null || true
  for d in dev proc sys run; do
    mkdir -p "$SRC/$d" 2>/dev/null || true
    mount --bind "/$d" "$SRC/$d" 2>/dev/null || true
  done
  # Keep the medium visible inside the chroot — the kernel/initrd
  # borrow below searches /mnt/iso for the boot pair.
  mkdir -p "$SRC/mnt/iso" 2>/dev/null || true
  mount --bind /mnt/iso "$SRC/mnt/iso" 2>/dev/null || true
  chroot "$SRC" /bin/sh -c 'export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin; f=/tmp/qp-install.sh; { command -v curl >/dev/null 2>&1 && curl -fsSL "SEEDURL_HERE" -o "$f" || command -v wget >/dev/null 2>&1 && wget -q -O "$f" "SEEDURL_HERE"; } && [ -s "$f" ] && exec sh "$f"; echo FETCHFAIL; exit 1' && exit 0
  echo "${TM}FAIL__ chroot"; exit 1
fi

# --- disk: MBR + one ext4 — i386-pc grub needs no ESP ----------------
# Bare initramfs shells can lack /dev nodes for the target disk
# (galliumos baytrail: neither vda nor sda existed — the devtmpfs
# mount silently failed). Probe the usual names, then /sys/block
# with mknod for whatever devtmpfs never populated.
DISK=
for n in vda sda hda nvme0n1 mmcblk0; do
  [ -b "/dev/$n" ] && { DISK="/dev/$n"; break; }
done
if [ -z "$DISK" ]; then
  for e in /sys/block/*/dev; do
    n=$(basename "$(dirname "$e")")
    case "$n" in sr*|loop*|ram*|fd*|zram*|dm-*) continue;; esac
    [ -b "/dev/$n" ] || mknod "/dev/$n" b $(cat "$e" | tr ':' ' ') 2>/dev/null || true
    [ -b "/dev/$n" ] && { DISK="/dev/$n"; break; }
  done
fi
[ -n "$DISK" ] || DISK=/dev/vda
wipefs -a "$DISK" 2>/dev/null || true
printf 'label: dos\n, ,83,*\n' | sfdisk -f "$DISK"
blockdev --rereadpt "$DISK" 2>/dev/null || partprobe "$DISK" 2>/dev/null || true
sleep 2
if [ ! -b "${DISK}1" ]; then
  DMJ=$(cat "/sys/class/block/$(basename "${DISK}1")/dev" 2>/dev/null)
  [ -n "$DMJ" ] && mknod "${DISK}1" b ${DMJ/:/ }
fi
[ -b "${DISK}1" ] || { echo "${TM}FAIL__ nopart"; exit 1; }
mkfs.ext4 -F -L livecloneroot "${DISK}1"

mkdir -p /mnt/dst
mount "${DISK}1" /mnt/dst
# tar --one-file-system never crosses into /proc /sys /dev /run or the
# /mnt/dst target itself; the excludes keep empty mount dirs.
if [ "$SRC" = / ]; then
  tar --one-file-system -C / \
    --exclude='./proc' --exclude='./sys' --exclude='./dev' --exclude='./run' \
    --exclude='./tmp' --exclude='./mnt' --exclude='./media' \
    --exclude='./lost+found' --exclude='./swapfile' -cf - . \
    | tar -C /mnt/dst -xf - || { echo "${TM}FAIL__ cp"; exit 1; }
  mkdir -p /mnt/dst/proc /mnt/dst/sys /mnt/dst/dev /mnt/dst/run \
           /mnt/dst/tmp /mnt/dst/mnt /mnt/dst/media
  chmod 1777 /mnt/dst/tmp
else
  tar -C "$SRC" -cf - . | tar -C /mnt/dst -xf - || { echo "${TM}FAIL__ cp"; exit 1; }
fi
sync

# Some live layouts (knoppix/slax/modular) keep kernel+initrd on the
# medium, outside the rootfs — a cloned /boot without them can never
# generate a working grub.cfg. Borrow the pair we booted from.
if ! ls /mnt/dst/boot/vmlinuz* /mnt/dst/boot/kernel* /mnt/dst/boot/bzimage* \
      /mnt/dst/boot/linux* >/dev/null 2>&1; then
  for d in /mnt/iso /cdrom /run/live/medium /run/archiso/bootmnt /run/miso/bootmnt /; do
    [ -d "$d" ] || continue
    K=$(find "$d" -maxdepth 4 -name 'vmlinuz*' -o -name 'kernel*' -o -name 'bzimage*' 2>/dev/null | head -1)
    I=$(find "$d" -maxdepth 4 -name 'initrd*' -o -name 'initramfs*' -o -name 'initrfs*' 2>/dev/null | head -1)
    # Slackware-live ships its union-mount ramdisk as the ISO initrd —
    # on bare ext4 it hunts LABEL=LIVE and panics. minios's slax
    # initrfs does the same module-mount dance. The kernels need a
    # real generated ramdisk instead; borrow the kernel alone.
    case "$OSNAME" in slackel|slax|wifislax|porteus|minios) I=;; esac
    if [ -n "$K" ] && [ -n "$I" ]; then
      # Keep the vendor basename — mkinitcpio presets reference
      # /boot/vmlinuz-<pkgbase> by name (cachyos ships linux-cachyos
      # and linux-cachyos-lts presets); a renamed vmlinuz-live leaves
      # every preset pointing at a file that does not exist, and the
      # ISO's archiso initrd would boot-hunt the medium anyway.
      cp "$K" "/mnt/dst/boot/$(basename "$K")" && \
        cp "$I" "/mnt/dst/boot/$(basename "$I")" && break
    elif [ -n "$K" ] && [ -z "$I" ]; then
      case "$OSNAME" in
        slackel|slax|wifislax|porteus|minios)
          cp "$K" "/mnt/dst/boot/$(basename "$K")" && break;;
      esac
    fi
  done
fi

mkdir -p /mnt/dst/boot /mnt/dst/proc /mnt/dst/sys /mnt/dst/dev/pts
mount --bind /dev /mnt/dst/dev
mount -t proc proc /mnt/dst/proc
mount -t sysfs sysfs /mnt/dst/sys
mount -t devpts devpts /mnt/dst/dev/pts
# DNS for any in-chroot package-manager fallback (slirp net is up in
# the live env — the serial driver's pre-hook brought it up).
cp -L /etc/resolv.conf /mnt/dst/etc/resolv.conf 2>/dev/null || true

ROOTUUID=$(blkid -s UUID -o value "${DISK}1")
cat > /mnt/dst/etc/fstab <<EOF
UUID=$ROOTUUID / ext4 defaults 0 1
EOF
`)
	fmt.Fprintf(b, "echo %s > /mnt/dst/etc/hostname\n", p.Identity.Hostname)
	fmt.Fprintf(b, "grep -q %[1]s /mnt/dst/etc/hosts || echo '127.0.1.1 %[1]s' >> /mnt/dst/etc/hosts\n",
		p.Identity.Hostname)
	b.WriteString(`cat /proc/sys/kernel/random/uuid | tr -d '-' > /mnt/dst/etc/machine-id 2>/dev/null || true
cp /mnt/dst/etc/machine-id /mnt/dst/var/lib/dbus/machine-id 2>/dev/null || true
rm -f /mnt/dst/etc/ssh/ssh_host_*

# --- de-live: installer launchers, live autologin, live users -------
rm -f /mnt/dst/etc/xdg/autostart/*calamares* /mnt/dst/etc/xdg/autostart/*install* \
      /mnt/dst/etc/xdg/autostart/*os-installer* /mnt/dst/usr/share/applications/*calamares* 2>/dev/null || true
rm -rf /mnt/dst/usr/lib/calamares /mnt/dst/usr/share/calamares /mnt/dst/opt/calamares 2>/dev/null || true
for f in /mnt/dst/etc/sddm.conf /mnt/dst/etc/sddm.conf.d/*.conf \
         /mnt/dst/etc/lightdm/lightdm.conf /mnt/dst/etc/lightdm/lightdm.conf.d/*.conf \
         /mnt/dst/usr/share/lightdm/lightdm.conf.d/*.conf \
         /mnt/dst/etc/gdm/custom.conf /mnt/dst/etc/gdm3/custom.conf \
         /mnt/dst/etc/lxdm/lxdm.conf; do
  [ -f "$f" ] && sed -i '/^autologin/d;/^Automatic/d' "$f" || true
done
rm -f /mnt/dst/etc/lightdm/lightdm.conf.d/*live* /mnt/dst/etc/sddm.conf.d/*live* 2>/dev/null || true

# --- live-session services that would re-run on the installed boot ---
# debian-live's live-config re-executes its components every boot:
# hostname reset, live user re-creation, distro hooks. Purge its
# enablement + hook dirs so the clone boots as a plain system.
rm -rf /mnt/dst/etc/live/config.d /mnt/dst/lib/live/config.d \
      /mnt/dst/usr/lib/live/config.d /mnt/dst/usr/local/lib/live/config.d 2>/dev/null || true
rm -f /mnt/dst/etc/systemd/system/multi-user.target.wants/live-config.service \
      /mnt/dst/etc/systemd/system/*.wants/live-config.service \
      /mnt/dst/lib/systemd/system/multi-user.target.wants/live-config.service \
      /mnt/dst/usr/lib/systemd/system/multi-user.target.wants/live-config.service \
      /mnt/dst/etc/systemd/system/sockets.target.wants/live-config* \
      /mnt/dst/usr/lib/systemd/system/sockets.target.wants/live-config* \
      /mnt/dst/etc/systemd/system/*.wants/anaconda* \
      /mnt/dst/lib/systemd/system/*.wants/anaconda* \
      /mnt/dst/usr/lib/systemd/system/*.wants/anaconda* \
      /mnt/dst/etc/systemd/system/*.wants/*livecd* \
      /mnt/dst/lib/systemd/system/*.wants/*livecd* \
      /mnt/dst/usr/lib/systemd/system/*.wants/*livecd* \
      /mnt/dst/etc/systemd/system/*.wants/live-iso* \
      /mnt/dst/lib/systemd/system/*.wants/live-iso* \
      /mnt/dst/usr/lib/systemd/system/*.wants/live-iso* 2>/dev/null || true
# Wants-links are not the only enablement path: Fedora-live ships
# anaconda-livecd-init wanted through preset/alias chains the globs
# above cannot see (rosalinux-13: unit still 'loaded failed failed'
# after the purge). Mask every livecd/anaconda unit file itself —
# /etc/systemd/system/<unit> -> /dev/null wins over wants, presets
# and [Install] sections alike.
for ud in /mnt/dst/etc/systemd/system /mnt/dst/lib/systemd/system \
          /mnt/dst/usr/lib/systemd/system; do
  for u in "$ud"/*livecd*.service "$ud"/anaconda*.service \
           "$ud"/live-iso*.service; do
    [ -f "$u" ] || [ -L "$u" ] || continue
    ln -sf /dev/null "/mnt/dst/etc/systemd/system/$(basename "$u")" \
      2>/dev/null || true
  done
done
rm -f /mnt/dst/etc/rc*.d/*live-config* /mnt/dst/etc/rc*.d/*live-boot* \
      /mnt/dst/etc/rc*.d/*casper* /mnt/dst/etc/init.d/live-config \
      /mnt/dst/etc/init.d/live-boot /mnt/dst/etc/init.d/casper 2>/dev/null || true
# Some lives chain installer/persistence through rc.local — drop it
# only when it actually references live machinery; a stock rc.local
# is user content and stays.
if [ -f /mnt/dst/etc/rc.local ] && \
   grep -qiE 'live|casper|toram|clone|instal' /mnt/dst/etc/rc.local; then
  rm -f /mnt/dst/etc/rc.local
fi
# mkinitcpio/dracut: presets and conf.d can force live hooks/modules
# into the REGENERATED initramfs — a ramdisk still hunting for the
# medium never reaches the disk root. Drop live-named presets and
# strip the live-family words (no-op on guests whose configs never
# carried them).
rm -f /mnt/dst/etc/mkinitcpio.d/*archiso* /mnt/dst/etc/mkinitcpio.d/*miso* \
      /mnt/dst/etc/mkinitcpio.d/*sysresccd* /mnt/dst/etc/mkinitcpio.d/*knoppix* \
      2>/dev/null || true
for f in /mnt/dst/etc/mkinitcpio.conf /mnt/dst/etc/mkinitcpio.conf.d/*.conf \
         /mnt/dst/etc/mkinitcpio.d/*.preset \
         /mnt/dst/etc/dracut.conf /mnt/dst/etc/dracut.conf.d/*.conf; do
  # \< \> are zero-width word boundaries — a consuming boundary
  # pattern eats the separator space and skips adjacent live words.
  [ -f "$f" ] && sed -i -E \
    's/\<(archiso_shutdown|archiso_pxe|archiso|miso|sysresccd|knoppix|toram|casper|livenet|live)\>/ /g' \
    "$f" || true
done

export DISK
chroot /mnt/dst /bin/sh -s <<'CHROOT'
set -ex
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
# cp -L above can copy an EMPTY resolv.conf (live-boot/NM symlink
# targets exist only in the live /run) — guarantee a resolver for
# the in-chroot package-manager fallbacks regardless.
[ -s /etc/resolv.conf ] || { rm -f /etc/resolv.conf &&
  printf 'nameserver 10.0.2.3\nnameserver 1.1.1.1\n' > /etc/resolv.conf; }
`)
	fmt.Fprintf(b, "QPUSER='%s'\n", u)
}

// emitLiveCloneIdentity writes the account + SSH-key provisioning —
// non-root users get sudo NOPASSWD like every other provider.
func emitLiveCloneIdentity(b *strings.Builder, u, hash string, keys []string) {
	b.WriteString(`# Retire the live-session users — a cloned system greets the
# provisioned identity, not the installer persona.
for lu in live liveuser manjaro user anon demo guest slax porteus antix nx knopper; do
  [ "$lu" = "$QPUSER" ] || userdel -rf "$lu" 2>/dev/null || true
done
`)
	if u != "root" {
		fmt.Fprintf(b, "useradd -m -s /bin/bash %s 2>/dev/null || useradd -m -s /bin/sh %s 2>/dev/null || true\n", u, u)
		fmt.Fprintf(b, "for g in sudo wheel dialout audio video cdrom lpadmin fuse plugdev input render netdev; do getent group $g >/dev/null && usermod -aG $g %s; done; true\n", u)
	}
	fmt.Fprintf(b, "usermod -p '%s' %s\n", hash, u)
	fmt.Fprintf(b, "usermod -p '%s' root\n", hash)
	fmt.Fprintf(b, "mkdir -p /home/%s/.ssh /root/.ssh\n", u)
	fmt.Fprintf(b, "cat > /home/%s/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", u, strings.Join(keys, "\n"))
	fmt.Fprintf(b, "cat > /root/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", strings.Join(keys, "\n"))
	fmt.Fprintf(b, "chmod 700 /home/%s/.ssh /root/.ssh; chmod 600 /home/%s/.ssh/authorized_keys /root/.ssh/authorized_keys\n", u, u)
	fmt.Fprintf(b, "chown -R %s:%s /home/%s/.ssh 2>/dev/null; chown -R root:root /root/.ssh\n", u, u, u)
	if u != "root" {
		fmt.Fprintf(b, "mkdir -p /etc/sudoers.d; echo '%s ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/%s; chmod 440 /etc/sudoers.d/%s\n", u, u, u)
	}
}

// emitLiveCloneServices writes the sshd/qga/grub asserts — each tries
// the guest-native package manager first (pmTryScript) and fails the
// install loudly instead of surfacing as a boot-time timeout.
func emitLiveCloneServices(b *strings.Builder, osName, fam string) {
	if osName == "deepin" {
		// deepin 25's live ships /etc/apt/sources.list EMPTY by upstream
		// design — deepin forum moderators confirm the defect (fix
		// promised in a future image). A cloned root inherits the void
		// and every apt transaction reports 'no installation candidate'
		// (probe-verified: the sweep's deepin run died at nosshd through
		// the whole pm fallthrough chain). Write the canonical crimson
		// suite — probe-verified to carry openssh-server — unless the
		// payload already carries the real repo (fixed images). The
		// guard must match the beige repo path specifically, never
		// the bare host: the live's driver.list ships 'deb
		// https://community-packages.deepin.com/driver-25/ snipe
		// non-free' (written by dde-printer) — a narrow printer-driver
		// index without openssh-server — and a bare-host grep waves
		// it through exactly like the appstore.list 'crimson' line
		// did before it (probe-verified on the 25.2.0 cloned disk:
		// sources.list empty, driver.list+appstore.list present,
		// both narrow, nosshd again). The camel keyring already in
		// the image's trusted.gpg.d verifies the beige InRelease —
		// probe-verified in a clean container: update fetches
		// crimson/community Packages with only that key present.
		b.WriteString(`
grep -rsq 'community-packages.deepin.com/beige' /etc/apt/sources.list /etc/apt/sources.list.d/ 2>/dev/null ||
  echo 'deb https://community-packages.deepin.com/beige/ crimson main commercial community' > /etc/apt/sources.list
`)
	}
	b.WriteString(`# apt expects its cache skeleton even on live-cloned roots
# that never ran a real install — syslinuxos died at nosshd because
# apt-get aborted on the missing archives dir before any pm probe
# could succeed. Harmless dirs on non-apt payloads.
mkdir -p /var/cache/apt/archives/partial /var/lib/apt/lists/partial \
  /var/cache/debconf /var/log/apt 2>/dev/null || true
# sshd: assert first — most desktop lives ship openssh already.
# Missing → the native pm installs it through slirp; still missing is
# an honest install failure instead of a 15min wait-ssh dead end.
# The try order comes from the catalog family (pmTryScript) — the
# guest's own pm goes first, the rest remain as fallback.
if [ ! -x /usr/sbin/sshd ]; then
`)
	b.WriteString(pmTryScript(osName, "sshd"))
	b.WriteString(`
fi
[ -x /usr/sbin/sshd ] || { echo "${TM}FAIL__ nosshd"; exit 1; }
# A pm-installed sshd can still outrun the cloned libs — surface it
# now, not at boot. Undefined linkage → same FAIL, never a timeout.
ldd -r /usr/sbin/sshd 2>/dev/null | grep -qE 'not found|undefined' && \
  { echo "${TM}FAIL__ sshdlink"; exit 1; }
# qemu-guest-agent: best-effort — the pm-install path is the same
# as sshd; a guest without the package simply loses QMP conveniences.
if [ ! -x /usr/sbin/qemu-ga ] && [ ! -x /usr/bin/qemu-ga ]; then
`)
	b.WriteString(pmTryScript(osName, "qga"))
	b.WriteString(`
fi
ssh-keygen -A 2>/dev/null || ssh-keygen -t ed25519 -f /etc/ssh/ssh_host_ed25519_key -N '' 2>/dev/null || true
# sshd_config: drop-in dir + password+key auth whatever the base was.
mkdir -p /etc/ssh/sshd_config.d
printf 'PasswordAuthentication yes\nPubkeyAuthentication yes\n' > /etc/ssh/sshd_config.d/99-qp.conf
grep -q 'sshd_config.d' /etc/ssh/sshd_config 2>/dev/null || \
  sed -i '1i Include /etc/ssh/sshd_config.d/*.conf' /etc/ssh/sshd_config 2>/dev/null || true
# OpenSSH without the Include keyword (Debian 8/jessie era — refracta
# 8.3) aborts on the line above: 'Bad configuration option: Include'
# and sshd never starts. sshd -t validates the whole file; on failure
# strip our Include and inline the two directives instead (first-match
# wins, so line 1 beats any later 'no').
SSHD=$(command -v sshd 2>/dev/null || ls /usr/sbin/sshd /usr/local/sbin/sshd /usr/lib/ssh/sshd /usr/lib/openssh/sshd 2>/dev/null | head -1)
if [ -n "$SSHD" ] && ! "$SSHD" -t >/dev/null 2>&1; then
  sed -i '\#^Include /etc/ssh/sshd_config.d/\*\.conf#d' /etc/ssh/sshd_config 2>/dev/null || true
  grep -q '^PasswordAuthentication' /etc/ssh/sshd_config || \
    sed -i '1i PasswordAuthentication yes\nPubkeyAuthentication yes' /etc/ssh/sshd_config
fi

# --- service enablement by init -------------------------------------
if command -v systemctl >/dev/null 2>&1; then
  systemctl unmask sshd ssh 2>/dev/null || true
  systemctl enable sshd ssh NetworkManager systemd-networkd dhcpcd qemu-guest-agent 2>/dev/null || true
  systemctl enable serial-getty@ttyS0.service 2>/dev/null || true
  # ifupdown's networking.service is enabled by default on Debian
  # derivatives but has no /etc/network/interfaces entry for the NIC
  # once NetworkManager/systemd-networkd/dhcpcd carry the link — it
  # fails the boot into 'degraded' (mofolinux). Disable it only when
  # NetworkManager actually got enabled; NM DHCPs any ethernet device,
  # so connectivity is preserved. NM-less ifupdown payloads keep it.
  systemctl is-enabled NetworkManager.service >/dev/null 2>&1 && \
    systemctl disable networking.service 2>/dev/null || true
  # NTP: live images often ship the daemon disabled — when no
  # timesync unit is enabled, fall back to systemd-timesyncd so the
  # installed guest has a live clock source (rosalinux-13).
  ntpen=$(systemctl list-unit-files 'chrony*.service' 'ntp*.service' \
    'systemd-timesyncd.service' --no-legend 2>/dev/null | \
    awk '$2=="enabled"{print $1}')
  [ -z "$ntpen" ] && \
    systemctl enable systemd-timesyncd.service 2>/dev/null || true
  # Classic ISC/ntpsec/openntpd daemons segfault in minimal VMs
  # (ultimate-edition's ntpd SIGSEGVs at boot → crashes envcheck +
  # failed unit). systemd-timesyncd is the in-tree SNTP client —
  # swap it in for the fragile daemons; chrony stays untouched.
  if printf '%s\n' "$ntpen" | grep -qE '^(ntp|ntpsec|openntpd)'; then
    for u in ntp.service ntpsec.service openntpd.service; do
      systemctl mask "$u" >/dev/null 2>&1 || true
    done
    systemctl enable systemd-timesyncd.service >/dev/null 2>&1 || true
  fi
  for u in sshd.service ssh.service; do
    [ -f /usr/lib/systemd/system/$u ] && \
      ln -sf /usr/lib/systemd/system/$u /etc/systemd/system/multi-user.target.wants/$u 2>/dev/null || true
    [ -f /lib/systemd/system/$u ] && \
      ln -sf /lib/systemd/system/$u /etc/systemd/system/multi-user.target.wants/$u 2>/dev/null || true
  done
fi
# Live images that ship ufw ENABLED (septor: DEFAULT_INPUT_POLICY=DROP)
# blackhole every inbound packet at boot — sshd included — so wait-ssh
# only ever sees handshake i/o timeouts. 'ufw allow' is unsafe inside
# the chroot (it would program the HOST iptables), so splice the ACCEPT
# rule into user.rules directly; ufw.service loads it at guest boot.
# The rest of the firewall policy is left untouched.
if [ -f /etc/ufw/ufw.conf ] && grep -q '^ENABLED=yes' /etc/ufw/ufw.conf && \
   [ -f /etc/ufw/user.rules ] && ! grep -q -- '--dport 22' /etc/ufw/user.rules; then
  sed -i '/^### RULES ###/a -A ufw-user-input -p tcp -m tcp --dport 22 -j ACCEPT' \
    /etc/ufw/user.rules
fi
# firewalld (solydxk): the public zone's default policy drops all
# inbound — sshd runs yet :22 never answers (handshake i/o timeout,
# same signature as ufw). The clone is a provisioning test guest, so
# disable the daemon outright instead of carving zone rules.
if [ -f /etc/firewalld/firewalld.conf ] || command -v firewall-cmd >/dev/null 2>&1; then
  systemctl disable firewalld >/dev/null 2>&1 || true
  chkconfig firewalld off >/dev/null 2>&1 || true
  rm -f /etc/systemd/system/multi-user.target.wants/firewalld.service \
        /etc/systemd/system/dbus-org.fedoraproject.FirewallD1.service \
        /etc/dbus-1/system-services/org.fedoraproject.FirewallD1.service 2>/dev/null || true
fi
# Same blackhole class, other daemons: shorewall/nftables-persistent/
# ferm all program INPUT DROP policies that wait-ssh cannot see past.
for u in shorewall shorewall6 netfilter-persistent nftables iptables ferm; do
  systemctl disable "$u" >/dev/null 2>&1 || true
  chkconfig "$u" off >/dev/null 2>&1 || true
done
# pcscd (smart card daemon) can never work in a QEMU guest — no
# reader exists, so pcscd.socket fails at boot and drags
# system_state to degraded (sparkylinux svc-systemd rc=1).
systemctl mask pcscd.socket pcscd.service >/dev/null 2>&1 || true
# grub-btrfsd regenerates grub-btrfs.cfg — meaningless on the ext4
# clone root and its unit fails at boot (spirallinux svc-systemd).
systemctl mask grub-btrfsd.service grub-btrfsd.path grub-btrfsd.timer >/dev/null 2>&1 || true
# libvirt daemons need /dev/kvm — absent inside a QEMU guest, so the
# units fail at boot and drag system_state to degraded (ultimate-
# edition). Test guests never virtualize; mask the whole stack.
for u in libvirtd.service virtqemud.service virtlogd.service virtlockd.service; do
  systemctl mask "$u" >/dev/null 2>&1 || true
done
# sysvinit inittab fallback (devuan/slackware-family)
if [ -f /etc/inittab ] && ! grep -q 'ttyS0' /etc/inittab; then
  echo 'T0:23:respawn:/sbin/getty -L ttyS0 115200 vt100' >> /etc/inittab
fi
# openrc serial (artix/gentoo-openrc)
for rc in /etc/init.d/agetty.ttyS0 /etc/init.d/getty.ttyS0; do
  [ -f "$rc" ] && ln -sf "$rc" /etc/runlevels/default/$(basename "$rc") 2>/dev/null || true
done
# runit (void-class guests that landed here anyway)
[ -d /etc/runit/core-services ] && ln -sfn /etc/sv/agetty-ttyS0 /etc/runit/runsvdir/default/ 2>/dev/null || true
# sysv sshd boot script (devuan)
for s in /etc/init.d/ssh /etc/init.d/sshd; do
  [ -f "$s" ] && update-rc.d $(basename "$s") defaults 2>/dev/null || \
    chkconfig $(basename "$s") on 2>/dev/null || true
done

# --- persistent DHCP -------------------------------------------------
mkdir -p /etc/NetworkManager/system-connections
cat > /etc/NetworkManager/system-connections/quickprovision.nmconnection <<'NM'
[connection]
id=quickprovision
type=ethernet
autoconnect=true
autoconnect-priority=10

[ipv4]
method=auto

[ipv6]
method=auto
NM
chmod 600 /etc/NetworkManager/system-connections/quickprovision.nmconnection
# systemd-networkd + dhcpcd fallbacks for NM-less payloads.
mkdir -p /etc/systemd/network
cat > /etc/systemd/network/20-wired.network <<'NET'
[Match]
Name=e*

[Network]
DHCP=yes
NET
[ -f /etc/dhcpcd.conf ] && ! grep -q '^denyinterfaces' /etc/dhcpcd.conf || true

# apt/dpkg coherence: live payloads can leave packages half-configured
# or with broken deps after the clone strips live-session bits
# (spirallinux pkg-apt rc=1). Finish pending configures and let apt -f
# repair what it can over slirp — residual incoherence stays the
# envcheck's honest verdict.
if command -v apt-get >/dev/null 2>&1; then
  dpkg --configure -a >/dev/null 2>&1 || true
  apt-get -f install -y >/dev/null 2>&1 || true
fi

# --- serial console into the installed system ------------------------
mkdir -p /etc/default /etc/kernel/cmdline.d
echo 'console=ttyS0' > /etc/kernel/cmdline.d/qp-serial.conf
[ -f /etc/kernel/cmdline ] || echo 'console=ttyS0' > /etc/kernel/cmdline 2>/dev/null || true
grep -q 'console=ttyS0' /etc/kernel/cmdline 2>/dev/null || echo 'console=ttyS0' >> /etc/kernel/cmdline 2>/dev/null || true
[ -f /etc/default/grub ] || cat > /etc/default/grub <<'GRUB'
GRUB_DEFAULT=0
GRUB_TIMEOUT=3
GRUB_CMDLINE_LINUX=""
GRUB_CMDLINE_LINUX_DEFAULT="console=ttyS0"
GRUB
grep -q 'console=ttyS0' /etc/default/grub || \
  sed -i 's/GRUB_CMDLINE_LINUX_DEFAULT="\(.*\)"/GRUB_CMDLINE_LINUX_DEFAULT="\1 console=ttyS0"/' /etc/default/grub || true

# --- bootloader + initramfs ------------------------------------------
# i386-pc modules must exist — lives tuned for pure-UEFI sometimes
# lack them; the pm fallback installs grub-pc-bin/grub2-pc/grub.
if [ ! -d /usr/lib/grub/i386-pc ] && [ ! -d /usr/share/grub2/i386-pc ]; then
`)
	b.WriteString(pmTryScript(osName, "grub"))
	b.WriteString(`
fi
{ [ -d /usr/lib/grub/i386-pc ] || [ -d /usr/share/grub2/i386-pc ]; } || \
  { echo "${TM}FAIL__ nogrub"; exit 1; }
# 'cmd | tail' would mask the installer's exit status (tail always
# wins) — capture to a file so a missing grub-install still reaches
# the grub2-install fallback and FAIL__ grubinstall.
{ grub-install --target=i386-pc --boot-directory=/boot "$DISK" >/tmp/qp-grub1.log 2>&1 && tail -6 /tmp/qp-grub1.log; } || \
{ grub2-install --target=i386-pc --boot-directory=/boot "$DISK" >/tmp/qp-grub2.log 2>&1 && tail -6 /tmp/qp-grub2.log; } || \
{ tail -6 /tmp/qp-grub1.log /tmp/qp-grub2.log 2>/dev/null; echo "${TM}FAIL__ grubinstall"; exit 1; }
# 10_linux only globs /boot/vmlinuz-* — a kernel borrowed from the
# live medium under its bare name (lliurex ships 'vmlinuz', no
# version suffix) yields ZERO menuentries: the installed disk parks
# at the GRUB menu forever (lliurex-16.06 wait-ssh; disk autopsy
# showed grub.cfg with only memtest86+). Derive the suffix from the
# matching initrd and alias the kernel to the Debian pairing.
if [ -f /boot/vmlinuz ] && ! ls /boot/vmlinuz-* >/dev/null 2>&1; then
  I=$(ls /boot/initrd.img-* /boot/initramfs-* /boot/initrd-* /boot/initrd.img /boot/initrd /boot/initramfs.img /boot/initramfs 2>/dev/null | head -1)
  V=$(basename "$I" 2>/dev/null | sed 's/^initrd\.img-//; s/^initramfs-//; s/^initrd-//; s/^initrd\.img$//; s/^initrd$//; s/^initramfs\.img$//; s/^initramfs$//')
  [ -z "$V" ] && V=$(uname -r 2>/dev/null)
  [ -n "$V" ] && {
    # cp -L not ln -f: a symlinked /boot/vmlinuz hardlinked under the
    # versioned name aliases the LINK inode — when its target text is
    # the versioned name itself (Ubuntu initrd.img -> initrd.img-V
    # convention) the result is a self-referential ELOOP that even
    # mkinitramfs cannot overwrite (robolinux noinitramfs).
    cp -fL /boot/vmlinuz "/boot/vmlinuz-$V" 2>/dev/null || \
      cp -f /boot/vmlinuz "/boot/vmlinuz-$V"
    # 10_linux only emits entries for vmlinuz-X paired with
    # initrd.img-X — a bare 'initrd'/'initramfs' borrow never pairs,
    # so also expose the ramdisk under the Debian versioned name.
    B=$(basename "$I" 2>/dev/null)
    case "$B" in
      initrd.img-*|initramfs-*) : ;;
      *) [ -n "$B" ] && { cp -fL "/boot/$B" "/boot/initrd.img-$V" 2>/dev/null || \
           rm -f "/boot/initrd.img-$V"; } ;;
    esac
  } || true
fi
# Vendor spellings 10_linux doesn't glob: pisi ships
# /boot/kernel-<rel> + /boot/initramfs-<rel> (no .img, no vmlinuz-
# prefix). Alias both halves to the Debian pairing so the entry is
# emitted instead of dying at nogrubentry.
for K in /boot/kernel-* /boot/bzImage-* /boot/bzimage-*; do
  [ -f "$K" ] || continue
  B=$(basename "$K")
  V=${B#kernel-}; V=${V#bzImage-}; V=${V#bzimage-}; V=${V%.img}
  [ -n "$V" ] && [ "$V" != "$B" ] || continue
  [ -e "/boot/vmlinuz-$V" ] || ln -sf "$B" "/boot/vmlinuz-$V" 2>/dev/null || \
    cp -f "$K" "/boot/vmlinuz-$V"
done
for I in /boot/initramfs-*; do
  [ -f "$I" ] || continue
  B=$(basename "$I")
  V=$(echo "$B" | sed 's/^initramfs-//; s/\.img$//')
  [ -n "$V" ] && [ "$V" != "$B" ] || continue
  ls /boot/initrd.img-$V /boot/initramfs-$V.img >/dev/null 2>&1 && continue
  ln -sf "$B" "/boot/initrd.img-$V" 2>/dev/null || \
    cp -f "$I" "/boot/initrd.img-$V"
done
# Same pairing gap the other way: the clone can bring a versioned
# vmlinuz-* whose initrd never made it into /boot (squashfs /boot
# ships kernel only). Backfill initrd.img-<ver> from any ramdisk on
# disk so 10_linux still emits the entry.
for K in /boot/vmlinuz /boot/vmlinuz-*; do
  [ -f "$K" ] || continue
  V=${K#/boot/vmlinuz}; V=${V#-}
  [ -z "$V" ] && continue
  ls /boot/initrd.img-$V /boot/initramfs-$V.img /boot/initrd-$V* \
     /boot/initramfs-$V.img >/dev/null 2>&1 && continue
  # Only unversioned ramdisks are safe donors — pairing a vmlinuz-X
  # with initrd.img-Y (different version) boots a broken initramfs.
  I=$(ls /boot/initrd.img /boot/initrd /boot/initramfs.img /boot/initramfs 2>/dev/null | head -1)
  # cp -L dereferences symlink donors (Ubuntu's initrd.img ->
  # initrd.img-V); ln -f would hardlink the link inode into a
  # self-referential loop mkinitramfs cannot overwrite. When no
  # usable donor exists (live /boot kept only medium-pointing
  # symlinks — robolinux) synthesize the ramdisk now: update-grub
  # below emits the entry only when initrd.img-$V is already real.
  if [ -n "$I" ] && [ -e "$I" ]; then
    cp -fL "$I" "/boot/initrd.img-$V" 2>/dev/null || \
      rm -f "/boot/initrd.img-$V"
  else
    { command -v update-initramfs >/dev/null 2>&1 && \
      update-initramfs -c -k "$V" >/dev/null 2>&1; } || \
    { command -v mkinitramfs >/dev/null 2>&1 && \
      mkinitramfs -o "/boot/initrd.img-$V" "$V" >/dev/null 2>&1; } || true
  fi
done
# Slackware-live clones (slackel/slax/wifislax/porteus): the ISO
# initrd is the live union-mount ramdisk — borrowed or not, it can
# never boot bare ext4 (slackware's hunts LABEL=LIVE, porteus's
# re-mounts .xzm). Every Slackware userland ships /sbin/mkinitrd —
# build the real ramdisk from /lib/modules/<rel> and alias both
# halves into the vmlinuz-<rel>/initrd.img-<rel> pairing 10_linux
# globs, BEFORE update-grub snapshots /boot.
case "$OSNAME" in
  slackel|slax|wifislax|porteus)
    if command -v mkinitrd >/dev/null 2>&1 && \
       ! ls /boot/initrd.img-* >/dev/null 2>&1; then
      for m in /lib/modules/*/; do
        rel=$(basename "$m")
        # mkinitrd wants the kernel image under its release name —
        # expose the borrowed/union kernel as vmlinuz-<rel> first.
        if ! ls /boot/vmlinuz-$rel /boot/vmlinuz-huge-$rel \
             /boot/vmlinuz-generic-$rel >/dev/null 2>&1; then
          K=$(ls /boot/vmlinuz /boot/vmlinuz-* /boot/kernel* \
                /boot/bzImage* 2>/dev/null | head -1)
          [ -n "$K" ] && cp -fL "$K" "/boot/vmlinuz-$rel" 2>/dev/null || true
        fi
        mkinitrd -c -k "$rel" >/tmp/qp-ir.log 2>&1 || continue
        # mkinitrd emits /boot/initrd-<rel>.img (or initrd.img) —
        # normalize to the Debian-paired name 10_linux globs.
        NEW=$(ls -t /boot/initrd* 2>/dev/null | head -1)
        [ -n "$NEW" ] && [ "$NEW" != "/boot/initrd.img-$rel" ] && \
          cp -f "$NEW" "/boot/initrd.img-$rel" 2>/dev/null || true
        [ -e "/boot/vmlinuz-$rel" ] || \
          { K=$(ls /boot/vmlinuz /boot/vmlinuz-* 2>/dev/null | head -1); \
            [ -n "$K" ] && cp -fL "$K" "/boot/vmlinuz-$rel"; }
        break
      done
    fi
    ;;
  minios)
    # minios ships vmlinuz_<ver>/initrfs_<ver>.img — underscore names
    # match no grub glob, and the live initrfs is module-mount poison.
    # Pair kernel+ramdisk to /lib/modules/<rel> and regenerate the
    # initrd with the Debian tools the trixie userland carries.
    for m in /lib/modules/*/; do
      rel=$(basename "$m")
      K=$(ls /boot/vmlinuz /boot/vmlinuz-* /boot/vmlinuz_* /boot/kernel* \
            2>/dev/null | grep -v "vmlinuz-$rel" | head -1)
      [ -n "$K" ] && cp -fL "$K" "/boot/vmlinuz-$rel" 2>/dev/null || true
      { command -v update-initramfs >/dev/null 2>&1 && \
        update-initramfs -c -k "$rel" >/dev/null 2>&1; } || \
      { command -v mkinitramfs >/dev/null 2>&1 && \
        mkinitramfs -o "/boot/initrd.img-$rel" "$rel" >/dev/null 2>&1; } || true
      [ -e "/boot/initrd.img-$rel" ] && break
    done
    ;;
esac
# fedora defaults GRUB_ENABLE_BLSCFG=true: grub2-mkconfig then emits a
# config whose ONLY entry is "UEFI Firmware Settings" — the real boot
# entries are expected as BLS snippets under /boot/loader/entries that
# the flat live clone does not reliably carry (fedora-43 died here at
# nogrubentry with both kernels sitting in /boot). Force inline
# entries so the legacy boot config is self-contained; the key is
# absent or false already on non-BLS families, so this is inert there.
if [ -f /etc/default/grub ]; then
  sed -i 's/^GRUB_ENABLE_BLSCFG=.*/GRUB_ENABLE_BLSCFG=false/' /etc/default/grub
  grep -q '^GRUB_ENABLE_BLSCFG=' /etc/default/grub || \
    echo 'GRUB_ENABLE_BLSCFG=false' >> /etc/default/grub
fi
(update-grub 2>&1 || grub-mkconfig -o /boot/grub/grub.cfg 2>&1 || \
  grub2-mkconfig -o /boot/grub2/grub.cfg 2>&1 || \
  grub-mkconfig -o /boot/grub2/grub.cfg 2>&1) | tail -5 || true
# Immutable/OSTree families (deepin 25): grub-mkconfig delegates to
# deepin-immutable-grub-generate, which only writes entries for
# /ostree/deploy/* deployments — the flat clone carries /ostree/repo
# but no deployment, so generation dies with "no deploy dirs found"
# and grub.cfg never appears. The flat clone itself boots fine
# (probe-verified: direct kernel boot of the cloned disk reaches
# sshd end-to-end) — synthesize the entries statically instead of
# failing here. LABEL=livecloneroot is the deterministic label the
# pipeline formats the target with, so the root spec needs no
# device-name or UUID plumbing inside the chroot.
# The static fallback must fire not only when no cfg exists at all
# (deepin immutable) but also when generation produced a cfg with zero
# linux entries — fedora's blscfg-only output is structurally valid
# yet boots nothing, and overwriting it with working entries is
# strictly better than failing nogrubentry. Write both locations: the
# boot core reads /boot/grub on upstream-layout families but
# /boot/grub2 on fedora's patched grub2 — the unread copy is inert.
HASENT=
for CFG in /boot/grub/grub.cfg /boot/grub2/grub.cfg; do
  [ -s "$CFG" ] && \
    grep -qiE '^[[:space:]]*(linux|linuxefi|linux16)[[:space:]]+[^[:space:]]*(vmlinuz|bzimage|kernel|linux|image|zimage)' "$CFG" && \
    HASENT=1
done
if [ -z "$HASENT" ]; then
  mkdir -p /boot/grub /boot/grub2
  {
    echo 'set default=0'
    echo 'set timeout=5'
    # rescue kernels sort first alphabetically (vmlinuz-0-rescue-* on
    # fedora) but are the worst default — host-baked dracut images.
    # Real versioned kernels first, rescue copies last as a fallback.
    for K in $(ls /boot/vmlinuz-* 2>/dev/null | grep -v -- '-rescue' ; \
               ls /boot/vmlinuz-*rescue* 2>/dev/null); do
      [ -f "$K" ] || continue
      V=${K##*/vmlinuz-}
      INIR=
      for IC in "/boot/initrd.img-$V" "/boot/initramfs-$V.img"                 "/boot/initrd-$V" "/boot/initramfs-$V"; do
        [ -f "$IC" ] && { INIR=$IC; break; }
      done
      [ -n "$INIR" ] || continue
      echo "menuentry 'linux-$V' {"
      echo "  linux $K root=LABEL=livecloneroot rw console=ttyS0"
      echo "  initrd $INIR"
      echo '}'
    done
  } > /boot/grub/grub.cfg
  cp /boot/grub/grub.cfg /boot/grub2/grub.cfg 2>/dev/null || true
  [ -s /boot/grub/grub.cfg ] &&     echo "static grub.cfg synthesized — immutable/ostree fallback"
fi
[ -s /boot/grub/grub.cfg ] || [ -s /boot/grub2/grub.cfg ] || \
  { echo "${TM}FAIL__ nogrubcfg"; exit 1; }
# A non-empty grub.cfg can still lack a Linux entry — 10_linux emits
# nothing when no /boot/vmlinuz-* pairs with an initrd (the bare
# 'vmlinuz' borrow above), leaving only memtest86+ and parking the
# installed disk at the menu forever. Fail loudly here instead of
# dying silently at wait-ssh. memtest86+ entries use linux16 too, so
# match the kernel-ish path, not the command word.
GCFG=/boot/grub/grub.cfg; [ -s "$GCFG" ] || GCFG=/boot/grub2/grub.cfg
grep -qiE '^[[:space:]]*(linux|linuxefi|linux16)[[:space:]]+[^[:space:]]*(vmlinuz|bzimage|kernel|linux|image|zimage)' "$GCFG" || \
  { echo "${TM}FAIL__ nogrubentry"; exit 1; }
# Regenerate the initramfs — the clone carries the LIVE image's ramdisk
# whose hooks expect a cdrom/overlay, not a bare ext4 root (D24/D25
# class: a silent miss here turns into a wait-ssh timeout on a guest
# that can never boot). modular guests (slax/porteus/antiX) boot their
# own initrfs by design — same file is the installed boot path — so
# only the live-bound families fail loudly when no regen tool ran.
IRLOG=/tmp/qp-ir.log; : > "$IRLOG"; IR_OK=
IRM=/tmp/qp-ir-mark; touch "$IRM"
for t in "update-initramfs -u -k all" "dracut --regenerate-all --force" "mkinitcpio -P" "dracut -f"; do
  command -v "${t%% *}" >/dev/null 2>&1 || continue
  $t >>"$IRLOG" 2>&1 && { IR_OK=1; break; }
done
# mkinitcpio -P fails wholesale when ANY preset lacks its kernel file
# (cachyos ships linux/linux-cachyos/linux-cachyos-lts presets but the
# airootfs carries one kernel) — regenerate per present kernel instead.
if [ -z "$IR_OK" ] && command -v mkinitcpio >/dev/null 2>&1; then
  for k in /boot/vmlinuz-*; do
    [ -f "$k" ] || continue
    mkinitcpio -k "$k" -g "/boot/initramfs-${k##*/vmlinuz-}.img" \
      >>"$IRLOG" 2>&1 && IR_OK=1 && break
  done
fi
# Stale hook refs: mkinitcpio.conf.d can name hooks whose provider
# package never shipped in the clone (limine's btrfs-overlayfs on
# omarchy) — "Hook 'x' cannot be found" fails every preset. Strip
# unresolvable hook names from the mkinitcpio config and retry.
if [ -z "$IR_OK" ] && command -v mkinitcpio >/dev/null 2>&1 && \
   grep -q "cannot be found" "$IRLOG" 2>/dev/null; then
  for h in $(grep -o "Hook '[^']*' cannot be found" "$IRLOG" | \
            sed "s/.*'\\([^']*\\)'.*/\\1/" | sort -u | head -6); do
    for f in /etc/mkinitcpio.conf /etc/mkinitcpio.conf.d/*.conf \
             /etc/mkinitcpio.d/*.preset; do
      [ -f "$f" ] && sed -i -E \
        "s/(^|[^a-zA-Z0-9_-])${h}([^a-zA-Z0-9_-]|$)/\\1 \\2/g" \
        "$f" 2>/dev/null || true
    done
  done
  mkinitcpio -P >>"$IRLOG" 2>&1 && IR_OK=1
  if [ -z "$IR_OK" ]; then
    for k in /boot/vmlinuz-*; do
      [ -f "$k" ] || continue
      mkinitcpio -k "$k" -g "/boot/initramfs-${k##*/vmlinuz-}.img" \
        >>"$IRLOG" 2>&1 && IR_OK=1 && break
    done
  fi
fi
# Silent no-op guard: update-initramfs exits 0 while doing nothing
# when its read-only-media check fires — inside the chroot
# /proc/cmdline still carries the LIVE boot args (boot=casper/live),
# so lliurex-16.06 shipped the live ramdisk untouched and died at
# wait-ssh. A genuine regen leaves a fresh initrd* under the image
# roots; when nothing is newer than the marker, drive mkinitramfs
# per kernel — the low-level generator has no such guard.
if [ -n "$IR_OK" ] && command -v find >/dev/null 2>&1 && \
   ! find /boot /lib/modules /lib/initrd-image /usr/lib/initrd-image \
     -newer "$IRM" \( -name 'initrd*' -o -name 'initramfs*' -o -name 'initrfs*' \) \
     -print -quit 2>/dev/null | grep -q .; then
  IR_OK=
fi
if [ -z "$IR_OK" ] && command -v mkinitramfs >/dev/null 2>&1; then
  for k in /boot/vmlinuz-*; do
    [ -f "$k" ] || continue
    rel=${k##*/vmlinuz-}
    mkinitramfs -o "/boot/initrd.img-$rel" "$rel" >>"$IRLOG" 2>&1 \
      && IR_OK=1 && break
  done
fi
# Bare /boot/vmlinuz (no -suffix): recover the release from the
# modules dir the clone carried over.
if [ -z "$IR_OK" ] && command -v mkinitramfs >/dev/null 2>&1; then
  for m in /lib/modules/*/; do
    rel=$(basename "$m")
    mkinitramfs -o "/boot/initrd.img-$rel" "$rel" >>"$IRLOG" 2>&1 \
      && IR_OK=1 && break
  done
fi
# Slackware userlands ship /sbin/mkinitrd instead — it builds
# /boot/initrd-<rel>.img from /lib/modules/<rel> (slackware-live
# kernels carry -huge/-generic release suffixes).
if [ -z "$IR_OK" ] && command -v mkinitrd >/dev/null 2>&1; then
  for m in /lib/modules/*/; do
    rel=$(basename "$m")
    mkinitrd -c -k "$rel" >>"$IRLOG" 2>&1 && IR_OK=1 && break
  done
fi
tail -8 "$IRLOG" 2>/dev/null || true
`)
	fmt.Fprintf(b, "[ -n \"$IR_OK\" ] || [ \"%s\" = modular ] || \\\n  { echo \"${TM}FAIL__ noinitramfs\"; exit 1; }\n", fam)
	b.WriteString(`# grub.cfg was generated BEFORE the initramfs regen — when the
# pre-regen initrd.img-$V was absent or a dangling live-image symlink,
# 10_linux emitted the linux line with NO initrd stanza and the
# installed kernel boots bare: virtio_blk is a module, /dev/vda1 never
# appears, panic "Unable to mount root fs on unknown-block(0,0)"
# (vanillaos-22.10). Re-run grub config now that a real initrd exists.
if [ -n "$IR_OK" ]; then
  (update-grub 2>&1 || grub-mkconfig -o /boot/grub/grub.cfg 2>&1 || \
    grub2-mkconfig -o /boot/grub2/grub.cfg 2>&1 || \
    grub-mkconfig -o /boot/grub2/grub.cfg 2>&1) | tail -3 || true
fi
# The re-run can CLOBBER a working config: when the generator emits a
# blscfg-only or otherwise entry-less cfg it overwrites the static
# synthesis written before the regen — and now the regen-ed initrd is
# exactly what the static entries should pair with. Re-synthesize when
# entries are missing, same logic as the pre-regen pass.
HASENT=
for CFG in /boot/grub/grub.cfg /boot/grub2/grub.cfg; do
  [ -s "$CFG" ] && \
    grep -qiE '^[[:space:]]*(linux|linuxefi|linux16)[[:space:]]+[^[:space:]]*(vmlinuz|bzimage|kernel|linux|image|zimage)' "$CFG" && \
    HASENT=1
done
if [ -z "$HASENT" ]; then
  mkdir -p /boot/grub /boot/grub2
  {
    echo 'set default=0'
    echo 'set timeout=5'
    for K in $(ls /boot/vmlinuz-* 2>/dev/null | grep -v -- '-rescue' ; \
               ls /boot/vmlinuz-*rescue* 2>/dev/null); do
      [ -f "$K" ] || continue
      V=${K##*/vmlinuz-}
      INIR=
      for IC in "/boot/initrd.img-$V" "/boot/initramfs-$V.img"                 "/boot/initrd-$V" "/boot/initramfs-$V"; do
        [ -f "$IC" ] && { INIR=$IC; break; }
      done
      [ -n "$INIR" ] || continue
      echo "menuentry 'linux-$V' {"
      echo "  linux $K root=LABEL=livecloneroot rw console=ttyS0"
      echo "  initrd $INIR"
      echo '}'
    done
  } > /boot/grub/grub.cfg
  cp /boot/grub/grub.cfg /boot/grub2/grub.cfg 2>/dev/null || true
fi
sync
CHROOT

echo "__LIVECLONE_DONE__"
sync
umount /mnt/dst/dev/pts /mnt/dst/dev /mnt/dst/proc /mnt/dst/sys /mnt/dst 2>/dev/null || true
# PID1 shells have no systemd; sysrq is the reliable poweroff there,
# poweroff -f first for normal (archiso) boots.
poweroff -f 2>/dev/null || { echo 1 > /proc/sys/kernel/sysrq; echo o > /proc/sysrq-trigger; }
`)
}
