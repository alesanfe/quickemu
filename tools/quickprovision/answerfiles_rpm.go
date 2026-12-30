package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// --- Anaconda kickstart (fedora Server, alma, rocky, centos, oracle, tencentos) ---

// renderKickstart writes a minimal-but-complete anaconda answer file.
// The `poweroff` directive gives the same completion contract as the
// other providers: end of install is a qemu exit. The wheel group is
// the sudo mechanism across the RHEL family; the run user gets it
// plus NOPASSWD via %post.
// renderCombustion builds the MicroOS combustion script: `# combustion:
// network` is the documented flag that lets the dracut module bring the
// network up. The script runs inside transactional-update on first
// boot — /etc and /home are the mutable sides of the atomic system, so
// user/sshd/hostname changes persist without a snapshot reboot.
// renderAutoInst emits a drakx auto_inst.cfg.pl — a perl hashref.
// `useless_thing_accepted` is drakx's own flag that lets it continue
// past non-fatal cfg errors instead of dropping into the interactive
// wizard; `autoExitInstall` skips the end-of-install prompt and the
// postInstall shell hook powers the VM off for an observable exit.
func renderAutoInst(p *Profile, hash string, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	if host == "" {
		host = "mageia"
	}
	var sb strings.Builder
	sb.WriteString("#!/usr/bin/perl -cw\n$o = {\n")
	sb.WriteString(" 'useless_thing_accepted' => 1,\n 'autoExitInstall' => 1,\n 'isUpgrade' => 0,\n")
	// method => 'cdrom' mirrors --method=cdrom: stage2_phys_medium
	// then resolves drakx://media against the attached DVD. Without
	// it $o->{method} stays undef and urpm finds no media
	// ("no choosen media" at Choosing packages, seen on real KVM).
	sb.WriteString(" 'method' => 'cdrom',\n")
	// In auto_install drakx only pre-selects urpm media listed in
	// enabled_media — with the key absent every medium stays
	// temp_enabled-unset and enable_choosen_media ignores them all
	// (same "no choosen media" die). Names come from the DVD's
	// media_info/media.cfg `name=` fields.
	sb.WriteString(" 'enabled_media' => [ 'Core Release (Installer)', 'Nonfree Release (Installer)' ],\n 'supplmedia' => 0,\n")
	sb.WriteString(" 'interactiveSteps' => [],\n 'toDelete' => [],\n 'compssUsersChoice' => {},\n")
	fmt.Fprintf(&sb, " 'timezone' => { 'timezone' => 'UTC', 'UTC' => 1 },\n")
	fmt.Fprintf(&sb, " 'locale' => { 'lang' => 'en_US', 'langs' => { 'en_US' => 1 } },\n")
	fmt.Fprintf(&sb, " 'keyboard' => { 'KEYBOARD' => 'us', 'unsafe' => 1 },\n")
	sb.WriteString(" 'partitioning' => { 'auto_allocate' => 1, 'clearall' => 1 },\n")
	sb.WriteString(" 'authentication' => { 'shadow' => 1, 'blowfish' => 1 },\n")
	// Network: the legacy 'netc' answer keys are almost entirely
	// dropped by drakx's translator (any.pm %netc_translation only
	// maps DNS/domain keys; the rest of netc is deleted), and the
	// easy_dhcp fallback lives in the INTERACTIVE configureNetwork
	// override — auto_install never reaches it. Real KVM result: zero
	// ifcfg-* files → installed system had no network at all. Give
	// $o->{net} directly (same shape easy_dhcp produces); the
	// Networking step's configure_network then writes ifcfg-eth0 and
	// write_network_conf/write_hostname consume network.* — without
	// network.HOSTNAME the installed /etc/hostname stayed "localhost"
	// (real KVM disk autopsy).
	fmt.Fprintf(&sb, " 'net' => { 'network' => { 'HOSTNAME' => '%s' }, 'ifcfg' => { 'eth0' => { 'DEVICE' => 'eth0', 'BOOTPROTO' => 'dhcp', 'NETMASK' => '255.255.255.0', 'ONBOOT' => 'yes' } } },\n", host)
	fmt.Fprintf(&sb, " 'hostname' => '%s',\n", host)
	fmt.Fprintf(&sb, " 'superuser' => { 'name' => 'root', 'pw' => '%s', 'shell' => '/bin/bash', 'home' => '/root', 'realname' => 'root', 'icon' => 'default' },\n", hash)
	fmt.Fprintf(&sb, " 'users' => [ { 'name' => '%s', 'pw' => '%s', 'shell' => '/bin/bash', 'home' => '/home/%s', 'realname' => '%s', 'icon' => 'default', 'groups' => [] } ],\n", user, hash, user, user)
	// networkmanager is mandatory, not cosmetic: the minimal package
	// set leaves the guest with systemd-networkd units but NOTHING
	// enabled and no NetworkManager — drakx's ifcfg-eth0 is then dead
	// config (real KVM: installed system had zero network, hostfwd
	// port timed out forever). NM's ifcfg-rh plugin is exactly what
	// drakx's 'net.ifcfg' answer was written for.
	sb.WriteString(" 'default_packages' => [ 'basesystem', 'kernel-server-latest', 'openssh-server', 'sudo', 'qemu-guest-agent', 'networkmanager' ],\n")
	// security=0: levels >=1 make drakx write firewall_ports and
	// drakfirewall then drops inbound ssh (seen on real KVM — hostfwd
	// connected but no SSH banner ever arrived). These are throwaway
	// slirp automation guests; no perimeter to defend.
	sb.WriteString(" 'services' => [ 'sshd' ],\n 'security' => 0,\n 'mkbootdisk' => 0,\n 'X' => { 'disabled' => 1 },\n")
	// postInstall runs as `chroot /mnt bash -c` (steps.pm exitInstall)
	// — paths are already install-root-relative. drakx 'users' entries
	// have no authorized_keys support anywhere in stage2, so the run
	// key + profile keys are dropped here; sshd is enabled via a
	// wants-symlink since systemctl has no manager inside the chroot.
	// set -x + a marker file make a silent chroot failure visible on
	// the serial log and on the sealed disk (real KVM: an earlier
	// postInstall produced zero traces — no .ssh, no sudoers, and the
	// sshd wants-symlink ctime stayed at the drakx services step).
	var keyLines strings.Builder
	for _, k := range keys {
		if k = strings.TrimSpace(k); k != "" {
			fmt.Fprintf(&keyLines, "echo \"%s\" >> /home/%s/.ssh/authorized_keys; ", k, user)
		}
	}
	// poweroff inside the chroot hits systemd's "Running in chroot,
	// ignoring request" — bare `poweroff` is a no-op there (seen on
	// real KVM: Exit step completed, VM kept running). poweroff -f
	// tries the forced path first; the perl reboot(2) syscall is the
	// deterministic fallback (RB_POWER_OFF=0x4321fedc, magic2
	// 0x28121969=672274793, nr 169 on x86_64) and needs no init.
	// The grub.cfg sed pins net.ifnames=0 (drakx only propagates
	// console= from /proc/cmdline, never net.ifnames — without it the
	// installed NIC is enp1s0 and ifcfg-eth0 matches nothing) and
	// console=ttyS0 as a belt to the drakx propagation suspenders.
	// serial-getty@ttyS0 gives a login prompt on the serial console.
	post := "set -x; " +
		"echo QP-POSTINSTALL-RAN > /postinstall.ran; " +
		"mkdir -p /home/" + user + "/.ssh /etc/sudoers.d /etc/systemd/system/getty.target.wants && " +
		"chmod 700 /home/" + user + "/.ssh && " +
		keyLines.String() +
		"touch /home/" + user + "/.ssh/authorized_keys && " +
		"chown -R " + user + ":" + user + " /home/" + user + "/.ssh && " +
		"chmod 600 /home/" + user + "/.ssh/authorized_keys && " +
		"echo \"" + user + " ALL=(ALL) NOPASSWD:ALL\" > /etc/sudoers.d/" + user + " && " +
		"chmod 440 /etc/sudoers.d/" + user + "; " +
		"ln -sf /usr/lib/systemd/system/sshd.service /etc/systemd/system/multi-user.target.wants/sshd.service 2>/dev/null; " +
		"ln -sf /usr/lib/systemd/system/serial-getty@.service /etc/systemd/system/getty.target.wants/serial-getty@ttyS0.service 2>/dev/null; " +
		// NM belt: the rpm scriptlet should enable it, but if the
		// wants-symlink never landed the guest boots with no network
		// at all (nothing else reads ifcfg-* on this image).
		"ln -sf /usr/lib/systemd/system/NetworkManager.service /etc/systemd/system/multi-user.target.wants/NetworkManager.service 2>/dev/null; " +
		// sshd needs /run/sshd (privsep) which is tmpfs — the openssh
		// RPM ships no tmpfiles.d entry, so create it via tmpfiles.
		"mkdir -p /etc/tmpfiles.d && echo \"d /run/sshd 0755 root root -\" > /etc/tmpfiles.d/sshd-qp.conf; " +
		// First-boot diagnostics to the serial console: this image
		// has shown three distinct silent failures already (no
		// network manager, dead sshd-keygen units, lost postInstall
		// writes). A oneshot dumping state ~15s after multi-user
		// turns the next failure into readable serial.log lines
		// instead of another blind reinstall cycle.
		"mkdir -p /usr/local/sbin && " +
		"printf \"%s\\n\" \"#!/bin/sh\" \"sleep 15\" \"echo ===QP-BOOTDIAG===\" \"{\" \"ip -br addr\" \"ip route\" \"systemctl --failed --no-pager\" \"systemctl status sshd.service --no-pager | head -25\" \"journalctl -b --no-pager | grep -i sshd | tail -40\" \"journalctl -b --no-pager | grep -i fail | tail -30\" \"} > /dev/console 2>&1\" > /usr/local/sbin/qp-bootdiag.sh && chmod 755 /usr/local/sbin/qp-bootdiag.sh && " +
		"printf \"%s\\n\" \"[Unit]\" \"Description=QP boot diagnostics\" \"After=network-online.target\" \"Wants=network-online.target\" \"\" \"[Service]\" \"Type=oneshot\" \"ExecStart=/usr/local/sbin/qp-bootdiag.sh\" \"\" \"[Install]\" \"WantedBy=multi-user.target\" > /etc/systemd/system/qp-bootdiag.service && " +
		"ln -sf /etc/systemd/system/qp-bootdiag.service /etc/systemd/system/multi-user.target.wants/qp-bootdiag.service; " +
		"sed -i \"s/ audit=0/ audit=0 net.ifnames=0 console=ttyS0/\" /boot/grub2/grub.cfg 2>/dev/null; " +
		// Persistent journal: /var/log/journal must exist with the
		// right mode or journald stays volatile and every boot log —
		// including sshd-keygen failures — dies with /run (real KVM:
		// disk autopsy found an empty journal dir).
		"mkdir -p /var/log/journal && chmod 2755 /var/log/journal; " +
		// sshd-keygen@*.service failed on real KVM (host keys never
		// generated → sshd.service exited, wait-ssh timed out). The
		// likely cause is early-boot entropy starvation timing the
		// oneshot units out — pre-generate the keys here where the
		// pool is already warm; sshd.service only Wants the keygen
		// target, so existing keys are enough.
		"timeout 120 /usr/bin/ssh-keygen -A >/dev/null 2>&1; " +
		// /etc/hosts gets a hostname alias — drakx only writes
		// /etc/hostname via network.HOSTNAME and leaves hosts at the
		// localhost-only default.
		"grep -q \" " + host + "\" /etc/hosts 2>/dev/null || echo \"127.0.1.1 " + host + "\" >> /etc/hosts; " +
		// sync BEFORE the power cut: the perl reboot(2) syscall below
		// reaches kernel_power_off without a filesystem sync, and
		// virtio-blk shutdown does not flush the page cache — every
		// write this hook just made (authorized_keys, sudoers, ssh
		// host keys, the grub.cfg sed, /var/log/journal) was still
		// dirty and silently vanished. Disk autopsy of the installed
		// image showed /postinstall.ran absent and drakx's own
		// post-hook writes (report.bug, package_list.pl) missing too,
		// while older install-time writes survived. sync(2) is global
		// — it covers /mnt even from inside the chroot.
		"sync; sleep 2; sync; " +
		"poweroff -f 2>/dev/null; " +
		"perl -e \"syscall(169,0xfee1dead,672274793,0x4321fedc,0)\" 2>/dev/null; " +
		"poweroff 2>/dev/null"
	fmt.Fprintf(&sb, " 'postInstall' => '%s',\n", post)
	// Canary for the non-chroot hook: if this marker never reaches the
	// serial log, drakx never dispatched postInstall at all and the
	// chroot theory is wrong.
	sb.WriteString(" 'postInstallNonRooted' => 'echo QP-POSTINSTALL-NONROOTED >&2',\n")
	sb.WriteString("};\n")
	return sb.String()
}

