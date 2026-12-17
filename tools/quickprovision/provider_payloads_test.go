package main

// provider_payloads_test.go — the executable form of the provider
// matrix in docs/provisioning.md. Every provider's guest-consumed
// payload (answer file, seed user-data, install script, ignition,
// expect table) is rendered and checked token-by-token against the
// capabilities the matrix claims for it:
//
//	caps: capability -> alternative tokens; at least one must appear
//	gaps: capability -> reason it cannot be covered offline; for the
//	      distinctive-token capabilities (agent, serial) ABSENCE is
//	      asserted too, so a renderer that later gains the capability fails
//	      the gap row and forces the matrix (and docs) to be updated.
//
// "visual" is absent by definition (interactive) and appliance-image
// carries no guest payload — the downloaded image IS the contract;
// both are pinned as all-gap rows so a future renderer that starts
// emitting one has to be registered here.

import (
	"encoding/base64"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// caps is the capability vocabulary shared by every provider:
//
//	user   — the profile identity exists (not necessarily sshUser)
//	sudo   — privilege escalation for the profile user (sudo/doas/
//	         wheel+sudoers/admin group)
//	sshd   — an SSH server installed AND enabled on the final system
//	keys   — the run key + profile keys land in authorized_keys
//	host   — the profile hostname is applied
//	net    — first-boot network comes up (dhcp default counts only
//	         when the payload itself configures it)
//	serial — a login console survives on ttyS0/com0 post-install
//	boot   — a bootloader is installed/configured on the target disk
//	agent  — qemu-guest-agent shipped+enabled (QMP shutdown, IPs)
type coverageSpec struct {
	text string
	caps map[string][]string
	gaps map[string]string
}

// gapTokens lists the tokens distinctive enough that a claimed gap
// can also be absence-checked — these strings never appear in a
// payload unless the capability is actually being configured.
var gapTokens = map[string][]string{
	"agent":  {"qemu-guest-agent", "qemu-ga", "qemu_guest_agent", "qemuGuest", "qemu-ga.msi"},
	"serial": {"ttyS0", "serial-getty", "agetty -L", "comconsole", "consdev=com0", "com0"},
}

func renderAll(p *Profile, hash string, keys []string) map[string]string {
	pub := keys[0]
	keyStr := strings.Join(keys, "\n")
	keysYAML := "      - " + pub + "\n"
	return map[string]string{
		"alpine-unattended": renderAlpineAnswers(p, keyStr, "3.21") + alpineAutoStart,
		"anaconda-kickstart": renderKickstart(p, hash, keys) +
			renderKickstartISO(p, hash, keys, "fedora.iso"),
		"arch-pacstrap":       renderArchInstall(p, hash, keys),
		"artix-basestrap":     renderArtixInstall(p, hash, keys),
		"photon-kickstart":    renderPhotonKS(p, hash, keys, 8080),
		"calculate-clinstall": renderCalculateInstall(p, hash, keys),
		"casper-clone":        renderCasperInstall(p, hash, keys),
		"combustion":          renderCombustion(p, hash, keys),
		"coreos-ignition":     renderCoreOSIgnition(p, hash, keys),
		"debian-preseed":      renderPreseed(p, hash, keys),
		"flatcar-ignition": renderFlatcarIgnition(p, hash, keys) +
			renderFlatcarInstall(8080),
		"freebsd-shell":       renderFreeBSDInstall(p, hash, keys),
		"gentoo-stage3":       renderGentooInstall(p, hash, keys, "https://distfiles.gentoo.org/releases/amd64/autobuilds/current-stage3-amd64-systemd/stage3-amd64-systemd-20261115T170104Z.tar.xz"),
		"guix-serial":         renderGuixConfig(p, hash, true) + renderGuixInstall(8080),
		"hardenedbsd-shell":   renderHardenedBSDInstall(p, keys),
		"harvester-configurl": renderHarvesterConfig(p, hash, keys),
		"kairos-configurl":    renderKairosConfig(p, hash, keys),
		"k3os-configurl": renderK3osConfig(p, keys) +
			renderK3osBootArgs(p.Identity.Hostname, 8080),
		"kiwi-raw":        renderKiwiRawPayload(p, keys),
		"knoppix-clone":   renderKnoppixInstall(p, hash, keys),
		"live-clone":      renderLiveCloneInstall(p, hash, keys, "archiso", "http://10.0.2.2:8000/install.sh"),
		"macos-golden":    renderMacSetup(p, pub),
		"macos-recovery":  renderMacSetup(p, pub),
		"mageia-autoinst": renderAutoInst(p, hash, keys),
		"netbsd-sets":     renderNetbsdInstall(p, hash, keys, 40167),
		"nixos-serial": renderNixosConfig(p, hash, keys, false) +
			renderNixosConfig(p, hash, keys, true) +
			renderNixosInstall(p, 8080),
		"nocloud-image":       renderNoCloudUserData(p, hash, keys),
		"openbsd-autoinstall": renderOpenBSDConf(p, keys, 40123),
		"opensuse-autoyast":   renderAutoyast(p, hash, keys),
		"openwrt-serial":      renderOpenwrtConfig(p, hash, keys),
		"parrot-live":         renderParrotInstall(p, hash, keys),
		"proxmox-autoinstall": renderProxmoxAnswer(p, hash, keys, 8080) +
			renderProxmoxFirstboot(p, keys),
		"rancheros-configurl": renderRancherosConfig(p, keys,
			"http://10.0.2.2:8080/config.yaml", true),
		"routeros-chr":   renderRouterosConfig(p),
		"slackware-live": renderSlackwareInstall(p, hash, keys),
		"turnkey-clone":  renderTurnkeyCloneInstall(p, hash, keys),
		"solus-clone": renderSolusCloneInstall(p, hash, keys, 40123,
			[]string{"openssh-server", "openssh"}),
		"turnkey-live": "", // base64 blob — decoded in the test body
		"ubiquity-preseed": renderUbiquityPreseed(p, hash, keys, 44817) +
			renderUbiquityPlant(p, keys),
		"ultramarine-live":           renderUltramarineInstall(p, hash, keys, 8080),
		"ubuntu-autoinstall":         renderUbuntuAutoinstall(p, hash, keysYAML),
		"ubuntu-desktop-autoinstall": renderDesktopAutoinstall(p, hash, keysYAML),
		"void-xbps":                  renderVoidInstall(p, hash, keys, false),
		"windows-autounattend":       renderAutounattend(p, pub),
	}
}

// vyosPayload extracts the expect table — for dialog-driven providers
// the Go source of the driver IS the payload (each reply is a guest
// config command verbatim). Comment-only lines are stripped: a `//`
// remark about ttyS0 is not a sent command.
func vyosPayload(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile("provider_serial_net.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	i := strings.Index(s, "func (y *vyosLive) driveInstall")
	j := strings.Index(s, "func (m *routerosChr) id")
	if i < 0 || j < 0 {
		t.Fatal("vyos driveInstall not found in source")
	}
	var b strings.Builder
	for _, ln := range strings.Split(s[i:j], "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), "//") {
			continue
		}
		b.WriteString(ln + "\n")
	}
	return b.String()
}

// turnkeyLivePayload decodes the base64 extra_commands blob — the TOML
// ships the chroot script encoded; what matters is what the guest
// runs, not the wrapper.
func turnkeyLivePayload(p *Profile, hash string, keys []string) string {
	toml := renderTurnkeyInstall(p, hash, keys)
	i := strings.Index(toml, "echo ")
	j := strings.Index(toml, " | base64 -d")
	if i < 0 || j < 0 {
		return toml
	}
	dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(toml[i+5 : j]))
	if err != nil {
		return toml
	}
	return toml + "\n" + string(dec)
}

