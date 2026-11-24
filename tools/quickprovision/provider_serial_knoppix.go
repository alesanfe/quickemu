package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kdomanski/iso9660"
)

// provider_serial_knoppix.go — Knoppix "poor man's install" clone,
// driven entirely over the serial console.
//
// Knoppix's layout is unique: /boot/isolinux holds linux/linux64
// (bare names, ISO9660 trailing-dot) + minirt.gz, and the whole live
// system is the /KNOPPIX/KNOPPIX cloop image — no squashfs, no
// kernel/initrd name pair any shared extractor can spell.
//
// Install boot: `knoppix init=/bin/bash` drops PID1 bash on ttyS0 —
// the documented cheatcode — giving a root shell with no login.
// The script partitions the disk, copies the cloop + boot files into
// /KNOPPIX/, creates knoppix-data.img (the ext2 image minirt mounts as
// the unionfs rw upper — REQUIRED under QEMU, which forces ro+persistence
// off unless the `image` cheatcode is passed), seeds sshd host keys +
// the run pubkey + a sysvinit S99ssh link inside it, installs syslinux
// (MBR+VBR — the ISO's own bootloader family), and powers off.
//
// Installed boot: syslinux → linux64 + minirt.gz with
// `fromhd=/dev/vda1 knoppix_dir=KNOPPIX image` — minirt finds the cloop
// and data image on the partition, the union mounts data.img rw, the
// S99ssh link starts the cloop's own sshd, and the profile key lands
// on the stock `knoppix` user.
type knoppixClone struct{}

func (k *knoppixClone) id() string                 { return "knoppix-clone" }
func (k *knoppixClone) needsSecondBoot() bool      { return true }
func (k *knoppixClone) interactive() bool          { return false }
func (k *knoppixClone) completion() completion     { return completion{kind: completePoweroff} }
func (k *knoppixClone) postInstallFiles() []string { return nil }
func (k *knoppixClone) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (k *knoppixClone) sshUser(p *Profile) string { return "knoppix" }

