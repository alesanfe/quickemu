package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// provider_answerfile_rancheros.go — RancherOS via its cloud-init
// url datasource.
//
// The ISO's stock global.cfg already autologins ttyS0; we add
// rancher.cloud_init.datasources=[url:…] pointing at a cloud-config
// served over slirp. `user-data` carries write_files → /etc/rc.local,
// which — guarded by the install medium being attached — runs
// `ros install -f --no-reboot`, echoes ROS_RC to ttyS0 and powers
// off. `config.yaml` is the config `ros install -c` persists to the
// state partition: same identity, no installer plumbing, so the
// installed boot is clean. needsSecondBoot covers the poweroff →
// disk boot → ssh(rancher) path.
type rancherosConfigURL struct{}

func (r *rancherosConfigURL) id() string            { return "rancheros-configurl" }
func (r *rancherosConfigURL) needsSecondBoot() bool { return true }
func (r *rancherosConfigURL) interactive() bool     { return false }

func (r *rancherosConfigURL) completion() completion {
	return completion{
		kind: completePoweroff,
		// rc.local powers off even when ros install fails — without
		// this the failed install reads as a clean finish.
		failRegex: `ROS_RC=[1-9]`,
	}
}
func (r *rancherosConfigURL) postInstallFiles() []string { return nil }
func (r *rancherosConfigURL) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}

// RancherOS's stock account is `rancher` (passwordless sudo); the
// top-level ssh_authorized_keys lands on it.
func (r *rancherosConfigURL) sshUser(p *Profile) string { return "rancher" }

func (r *rancherosConfigURL) prepare(run *runCtx) error {
	iso := confGet(run.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a rancheros ISO VM?", run.confPath)
	}
	iso = resolveConfPath(run.confPath, iso)
	// Boot pair names are versioned (vmlinuz-4.14.138-rancher,
	// initrd-v1.5.8) — extractDirPair requires exactly 1+1 in /boot.
	got, err := extractDirPair(iso, "boot", run.vmDir)
	if err != nil {
		return fmt.Errorf("rancheros boot files: %w", err)
	}
	keys := append([]string{run.kp.pub}, run.p.Identity.SSHAuthorizedKeys...)
	// Filenames must live in seedPublicFiles — the seed handler 404s
	// anything else (verified live: GET /boot.yaml → 404). user-data
	// is the cloud-init-canonical boot config; config.yaml is what
	// `ros install -c` persists to the state partition.
	if err := os.WriteFile(filepath.Join(run.artDir, "config.yaml"),
		[]byte(renderRancherosConfig(run.p, keys, "", false)), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(run.artDir)
	if err != nil {
		return err
	}
	run.seedSrv = srv
	// user-data is written AFTER the port is known — rc.local needs
	// the config.yaml URL baked in. The server reads files per
	// request, so this is safe: the guest only boots after prepare.
	installURL := fmt.Sprintf("http://10.0.2.2:%d/config.yaml", port)
	if err := os.WriteFile(filepath.Join(run.artDir, "user-data"),
		[]byte(renderRancherosConfig(run.p, keys, installURL, true)), 0o644); err != nil {
		return err
	}
	bootURL := fmt.Sprintf("http://10.0.2.2:%d/user-data", port)
	run.e.progress("prepare",
		fmt.Sprintf("rancheros config served at %s", bootURL))
	edits := commonConfEdits(run)
	delete(edits, "seed")
	edits["kernel"] = got["kernel"]
	edits["initrd"] = got["initrd"]
	// Stock global.cfg APPEND keeps autologin+consoles; the url
	// datasource makes cloud-init fetch user-data before docker.
	edits["boot_args"] = "rancher.autologin=tty1 rancher.autologin=ttyS0 " +
		"console=tty1 console=ttyS0 console=ttyS1 printk.devkmsg=on panic=10 " +
		"rancher.cloud_init.datasources=[url:" + bootURL + "]"
	// RancherOS 1.5.x installs a syslinux/MBR bootloader — verified
	// live: under OVMF the second boot found no EFI entry and fell to
	// PXE. SeaBIOS boots both phases: the live boot loads
	// -kernel/-initrd directly (firmware-agnostic) and the installed
	// syslinux MBR is exactly what legacy BIOS reads.
	edits["boot"] = "legacy"
	return confSet(run.confPath, edits)
}

// renderRancherosConfig emits the cloud-config. installer=true adds
// the write_files → rc.local that runs ros install once, guarded by
// /dev/sr0 so the installed boot (iso dropped from the conf) skips
// it entirely.
func renderRancherosConfig(p *Profile, keys []string, installURL string, installer bool) string {
	var b strings.Builder
	b.WriteString("#cloud-config\n")
	fmt.Fprintf(&b, "hostname: %s\n", p.Identity.Hostname)
	b.WriteString("ssh_authorized_keys:\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "  - %s\n", k)
	}
	if !installer {
		return b.String()
	}
	b.WriteString(`write_files:
  - path: /etc/rc.local
    permissions: "0755"
    owner: root
    content: |
      #!/bin/bash
      # quickprovision: install to disk once. The conf drops iso=
      # for the installed boot, so /dev/sr0 is absent there and this
      # exits before touching anything.
      [ -b /dev/sr0 ] || exit 0
      export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
      wait-for-docker
      command -v ros >/dev/null 2>&1 || { echo "ROS_RC=127" > /dev/ttyS0; exit 1; }
      ros install -f --no-reboot -d /dev/vda \
        -c ` + installURL + ` > /dev/ttyS0 2>&1
      echo "ROS_RC=$?" > /dev/ttyS0
      poweroff -f 2>/dev/null || shutdown -h now 2>/dev/null || halt -f 2>/dev/null
`)
	return b.String()
}