func renderCombustion(p *Profile, hash string, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	if host == "" {
		host = "microos"
	}
	var sb strings.Builder
	// Every step is guarded — combustion aborts the boot into dracut
	// emergency when the script exits non-zero, so nothing here may
	// fail (no set -e, || true everywhere, exit 0 at the end).
	sb.WriteString("#!/bin/sh\n# combustion: network\n")
	fmt.Fprintf(&sb, "hostnamectl set-hostname %s 2>/dev/null || echo '%s' > /etc/hostname || true\n", host, host)
	fmt.Fprintf(&sb, "useradd -m -G wheel -s /bin/bash %s 2>/dev/null || true\n", user)
	fmt.Fprintf(&sb, "echo '%s:%s' | chpasswd -e 2>/dev/null || true\n", user, hash)
	sb.WriteString("mkdir -p /etc/sudoers.d\necho 'wheel ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/wheel 2>/dev/null || true\nchmod 440 /etc/sudoers.d/wheel 2>/dev/null || true\n")
	fmt.Fprintf(&sb, "mkdir -p -m700 /home/%s/.ssh 2>/dev/null || true\n", user)
	for _, k := range keys {
		if k = strings.TrimSpace(k); k != "" {
			fmt.Fprintf(&sb, "echo '%s' >> /home/%s/.ssh/authorized_keys 2>/dev/null || true\n", k, user)
		}
	}
	fmt.Fprintf(&sb, "chown -R %s /home/%s/.ssh 2>/dev/null || true\nchmod 700 /home/%s/.ssh 2>/dev/null || true\nchmod 600 /home/%s/.ssh/authorized_keys 2>/dev/null || true\n", user, user, user, user)
	sb.WriteString("systemctl enable sshd.service 2>/dev/null || true\nexit 0\n")
	return sb.String()
}

