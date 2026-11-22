package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
		{"boot", "vmlinuz-linux", "initramfs-linux.img"},
	}},
	{"debianlive", [][]string{
		{"live", "vmlinuz", "initrd.img"},
		{"live", "vmlinuz0", "initrd0.img"},
		{"live", "vmlinuz", "initrd"},
		{"d-live", "vmlinuz", "initrd.img"},
	}},
	{"casper", [][]string{
		{"casper", "vmlinuz", "initrd"},
		{"casper", "vmlinuz", "initrd.img"},
		{"casper", "vmlinuz", "initrd.lz"},
	}},
	{"modular", [][]string{
		// slax/porteus/minios stack .sb/.xzm modules; antiX keeps a
		// single linuxfs squashfs — all keep kernel+initrd beside it
		// on the ISO, outside the merged rootfs.
		{"slax/boot", "vmlinuz", "initrfs.img"},
		{"boot/syslinux", "vmlinuz", "initrd.xz"},
		{"boot", "vmlinuz", "initrd.xz"},
		{"antiX", "vmlinuz", "initrd.gz"},
		{"minios/boot", "vmlinuz", "initrfs.img"},
		{"minios/boot", "vmlinuz", "initrd.img"},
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
	}},
}

// liveBootSpec picks the kernel args + clone mode for the family the
// ISO matched. archiso needs its own device hint or the initramfs
// drops to an emergency shell before airootfs mounts; manjaro's miso
// fork reads its own miso_* params, so both are passed — each
// initramfs ignores the other's.
func liveBootSpec(fam string, miso bool, label, host string) liveBoot {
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
			if miso {
				args += " misobasedir=manjaro misodevice=/dev/sr0"
			}
		}
		return liveBoot{args: args, merged: true}
	case fam == "debianlive":
		return liveBoot{args: "boot=live components hostname=" + host +
			" console=ttyS0 net.ifnames=0 init=/bin/sh"}
	case fam == "casper":
		return liveBoot{args: "boot=casper hostname=" + host +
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
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderLiveCloneInstall(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	label, _ := isoLabel(iso)
	miso, _ := isoHasTopDir(iso, "miso", "manjaro")
	spec := liveBootSpec(fam, miso, label, r.p.Identity.Hostname)
	r.e.progress("prepare", fmt.Sprintf("live family %s (merged=%v)", fam, spec.merged))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = firstOf(got, "vmlinuz-linux", "vmlinuz", "vmlinuz0", "vmlinuz64", "vmlinuz-lts", "kernel", "bzimage")
	edits["initrd"] = firstOf(got, "initramfs-linux.img", "initramfs.img", "initramfs-lts", "initrd.img", "initrd0.img", "initrfs.img", "initrd", "initrd.gz", "initrd.lz", "initrd.xz", "initrd64")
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
	"slax":     "root\ntoor\n",
	"porteus":  "root\ntoor\n",
	"minios":   "root\ntoor\n",
	"antix":    "root\nroot\n",
	"mxlinux":  "root\nroot\n",
	"pentoo":   "root\n",
	"finnix":   "root\n",
	"grml":     "root\n",
	"altlinux": "root\n",
}

// driveInstall waits for the root shell and hands install.sh to the
// shared serial driver: PID1 shells and archiso autologin both
// present a root prompt; a stray getty gets the OS's known login.
func (p *liveClone) driveInstall(ctx context.Context, r *runCtx) error {
	login := liveCloneLogin[r.p.System.OS]
	if login == "" {
		login = "root\n"
	}
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint:  `login:`,
		loginReply: login,
		prompt:     `sh-[0-9.]+# |# |root.{0,60}@.{0,60}#|]# `,
		pre: "export PATH=/usr/sbin:/usr/bin:/sbin:/bin; " +
			"for q in eth0 ens3 enp0s3 enp1s0; do ip link set $q up 2>/dev/null && break; done; " +
			"ip addr add 10.0.2.15/24 dev $q 2>/dev/null; " +
			"ip route add default via 10.0.2.2 dev $q 2>/dev/null; " +
			"echo nameserver 10.0.2.3 > /etc/resolv.conf",
		doneMarker: `__LIVECLONE_DONE__`,
		failMarker: `__LIVECLONE_FAIL__`,
	})
}