func TestProviderConfigCoverage(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "u1"
	p.Identity.Hostname = "h1"
	p.Identity.Password = "secretpw"
	hash := "$6$qptest$fakehashfortestonly"
	keys := []string{"ssh-ed25519 AAAATEST run"}
	payloads := renderAll(p, hash, keys)
	payloads["vyos-live"] = vyosPayload(t)
	payloads["turnkey-live"] = turnkeyLivePayload(p, hash, keys)
	// windows-autounattend FirstLogonCommands carry shell CommandLines —
	// the semantic layer lives in the unescaped command text.
	payloads["windows-autounattend"] += "\n" +
		strings.Join(commandLines(t, payloads["windows-autounattend"]), "\n")

	ssh := []string{"sshd", "openssh", "dropbear", "RemoteLogin", "OpenSSH", "set service ssh", "ip service set ssh"}
	anyKey := []string{"authorized_keys", "ssh_authorized_keys", "authorized-keys", "public-keys", "sshkey", "ssh-key", "ssh-ed25519", "import public-key", "qp.pub"}
	anyUser := []string{"useradd", "adduser", "pw useradd", "users:", "user --name", "identity:", "USEROPTS", "LocalAccounts", "dscl", "'users'", "Setup a user", "net-users", "passwd/group", "login user", "username"}
	anySudo := []string{"sudoers", "wheel", "sudo:", "NOPASSWD", "ALL=(ALL)", "Administrators", "'sudo'", "sudo ", "admin", "doas", "su -"}
	anyHost := []string{"hostname", "HOSTNAMEOPTS", "local-hostname", "host-name", "identity set name", "ComputerName", "set-hostname", "HOSTNAME"}
	anyNet := []string{"dhcp", "DHCP", "BOOTPROTO", "netcfg", "ifcfg", "network", "dhcpcd", "ifconfig", "address dhcp", "dhcp-client", "ip=dhcp", "IPAPPEND"}
	anyBoot := []string{"grub", "GRUB", "bootloader", "extlinux", "boot0cfg", "gpart boot", "bootctl", "syslinux", "installboot", "efi", "EFI", "mkbootdisk", "install image", "os-prober"}
	anySerial := gapTokens["serial"]
	anyAgent := gapTokens["agent"]

	specs := map[string]coverageSpec{
		"arch-pacstrap": {payloads["arch-pacstrap"], map[string][]string{
			"user": {"useradd"}, "sudo": {"sudoers"}, "sshd": ssh, "keys": anyKey,
			"host": {"hostname"}, "net": {"dhcpcd"}, "serial": {"ttyS0"},
			"boot": {"grub-install"}, "agent": anyAgent}, nil},
		"artix-basestrap": {payloads["artix-basestrap"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": ssh, "keys": anyKey,
			"host": anyHost, "net": anyNet, "serial": {"ttyS0"}, "boot": anyBoot,
			"agent": anyAgent}, nil},
		"calculate-clinstall": {payloads["calculate-clinstall"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": ssh, "keys": anyKey,
			"host": anyHost, "net": anyNet, "serial": anySerial, "boot": anyBoot,
			"agent": anyAgent}, nil},
		"casper-clone": {payloads["casper-clone"], map[string][]string{
			"user": {"useradd"}, "sudo": {"sudoers"}, "sshd": {"openssh-server"},
			"keys": anyKey, "host": {"hostname"}, "net": anyNet,
			"serial": anySerial, "boot": {"grub-install"}, "agent": anyAgent}, nil},
		"alpine-unattended": {payloads["alpine-unattended"], map[string][]string{
			"user": {"USEROPTS"}, "sshd": {"SSHDOPTS=openssh", "openssh"},
			"keys": {"USERSSHKEY", "ROOTSSHKEY"}, "host": {"HOSTNAMEOPTS"},
			"net": {"dhcp"}, "serial": {"ttyS0"}, "boot": anyBoot, "agent": anyAgent},
			map[string]string{
				"sudo": "sshUser=root model — USEROPTS groups are hardware access, not privilege"},
		},
		"anaconda-kickstart": {payloads["anaconda-kickstart"], map[string][]string{
			"user": {"user --name"}, "sudo": anySudo, "sshd": ssh, "keys": anyKey,
			"host": {"hostname"}, "net": {"bootproto=dhcp"}, "serial": {"console=ttyS0"},
			"boot": {"bootloader"}, "agent": anyAgent}, nil},
		"photon-kickstart": {payloads["photon-kickstart"], map[string][]string{
			"user": {"useradd"}, "sudo": {"sudoers", "NOPASSWD"}, "sshd": {"sshd"},
			"keys": {"public_key", "authorized_keys"}, "host": {"hostname"},
			"net": {"DHCP", "networkd"}, "serial": {"console"},
			"boot": {"bootmode", "partitions"}, "agent": {"qemu-guest-agent"}}, nil},
		"attach": {"", nil, map[string]string{
			"user":   "existing install is the contract — attach only provisions",
			"sudo":   "existing install is the contract",
			"sshd":   "existing install is the contract (forward ensured, not sshd)",
			"keys":   "identity.ssh_key_file/password — profile's own credentials",
			"host":   "existing install is the contract",
			"net":    "existing install is the contract",
			"serial": "conf-defined", "boot": "existing install is the contract",
			"agent": "existing install is the contract"}},
		"appliance-image": {"", nil, map[string]string{
			"user": "image is the contract", "sudo": "image is the contract",
			"sshd": "image is the contract", "keys": "image is the contract",
			"host": "image is the contract", "net": "image is the contract",
			"serial": "image-defined", "boot": "image-defined", "agent": "image-defined"}},
		"combustion": {payloads["combustion"], map[string][]string{
			"user": {"useradd"}, "sudo": {"sudoers"}, "sshd": {"sshd"},
			"keys": anyKey, "host": {"hostname"}, "net": {"combustion: network"}},
			map[string]string{
				"serial": "image default cmdline", "boot": "image is preinstalled",
				"agent": "MicroOS kvm image ships it; combustion must stay zero-fail"}},
		"coreos-ignition": {payloads["coreos-ignition"], map[string][]string{
			"user": {"users"}, "sudo": anySudo, "keys": {"sshAuthorizedKeys"},
			"host": {"hostname"}, "agent": anyAgent},
			map[string]string{
				"sshd": "coreos ships sshd enabled in the image", "net": "image NetworkManager",
				"serial": "image-defined", "boot": "pre-imaged qcow2"}},
		"flatcar-ignition": {payloads["flatcar-ignition"], map[string][]string{
			"user": {"users"}, "sudo": anySudo, "keys": {"sshAuthorizedKeys"},
			"host": {"hostname"}, "boot": {"flatcar-install", "dd"}, "agent": anyAgent},
			map[string]string{
				"sshd": "flatcar ships sshd enabled", "net": "image default",
				"serial": "image-defined"}},
		"debian-preseed": {payloads["debian-preseed"], map[string][]string{
			"user": {"passwd/username", "passwd/user-fullname"}, "sudo": anySudo,
			"sshd": {"openssh"}, "keys": {"authorized-keys", "in-target"},
			"host": {"netcfg/get_hostname", "hostname"}, "net": {"netcfg", "dhcp"},
			"serial": {"console=ttyS0"}, "boot": {"grub"}}, nil},
		"freebsd-shell": {payloads["freebsd-shell"], map[string][]string{
			"user": {"pw useradd", "useradd"}, "sudo": {"sudo"}, "sshd": {"sshd_enable"},
			"keys": anyKey, "host": {"hostname"}, "net": {"dhcp", "DHCP"},
			"serial": {"comconsole"}, "boot": {"gpart", "boot"}, "agent": anyAgent}, nil},
		"hardenedbsd-shell": {payloads["hardenedbsd-shell"], map[string][]string{
			"user": {"pw useradd", "useradd"}, "sshd": {"sshd_enable"},
			"keys": anyKey, "host": {"hostname"}, "net": {"dhcp", "DHCP"},
			"serial": {"comconsole"}, "boot": {"gpart", "boot"}},
			map[string]string{
				"sudo":  "no offline sudo/pkg repo — wheel membership only",
				"agent": "pkg cannot be reached at install time"}},
		"gentoo-stage3": {payloads["gentoo-stage3"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": ssh, "keys": anyKey,
			"host": anyHost, "net": anyNet, "serial": anySerial, "boot": anyBoot,
			"agent": anyAgent}, nil},
		"guix-serial": {payloads["guix-serial"], map[string][]string{
			"user": {"users"}, "sudo": {"wheel"}, "sshd": {"openssh"},
			"keys": {"authorized-keys", "authorized_keys"}, "host": {"host-name"},
			"net": {"dhcp"}, "serial": {"ttyS0"}, "boot": {"bootloader"},
			"agent": anyAgent}, nil},
		"harvester-configurl": {payloads["harvester-configurl"], map[string][]string{
			"keys": {"ssh_authorized_keys"}, "host": {"hostname"}},
			map[string]string{
				"user": "rancher root model", "sudo": "root model",
				"sshd": "harvester image ships sshd", "serial": "harvester image",
				"net":  "no install.networks/vip emitted — mgmt iface default",
				"boot": "harvester installer", "agent": "harvester os ships qemu-guest-agent"}},
		"kairos-configurl": {payloads["kairos-configurl"], map[string][]string{
			"user": {"users"}, "sudo": {"sudoers", "admin"}, "sshd": {"sshd", "ssh"},
			"keys": {"ssh_authorized_keys"}, "host": {"hostname"},
			"serial": {"ttyS0"}, "boot": {"grub_options"}},
			map[string]string{
				"net":   "kairos stages are installer-defined",
				"agent": "no qemu-guest-agent in kairos base"}},
		"k3os-configurl": {payloads["k3os-configurl"], map[string][]string{
			"keys": anyKey, "host": anyHost, "serial": anySerial},
			map[string]string{
				"user":  "k3os ships the rancher account — config.yaml carries no user stanza",
				"sudo":  "rancher privileges are image-defined",
				"sshd":  "k3os image ships openssh — config.yaml injects authorized_keys only",
				"net":   "slirp dhcp default",
				"boot":  "k3os install.sh owns the boot entries",
				"agent": "no qemu-guest-agent in k3os"}},
		"kiwi-raw": {payloads["kiwi-raw"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "keys": anyKey, "host": anyHost,
			"serial": anySerial, "boot": {"menuentry", "fs-uuid"}},
			map[string]string{
				"sshd":  "appliance image ships sshd — payload bridges credentials over serial",
				"net":   "appliance image ships network config",
				"agent": "appliance image-defined"}},
		"knoppix-clone": {payloads["knoppix-clone"], map[string][]string{
			"sshd": {"sshd", "S99ssh"}, "keys": anyKey, "host": anyHost,
			"serial": anySerial, "boot": {"syslinux"}},
			map[string]string{
				"user":  "stock knoppix account — password patched via data-image shadow, no useradd",
				"sudo":  "knoppix live-account privileges are image-defined",
				"net":   "knoppix live networking is cheatcode/image-defined",
				"agent": "no qemu-guest-agent in the knoppix cloop"}},
		"live-clone": {payloads["live-clone"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": {"sshd", "openssh"},
			"keys": anyKey, "host": anyHost, "net": anyNet,
			"serial": anySerial, "boot": anyBoot, "agent": anyAgent}, nil},
		"macos-golden": {payloads["macos-golden"], map[string][]string{
			"user": {"dscl"}, "sudo": anySudo, "sshd": {"com.openssh.sshd", "openssh"},
			"keys": anyKey, "host": {"hostname", "HostName"}},
			map[string]string{
				"net": "DHCP default", "serial": "no serial console on darwin",
				"boot": "golden image prebuilt", "agent": "no qemu agent for darwin"}},
		"macos-recovery": {payloads["macos-recovery"], map[string][]string{
			"user": {"dscl"}, "sudo": anySudo, "sshd": {"com.openssh.sshd", "openssh"},
			"keys": anyKey, "host": {"hostname", "HostName"}},
			map[string]string{
				"net": "DHCP default", "serial": "no serial console on darwin",
				"boot": "installer lays it down", "agent": "no qemu agent for darwin"}},
		"mageia-autoinst": {payloads["mageia-autoinst"], map[string][]string{
			"user": {"'users'"}, "sudo": {"sudo"}, "sshd": {"sshd"},
			"keys": anyKey, "host": {"HOSTNAME", "hostname"}, "net": {"BOOTPROTO", "dhcp"},
			"serial": anySerial, "boot": {"mkbootdisk", "grub"}, "agent": anyAgent}, nil},
		"netbsd-sets": {payloads["netbsd-sets"], map[string][]string{
			"user": {"useradd"}, "sshd": {"sshd"}, "keys": anyKey,
			"host": {"hostname"}, "net": {"dhcpcd", "dhcp"}, "serial": {"com0"},
			"boot": {"installboot", "boot"},
			// PKG_PATH persisted into pkg_install.conf — post-boot
			// pkg_add/pkgin can now actually resolve qemu-guest-agent.
			"agent": {"PKG_PATH", "pkg_install.conf"}},
			map[string]string{
				"sudo": "base ships no sudo — wheel only"}},
		"nixos-serial": {payloads["nixos-serial"], map[string][]string{
			"user": {"users"}, "sudo": anySudo, "sshd": {"openssh", "sshd"},
			"keys": {"authorizedKeys", "authorized_keys"}, "host": {"hostName"},
			"net": anyNet, "serial": {"ttyS0"}, "boot": {"grub", "boot.loader"},
			"agent": anyAgent}, nil},
		"nocloud-image": {payloads["nocloud-image"], map[string][]string{
			"user": {"users:"}, "sudo": {"sudo:"}, "keys": {"ssh_authorized_keys"},
			"host": {"hostname"}, "agent": anyAgent},
			map[string]string{
				"sshd": "image ships it — cloud-init cannot install a server offline",
				"net":  "image-defined", "serial": "image-defined", "boot": "pre-imaged disk"}},
		"openbsd-autoinstall": {payloads["openbsd-autoinstall"], map[string][]string{
			"user": {"Setup a user"}, "keys": {"Public ssh key"},
			"host": {"hostname"}, "net": {"dhcp"}, "serial": {"com0"}},
			map[string]string{
				"sudo": "no doas.conf written — root ssh model",
				"sshd": "openbsd enables sshd in base", "boot": "installer handles",
				"agent": "no qemu-guest-agent package"}},
		"opensuse-autoyast": {payloads["opensuse-autoyast"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": {"sshd"}, "keys": anyKey,
			"host": anyHost, "net": anyNet, "serial": {"serial-getty"}},
			map[string]string{"boot": "autoyast installs the bootloader by default"}},
		"openwrt-serial": {payloads["openwrt-serial"], map[string][]string{
			"keys": anyKey, "host": anyHost, "net": {"dhcp"}},
			map[string]string{
				"user": "root appliance", "sudo": "root appliance",
				"sshd": "dropbear ships in image", "serial": "image-defined",
				"boot": "image-defined", "agent": "no qga in openwrt image"}},
		"parrot-live": {payloads["parrot-live"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": {"ssh.service", "ssh.socket"},
			"keys": anyKey, "host": anyHost, "net": {"NetworkManager"},
			"serial": anySerial, "boot": anyBoot, "agent": anyAgent}, nil},
		"proxmox-autoinstall": {payloads["proxmox-autoinstall"], map[string][]string{
			"keys": anyKey, "host": {"fqdn", "hostname"}, "net": anyNet},
			map[string]string{
				"user": "root-admin model", "sudo": "root model",
				"sshd": "PVE image ships sshd", "serial": "PVE grub",
				"boot": "proxmox installer", "agent": "qemu-guest-agent not applicable to the hypervisor install"}},
		"rancheros-configurl": {payloads["rancheros-configurl"], map[string][]string{
			"keys": anyKey, "host": anyHost, "serial": anySerial},
			map[string]string{
				"user":  "rancher account is fixed by the ROS image",
				"sudo":  "rancher sudo is image-defined",
				"sshd":  "ROS image ships sshd — user-data injects keys only",
				"net":   "slirp dhcp default",
				"boot":  "ros install owns the boot entries",
				"agent": "no qemu-guest-agent in RancherOS"}},
		"routeros-chr": {payloads["routeros-chr"], map[string][]string{
			"sshd": {"ip service set ssh"}, "keys": {"ssh-keys import"},
			"host": {"identity set name"}, "net": {"dhcp-client"}},
			map[string]string{
				"user": "admin account is fixed", "sudo": "router appliance",
				"serial": "CHR serial default", "boot": "CHR image",
				"agent": "no qga in RouterOS"}},
		"slackware-live": {payloads["slackware-live"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": {"sshd", "rc.sshd"},
			"keys": anyKey, "host": anyHost, "net": anyNet, "serial": anySerial,
			"boot": {"grub", "elilo", "lilo"}},
			map[string]string{"agent": "no official slackware package"}},
		"turnkey-clone": {payloads["turnkey-clone"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": {"ssh-keygen", "ssh_host", "sshd_config"},
			"keys": anyKey, "host": anyHost, "serial": anySerial, "boot": anyBoot,
			"agent": anyAgent},
			map[string]string{
				"net": "image /etc/network/interfaces provides dhcp — eth0 naming pinned via net.ifnames=0"}},
		"solus-clone": {payloads["solus-clone"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": {"ssh-keygen", "sshd"},
			"keys": anyKey, "host": anyHost, "serial": {"ttyS0"},
			"boot": {"clr-boot-manager", "grub"}, "agent": {"qemu-ga"}},
			map[string]string{
				"net": "cloned live rootfs ships NetworkManager — enabled via systemctl"}},
		"turnkey-live": {payloads["turnkey-live"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": {"systemctl enable", "ssh"},
			"keys": anyKey, "host": anyHost, "net": {"DHCP", "networkd"},
			"serial": anySerial, "boot": {"grub"}}, nil},
		"ubiquity-preseed": {payloads["ubiquity-preseed"], map[string][]string{
			"user": {"passwd/username", "passwd/user-fullname"}, "sudo": anySudo,
			"sshd": {"openssh"}, "keys": {"authorized_keys", "authorized-keys"},
			"host": {"netcfg/get_hostname", "hostname"}, "net": anyNet,
			"serial": {"ttyS0"}, "boot": {"grub"}, "agent": anyAgent}, nil},
		"ultramarine-live": {payloads["ultramarine-live"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": {"sshd.service", "sshd"},
			"keys": anyKey, "host": anyHost, "net": {"nmconnection", "NetworkManager"},
			"serial": anySerial, "boot": anyBoot, "agent": anyAgent}, nil},
		"ubuntu-autoinstall": {payloads["ubuntu-autoinstall"], map[string][]string{
			"user": {"identity:", "username"}, "sudo": {"sudoers"},
			"sshd": {"install-server: true"}, "keys": {"authorized-keys"},
			"host": {"hostname"}, "serial": {"ttyS0"}, "boot": {"grub"},
			"agent": anyAgent},
			map[string]string{"net": "subiquity default is dhcp when no network section"}},
		"ubuntu-desktop-autoinstall": {payloads["ubuntu-desktop-autoinstall"], map[string][]string{
			"user": {"identity:", "username"}, "sshd": {"install-server: true"},
			"keys": {"authorized-keys"}, "host": {"hostname"},
			"serial": anySerial, "agent": anyAgent},
			map[string]string{
				"sudo": "desktop schema carries it via user-data runcmd",
				"net":  "desktop installer default dhcp", "boot": "desktop installer"}},
		"void-xbps": {payloads["void-xbps"], map[string][]string{
			"user": anyUser, "sudo": anySudo, "sshd": ssh, "keys": anyKey,
			"host": anyHost, "net": anyNet, "serial": anySerial, "boot": anyBoot,
			"agent": anyAgent}, nil},
		"vyos-live": {payloads["vyos-live"], map[string][]string{
			"user": {"login user"}, "sshd": {"set service ssh"},
			"keys": {"public-keys"}, "host": {"host-name"}, "net": {"dhcp"},
			"boot": {"install image"}},
			map[string]string{
				"sudo":   "vyos users are privilege-typed, no sudo",
				"serial": "vyos grub default", "agent": "no qga in vyos"}},
		"windows-autounattend": {payloads["windows-autounattend"], map[string][]string{
			"user": {"LocalAccounts"}, "sudo": {"Administrators"},
			"sshd": {"OpenSSH"}, "host": {"ComputerName"}, "agent": {"qemu-ga"}},
			map[string]string{
				"keys": "ssh keys via provision step post-boot",
				"net":  "windows dhcp default", "serial": "no serial console",
				"boot": "windows installer"}},
		"visual": {"", nil, map[string]string{
			"user": "interactive by definition", "sudo": "interactive",
			"sshd": "interactive", "keys": "interactive", "host": "interactive",
			"net": "interactive", "serial": "interactive", "boot": "interactive",
			"agent": "interactive"}},
	}

	// Every registered provider must have a row — a new provider added
	// to providerCtors without a matrix row fails here.
	for name := range providerCtors {
		if _, ok := specs[name]; !ok {
			t.Errorf("provider %q has no matrix row", name)
		}
	}
	for name := range specs {
		if _, ok := providerCtors[name]; !ok {
			t.Errorf("matrix row %q names no registered provider", name)
		}
	}

	for _, name := range slices.Sorted(maps.Keys(specs)) {
		spec := specs[name]
		for cap, toks := range spec.caps {
			found := false
			for _, tok := range toks {
				if strings.Contains(spec.text, tok) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("%s: cap %s claimed but no token %v in payload", name, cap, toks)
			}
		}
		for cap, reason := range spec.gaps {
			toks, ok := gapTokens[cap]
			if !ok {
				continue
			}
			for _, tok := range toks {
				if strings.Contains(spec.text, tok) {
					t.Errorf("%s: cap %s declared gap (%s) but payload now contains %q — update the matrix and docs",
						name, cap, reason, tok)
				}
			}
		}
	}
}

// TestSeedAnswersAreAllowlisted scans every seedBootSpec literal for
// its answer-file name and requires it in seedPublicFiles — the seed
// handler default-denies anything unlisted, and an unlisted name
// means the guest's installer loops on 404 for hours (opensuse's
// autoinst.xml did exactly that). prepareSeedBoot now fail-fasts at
// prepare time too; this test keeps the static list honest.
func TestSeedAnswersAreAllowlisted(t *testing.T) {
	entries, err := filepath.Glob("provider*.go")
	if err != nil || len(entries) == 0 {
		t.Fatalf("provider sources: %v", err)
	}
	answerRe := regexp.MustCompile(`answer:\s*"([^"]+)"`)
	for _, f := range entries {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, m := range answerRe.FindAllSubmatch(b, -1) {
			name := string(m[1])
			if !seedPublicFiles[name] {
				t.Errorf("%s: answer %q is served to the guest but "+
					"missing from seedPublicFiles", f, name)
			}
		}
	}
}