func (k *knoppixClone) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a knoppix ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractKnoppixBoot(iso, r.vmDir)
	if err != nil {
		return fmt.Errorf("knoppix boot files: %w", err)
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
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderKnoppixInstall(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got["kernel"]
	edits["initrd"] = got["initrd"]
	// Stock isolinux APPEND + init=/bin/bash (PID1 root shell on
	// ttyS0) + console=ttyS0. `knoppix` selects nothing extra — the
	// kernel is chosen host-side (linux64).
	edits["boot_args"] = "lang=en apm=power-off initrd=minirt.gz " +
		"nomce hpsa.hpsa_allow_any=1 loglevel=1 " +
		"knoppix init=/bin/bash console=ttyS0"
	edits["keep_media"] = "on"
	// fromhd boot needs the disk visible to minirt BEFORE any module
	// can load (the modules live on the very partition being mounted).
	// virtio_blk is a module in KNOPPX/modules → /dev/vda never
	// appears at minirt time ("Could not mount disk to /mnt-system").
	// ata_piix is builtin in the knoppix kernel → storage=ide gives
	// /dev/sda with zero module dependency.
	edits["storage"] = "ide"
	// syslinux MBR/VBR needs SeaBIOS — same lesson as rancheros:
	// under OVMF the installed boot finds no EFI entry.
	if r.p.Machine.Boot == "" {
		edits["boot"] = "legacy"
	}
	return confSet(r.confPath, edits)
}

// driveInstall: init=/bin/bash lands on a root prompt — no login
// dance needed, but a stray getty still gets the knoppix/no-password
// reply just in case.
func (k *knoppixClone) driveInstall(ctx context.Context, r *runCtx) error {
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint:  `login:`,
		loginReply: "knoppix\n",
		prompt:     `sh-[0-9.]+# |(^|\n)# |root.{0,60}@.{0,60}#`,
		// init=/bin/bash skips knoppix's network setup entirely —
		// slirp is a fixed 10.0.2.0/24 so a static lease is enough;
		// no DHCP client needed. The NIC name is whatever the kernel
		// assigned (eth0 vs ens3), pick the first that exists.
		pre: "export PATH=/usr/sbin:/usr/bin:/sbin:/bin; " +
			// init=/bin/bash skips ALL of minirt's late setup: no
			// proc/sys/devtmpfs mounts, no module autoload, no NIC
			// config. Mount the pseudo-fs first or /sys/class/net
			// and modprobe's module tree are invisible.
			"mount -t proc proc /proc 2>/dev/null; " +
			"mount -t sysfs sysfs /sys 2>/dev/null; " +
			"mount -t devtmpfs devtmpfs /dev 2>/dev/null; " +
			"mount -t tmpfs tmpfs /tmp 2>/dev/null; " +
			"mount -t devpts devpts /dev/pts 2>/dev/null; " +
			// PCI transport MUST precede the net driver —
			// virtio_net probes nothing without virtio_pci
			// bound (verified on the real cloop: eth0 appears
			// only after this order).
			"for m in virtio_pci virtio_ring virtio virtio_net virtio_blk virtio_scsi " +
			"scsi_mod sd_mod sr_mod ahci nvme; do modprobe $m 2>/dev/null; done; " +
			"Q=$(ip -o link 2>/dev/null | awk -F': ' '{print $2}' | grep -v '^lo' | head -1); " +
			"[ -n \"$Q\" ] || Q=$(ls /sys/class/net 2>/dev/null | grep -v '^lo$' | head -1); " +
			"[ -n \"$Q\" ] || Q=eth0; " +
			"if command -v ip >/dev/null; then " +
			"ip link set $Q up; ip addr add 10.0.2.15/24 dev $Q 2>/dev/null; " +
			"ip route add default via 10.0.2.2 dev $Q 2>/dev/null; " +
			"elif command -v ifconfig >/dev/null; then " +
			"ifconfig $Q up 10.0.2.15 netmask 255.255.255.0; route add default gw 10.0.2.2; fi; " +
			"echo nameserver 10.0.2.3 > /etc/resolv.conf; " +
			// curl is optional in Debian live media — when absent,
			// drop a wget-backed shim at /tmp/curl so the shared
			// `curl -sf URL | sh` fetch line still works.
			"if ! command -v curl >/dev/null && command -v wget >/dev/null; then " +
			"printf '#!/bin/sh\\nexec wget -q -O - \"$1\"\\n' > /tmp/curl; " +
			"chmod +x /tmp/curl; export PATH=/tmp:$PATH; fi",
		doneMarker: `__KNOPPIX_DONE__`,
		failMarker: `__KNOPPIX_FAIL__`,
	})
}

// knoppixBootRanks orders kernel/initrd name candidates: the 64-bit
// kernel wins (linux64 > linux > vmlinuz64 > vmlinuz), initrd prefers
// the stock minirt.gz over generic names. Candidates are normalized
// ISO names (lowercase, trailing ISO9660 dot stripped, ;version cut).
var knoppixKernRanks = []struct {
	prefix string
	exact  bool
	rank   int
}{
	{"linux64", true, 0},
	{"vmlinuz64", true, 1},
	{"linux", true, 2},
	{"vmlinuz", true, 3},
	{"vmlinuz", false, 4}, // vmlinuz-* variants
	{"linux", false, 5},   // linux* leftovers (linux32 etc.)
}

var knoppixInitRanks = []struct {
	prefix string
	rank   int
}{
	{"minirt", 0},
	{"initrd", 1},
	{"initramfs", 2},
	{"initrfs", 3},
}