// kickstartNetinst decides whether the installer ISO lacks an
// on-media package repo, in which case the kickstart must omit the
// source command and let anaconda pick the product's remote mirror.
// Three signals, strongest evidence wins:
//
//  1. OS name — products whose only installer ISO is repo-less
//     (ovirt-node's el8/el9 spin, ultramarine's live squashfs,
//     springdale's single netinst media).
//  2. Edition name — explicit media-type editions the catalog
//     declares (boot/netinst/netboot/network/everything/netinstall).
//     "minimal" is deliberately absent: minimal ISOs DO carry a
//     local repo (BaseOS+Minimal variants) — they are handled by
//     kickstartMirrorRepos supplements instead.
//  3. ISO basename — the ground truth when the profile carries no
//     edition (springdale editions=[] hardcodes "netinst" into the
//     URL; openeuler's netinst media names itself in the filename).
func kickstartNetinst(p *Profile, isoBase string) bool {
	switch p.System.OS {
	case "ovirt-node", "ultramarine", "springdale":
		return true
	}
	switch strings.ToLower(p.System.Edition) {
	case "boot", "netinst", "netboot", "network", "everything",
		"netinstall":
		return true
	}
	base := strings.ToLower(isoBase)
	// "everything"/"minimal" are deliberately absent: Fedora
	// Everything is a full ~20GB media and most minimal ISOs carry a
	// local repo — treating either as netinst would break them.
	// Declared editions still cover "everything" via the check above.
	// The exception is per-OS: anolis and eurolinux "minimal" media
	// are repo-less netinst spins (their source spoke dies with
	// cdrom — verified on the anolis-latest minimal abort).
	for _, tok := range []string{
		"netinst", "netboot", "netinstall",
	} {
		if strings.Contains(base, tok) {
			return true
		}
	}
	if p.System.OS == "anolis" || p.System.OS == "eurolinux" {
		if strings.Contains(base, "minimal") ||
			strings.EqualFold(p.System.Edition, "minimal") {
			return true
		}
	}
	return false
}

// kickstartMinimalMedia reports whether the installer ISO is a
// "minimal" media — small local repo (BaseOS+Minimal variants) that
// lacks parts of AppStream such as qemu-guest-agent. Detected by
// edition name or ISO basename token.
func kickstartMinimalMedia(p *Profile, isoBase string) bool {
	if strings.EqualFold(p.System.Edition, "minimal") {
		return true
	}
	return strings.Contains(strings.ToLower(isoBase), "minimal")
}

// mirrorRepo is one `repo --name/--baseurl` supplement line.
type mirrorRepo struct {
	name string
	url  string
}

// kickstartMirrorRepos returns the public mirror repos that supplement
// a minimal installer's incomplete local repo. Only products whose
// minimal media is known to miss AppStream packages get entries —
// the lines are additive fallback sources (anaconda resolves missing
// packages from them while preferring on-media content), so distros
// with complete minimal media are unaffected by their absence.
func kickstartMirrorRepos(p *Profile, isoBase string) []mirrorRepo {
	if !kickstartMinimalMedia(p, isoBase) {
		return nil
	}
	rel := isoVersion(isoBase)
	if rel == "" {
		rel = isoMajor(isoBase)
	}
	arch := ksRepoArch(p)
	switch p.System.OS {
	case "rockylinux", "alma":
		// Rocky/Alma repo trees are keyed by major version only.
		major := strings.SplitN(rel, ".", 2)[0]
		if major == "" {
			return nil
		}
		var base string
		if p.System.OS == "alma" {
			base = "https://repo.almalinux.org/almalinux/" + major + "/"
		} else {
			base = "https://dl.rockylinux.org/pub/rocky/" + major + "/"
		}
		return []mirrorRepo{
			{p.System.OS + "-baseos", base + "BaseOS/" + arch + "/os/"},
			{p.System.OS + "-appstream", base + "AppStream/" + arch + "/os/"},
		}
	case "tencentos":
		if rel == "" {
			return nil
		}
		base := "https://mirrors.cloud.tencent.com/tencentos/" + rel + "/"
		return []mirrorRepo{
			{"tencentos-baseos", base + "BaseOS/" + arch + "/os/"},
			{"tencentos-appstream", base + "AppStream/" + arch + "/os/"},
		}
	case "opencloudos":
		if rel == "" {
			return nil
		}
		base := "https://mirrors.tencent.com/opencloudos/" + rel + "/"
		return []mirrorRepo{
			{"opencloudos-baseos", base + "BaseOS/" + arch + "/os/"},
			{"opencloudos-appstream", base + "AppStream/" + arch + "/os/"},
		}
	}
	return nil
}

