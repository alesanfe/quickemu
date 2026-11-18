package main

import (
	"fmt"
	"golang.org/x/crypto/ssh"
	"os"
	"strings"
)

// runner_guest.go: guest-side helpers — package-manager detect,
// privilege escalation, install command shaping and small file utils.

// --- guest helpers -----------------------------------------------------

// detectPkgMgr sniffs the guest for a supported package manager.
func detectPkgMgr(c *ssh.Client) string {
	for _, pm := range []struct{ name, probe string }{
		{"apt", "command -v apt-get"},
		{"apk", "command -v apk"},
		{"dnf", "command -v dnf"},
		{"zypper", "command -v zypper"},
		{"pacman", "command -v pacman"},
	} {
		if _, rc, err := sshExec(c, pm.probe); err == nil && rc == 0 {
			return pm.name
		}
	}
	return ""
}

// priv returns the privilege prefix for guest commands — providers
// that log in as root (alpine unattended) need none, everyone else
// goes through sudo.
func (r *runCtx) priv() string {
	if r.prov.sshUser(r.p) == "root" {
		return ""
	}
	return "sudo "
}

func pkgInstallCmd(pm, pkg, priv string) (string, error) {
	q := shellQ(pkg)
	switch pm {
	case "apt":
		// DPkg::Lock::Timeout: unattended-upgrades/cloud-init hold the
		// dpkg lock well past 'cloud-init status --wait' on Debian.
		lock := " -o DPkg::Lock::Timeout=600 "
		return priv + "DEBIAN_FRONTEND=noninteractive apt-get" + lock + "install -y " + q +
			" || (" + priv + "apt-get" + lock + "update && " + priv + "DEBIAN_FRONTEND=noninteractive apt-get" + lock + "install -y " + q + ")", nil
	case "apk":
		return priv + "apk add " + q, nil
	case "dnf":
		return priv + "dnf install -y " + q, nil
	case "zypper":
		return priv + "zypper --non-interactive install " + q, nil
	case "pacman":
		return priv + "pacman -S --noconfirm " + q, nil
	}
	return "", fmt.Errorf("unsupported package manager %s", pm)
}

// installGuestAgent lands qemu-guest-agent on every guest where a
// supported package manager exists — the QMP guest channel (clean
// shutdown, IP reporting) should be present on any provisioned VM,
// not opt-in per profile. Best-effort by contract: a guest without
// the package (or without a supported pm — Void/Gentoo/BSD get the
// agent from their install payload instead) reports a note, never a
// failure.
func (r *runCtx) installGuestAgent(c *ssh.Client, priv string) {
	pm := detectPkgMgr(c)
	if pm == "" {
		return
	}
	cmd, err := pkgInstallCmd(pm, "qemu-guest-agent", priv)
	if err != nil {
		return
	}
	out, rc, err := sshExec(c, cmd+" 2>&1")
	if err != nil || rc != 0 {
		r.e.progress("provision",
			"qemu-guest-agent not installable — skipping: "+tailLines(out, 1))
		return
	}
	// Enable+start under whatever init the guest runs. qemu-guest-agent
	// ships a service unit on systemd/openrc/sysv with the same name.
	for _, en := range []string{
		priv + "systemctl enable --now qemu-guest-agent",
		priv + "rc-update add qemu-guest-agent default && " +
			priv + "rc-service qemu-guest-agent start",
		priv + "service qemu-guest-agent start",
	} {
		if _, rc, _ := sshExec(c, en+" >/dev/null 2>&1"); rc == 0 {
			r.e.progress("provision", "qemu-guest-agent installed + enabled")
			return
		}
	}
	r.e.progress("provision", "qemu-guest-agent installed (no svc manager matched)")
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}

func moveFile(src, dst string) {
	if b, err := os.ReadFile(src); err == nil {
		_ = os.WriteFile(dst, b, 0o600)
		_ = os.Remove(src)
	}
}
