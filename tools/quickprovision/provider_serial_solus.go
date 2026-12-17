package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ulikunitz/xz"
)

// provider_serial_solus.go — Solus live ISO -> installed system,
// serial-driven clone (turnkey-clone pattern applied to Solus's
// Calamares-only media).
//
// Confirmed on real boots of Solus-4.4-Budgie.iso:
//   - kernel=/boot/kernel, initrd=/boot/initrd.img, volid=SolusLiveBudgie
//   - squashfs=/LiveOS/squashfs.img (dracut dmsquash-live layout);
//     the real rootfs is the nested LiveOS/rootfs.img ext4 image
//   - dracut honours init= post-switch_root → PID1 shell inside the
//     live rootfs (full userland: useradd, mkfs, eopkg, grub-install)
//   - clr-boot-manager writes grub.cfg but never MBR boot code →
//     unconditional grub-install --target=i386-pc
//   - the live openssh package is CLIENT-ONLY (no sshd, no unit) —
//     Solus splits the server into the openssh-server package, which
//     install.sh installs inside the chroot (NAT is up before the
//     script runs: the pre-step configures a static 10.0.2.15)

type solusClone struct{}

func (s *solusClone) id() string                 { return "solus-clone" }
func (s *solusClone) needsSecondBoot() bool      { return true }
func (s *solusClone) interactive() bool          { return false }
func (s *solusClone) completion() completion     { return completion{kind: completePoweroff} }
func (s *solusClone) postInstallFiles() []string { return nil }
func (s *solusClone) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso", "keep_media"}
}
func (s *solusClone) sshUser(p *Profile) string { return p.Identity.Username }

func (s *solusClone) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	reattachISO := ""
	if iso == "" {
		// Re-run after a completed install: dropConfKeys removed
		// iso= but acquire-image already downloaded the medium
		// into vmDir — reattach it so the live boot has media.
		if ents, e := os.ReadDir(r.vmDir); e == nil {
			for _, en := range ents {
				if strings.HasSuffix(strings.ToLower(en.Name()), ".iso") {
					reattachISO = filepath.Join(r.vmDir, en.Name())
					break
				}
			}
		}
		if reattachISO == "" {
			return fmt.Errorf("conf %s has no iso= — is this a Solus ISO VM?", r.confPath)
		}
		iso = reattachISO
	} else {
		iso = resolveConfPath(r.confPath, iso)
	}
	got, err := extractCandidates(iso, r.vmDir, [][]string{
		// Confirmed on Solus-4.4-Budgie.iso (Rock Ridge): the kernel
		// ships as /boot/kernel with no extension; initrd is
		// /boot/initrd.img. isolinux.cfg is unreachable on partial
		// downloads (sector ~200M) but the loader pair is fixed.
		{"boot", "kernel", "initrd.img"},
		{"isolinux", "kernel", "initrd.img"},
	})
	if err != nil {
		return fmt.Errorf("solus boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	// Prefetch the openssh-server dep closure into the seed dir — the
	// fetched names are baked into install.sh's fetch loop.
	pkgNames, err := fetchSolusPackages(r.artDir)
	if err != nil {
		return fmt.Errorf("solus package bundle: %w", err)
	}
	// The seed server binds first so install.sh can embed its port:
	// the chroot fetches the openssh bundle from the same origin that
	// served install.sh itself.
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderSolusCloneInstall(r.p, hash, keys, port, pkgNames)), 0o644); err != nil {
		return err
	}
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = firstOf(got, "kernel", "vmlinuz")
	edits["initrd"] = firstOf(got, "initrd.img", "initrd")
	// Dracut dmsquash-live honours init= as the *post-switch_root*
	// init, so init=/bin/sh lands a PID1 shell inside the live
	// rootfs — full Solus userland (useradd, mkfs, eopkg) without
	// needing a chroot for tools. The medium stays mounted under
	// /run/initramfs/live.
	// Mirrors the real isolinux append on Solus-4.4-Budgie.iso:
	//   initrd=/boot/initrd.img root=live:CDLABEL=<volid> ro rd.luks=0
	//   rd.md=0 rd.live.overlay.overlayfs=1 quiet splash --
	// console=ttyS0 + init=/bin/sh swap the GUI boot for a serial PID1
	// shell inside the live rootfs.
	bootArgs := "console=ttyS0 init=/bin/sh"
	if label, lerr := isoLabel(iso); lerr == nil && label != "" {
		// rd.retry keeps dracut polling for the CDLABEL device
		// instead of dropping to the curl-less emergency shell on
		// slow QEMU cdrom enumeration (observed flake run1-vs-run2).
		bootArgs = "root=live:CDLABEL=" + label +
			" ro rd.luks=0 rd.md=0 rd.live.overlay.overlayfs=1 rd.retry=90 " + bootArgs + " --"
	}
	edits["boot_args"] = bootArgs
	// keep_media: the launcher strips iso= when the disk already
	// holds a filesystem ("used" probe) — right for normal VMs but it
	// removes the live medium dracut needs on RETRIED installs over a
	// partially-written clone disk (observed: second run booted with
	// no cdrom, dracut timed out on /dev/disk/by-label/SolusLiveBudgie).
	edits["keep_media"] = "on"
	// Reattach the medium a prior dropConfKeys removed — without it
	// the live boot has nothing to mount.
	if reattachISO != "" {
		edits["iso"] = reattachISO
	}
	// Solus live media is dual-mode but the cloned system's
	// bootloader path is unverified — SeaBIOS until proven otherwise.
	if r.p.Machine.Boot == "" {
		edits["boot"] = "legacy"
	}
	return confSet(r.confPath, edits)
}