// renderLiveCloneInstall emits the install script run inside the live
// rootfs. Family-agnostic: the clone source is the merged "/" when it
// is a real rootfs, else the squashfs under the live mounts (plus the
// Fedora LiveOS/rootfs.img nesting). All profile values are
// interpolated host-side; the script carries no secrets beyond the
// already-hashed password.
func renderLiveCloneInstall(p *Profile, hash string, keys []string) string {
	u := p.Identity.Username
	var b strings.Builder
	b.WriteString(`#!/bin/sh
# generic live rootfs -> installed system clone (provider_serial_liveclone.go).
# set -e + explicit fail marker: a half-written disk must fail the run.
set -ex
TM="__LIVECLONE_"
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
           /run/archiso/bootmnt/arch/x86_64/airootfs.sfs \
           /run/miso/bootmnt/miso/x86_64/rootfs.sfs \
           /antiX/linuxfs /run/live/medium/antiX/linuxfs; do
    [ -f "$c" ] && SQ="$c" && break
  done
  if [ -z "$SQ" ]; then
    mkdir -p /mnt/iso
    mount -o ro /dev/sr0 /mnt/iso 2>/dev/null || mount -o ro /dev/cdrom /mnt/iso || true
    for c in /mnt/iso/LiveOS/squashfs.img /mnt/iso/live/filesystem.squashfs \
             /mnt/iso/antiX/linuxfs /mnt/iso/KNOPPIX/KNOPPIX; do
      [ -f "$c" ] && SQ="$c" && break
    done
  fi
  # Modular live stacks (slax .sb, porteus .xzm, minios .sb): no single
  # squashfs carries the rootfs — overlay-mount the sorted module set.
  if [ -z "$SQ" ]; then
    MODS=$(find /mnt/iso -maxdepth 3 \( -name '*.sb' -o -name '*.xzm' \) 2>/dev/null | sort)
    if [ -n "$MODS" ]; then
      LOWER=""
      i=0
      for m in $MODS; do
        i=$((i+1)); mkdir -p /mnt/mod$i
        mount -o loop,ro "$m" /mnt/mod$i 2>/dev/null && \
          LOWER="${LOWER:+$LOWER:}/mnt/mod$i"
      done
      if [ -n "$LOWER" ]; then
        mkdir -p /mnt/src
        mount -t overlay -o "lowerdir=$LOWER" overlay /mnt/src && SQ=overlay || true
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

# --- disk: MBR + one ext4 — i386-pc grub needs no ESP ----------------
DISK=/dev/vda
[ -b "$DISK" ] || DISK=/dev/sda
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
    if [ -n "$K" ] && [ -n "$I" ]; then
      cp "$K" /mnt/dst/boot/vmlinuz-live && cp "$I" /mnt/dst/boot/initrd-live && break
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
	fmt.Fprintf(&b, "echo %s > /mnt/dst/etc/hostname\n", p.Identity.Hostname)
	fmt.Fprintf(&b, "grep -q %[1]s /mnt/dst/etc/hosts || echo '127.0.1.1 %[1]s' >> /mnt/dst/etc/hosts\n",
		p.Identity.Hostname)
	b.WriteString(`cat /proc/sys/kernel/random/uuid > /mnt/dst/etc/machine-id 2>/dev/null || true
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

export DISK
chroot /mnt/dst /bin/sh -s <<'CHROOT'
set -ex
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
`)
	fmt.Fprintf(&b, "QPUSER='%s'\n", u)
	b.WriteString(`# Retire the live-session users — a cloned system greets the
# provisioned identity, not the installer persona.
for lu in live liveuser manjaro user anon; do
  [ "$lu" = "$QPUSER" ] || userdel -rf "$lu" 2>/dev/null || true
done
`)
	if u != "root" {
		fmt.Fprintf(&b, "useradd -m -s /bin/bash %s 2>/dev/null || useradd -m -s /bin/sh %s 2>/dev/null || true\n", u, u)
		fmt.Fprintf(&b, "for g in sudo wheel dialout audio video cdrom lpadmin fuse plugdev input render netdev; do getent group $g >/dev/null && usermod -aG $g %s; done; true\n", u)
	}
	fmt.Fprintf(&b, "usermod -p '%s' %s\n", hash, u)
	fmt.Fprintf(&b, "usermod -p '%s' root\n", hash)
	fmt.Fprintf(&b, "mkdir -p /home/%s/.ssh /root/.ssh\n", u)
	fmt.Fprintf(&b, "cat > /home/%s/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", u, strings.Join(keys, "\n"))
	fmt.Fprintf(&b, "cat > /root/.ssh/authorized_keys <<'KEYS'\n%s\nKEYS\n", strings.Join(keys, "\n"))
	fmt.Fprintf(&b, "chmod 700 /home/%s/.ssh /root/.ssh; chmod 600 /home/%s/.ssh/authorized_keys /root/.ssh/authorized_keys\n", u, u)
	fmt.Fprintf(&b, "chown -R %s:%s /home/%s/.ssh 2>/dev/null; chown -R root:root /root/.ssh\n", u, u, u)
	if u != "root" {
		fmt.Fprintf(&b, "mkdir -p /etc/sudoers.d; echo '%s ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/%s; chmod 440 /etc/sudoers.d/%s\n", u, u, u)
	}
	b.WriteString(`# sshd: assert first — most desktop lives ship openssh already.
# Missing → the native pm installs it through slirp; still missing is
# an honest install failure instead of a 15min wait-ssh dead end.
if [ ! -x /usr/sbin/sshd ]; then
  for try in "apt-get update && apt-get install -y openssh-server" \
             "pacman -Sy --noconfirm openssh" \
             "dnf install -y openssh-server" \
             "yum install -y openssh-server" \
             "zypper --non-interactive install openssh" \
             "xbps-install -Sy openssh" \
             "apk add openssh" \
             "eopkg install -y --ignore-dependency --ignore-file-conflicts openssh-server" \
             "urpmi --auto openssh-server" \
             "tazpkg -gi openssh"; do
    sh -c "$try" >/dev/null 2>&1 && break
  done
fi
[ -x /usr/sbin/sshd ] || { echo "${TM}FAIL__ nosshd"; exit 1; }
# A pm-installed sshd can still outrun the cloned libs — surface it
# now, not at boot. Undefined linkage → same FAIL, never a timeout.
ldd -r /usr/sbin/sshd 2>/dev/null | grep -qE 'not found|undefined' && \
  { echo "${TM}FAIL__ sshdlink"; exit 1; }
# qemu-guest-agent: best-effort — the pm-install path is the same
# as sshd; a guest without the package simply loses QMP conveniences.
if [ ! -x /usr/sbin/qemu-ga ] && [ ! -x /usr/bin/qemu-ga ]; then
  for try in "apt-get update && apt-get install -y qemu-guest-agent" \
             "pacman -Sy --noconfirm qemu-guest-agent" \
             "dnf install -y qemu-guest-agent" \
             "zypper --non-interactive install qemu-guest-agent" \
             "xbps-install -Sy qemu-guest-agent" \
             "apk add qemu-guest-agent" \
             "eopkg install -y --ignore-dependency --ignore-file-conflicts qemu-guest-agent" \
             "urpmi --auto qemu-guest-agent" \
             "emerge -1 app-emulation/qemu-guest-agent"; do
    sh -c "$try" >/dev/null 2>&1 && break
  done
fi
ssh-keygen -A 2>/dev/null || ssh-keygen -t ed25519 -f /etc/ssh/ssh_host_ed25519_key -N '' 2>/dev/null || true
# sshd_config: drop-in dir + password+key auth whatever the base was.
mkdir -p /etc/ssh/sshd_config.d
grep -q 'sshd_config.d' /etc/ssh/sshd_config 2>/dev/null || \
  sed -i '1i Include /etc/ssh/sshd_config.d/*.conf' /etc/ssh/sshd_config 2>/dev/null || true
printf 'PasswordAuthentication yes\nPubkeyAuthentication yes\n' > /etc/ssh/sshd_config.d/99-qp.conf

# --- service enablement by init -------------------------------------
if command -v systemctl >/dev/null 2>&1; then
  systemctl unmask sshd ssh 2>/dev/null || true
  systemctl enable sshd ssh NetworkManager systemd-networkd dhcpcd qemu-guest-agent 2>/dev/null || true
  systemctl enable serial-getty@ttyS0.service 2>/dev/null || true
  for u in sshd.service ssh.service; do
    [ -f /usr/lib/systemd/system/$u ] && \
      ln -sf /usr/lib/systemd/system/$u /etc/systemd/system/multi-user.target.wants/$u 2>/dev/null || true
    [ -f /lib/systemd/system/$u ] && \
      ln -sf /lib/systemd/system/$u /etc/systemd/system/multi-user.target.wants/$u 2>/dev/null || true
  done
fi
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
  for try in "apt-get update && apt-get install -y grub-pc-bin" \
             "pacman -Sy --noconfirm grub" \
             "dnf install -y grub2-pc" \
             "yum install -y grub2-pc" \
             "zypper --non-interactive install grub2-i386-pc" \
             "xbps-install -Sy grub" \
             "apk add grub-bios" \
             "eopkg install -y --ignore-dependency --ignore-file-conflicts grub" \
             "urpmi --auto grub" \
             "emerge -1 sys-boot/grub"; do
    sh -c "$try" >/dev/null 2>&1 && break
  done
fi
{ [ -d /usr/lib/grub/i386-pc ] || [ -d /usr/share/grub2/i386-pc ]; } || \
  { echo "${TM}FAIL__ nogrub"; exit 1; }
grub-install --target=i386-pc --boot-directory=/boot "$DISK" 2>&1 | tail -6 || \
  grub2-install --target=i386-pc --boot-directory=/boot "$DISK" 2>&1 | tail -6 || \
  { echo "${TM}FAIL__ grubinstall"; exit 1; }
(update-grub 2>&1 || grub-mkconfig -o /boot/grub/grub.cfg 2>&1 || \
  grub2-mkconfig -o /boot/grub2/grub.cfg 2>&1 || \
  grub-mkconfig -o /boot/grub2/grub.cfg 2>&1) | tail -5 || true
[ -s /boot/grub/grub.cfg ] || [ -s /boot/grub2/grub.cfg ] || \
  { echo "${TM}FAIL__ nogrubcfg"; exit 1; }
# Regenerate the initramfs — the clone carries the LIVE image's ramdisk
# whose hooks expect a cdrom/overlay, not a bare ext4 root.
( update-initramfs -u -k all 2>&1 || dracut --regenerate-all --force 2>&1 || \
  mkinitcpio -P 2>&1 || dracut -f 2>&1 ) | tail -8 || true
sync
CHROOT

echo "__LIVECLONE_DONE__"
sync
umount /mnt/dst/dev/pts /mnt/dst/dev /mnt/dst/proc /mnt/dst/sys /mnt/dst 2>/dev/null || true
# PID1 shells have no systemd; sysrq is the reliable poweroff there,
# poweroff -f first for normal (archiso) boots.
poweroff -f 2>/dev/null || { echo 1 > /proc/sys/kernel/sysrq; echo o > /proc/sysrq-trigger; }
`)
	return b.String()
}
