package main

import (
	"fmt"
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

func renderKickstart(p *Profile, hash string, keys []string) string {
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
	// `cdrom` sources packages from the media — only DVDs carry them.
	// Netinst editions (boot/netinst/everything ISOs) omit the source
	// command so anaconda falls back to the product's default remote
	// mirror. ovirt-node names its editions el8/el9 but ships a
	// repo-less installer ISO, and ultramarine's live-anaconda image
	// carries its product repos inside the squashfs — both get the
	// same no-source treatment, keyed by OS name.
	netinst := p.System.OS == "ovirt-node" || p.System.OS == "ultramarine"
	switch strings.ToLower(p.System.Edition) {
	case "boot", "netinst", "netboot", "network", "everything":
		netinst = true
	}
	if !netinst {
		sb.WriteString("cdrom\n")
	}
	sb.WriteString("zerombr\nclearpart --all --initlabel\nautopart --type=plain\n")
	sb.WriteString("bootloader --location=mbr\n")
	sb.WriteString("rootpw --lock\n")
	fmt.Fprintf(&sb, "user --name=%s --password=%s --iscrypted --groups=wheel\n", user, hash)
	for _, k := range keys {
		fmt.Fprintf(&sb, "sshkey --username=%s %s\n", user, yamlQ(strings.TrimSpace(k)))
	}
	sb.WriteString("selinux --permissive\n") // qemu-guest-agent + NOPASSWD sudo stay simple
	sb.WriteString("firewall --service=ssh\n")
	// --enabled takes a comma-separated list; a space-joined string is
	// parsed as ONE service name and anaconda aborts with
	// "Error enabling service sshd qemu-guest-agent" (seen on the
	// Everything netinst).
	if p.System.OS == "koozali" {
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
	} else {
		sb.WriteString("%packages\n@core\nopenssh-server\nsudo\nqemu-guest-agent\ncurl\n%end\n")
	}
	if p.System.OS == "ultramarine" {
		// The live-anaconda image can mount the target at either
		// /mnt/sysimage or /mnt/sysroot depending on the anaconda
		// build — probe both. Also pin console=ttyS0 into the BLS
		// entries so the installed system stays reachable on serial
		// for post-install debugging (SSH remains the success path).
		fmt.Fprintf(&sb, "%%post --nochroot\n"+
			"T=/mnt/sysimage; [ -f /mnt/sysroot/etc/os-release ] && T=/mnt/sysroot\n"+
			"mkdir -p $T/etc/sudoers.d\n"+
			"echo '%s ALL=(ALL) NOPASSWD:ALL' > $T/etc/sudoers.d/%s\n"+
			"chmod 440 $T/etc/sudoers.d/%s\n"+
			"for e in $T/boot/loader/entries/*.conf; do [ -f \"$e\" ] && "+
			"sed -i 's/^options \\(.*\\)$/options \\1 console=ttyS0/' \"$e\"; done\n"+
			"%%end\n", user, user, user)
	} else {
		fmt.Fprintf(&sb, "%%post --nochroot\nmkdir -p /mnt/sysimage/etc/sudoers.d\n"+
			"echo '%s ALL=(ALL) NOPASSWD:ALL' > /mnt/sysimage/etc/sudoers.d/%s\n"+
			"chmod 440 /mnt/sysimage/etc/sudoers.d/%s\n%%end\n", user, user, user)
	}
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
      <second_stage config:type="boolean">true</second_stage>
    </mode>
  </general>
  <keyboard><keymap>` + kbd + `</keymap></keyboard>
  <language><language>` + lang + `</language></language>
  <timezone><timezone>` + tz + `</timezone><hwclock>UTC</hwclock></timezone>
  <networking>
    <keep_install_network config:type="boolean">true</keep_install_network>
    <hostname>` + host + `</hostname>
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
      </enable>
    </services>
  </services-manager>
  <firewall>
    <enable_firewall config:type="boolean">false</enable_firewall>
    <start_firewall config:type="boolean">false</start_firewall>
  </firewall>
  <scripts>
    <post-scripts config:type="list">
      <script>
        <filename>sudo.sh</filename>
        <interpreter>shell</interpreter>
        <source><![CDATA[#!/bin/sh
echo '` + user + ` ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/` + user + `
chmod 440 /etc/sudoers.d/` + user + `
]]></source>
      </script>
    </post-scripts>
  </scripts>
</profile>
`
}