func (s *solusClone) driveInstall(ctx context.Context, r *runCtx) error {
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint:  `\[rootfs ~\]#|emergency|login:`,
		loginReply: "exit\n",
		prompt:     `sh-[0-9.]+# |(^|\n)# `,
		pre: "export PATH=/usr/sbin:/usr/bin:/sbin:/bin; " + slirpLinkUp +
			"ip addr add 10.0.2.15/24 dev $q 2>/dev/null; " +
			"ip route add default via 10.0.2.2 dev $q 2>/dev/null; " +
			"echo nameserver 10.0.2.3 > /etc/resolv.conf",
		doneMarker: `QP-SOLUS-DONE`,
		failMarker: `QP-SOLUS-FAILED rc=[0-9]+`,
	})
}

// solusPackageIndex is the live Solus repo index — the ISO's pinned
// repo (cdn.getsol.us/repo/shannon) serves 404 for every package URL
// today while the index itself still refreshes; packages.getsol.us
// is the host that actually serves them (verified 2026-11-21).
const solusPackageIndex = "https://packages.getsol.us/unstable/eopkg-index.xml.xz"

// solusSeedPackages roots the dependency walk. The live payload ships
// the openssh client only; sshd is the separate openssh-server.
// qemu-guest-agent rides along because the post-boot provision lane
// installs it anyway — pre-seeded it resolves from local files
// instead of a 24min+ python dep-resolution against the fresh index
// under TCG (observed 2026-11-21).
var solusSeedPackages = []string{"openssh-server", "openssh", "xauth", "qemu-guest-agent"}

// eopkgPackage is one <Package> definition in the eopkg index — the
// name, its downloadable artifact and the runtime dep names needed
// to close the install locally.
type eopkgPackage struct {
	Name string `xml:"Name"`
	URI  string `xml:"PackageURI"`
	Deps []struct {
		Name string `xml:",chardata"`
	} `xml:"RuntimeDependencies>Dependency"`
}