// extractKnoppixBoot pulls the kernel + minirt.gz from
// /boot/isolinux (fallback /boot/syslinux) — names the shared
// extractors can't spell (linux64., linux., minirt.gz). The ISO
// ships BOTH linux (32-bit) and linux64 (64-bit): best-rank wins,
// ties at the same rank stay honest failures.
func extractKnoppixBoot(isoPath, outDir string) (got map[string]string, err error) {
	defer isoPanicGuard(isoPath, &err)
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return nil, err
	}
	root, err := img.RootDir()
	if err != nil {
		return nil, err
	}
	var dir *iso9660.File
	for _, dpath := range []string{"boot/isolinux", "boot/syslinux", "isolinux"} {
		dir = root
		ok := true
		for _, seg := range strings.Split(dpath, "/") {
			want := dirNorm(seg)
			kids, kerr := isoChildren(dir)
			if kerr != nil {
				return nil, kerr
			}
			var next *iso9660.File
			for _, k := range kids {
				if !k.IsDir() {
					continue
				}
				nm := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
				nm = strings.TrimSuffix(nm, ".")
				if dirNorm(nm) == want {
					next = k
					break
				}
			}
			if next == nil {
				ok = false
				break
			}
			dir = next
		}
		if ok {
			break
		}
	}
	if dir == nil || dir == root {
		return nil, fmt.Errorf("iso boot dir not found in %s", isoPath)
	}
	kids, err := isoChildren(dir)
	if err != nil {
		return nil, err
	}
	type cand struct {
		file *iso9660.File
		name string
	}
	var kerns, inits []cand
	bestK, bestI := -1, -1
	for _, k := range kids {
		if k.IsDir() || k.Mode()&os.ModeSymlink != 0 {
			continue
		}
		name := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
		name = strings.TrimSuffix(name, ".")
		if _, ok := isoEntryName(name); !ok {
			continue
		}
		nn := dirNorm(name)
		for _, rk := range knoppixKernRanks {
			if (rk.exact && nn == rk.prefix) || (!rk.exact && strings.HasPrefix(nn, rk.prefix)) {
				if bestK < 0 || rk.rank < bestK {
					bestK = rk.rank
					kerns = kerns[:0]
				}
				if rk.rank == bestK {
					kerns = append(kerns, cand{k, name})
				}
				break
			}
		}
		for _, ri := range knoppixInitRanks {
			if strings.HasPrefix(nn, ri.prefix) {
				if bestI < 0 || ri.rank < bestI {
					bestI = ri.rank
					inits = inits[:0]
				}
				if ri.rank == bestI {
					inits = append(inits, cand{k, name})
				}
				break
			}
		}
	}
	if bestK < 0 || len(kerns) != 1 {
		return nil, fmt.Errorf("%s: %d kernel candidates at best rank — need exactly 1", isoPath, len(kerns))
	}
	if bestI < 0 || len(inits) != 1 {
		return nil, fmt.Errorf("%s: %d initrd candidates at best rank — need exactly 1", isoPath, len(inits))
	}
	got = map[string]string{}
	budget := &isoBudget{}
	for _, s := range []struct {
		canon string
		c     cand
	}{{"kernel", kerns[0]}, {"initrd", inits[0]}} {
		dst := filepath.Join(outDir, s.c.name)
		w, err := os.Create(dst)
		if err != nil {
			return nil, err
		}
		err = budget.copy(w, s.c.file.Reader(), s.c.file.Size())
		w.Close()
		if err != nil {
			return nil, err
		}
		got[s.canon] = dst
	}
	return got, nil
}