// qubesFedoraBase maps a Qubes release to the Fedora Everything
// metalink its dom0 is built on — the Qubes media repo carries
// openssh/sudo/curl but NO openssh-server/qemu-guest-agent (verified
// against the on-ISO primary repodata), so kickstart needs the
// matching fedora repo for the provision toolset. A metalink beats
// a mirror-redirect baseurl: dnf receives the full mirror list and
// fails over itself when one stalls — a single redirected baseurl
// wedged the install for 20min on a dead mirror with zero disk I/O.
// Unknown releases return "".
func qubesFedoraBase(release string) string {
	fc := map[string]string{
		"4.3": "41",
		"4.2": "37",
		"4.1": "32",
		"4.0": "25",
	}[isoMajor(release)]
	if fc == "" {
		// "latest" tracks the newest line — treat unknowns as fc41.
		if release == "latest" || release == "" {
			fc = "41"
		}
	}
	if fc == "" {
		return ""
	}
	return "https://mirrors.fedoraproject.org/metalink?repo=fedora-" +
		fc + "&arch=x86_64"
}

// isoVersion extracts the first X.Y version token from an installer
// ISO basename ("Rocky-10.1-x86_64-minimal.iso" → "10.1",
// "TencentOS-Server-4.4-20260625.4-x86_64-minimal.iso" → "4.4").
func isoVersion(isoBase string) string {
	return regexp.MustCompile(`(\d+\.\d+)`).FindString(isoBase)
}

// isoMajor extracts a bare major version when the basename carries
// no minor ("AlmaLinux-10-x86_64-minimal.iso" → "10").
func isoMajor(isoBase string) string {
	return regexp.MustCompile(`(\d+)`).FindString(isoBase)
}

// ksRepoArch spells the profile arch the way the RPM mirrors lay
// their trees out — aarch64 for arm64 guests, x86_64 otherwise.
// Repo paths below were validated on x86_64 mirrors; the arm64
// anaconda cases (alma-*/centos-stream-*-arm64) need the same
// trees under their own arch dir or url= hands them x86 packages.
func ksRepoArch(p *Profile) string {
	if p.System.Arch == "arm64" || p.System.Arch == "aarch64" {
		return "aarch64"
	}
	return "x86_64"
}

// netinstSourceURL builds the anaconda `url` source for netinst
// products whose ISO carries no usable .treeinfo mirrorlist —
// anaconda then has no discovery path and needs the install tree
// spelled out. "" when the ISO basename yields no version.
func netinstSourceURL(os, isoBase string) string {
	switch os {
	case "springdale":
		// Public repo tree with .treeinfo covering the
		// AppStream+BaseOS+Updates_* variants.
		if rel := isoVersion(isoBase); rel != "" {
			return "http://springdale.princeton.edu/data/springdale/" +
				rel + "/x86_64/os/"
		}
	case "openeuler":
		// repo.openeuler.org mirrors the full install tree under
		// OS/<arch>/; the release token ("24.03-LTS-SP2") is parsed
		// from the ISO name, falling back to the bare LTS dir.
		rel := regexp.MustCompile(`(\d{2}\.\d{2}-LTS-SP\d+)`).
			FindString(isoBase)
		if rel == "" {
			rel = regexp.MustCompile(`(\d{2}\.\d{2}-LTS)`).
				FindString(isoBase)
		}
		if rel != "" {
			return "https://repo.openeuler.org/openEuler-" + rel +
				"/OS/x86_64/"
		}
	}
	return ""
}

func renderKickstart(p *Profile, hash string, keys []string) string {
	return renderKickstartISO(p, hash, keys, "")
}