// fetchSolusPackages downloads the FULL runtime-dep closure of
// solusSeedPackages into artDir as <name>.eopkg. The 4.4 payload is
// ~19 months stale against the unstable repo, so eopkg upgrades the
// whole dependency tree (observed: 3.3GB of writes chasing releaseFrom
// floors) — a partial bundle just moves those fetches onto the TCG
// guest's 80KB/s link and blows the install window. Host-side the
// whole closure is ~200MB over LAN-speed links.
func fetchSolusPackages(artDir string) ([]string, error) {
	cli := &http.Client{Timeout: 120 * time.Second}
	resp, err := cli.Get(solusPackageIndex)
	if err != nil {
		return nil, fmt.Errorf("eopkg index fetch: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("eopkg index: HTTP %d", resp.StatusCode)
	}
	xzr, err := xz.NewReader(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("eopkg index xz: %w", err)
	}
	pkgs := map[string]*eopkgPackage{}
	dec := xml.NewDecoder(xzr)
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "Package" {
			continue
		}
		var p eopkgPackage
		if err := dec.DecodeElement(&p, &se); err != nil || p.Name == "" || p.URI == "" {
			continue
		}
		if strings.HasSuffix(p.Name, "-dbginfo") || strings.HasSuffix(p.Name, "-devel") ||
			strings.HasSuffix(p.Name, "-doc") || strings.HasSuffix(p.Name, "-32bit") {
			continue
		}
		pkgs[p.Name] = &p
	}
	seen := map[string]bool{}
	queue := append([]string{}, solusSeedPackages...)
	var names []string
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if seen[n] {
			continue
		}
		seen[n] = true
		p, ok := pkgs[n]
		if !ok {
			continue // absent from the index — eopkg resolves it
		}
		names = append(names, n)
		for _, d := range p.Deps {
			if !seen[d.Name] {
				queue = append(queue, d.Name)
			}
		}
	}
	for _, n := range names {
		uri := "https://packages.getsol.us/unstable/" + pkgs[n].URI
		pr, err := cli.Get(uri)
		if err != nil {
			return nil, fmt.Errorf("%s fetch: %w", n, err)
		}
		if pr.StatusCode != 200 {
			pr.Body.Close()
			return nil, fmt.Errorf("%s: HTTP %d", n, pr.StatusCode)
		}
		f, err := os.Create(filepath.Join(artDir, n+".eopkg"))
		if err != nil {
			pr.Body.Close()
			return nil, err
		}
		_, err = io.Copy(f, pr.Body)
		f.Close()
		pr.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%s write: %w", n, err)
		}
	}
	return names, nil
}

// renderSolusCloneInstall mirrors renderTurnkeyCloneInstall for the
// Solus live rootfs: mount the squashfs + nested rootfs.img, tar-clone
// onto ext4, chroot fixups (user/keys/groups/openssh-server/hostname/
// de-live), bootloader. The desktop ships in the image; only the
// server half of openssh is missing from the live payload.
func renderSolusCloneInstall(p *Profile, hash string, keys []string, seedPort int, pkgs []string) string {
	u := p.Identity.Username
	var b strings.Builder
	emitSolusBase(&b, p, u, hash, keys, seedPort, pkgs)
	emitSolusServices(&b, p)
	return b.String()
}

