package main

import (
	"encoding/base64"
	"fmt"
	"strings"
)

// renderTurnkeyInstall emits install.toml for tkl-installer's
// unattended mode. extra_commands runs inside the target chroot via
// /bin/bash -c — the whole post-install script rides inside as one
// base64 blob so no shell quoting survives to the serial line.
func renderTurnkeyInstall(p *Profile, hash string, keys []string) string {
	u := p.Identity.Username
	var chroot strings.Builder
	fmt.Fprintf(&chroot, "set -x\n")
	fmt.Fprintf(&chroot, "echo '%s' > /etc/hostname\n", p.Identity.Hostname)
	fmt.Fprintf(&chroot, "useradd -m -s /bin/bash %s 2>/dev/null || true\n", u)
	fmt.Fprintf(&chroot, "usermod -p '%s' %s\n", hash, u)
	fmt.Fprintf(&chroot, "mkdir -p /home/%s/.ssh /etc/sudoers.d\n", u)
	fmt.Fprintf(&chroot, "echo '%s ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/%s\n", u, u)
	fmt.Fprintf(&chroot, "cat > /home/%s/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n",
		u, strings.Join(keys, "\n"))
	fmt.Fprintf(&chroot, "chmod 700 /home/%s/.ssh\nchmod 600 /home/%s/.ssh/authorized_keys\n", u, u)
	fmt.Fprintf(&chroot, "chown -R %s:%s /home/%s/.ssh\n", u, u, u)
	// systemd-networkd DHCP covers whichever NIC name the installed
	// system lands on (enp1s0 under predictable names, eth0 under
	// net.ifnames=0); ifupdown's eth0 stanzas stay harmless.
	fmt.Fprintf(&chroot, `mkdir -p /etc/systemd/network
printf '[Match]\nName=e*\n\n[Network]\nDHCP=yes\n' > /etc/systemd/network/99-qp.network
systemctl enable systemd-networkd ssh 2>/dev/null || systemctl enable sshd || true
ln -sf /run/systemd/resolve/stub-resolv.conf /etc/resolv.conf 2>/dev/null || true
systemctl enable systemd-resolved 2>/dev/null || true
sed -i 's/^GRUB_CMDLINE_LINUX_DEFAULT="/&console=ttyS0 /' /etc/default/grub 2>/dev/null
update-grub 2>/dev/null || grub-mkconfig -o /boot/grub/grub.cfg 2>/dev/null || true
`)
	payload := base64.StdEncoding.EncodeToString([]byte(chroot.String()))
	return fmt.Sprintf(`disk = "/dev/vda"
scheme_type = "guided"
force_wipe = true
unattended = true
reboot_after = false
separate_boot = false
extra_commands = ["echo %s | base64 -d | bash"]
`, payload)
}