// renderKickstartISO is renderKickstart with the installer ISO's
// basename — the ground truth for the cdrom-vs-mirror decision when
// the profile's edition is empty or generic (springdale ships a
// single netinst ISO; rocky/alma/anolis "minimal" ISOs are netinst
// too, and the filename carries the token the edition name lacks).
func renderKickstartISO(p *Profile, hash string, keys []string, isoBase string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	lang := p.Locale.Lang
	if lang == "" {
		lang = "en_US.UTF-8"
	}
	kbd := p.Locale.Keyboard
	if kbd == "" {
		kbd = "us"
	}
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	var sb strings.Builder
	sb.WriteString("text\n")
	fmt.Fprintf(&sb, "lang %s\nkeyboard %s\ntimezone %s --utc\n", lang, kbd, tz)
	fmt.Fprintf(&sb, "network --bootproto=dhcp --device=link --activate --hostname=%s\n", host)
	// `cdrom` sources packages from the media — full DVDs and
	// minimal ISOs (which carry a small local repo) use it. Repo-less
	// netinst media and products like ovirt-node/ultramarine/
	// springdale omit the source command so anaconda falls back to
	// the product's default remote mirror — or, for springdale whose
	// ISO lacks .treeinfo entirely, an explicit url= source.
	// kickstartNetinst weighs OS name, edition and ISO basename.
	netinst := kickstartNetinst(p, isoBase)
	switch {
	case !netinst:
		sb.WriteString("cdrom\n")
		// Minimal ISOs carry a local repo but an incomplete one —
		// AppStream packages like qemu-guest-agent are absent and
		// anaconda aborts on the missing package. Mirror repos fill
		// the gap; they serve the same product's repos, so version
		// skew against on-media content is a non-issue.
		for _, r := range kickstartMirrorRepos(p, isoBase) {
			fmt.Fprintf(&sb, "repo --name=%s --baseurl=%s\n",
				r.name, r.url)
		}
		if p.System.OS == "koozali" || p.System.OS == "issabel" {
			// SME Server's appliance media repo carries appliance
			// groups only — no NetworkManager, so anaconda aborts on
			// "missing packages". The product itself is EL8 on Rocky
			// repos; the public Rocky 8 tree resolves the generic
			// package set while cdrom keeps appliance content.
			// Issabel 5 is the same class (anaconda
			// 33.16.10.5-1.el8.rocky): its media repo lacks
			// qemu-guest-agent and the install aborts on
			// "missing packages: qemu-guest-agent".
			for _, r := range []mirrorRepo{
				{p.System.OS + "-baseos", "https://dl.rockylinux.org/pub/rocky/8/BaseOS/x86_64/os/"},
				{p.System.OS + "-appstream", "https://dl.rockylinux.org/pub/rocky/8/AppStream/x86_64/os/"},
			} {
				fmt.Fprintf(&sb, "repo --name=%s --baseurl=%s\n",
					r.name, r.url)
			}
		}
		if p.System.OS == "freepbx" && (p.System.Release == "15" || p.System.Release == "16") {
			// FreePBX 15/16 distro is CentOS 7 — EOL, so its media
			// repo predates qemu-guest-agent splits and anaconda
			// can abort on "missing packages" the same way issabel
			// did. vault.centos.org keeps the 7.9 tree; the single
			// os/ repo carries Base+the guest toolset.
			sb.WriteString("repo --name=centos7-vault --baseurl=https://vault.centos.org/7.9.2009/os/x86_64/\n")
		}
	case p.System.OS == "alma" || p.System.OS == "rockylinux":
		// Boot/netinst media: with no source command anaconda falls
		// back to its default-mirror discovery — alma-10 boot media
		// resolves it, but alma-8.10/9 boot ISOs fail the source
		// spoke outright ("Error setting up software source"). The
		// spoke needs a real source command — `repo` lines are only
		// supplements and never satisfy it (alma-9-boot aborted with
		// repo lines present). url= at the BaseOS tree + AppStream
		// repo is the deterministic shape.
		rel := isoVersion(isoBase)
		if rel == "" {
			rel = isoMajor(isoBase)
		}
		if major := strings.SplitN(rel, ".", 2)[0]; major != "" {
			base := "https://repo.almalinux.org/almalinux/" + major + "/"
			if p.System.OS == "rockylinux" {
				base = "https://dl.rockylinux.org/pub/rocky/" + major + "/"
			}
			arch := ksRepoArch(p)
			fmt.Fprintf(&sb, "url --url=%sBaseOS/%s/os/\n", base, arch)
			fmt.Fprintf(&sb, "repo --name=%s-appstream --baseurl=%sAppStream/%s/os/\n",
				p.System.OS, base, arch)
		}
	case p.System.OS == "springdale":
		// springdale.princeton.edu serves a COMPOSE tree: os/ carries
		// a .treeinfo pointing at per-variant repos below it — a
		// proper install tree, so url= works directly (verified:
		// .treeinfo 200 at .../9/x86_64/os/). Bare repo= lines never
		// satisfied the source spoke (springdale aborted on it).
		if rel := isoVersion(isoBase); rel != "" {
			fmt.Fprintf(&sb, "url --url=http://springdale.princeton.edu/data/springdale/%s/x86_64/os/\n", rel)
		} else if major := isoMajor(isoBase); major != "" {
			fmt.Fprintf(&sb, "url --url=http://springdale.princeton.edu/data/springdale/%s/x86_64/os/\n", major)
		}
	case p.System.OS == "openeuler":
		// These netinst ISOs ship no usable .treeinfo mirrorlist,
		// so anaconda cannot discover the mirror itself — point
		// url= at the product's public install tree.
		if u := netinstSourceURL(p.System.OS, isoBase); u != "" {
			fmt.Fprintf(&sb, "url --url=%s\n", u)
		}
	case p.System.OS == "ovirt-node":
		// The node-ng ISO's .treeinfo carries images only — no repo
		// hints at all — so anaconda has zero discovery path and dies
		// on "Error setting up software source". The guest is
		// CentOS Stream 9 + the oVirt 4.5 engine repo. url= needs a
		// concrete tree (mirror.centos.org serves it); the extra
		// repos keep metalink failover for the payload.
		sb.WriteString("url --url=https://mirror.stream.centos.org/9-stream/BaseOS/x86_64/os/\n")
		for _, r := range []struct{ name, metalink string }{
			{"appstream", "https://mirrors.centos.org/metalink?repo=centos-appstream-9-stream&arch=x86_64&protocol=https"},
			{"ovirt", "https://resources.ovirt.org/pub/ovirt-4.5/rpm/el9/"},
		} {
			if strings.HasPrefix(r.metalink, "https://mirrors.centos.org") {
				fmt.Fprintf(&sb, "repo --name=%s --metalink=%s\n", r.name, r.metalink)
			} else {
				fmt.Fprintf(&sb, "repo --name=%s --baseurl=%s\n", r.name, r.metalink)
			}
		}
	case p.System.OS == "anolis":
		// AnolisOS netinst media (boot + minimal variants) ship no
		// usable mirrorlist — the source spoke dies without an
		// explicit tree. Layout differs per line: 8.x splits
		// BaseOS/AppStream, while 7.x/23.x serve one flat repo under
		// os/x86_64/os/ (repodata verified on mirrors.openanolis.cn).
		rel := isoVersion(isoBase)
		if rel == "" {
			rel = isoMajor(isoBase)
		}
		if rel != "" {
			base := "https://mirrors.openanolis.cn/anolis/" + rel + "/"
			arch := ksRepoArch(p)
			if strings.HasPrefix(rel, "8.") {
				fmt.Fprintf(&sb, "url --url=%sBaseOS/%s/os/\n", base, arch)
				fmt.Fprintf(&sb, "repo --name=anolis-appstream --baseurl=%sAppStream/%s/os/\n", base, arch)
			} else {
				fmt.Fprintf(&sb, "url --url=%sos/%s/os/\n", base, arch)
			}
		}
	case p.System.OS == "eurolinux":
		// EuroLinux netinst/minimal media carry no on-media repo —
		// the source spoke dies ("Installation source"). The public
		// CDN layout is documented: server/<major>/<arch>/<Repo>/os.
		rel := isoVersion(isoBase)
		if rel == "" {
			rel = isoMajor(isoBase)
		}
		if major := strings.SplitN(rel, ".", 2)[0]; major != "" {
			base := "https://fbi.cdn.euro-linux.com/dist/eurolinux/server/" +
				major + "/" + ksRepoArch(p) + "/"
			fmt.Fprintf(&sb, "url --url=%sBaseOS/os\n", base)
			fmt.Fprintf(&sb, "repo --name=eurolinux-appstream --baseurl=%sAppStream/os\n", base)
		}
	case p.System.OS == "koozali" || p.System.OS == "issabel":
		// The netinstall editions of these EL8 appliances carry no
		// usable media repo, so the cdrom-source kickstart shape
		// can't apply — the source spoke dies. Point url= at the
		// Rocky 8 tree they are rebuilt on (same repos the cdrom
		// branch supplements with).
		sb.WriteString("url --url=https://dl.rockylinux.org/pub/rocky/8/BaseOS/x86_64/os/\n")
		sb.WriteString("repo --name=rocky8-appstream --baseurl=https://dl.rockylinux.org/pub/rocky/8/AppStream/x86_64/os/\n")
	}
	switch p.System.OS {
	case "qubes":
		// Qubes' anaconda fork refuses --type=plain and autopart
		// --type=thinp inherits LUKS with no passphrase path on
		// cmdline (serial prompt that never answers). Emit their
		// documented explicit thin-pool layout instead — no
		// --encrypted flags anywhere.
		sb.WriteString("zerombr\nclearpart --all --initlabel --drives=vda\n" +
			"part /boot/efi --fstype=efi --ondisk=vda --size=600\n" +
			"part /boot --fstype=ext4 --ondisk=vda --size=1024\n" +
			"part pv.01 --fstype=lvmpv --ondisk=vda --size=1 --grow\n" +
			"volgroup qubes_dom0 pv.01 --reserved-percent=20\n" +
			"logvol swap --vgname=qubes_dom0 --size=4096 --name=swap\n" +
			"logvol none --vgname=qubes_dom0 --size=20480 --thinpool --name=root-pool\n" +
			"logvol / --vgname=qubes_dom0 --size=1024 --grow --thin --poolname=root-pool --name=root\n")
		// The Qubes media repo lacks openssh-server/qemu-guest-agent —
		// dom0 is fedora-based, so its matching Everything repo fills
		// the gap (anaconda fetched ks.cfg over http; net stays up).
		// --metalink: per-request redirect baseurls pinned the install
		// to one mirror; a stalled mirror produced 20min of zero disk
		// I/O while dnf waited. Metalink hands dnf the mirror list.
		if u := qubesFedoraBase(p.System.Release); u != "" {
			fmt.Fprintf(&sb, "repo --name=fedora-everything --metalink=%s\n", u)
		}
	default:
		sb.WriteString("zerombr\nclearpart --all --initlabel\nautopart --type=plain\n")
	}
	sb.WriteString("bootloader --location=mbr\n")
	sb.WriteString("rootpw --lock\n")
	fmt.Fprintf(&sb, "user --name=%s --password=%s --iscrypted --groups=wheel\n", user, hash)
	// SSH keys ride %post, not the sshkey directive: every sshkey
	// line re-declares the user and pykickstart warns "ssh user
	// already defined" per extra line — harmless on new anaconda,
	// fatal on old trees (nethserver's F22 pykickstart crashes inside
	// the warning path with AttributeError: 'F22_SshKeyData' object
	// has no attribute 'name').
	sb.WriteString("selinux --permissive\n") // qemu-guest-agent + NOPASSWD sudo stay simple
	sb.WriteString("firewall --service=ssh\n")
	// --enabled takes a comma-separated list; a space-joined string is
	// parsed as ONE service name and anaconda aborts with
	// "Error enabling service sshd qemu-guest-agent" (seen on the
	// Everything netinst).
	// eurolinux repos ship no qemu-guest-agent — anaconda aborts the
	// whole install on "missing packages" otherwise (seen on the
	// eurolinux-9-minimal run).
	noQGA := p.System.OS == "eurolinux"
	if p.System.OS == "koozali" || noQGA {
		sb.WriteString("services --enabled=sshd\n")
	} else {
		sb.WriteString("services --enabled=sshd,qemu-guest-agent\n")
	}
	sb.WriteString("poweroff\n")
	if p.System.OS == "koozali" {
		// SME Server ships appliance groups only — comps.xml has no @core,
		// so anaconda aborts with "missing groups or modules: @core".
		// --nocore + an explicit EL8 base set instead.
		sb.WriteString("%packages --nocore\n" +
			"kernel\nkernel-core\nkernel-modules\n" +
			"systemd\nbash\ncoreutils\nfilesystem\nxfsprogs\nsetup\n" +
			"NetworkManager\nopenssh-server\nsudo\ncurl\n" +
			"grub2-tools\ngrub2-tools-extra\ngrub2-efi-x64\n%end\n")
	} else if p.System.OS == "qubes" {
		// No @core comps group on Qubes media; the named set resolves
		// against the fedora-everything repo declared above.
		sb.WriteString("%packages\nopenssh-server\nsudo\nqemu-guest-agent\ncurl\n%end\n")
	} else if noQGA {
		sb.WriteString("%packages\n@core\nopenssh-server\nsudo\ncurl\n%end\n")
	} else {
		sb.WriteString("%packages\n@core\nopenssh-server\nsudo\nqemu-guest-agent\ncurl\n%end\n")
	}
	// The live-anaconda image can mount the target at either
	// /mnt/sysimage or /mnt/sysroot depending on the anaconda build
	// (ultramarine proved both) — probe. The BLS loop also pins
	// console=ttyS0 into the installed loader entries: every kickstart
	// consumer is Fedora-family (BLS), so the serial console survives
	// the install instead of going silent on the second boot.
	// SSH authorized_keys lands here too — see the sshkey note above.
	sshPost := ""
	if len(keys) > 0 {
		var kb strings.Builder
		for _, k := range keys {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			kb.WriteString("'" + strings.ReplaceAll(k, "'", `'\''`) + "' ")
		}
		if kb.Len() > 0 {
			sshPost = fmt.Sprintf(
				"mkdir -p $T/home/%[1]s/.ssh\n"+
					"printf '%%s\\n' %s > $T/home/%[1]s/.ssh/authorized_keys\n"+
					"chmod 700 $T/home/%[1]s/.ssh\n"+
					"chmod 600 $T/home/%[1]s/.ssh/authorized_keys\n"+
					// nochroot runs in the installer env where the new
					// user does not resolve — chown dev:dev fails and
					// root:root 0700 on .ssh makes sshd's unprivileged
					// authorized_keys read EACCES (seen on alma-10.3:
					// "Could not open authorized keys: Permission
					// denied"). Resolve uid:gid numerically from the
					// target's passwd instead.
					"_uid=$(awk -F: -v u=%[1]s '$1==u{print $3\":\"$4}' $T/etc/passwd)\n"+
					"[ -n \"$_uid\" ] && chown -R \"$_uid\" $T/home/%[1]s/.ssh\n",
				user, kb.String())
		}
	}
	fmt.Fprintf(&sb, "%%post --nochroot\n"+
		"T=/mnt/sysimage; [ -f /mnt/sysroot/etc/os-release ] && T=/mnt/sysroot\n"+
		"mkdir -p $T/etc/sudoers.d\n"+
		"echo '%s ALL=(ALL) NOPASSWD:ALL' > $T/etc/sudoers.d/%s\n"+
		"chmod 440 $T/etc/sudoers.d/%s\n"+
		"%s"+
		"for e in $T/boot/loader/entries/*.conf; do [ -f \"$e\" ] && "+
		"sed -i 's/^options \\(.*\\)$/options \\1 console=ttyS0/' \"$e\"; done\n"+
		"%%end\n", user, user, user, sshPost)
	return sb.String()
}