// emitSolusBase writes the payload fetch + de-live pass and the
// identity provisioning for the cloned Solus system.
func emitSolusBase(b *strings.Builder, p *Profile, u, hash string, keys []string, seedPort int, pkgs []string) {
	b.WriteString(`#!/bin/sh
# Solus live rootfs -> installed system clone. Same contract as the
# turnkey path: set -e + a self-constructed fail marker so a partial
# clone can never read as success.
set -ex
TM="QP-SOLUS-"
trap 'rc=$?; [ $rc -ne 0 ] && echo "${TM}FAILED rc=$rc"' EXIT
mount -t proc proc /proc 2>/dev/null || true
mount -t sysfs sysfs /sys 2>/dev/null || true
mount -t devtmpfs devtmpfs /dev 2>/dev/null || true
mount -t devpts devpts /dev/pts 2>/dev/null || true
mkdir -p /dev/shm 2>/dev/null || true

# --- locate the squashfs on the live medium -------------------------
SQ=""
for c in /run/initramfs/live/LiveOS/squashfs.img \
         /run/initramfs/squashfs/LiveOS/squashfs.img \
         /run/live/medium/LiveOS/squashfs.img \
         /cdrom/LiveOS/squashfs.img \
         /mnt/iso/LiveOS/squashfs.img; do
  [ -f "$c" ] && SQ="$c" && break
done
if [ -z "$SQ" ]; then
  mkdir -p /mnt/iso
  mount -o ro /dev/sr0 /mnt/iso 2>/dev/null || mount -o ro /dev/cdrom /mnt/iso || true
  for c in /mnt/iso/LiveOS/squashfs.img /mnt/iso/live/filesystem.squashfs; do
    [ -f "$c" ] && SQ="$c" && break
  done
fi
echo "SQ=$SQ"
[ -n "$SQ" ] && [ -f "$SQ" ] || { echo "${TM}FAILED nosquashfs"; exit 1; }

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
blockdev --rereadpt "$DISK" 2>/dev/null || true
sleep 2
if [ ! -b "${DISK}1" ]; then
  DMJ=$(cat "/sys/class/block/$(basename "${DISK}1")/dev" 2>/dev/null)
  [ -n "$DMJ" ] && mknod "${DISK}1" b ${DMJ/:/ }
fi
[ -b "${DISK}1" ] || { echo "${TM}FAILED nopart"; exit 1; }
mkfs.ext4 -F -L solusroot "${DISK}1"

# Fedora-style live layout: the squashfs only holds LiveOS/rootfs.img —
# the actual root filesystem is the nested ext4 image inside it.
mkdir -p /mnt/src /mnt/root /mnt/dst
mount -o loop,ro "$SQ" /mnt/src || { echo "${TM}FAILED sqmount"; exit 1; }
SRC=/mnt/src
if [ -f /mnt/src/LiveOS/rootfs.img ]; then
  mount -o loop,ro /mnt/src/LiveOS/rootfs.img /mnt/root || { echo "${TM}FAILED rootfsmount"; exit 1; }
  SRC=/mnt/root
fi
mount "${DISK}1" /mnt/dst
# tar-pipe clone: cp -a segfaults inside the Solus live env on
# xattr-carrying files (libc crash observed mid-copy on 4.4 Budgie);
# tar preserves mode/symlinks/mtimes without touching libattr paths.
tar -C "$SRC" -cf - . | tar -C /mnt/dst -xf - || { echo "${TM}FAILED cp"; exit 1; }
sync
# Keep SRC mounted through the chroot — the soname-compat pass below
# restores from it whatever versioned libs a forced upgrade dropped.

mkdir -p /mnt/dst/boot /mnt/dst/proc /mnt/dst/sys /mnt/dst/dev/pts
mount --bind /dev /mnt/dst/dev
mount -t proc proc /mnt/dst/proc
mount -t sysfs sysfs /mnt/dst/sys
mount -t devpts devpts /mnt/dst/dev/pts
# DNS for eopkg inside the chroot (the clone's /etc/resolv.conf is a
# dangling run/* symlink in the cold image).
cp -L /etc/resolv.conf /mnt/dst/etc/resolv.conf 2>/dev/null || true

ROOTUUID=$(blkid -s UUID -o value "${DISK}1")
cat > /mnt/dst/etc/fstab <<EOF
UUID=$ROOTUUID / ext4 defaults 0 1
EOF
`)
	fmt.Fprintf(b, "echo %s > /mnt/dst/etc/hostname\n", p.Identity.Hostname)
	fmt.Fprintf(b, "grep -q %[1]s /mnt/dst/etc/hosts || echo '127.0.1.1 %[1]s' >> /mnt/dst/etc/hosts\n",
		p.Identity.Hostname)
	b.WriteString(`cat /proc/sys/kernel/random/uuid > /mnt/dst/etc/machine-id 2>/dev/null || true
rm -f /mnt/dst/etc/ssh/ssh_host_*

# Fetch the openssh bundle from the seed HTTP INTO the target's /tmp
# — done in the live env (curl is guaranteed there; it fetched this
# script) so the chroot only needs eopkg. Host bridge = LAN speed.
mkdir -p /mnt/dst/tmp/qp-pkgs
`)
	fmt.Fprintf(b, "for p in %s; do curl -sf -o /mnt/dst/tmp/qp-pkgs/$p.eopkg http://10.0.2.2:%d/$p.eopkg || true; done\n",
		strings.Join(pkgs, " "), seedPort)
	b.WriteString(`chroot /mnt/dst /bin/bash -s <<'CHROOT'
set -ex
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
TM="QP-SOLUS-"
`)
	fmt.Fprintf(b, "QPUSER='%s'\n", u)
	if u != "root" {
		fmt.Fprintf(b, "useradd -m -s /bin/bash %s 2>/dev/null || true\n", u)
		// Desktop parity with the live user: sudo + hardware groups
		// (observed gap — the clone left dev in only its own group).
		fmt.Fprintf(b, "for g in sudo wheel dialout audio video cdrom lpadmin fuse plugdev; do getent group $g >/dev/null && usermod -aG $g %s; done; true\n", u)
	}
	fmt.Fprintf(b, "usermod -p '%s' %s\n", hash, u)
	fmt.Fprintf(b, "usermod -p '%s' root\n", hash)
	fmt.Fprintf(b, "mkdir -p /home/%s/.ssh /root/.ssh\n", u)
	fmt.Fprintf(b, "cat > /home/%s/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", u, strings.Join(keys, "\n"))
	fmt.Fprintf(b, "cat > /root/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", strings.Join(keys, "\n"))
	fmt.Fprintf(b, "chmod 700 /home/%s/.ssh /root/.ssh; chmod 600 /home/%s/.ssh/authorized_keys /root/.ssh/authorized_keys\n", u, u)
	fmt.Fprintf(b, "chown -R %s:%s /home/%s/.ssh; chown -R root:root /root/.ssh\n", u, u, u)
	if u != "root" {
		fmt.Fprintf(b, "mkdir -p /etc/sudoers.d; echo '%s ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/%s; chmod 440 /etc/sudoers.d/%s\n", u, u, u)
	}
}