// renderKnoppixInstall emits the install script run inside the live
// rootfs. Knoppix has no installer: this is the documented "poor
// man's install" — copy the KNOPPIX dir to a partition, keep the boot
// files beside it, add a persistent knoppix-data.img (ext2, mounted
// as the unionfs rw layer — without it nothing survives reboot and
// QEMU forces persistence off unless `image` is on the cmdline),
// enable sshd through that image, and install syslinux so BIOS can
// find the system again.
func renderKnoppixInstall(p *Profile, hash string, keys []string) string {
	var sb strings.Builder
	sb.WriteString(`#knoppix-clone — serial-driven poor-man's install.
set -u
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH
say()  { echo "__KNOPPIX_STEP__ $*"; }
fail() { echo "__KNOPPIX_FAIL__ $*"; sleep 2; poweroff -f; exit 1; }
trap 'fail trap' ERR

say begin
command -v parted >/dev/null || command -v sfdisk >/dev/null || fail nodiskutil
command -v mkfs.ext2 >/dev/null || command -v mke2fs >/dev/null || fail nomkfs
command -v syslinux >/dev/null || fail nosyslinux

# --- pick the disk: virtio first, then the first sd* ----------------
DISK=""
for d in /dev/vda /dev/sda /dev/nvme0n1; do
  [ -b "$d" ] && ! lsblk -no FSTYPE "$d" 2>/dev/null | grep -q . && DISK="$d" && break
done
[ -n "$DISK" ] || fail nodisk
say disk=$DISK

# --- mount the ISO read-only for the KNOPPIX payload -----------------
ISO=""
for s in /dev/sr0 /dev/sr1 /dev/cdrom; do [ -b "$s" ] && ISO="$s" && break; done
[ -n "$ISO" ] || fail noiso
mkdir -p /tmp/kxiso
mount -t iso9660 -o ro "$ISO" /tmp/kxiso 2>/dev/null || \
  mount -o ro "$ISO" /tmp/kxiso 2>/dev/null || fail isomount
[ -f /tmp/kxiso/KNOPPIX/KNOPPIX ] || fail nocloop
say isomounted

# --- partition + format ---------------------------------------------
# Bootloader/fs pairing: syslinux only writes FAT/NTFS boot sectors
# ("invalid media signature" on ext4 — seen live), while extlinux
# (same package) handles ext2/3/4 but its old CLI takes the device
# and has no --mbr. Prefer the canonical knoppix persistent layout
# vfat+syslinux; fall back to ext4+extlinux.
if command -v syslinux >/dev/null && \
   { command -v mkfs.vfat >/dev/null || command -v mkfs.fat >/dev/null; }; then
  BL=syslinux; FS=vfat; PTYPE=c
elif command -v extlinux >/dev/null; then
  BL=extlinux; FS=ext4; PTYPE=83
else
  fail nobootloader
fi
# parted fs-type vocabulary differs from mkfs's: it rejects "vfat"
# (verified: "token inválido" on GNU parted 3.6) — its name is fat32.
PFS=$FS; [ "$PFS" = vfat ] && PFS=fat32
if command -v parted >/dev/null; then
  parted -s "$DISK" mklabel msdos "mkpart primary $PFS 1MiB 100%" || fail partition
else
  printf 'type=%s\n' "$PTYPE" | sfdisk "$DISK" >/dev/null || fail partition
fi
sleep 1
P1="${DISK}1"
[ -b "$P1" ] || P1="$DISK"
if [ "$FS" = vfat ]; then
  mkfs.vfat -F 32 "$P1" >/dev/null 2>&1 || mkfs.fat -F 32 "$P1" >/dev/null 2>&1 || fail mkfs
else
  mkfs.ext4 -F "$P1" >/dev/null 2>&1 || fail mkfs
fi
mkdir -p /mnt
mount "$P1" /mnt || fail mount
mkdir -p /mnt/KNOPPIX
say formatted

# --- copy the live payload ------------------------------------------
# The whole KNOPPIX dir comes along: the cloop image AND the
# modules/ tree minirt loads drivers from on the installed boot.
cp -r /tmp/kxiso/KNOPPIX/. /mnt/KNOPPIX/ || fail copycloop
# The media's knoppix-data.inf is a persistence template — drop it
# so only our knoppix-data.img drives mountdata.
rm -f /mnt/KNOPPIX/knoppix-data.inf
BDIR=$(find /tmp/kxiso -xdev -type d \( -iname 'isolinux' -o -iname 'syslinux' \) 2>/dev/null | head -1)
[ -n "$BDIR" ] || fail nobootdir
KF=$(ls "$BDIR" | grep -i '^linux64' | head -1)
[ -n "$KF" ] || KF=$(ls "$BDIR" | grep -i '^linux' | grep -v '64' | head -1)
[ -n "$KF" ] || fail copyk
cp "$BDIR/$KF" /mnt/KNOPPIX/linux64 || fail copyk
IF=$(ls "$BDIR" | grep -i '^minirt' | head -1)
[ -n "$IF" ] || IF=$(ls "$BDIR" | grep -i '^initrd' | head -1)
[ -n "$IF" ] || fail copyi
cp "$BDIR/$IF" /mnt/KNOPPIX/minirt.gz || fail copyi
sync
say payloadcopied

# --- persistent data image (unionfs rw upper) ------------------------
# minirt mounts it -t ext2 as /KNOPPIX-DATA; >=100M enforced by init.
dd if=/dev/zero of=/mnt/KNOPPIX/knoppix-data.img bs=1M count=2048 status=none || fail ddimg
mkfs.ext2 -F /mnt/KNOPPIX/knoppix-data.img >/dev/null 2>&1 || fail mkfsimg
mkdir -p /tmp/kxdata
mount -o loop /mnt/KNOPPIX/knoppix-data.img /tmp/kxdata || fail dataimgmount

# --- sshd: host keys + pubkey + sysvinit enable ---------------------
# The cloop ships openssh-server and its own rc?.d/S??ssh links, but
# Debian sshd refuses to start without host keys and the cloop ships
# none — generate them straight into the data image (the union is
# already up at this point, so ssh-keygen resolves through it).
command -v ssh-keygen >/dev/null || fail nokeygen
mkdir -p /tmp/kxdata/etc/ssh /tmp/kxdata/home/knoppix/.ssh
chmod 700 /tmp/kxdata/home/knoppix/.ssh
for t in rsa ecdsa ed25519; do
  ssh-keygen -q -t "$t" -f "/tmp/kxdata/etc/ssh/ssh_host_${t}_key" -N '' || fail keygen
  chmod 600 "/tmp/kxdata/etc/ssh/ssh_host_${t}_key"*
done
cat > /tmp/kxdata/home/knoppix/.ssh/authorized_keys <<'EOFKEYS'
`)
	for _, k := range keys {
		sb.WriteString("  " + strings.TrimSpace(k) + "\n")
	}
	sb.WriteString(`EOFKEYS
KUID=$(id -u knoppix 2>/dev/null || echo 1000)
KGID=$(id -g knoppix 2>/dev/null || echo 1000)
chown -R "$KUID:$KGID" /tmp/kxdata/home/knoppix
# password for the stock knoppix user: the data image is NOT inside
# the union yet, so usermod can't see it — copy the whole live
# /etc/shadow into the upper layer and patch the knoppix line.
if [ -f /etc/shadow ]; then
  cp /etc/shadow /tmp/kxdata/etc/shadow
  sed -i 's|^knoppix:[^:]*:|knoppix:` + hash + `:|' /tmp/kxdata/etc/shadow
fi
echo "` + p.Identity.Hostname + `" > /tmp/kxdata/etc/hostname
# sysvinit runlevel links — /etc/init.d/ssh exists in the cloop and
# resolves through the union lower layer.
for rl in 2 3 4 5; do
  ln -sf ../init.d/ssh "/tmp/kxdata/etc/rc${rl}.d/S99ssh" 2>/dev/null || true
done
umount /tmp/kxdata || fail dataimgumount
say sshdseeded

# --- bootloader -----------------------------------------------------
# MBR chainload is mandatory: without it SeaBIOS finds no boot code
# and the second boot hangs silently (seen live — black screen, zero
# disk reads). mbr.bin ships with the syslinux package; if neither
# path exists the install must fail honestly, not write an
# unbootable disk.
MBR=""
for m in /usr/lib/syslinux/mbr.bin /usr/lib/syslinux/mbr \
         /usr/share/syslinux/mbr.bin /usr/share/syslinux/mbr /boot/mbr.bin; do
  [ -f "$m" ] && MBR="$m" && break
done
[ -n "$MBR" ] || fail nombr
# extlinux's old CLI takes the device (not the mountpoint) and has
# no --mbr — the VBR alone is useless without the MBR above.
if [ "$BL" = extlinux ]; then
  extlinux --install "$P1" || fail extlinux
else
  syslinux -i "$P1" || fail syslinux
fi
dd if="$MBR" of="$DISK" bs=440 count=1 conv=notrunc || fail mbrwrite
cat > /mnt/syslinux.cfg <<'EOF'
DEFAULT knoppix
PROMPT 0
TIMEOUT 50
LABEL knoppix
  KERNEL KNOPPIX/linux64
  APPEND fromhd=/dev/PART knoppix_dir=KNOPPIX image 2 lang=en apm=power-off initrd=minirt.gz nomce hpsa.hpsa_allow_any=1 loglevel=1 console=ttyS0
  INITRD KNOPPIX/minirt.gz
EOF
# extlinux reads extlinux.conf, not syslinux.cfg — same content.
if [ "$BL" = extlinux ]; then cp /mnt/syslinux.cfg /mnt/extlinux.conf; fi
sed -i "s|/dev/PART|$P1|" /mnt/syslinux.cfg
[ "$BL" = extlinux ] && sed -i "s|/dev/PART|$P1|" /mnt/extlinux.conf
sync
umount /mnt || fail umount
umount /tmp/kxiso || true
say installed
echo __KNOPPIX_DONE__
poweroff -f
`)
	return sb.String()
}