// --- openSUSE AutoYaST ----------------------------------------------

// renderAutoyast writes a minimal AutoYaST profile. <final_halt>
// gives the same poweroff completion contract as the other providers
// (supported since SLE 15 SP3 / Leap 15.3 — all cataloged releases).
// The firewall is disabled outright rather than punched for ssh —
// these are throwaway automation VMs on slirp.
func renderAutoyast(p *Profile, hash string, keys []string) string {
	user := p.Identity.Username
	host := p.Identity.Hostname
	// YaST wants "es_ES" not "es_ES.UTF-8".
	lang := strings.SplitN(p.Locale.Lang, ".", 2)[0]
	if lang == "" {
		lang = "en_US"
	}
	kbd := p.Locale.Keyboard
	if kbd == "" {
		kbd = "us"
	}
	tz := p.Locale.Timezone
	if tz == "" {
		tz = "UTC"
	}
	var keysXML strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&keysXML, "        <listentry>%s</listentry>\n",
			strings.TrimSpace(k))
	}
	return `<?xml version="1.0"?>
<!DOCTYPE profile>
<profile xmlns="http://www.suse.com/1.0/yast2ns" xmlns:config="http://www.suse.com/1.0/configns">
  <general>
    <mode>
      <confirm config:type="boolean">false</confirm>
      <final_halt config:type="boolean">true</final_halt>
      <!-- second_stage reboots into the installed system for the
           remaining config — but this VM boots the loader kernel
           directly (-kernel/-initrd), so ANY reboot re-enters the
           installer and loops the whole profile. Disabling it keeps
           all setup in stage 1. Leap ignores final_halt too — the
           conf carries -no-reboot so the handoff reboot exits QEMU,
           which is the run's poweroff completion contract. -->
      <second_stage config:type="boolean">false</second_stage>
    </mode>
  </general>
  <keyboard><keymap>` + kbd + `</keymap></keyboard>
  <language><language>` + lang + `</language></language>
  <timezone><timezone>` + tz + `</timezone><hwclock>UTC</hwclock></timezone>
  <kdump>
    <add_crash_kernel config:type="boolean">true</add_crash_kernel>
    <crash_kernel config:type="list">
      <listentry>72M,low</listentry>
      <listentry>256M,high</listentry>
    </crash_kernel>
  </kdump>
  <networking>
    <keep_install_network config:type="boolean">true</keep_install_network>
    <dns>
      <hostname>` + host + `</hostname>
    </dns>
  </networking>
  <partitioning config:type="list">
    <drive>
      <device>/dev/vda</device>
      <initialize config:type="boolean">true</initialize>
      <use>all</use>
    </drive>
  </partitioning>
  <software>
    <patterns config:type="list">
      <pattern>base</pattern>
      <pattern>minimal_base</pattern>
    </patterns>
    <packages config:type="list">
      <package>openssh</package>
      <package>sudo</package>
      <package>qemu-guest-agent</package>
      <package>curl</package>
      <package>iputils</package>
      <package>chrony</package>
    </packages>
  </software>
  <users config:type="list">
    <user>
      <username>root</username>
      <user_password>!</user_password>
      <encrypted config:type="boolean">true</encrypted>
    </user>
    <user>
      <username>` + user + `</username>
      <user_password>` + hash + `</user_password>
      <encrypted config:type="boolean">true</encrypted>
      <fullname>` + user + `</fullname>
      <shell>/bin/bash</shell>
      <authorized_keys config:type="list">
` + keysXML.String() + `      </authorized_keys>
    </user>
  </users>
  <services-manager>
    <default_target>multi-user</default_target>
    <services>
      <enable config:type="list">
        <service>sshd</service>
        <service>qemu-guest-agent</service>
        <service>chronyd</service>
      </enable>
    </services>
  </services-manager>
  <firewall>
    <enable_firewall config:type="boolean">false</enable_firewall>
    <start_firewall config:type="boolean">false</start_firewall>
  </firewall>
  <scripts>
    <!-- chroot-scripts run INSIDE stage-1 chrooted on the target —
         post-scripts are skipped entirely when second_stage is off
         (verified: the sudoers drop-in and the getty unit below never
         materialised, and guest-reboot then has no sudo path). -->
    <chroot-scripts config:type="list">
      <script>
        <filename>sudo.sh</filename>
        <chrooted config:type="boolean">true</chrooted>
        <interpreter>shell</interpreter>
        <source><![CDATA[#!/bin/sh
# /etc/sudoers.d does not exist yet — chroot-scripts run before sudo
# installs (verified: echo > .../dev failed ENOENT on Leap 15.6).
mkdir -p /etc/sudoers.d
echo '` + user + ` ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/` + user + `
chmod 440 /etc/sudoers.d/` + user + `
printf '127.0.1.1 ` + host + `\n' >> /etc/hosts
mkdir -p /usr/local/sbin /etc/systemd/system/multi-user.target.wants
cat > /usr/local/sbin/qp-repos.sh <<'REPOS'
for repo in /etc/zypp/repos.d/*.repo; do
  grep -Eq '^baseurl=(cd|dvd):' "$repo" || continue
  sed 's/^enabled=.*/enabled=0/' "$repo" > "$repo.qp-new" &&
    cat "$repo.qp-new" > "$repo"
  rm -f "$repo.qp-new"
done
. /etc/os-release
if [ "$ID" = opensuse-leap ] && [ ! -f /etc/zypp/repos.d/repo-oss.repo ]; then
  cat > /etc/zypp/repos.d/repo-oss.repo <<BASE
[repo-oss]
name=openSUSE Leap OSS
baseurl=https://download.opensuse.org/distribution/leap/$VERSION_ID/repo/oss/
enabled=1
autorefresh=1
gpgcheck=1
BASE
fi
REPOS
cat > /etc/systemd/system/qp-repos.service <<'UNIT'
[Unit]
Description=Disable detached installation media repositories
Before=sshd.service
[Service]
Type=oneshot
ExecStart=/bin/sh /usr/local/sbin/qp-repos.sh
RemainAfterExit=yes
[Install]
WantedBy=multi-user.target
UNIT
ln -sf /etc/systemd/system/qp-repos.service /etc/systemd/system/multi-user.target.wants/qp-repos.service
# Keep a login prompt reachable on the serial console — yast propagates
# console= to the kernel cmdline but no getty listens on ttyS0 without
# this unit. The unit file is not installed yet either, so lay the
# wants symlink down directly; it resolves once systemd lands.
mkdir -p /etc/systemd/system/getty.target.wants
ln -sf /usr/lib/systemd/system/serial-getty@.service \
  /etc/systemd/system/getty.target.wants/serial-getty@ttyS0.service \
  2>/dev/null || systemctl enable serial-getty@ttyS0.service 2>/dev/null || true
]]></source>
      </script>
    </chroot-scripts>
  </scripts>
</profile>
`
}