// emitSolusServices writes the sshd assert, the optional autologin
// drop-in and the clr-boot-manager/grub tail.
func emitSolusServices(b *strings.Builder, p *Profile) {
	b.WriteString(`# sshd: the live payload ships only the openssh CLIENT — the
# server is the separate openssh-server package (observed: cloned
# system had no /usr/sbin/sshd and no sshd.service; :22 refused).
# The .eopkg bundle is fetched from the seed HTTP (host bridge —
# LAN speed, no DNS needed) and installed locally; guest-side eopkg
# fetches under TCG proved 30-45min slow. The repo repoint stays so
# the LATER provision-phase eopkg installs work over SSH — the
# image's "Solus" repo points at cdn.getsol.us/repo/shannon whose
# package URLs ALL 404 today.
eopkg -y remove-repo Solus 2>/dev/null || true
eopkg -y add-repo --ignore-check Solus https://packages.getsol.us/unstable/eopkg-index.xml.xz 2>&1 | tail -5 || true
# --ignore-file-conflicts: the frozen payload ships openssl-11 which
# claims /usr/bin/openssl + /etc/ssl paths the new openssl 3.x needs
# (observed: eopkg aborted the whole batch listing them; openssl-11
# no longer exists in the repo so it can't be co-upgraded — the flag
# lets 3.x win the shared paths while 1.1's compat libs stay for
# revdeps elsewhere in the desktop payload).
# --ignore-dependency: the bundle is already the full BFS closure, so
# eopkg's python dep-solver (30-45min parsing the 40MB index under
# TCG — observed: two await-install timeouts at exactly 45m) buys us
# nothing; skipping it turns the install into a pure local unpack.
# Install ONLY what the snapshot lacks: handing eopkg a package that
# is already installed upgrades it in place and drops the old soname
# the cloned binaries still link (observed on the real run — the
# batch's libffi 7->8 upgrade removed libffi.so.7, which broke
# slick-greeter, budgie-daemon and budgie-wm; the desktop could never
# render). missing ∩ closure stays dep-closed, so the batch remains
# fully local — and --ignore-safety keeps eopkg's safety switch from
# escalating this into a ~500-package distro upgrade.
eopkg list-installed 2>/dev/null | awk '{print $1}' > /tmp/qp-installed
inst=""
for f in /tmp/qp-pkgs/*.eopkg; do
  n=$(basename "$f" .eopkg)
  grep -qx "$n" /tmp/qp-installed || inst="$inst $f"
done
eopkg install -y --ignore-dependency --ignore-file-conflicts --ignore-safety $inst 2>&1 | tail -15 || true
# Pipe-through-tail masks eopkg's rc — assert the binary itself so
# a failed install can never read as success.
[ -x /usr/sbin/sshd ] || { echo "${TM}FAILED nosshd"; exit 1; }
# --ignore-dependency also skipped versioned deps: a fresh binary can
# still need a newer glibc/openssl/etc than the 2024 snapshot ships.
# ldd -r surfaces that as "not found" or "undefined symbol" — in that
# case fall back to installing the whole local bundle (real upgrades,
# still offline); the soname-compat pass outside then restores any
# old-versioned library the payload binaries still link.
if ldd -r /usr/sbin/sshd /usr/sbin/qemu-ga /usr/bin/qemu-ga 2>/dev/null | grep -qE 'not found|undefined'; then
  eopkg install -y --ignore-dependency --ignore-file-conflicts --ignore-safety /tmp/qp-pkgs/*.eopkg 2>&1 | tail -10 || true
  ldd -r /usr/sbin/sshd 2>/dev/null | grep -qE 'not found|undefined' && { echo "${TM}FAILED sshdlink"; exit 1; }
fi
# usysconf materializes the stateless /etc defaults (Solus keeps
# package configs under /usr/share/defaults/etc and syncs missing
# files at boot; in a cold clone that sync has not run yet).
usysconf run 2>&1 | tail -10 || true
ssh-keygen -A
systemctl unmask sshd 2>/dev/null || true
systemctl enable sshd NetworkManager 2>/dev/null || true
[ -f /usr/lib/systemd/system/sshd.service ] && \
  ln -sf /usr/lib/systemd/system/sshd.service /etc/systemd/system/multi-user.target.wants/sshd.service 2>/dev/null || true
# The cloned /etc/ssh is nearly empty (stateless) — write the real
# sshd_config outright so the drop-in dir is always included.
cat > /etc/ssh/sshd_config <<'CFG'
Include /etc/ssh/sshd_config.d/*.conf
PasswordAuthentication yes
PubkeyAuthentication yes
PermitRootLogin prohibit-password
CFG
mkdir -p /etc/ssh/sshd_config.d
printf 'PasswordAuthentication yes\nPubkeyAuthentication yes\n' > /etc/ssh/sshd_config.d/99-qp.conf
# Serial console on the installed system — clr-boot-manager reads
# /etc/kernel/cmdline.d/*.conf, grub reads GRUB_CMDLINE_LINUX_DEFAULT.
# The getty is enabled explicitly as well: kernel cmdline alone did
# not produce a serial login on the real cloned boot.
mkdir -p /etc/kernel/cmdline.d
echo 'console=ttyS0' > /etc/kernel/cmdline.d/qp-serial.conf
[ -f /etc/kernel/cmdline ] || echo 'console=ttyS0' > /etc/kernel/cmdline
grep -q 'console=ttyS0' /etc/kernel/cmdline 2>/dev/null || echo 'console=ttyS0' >> /etc/kernel/cmdline
systemctl enable serial-getty@ttyS0.service 2>/dev/null || true
[ -f /etc/default/grub ] && ! grep -q 'console=ttyS0' /etc/default/grub && \
  sed -i 's/GRUB_CMDLINE_LINUX_DEFAULT="\(.*\)"/GRUB_CMDLINE_LINUX_DEFAULT="\1 console=ttyS0"/' /etc/default/grub || true
# De-live the cloned rootfs: the live image ships a LightDM autologin
# for user "live" plus a Calamares "Install OS" launcher — an installed
# system must greet the provisioned identity user, not the installer.
# The live autologin lives in the VENDOR config
# /usr/share/lightdm/lightdm.conf.d/budgie_config.conf (observed:
# autologin-user=live survived an /etc-only rewrite and the greeter
# still listed "Live User") — neutralize it in every conf file, then
# write the real autologin drop-in when the profile asks for it.
for f in /etc/lightdm/lightdm.conf /etc/lightdm/lightdm.conf.d/*.conf \
         /usr/share/lightdm/lightdm.conf.d/*.conf \
         /usr/share/lightdm/lightdm.conf /etc/sddm.conf /etc/sddm.conf.d/*.conf /etc/gdm/custom.conf; do
  [ -f "$f" ] && sed -i "s/^autologin-user[[:space:]]*=[[:space:]]*live/#autologin-user=live/" "$f" 2>/dev/null || true
done
rm -f /etc/xdg/autostart/*calamares* /etc/xdg/autostart/*os-installer* 2>/dev/null || true
rm -f /home/*/Desktop/*[Ii]nstall* /home/live/Desktop/* 2>/dev/null || true
rm -f /usr/share/applications/*calamares*.desktop 2>/dev/null || true
id live >/dev/null 2>&1 && { usermod -L live; usermod -s /usr/sbin/nologin live 2>/dev/null || usermod -s /sbin/nologin live; } || true
`)
	if p.Identity.Autologin {
		b.WriteString(`mkdir -p /etc/lightdm/lightdm.conf.d
cat > /etc/lightdm/lightdm.conf.d/99-qp-autologin.conf <<AUTO
[Seat:*]
autologin-user=$QPUSER
autologin-user-timeout=0
AUTO
`)
	}
	b.WriteString(`# Solus-native bootloader: clr-boot-manager generates the grub.cfg
# (and syncs kernels into /boot) for legacy boots, but it never
# writes MBR boot code inside a chroot — a disk cloned this way had
# a valid partition table and an all-zero boot sector (observed:
# "Booting from Hard Disk" hang). grub-install is therefore
# UNCONDITIONAL: it embeds i386-pc core.img into the post-MBR gap
# and leaves CBM's grub.cfg in place. If i386-pc modules are absent
# the whole install fails loud — a silent unbootable disk is worse.
clr-boot-manager update 2>&1 | tail -8 || true
GRUBDEV=/dev/vda; [ -b /dev/vda ] || GRUBDEV=/dev/sda
grub-install --target=i386-pc "$GRUBDEV" 2>&1 | tail -8
[ -s /boot/grub/grub.cfg ] || grub-mkconfig -o /boot/grub/grub.cfg 2>&1 | tail -3
# Fail loudly if the MBR boot code (first 440 bytes) is still zero.
dd if="$GRUBDEV" bs=440 count=1 2>/dev/null | od -An -vtx1 | tr -d ' \n' | grep -q '[1-9a-f]' \
  || { echo "${TM}FAILED nobootcode"; exit 1; }
[ -s /boot/grub/grub.cfg ] || { echo "${TM}FAILED nogrubcfg"; exit 1; }
sync
CHROOT

# Soname-compat pass: if eopkg still upgraded a lib the frozen payload
# binaries link (version-floored dep, file-conflict winner), the old
# soname is gone and every binary needing it fails to start — the real
# run lost libffi.so.7 this way. Restore any versioned .so the live
# rootfs has that the target lost, then re-index: soname-versioned
# libraries are built to coexist.
for d in lib lib64 usr/lib usr/lib64; do
  [ -d "$SRC/$d" ] || continue
  for l in "$SRC/$d"/*.so.*; do
    [ -e "$l" ] || continue
    n=${l##*/}
    [ -e "/mnt/dst/$d/$n" ] || cp -a "$l" "/mnt/dst/$d/$n" 2>/dev/null || true
  done
done
chroot /mnt/dst /sbin/ldconfig 2>/dev/null || chroot /mnt/dst /usr/sbin/ldconfig 2>/dev/null || true
[ "$SRC" = /mnt/root ] && umount /mnt/root 2>/dev/null || true
umount /mnt/src 2>/dev/null || true

echo "QP-SOLUS-DONE"
sync
umount /mnt/dst/dev/pts /mnt/dst/dev /mnt/dst/proc /mnt/dst/sys /mnt/dst 2>/dev/null || true
poweroff -f 2>/dev/null || echo o > /proc/sysrq-trigger
`)
}