// --- Photon OS kickstart (photon-5.0) -----------------------------------
//
// renderPhotonKS emits the JSON kickstart photon-os-installer reads
// from ks=<url>: fixed-layout disk + a root key, the minimal package
// preset, and a postinstall that materialises the identity user (the
// JSON schema has no user section — only root's password/public_key),
// enables sshd+networkd for the second boot and finally signals the
// seed webhook. Photon reboots on success rather than powering off,
// so the /done POST is the completion contract; the wget and
// /dev/console lines are the fallback path through the same chroot.
func renderPhotonKS(p *Profile, hash string, keys []string, artPort int) string {
	user := p.Identity.Username
	if user == "" {
		user = "quickemu"
	}
	host := p.Identity.Hostname
	if host == "" {
		host = "photon"
	}
	var kb strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&kb, "%s\n", strings.TrimSpace(k))
	}
	done := fmt.Sprintf("http://10.0.2.2:%d/done", artPort)
	post := []string{
		// photon's postinstall is a script list — the shebang is the
		// first element (documented in the kickstart guide sample).
		"#!/bin/sh",
		"useradd -m -G wheel -s /bin/bash " + user + " 2>/dev/null || true",
		"echo " + shellQ(user+":"+hash) + " | chpasswd -e",
		"mkdir -p /home/" + user + "/.ssh && printf %s " + shellQ(kb.String()) +
			"> /home/" + user + "/.ssh/authorized_keys",
		"chmod 700 /home/" + user + "/.ssh; chmod 600 /home/" + user +
			"/.ssh/authorized_keys; chown -R " + user + ":" + user + " /home/" + user + "/.ssh",
		"echo " + shellQ(user+" ALL=(ALL) NOPASSWD:ALL") + " > /etc/sudoers.d/90-" + user +
			"; chmod 440 /etc/sudoers.d/90-" + user,
		// networkd+resolved carry DHCP into the installed boot; sshd
		// is the wait-ssh gate. Idempotent — photon minimal already
		// ships openssh, but enable is cheap insurance either way.
		"printf '[Match]\\nName=e*\\n\\n[Network]\\nDHCP=yes\\n' > /etc/systemd/network/99-qp-dhcp.network",
		"systemctl enable sshd systemd-networkd systemd-resolved qemu-guest-agent 2>/dev/null || true",
		"curl -s -o /dev/null -X POST -d done " + done +
			" || wget -q -O /dev/null --post-data=done " + done +
			" || echo QP-PHOTON-DONE > /dev/console",
	}
	ks := map[string]any{
		"hostname": host,
		"password": map[string]any{"crypted": true, "text": hash},
		"disk":     "/dev/vda",
		"partitions": []map[string]any{
			{"mountpoint": "/boot", "size": 512, "filesystem": "ext4"},
			{"mountpoint": "/", "size": 0, "filesystem": "ext4"},
		},
		// packagelist_file names one of the ISO's preset manifests
		// (packages_minimal.json = minimal+linux+initramfs);
		// additional_packages is the documented top-up list.
		"packagelist_file":    "packages_minimal.json",
		"additional_packages": []string{"openssh", "sudo", "curl", "qemu-guest-agent"},
		"network":             map[string]string{"type": "dhcp"},
		"public_key":          strings.TrimSpace(keys[0]),
		"postinstall":         post,
		"eject_cdrom":         true,
		"bootmode":            "dualmode",
		"linux_flavor":        "linux",
	}
	b, _ := json.MarshalIndent(ks, "", "  ")
	return string(b)
}
