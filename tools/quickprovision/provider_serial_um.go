package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// provider_serial_um.go — Ultramarine's -live-anaconda ISOs.
//
// These are Fedora-live hybrids: /boot/vmlinuz + initramfs.img boot a
// live desktop (EROFS rootfs) that carries anaconda and the product
// repos, but there is no installer dracut stage — inst.ks on the
// kernel cmdline is ignored and the machine lands on a login prompt.
// The flow is therefore interactive-serial: log in as liveuser
// (empty-password sudo), fetch the kickstart over slirp and run
// `anaconda -T -C` ourselves. Completion is the ks `poweroff`
// directive (guest exit) or the RC marker we echo afterwards.
type ultramarineLive struct{}

func (u *ultramarineLive) id() string                 { return "ultramarine-live" }
func (u *ultramarineLive) needsSecondBoot() bool      { return true }
func (u *ultramarineLive) interactive() bool          { return false }
func (u *ultramarineLive) completion() completion     { return completion{kind: completePoweroff} }
func (u *ultramarineLive) postInstallFiles() []string { return nil }
func (u *ultramarineLive) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (u *ultramarineLive) sshUser(p *Profile) string { return p.Identity.Username }

func (u *ultramarineLive) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this an Ultramarine ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	vol, err := isoVolumeID(iso)
	if err != nil {
		return fmt.Errorf("ultramarine ISO label: %w", err)
	}
	// Fedora-live hybrids keep the boot pair in one of two layouts:
	// ultramarine's /boot/{vmlinuz,initramfs.img} or the classic
	// live ISO's /images/pxeboot/{vmlinuz,initrd.img} (risios).
	var got map[string]string
	for _, l := range []struct {
		dir   string
		names []string
	}{
		{"boot", []string{"vmlinuz", "initramfs.img"}},
		{"images/pxeboot", []string{"vmlinuz", "initrd.img"}},
		{"images/pxeboot", []string{"vmlinuz", "initramfs.img"}},
	} {
		if got, err = extractBootfiles(iso, l.dir, r.vmDir, l.names); err == nil {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("ultramarine boot files: %w", err)
	}
	if got["initramfs.img"] == "" {
		got["initramfs.img"] = got["initrd.img"]
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	// No cdrom/url source line: anaconda inside the live image uses
	// the product repos it was built with (ultramarine.repo & co).
	if err := os.WriteFile(filepath.Join(r.artDir, "ks.cfg"),
		[]byte(renderKickstart(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	// install.sh is written after the server is up so it can embed the
	// seed port — the server reads files per request, so the late write
	// is still served.
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderUltramarineInstall(r.p, hash, keys, port)), 0o644); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got["vmlinuz"]
	edits["initrd"] = got["initramfs.img"]
	// root=live:CDLABEL=<ISO volume id> mounts the EROFS live rootfs;
	// rd.live.image tells dracut to find LiveOS/squashfs.img on it.
	edits["boot_args"] = fmt.Sprintf(
		"root=live:CDLABEL=%s rd.live.image console=ttyS0", vol)
	return confSet(r.confPath, edits)
}

// driveInstall logs into the live session and runs install.sh. The
// script uses anaconda as resolver+downloader — its libdnf5
// transaction wedges at "Preparing transaction" — then finishes with
// rpm --root on the RPM cache anaconda fetched. The guest powers off
// itself at the end; __UM_INSTALL_FAIL__ marks a dead end.
func (u *ultramarineLive) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	if err := r.waitSerialPattern(ctx, `login:`, 15*time.Minute); err != nil {
		return err
	}
	if err := r.ser.write("liveuser\n"); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	// liveuser has an empty password: if the getty asks Password: a
	// bare Enter satisfies it, and at a plain shell it is a no-op.
	time.Sleep(2 * time.Second)
	_ = r.ser.write("\n")
	time.Sleep(2 * time.Second)
	// Confirm the shell is up before typing the payload — the getty
	// can lag a few seconds behind the password-less login. The
	// marker is quoted so the tty echo can't satisfy the match.
	if err := r.ser.write("echo __UM_''RDY__\n"); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	if err := r.waitSerialPattern(ctx, `__UM_RDY__`, 3*time.Minute); err != nil {
		return err
	}
	time.Sleep(2 * time.Second)
	cmd := fmt.Sprintf(
		"curl -sf http://10.0.2.2:%d/install.sh -o /tmp/install.sh && "+
			"echo '' | sudo -S bash /tmp/install.sh\n", r.artPort)
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "ultramarine install.sh running (anaconda+rpm fallback)")
	reFail := regexp.MustCompile(`__UM_INSTALL_FAIL__`)
	log := filepath.Join(r.artDir, "serial.log")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if pid := int(r.qemuPID.Load()); pid > 0 && !pidAlive(pid) {
			// powered off — clean unless the fail marker was logged
			if b, err := os.ReadFile(log); err == nil &&
				reFail.Match(b[r.serMark:]) {
				return fmt.Errorf("ultramarine install failed (see serial.log)")
			}
			return nil
		}
		if b, err := os.ReadFile(log); err == nil && reFail.Match(b[r.serMark:]) {
			return fmt.Errorf("ultramarine install failed: %s",
				failTail(b[r.serMark:]))
		}
		time.Sleep(5 * time.Second)
	}
	return fmt.Errorf("ultramarine install did not finish within %s", timeout)
}

// failTail extracts the most recent __UM_INSTALL_FAIL__ reason line.
func failTail(b []byte) string {
	lines := strings.Split(string(b), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "__UM_INSTALL_FAIL__") {
			return strings.TrimSpace(lines[i])
		}
	}
	return "unknown"
}

// renderUltramarineInstall emits the script run inside the live
// session. anaconda resolves the package set and downloads the
// payload RPMs, but its libdnf5 transaction wedges at "Preparing
// transaction" — reproduced on the manual probe and the e2e attempt
// (single-core spin, zero disk writes for 30+ min). The script
// therefore uses anaconda only as resolver+downloader: a watchdog
// kills it once the RPM cache stops growing, then rpm --root over
// the cached RPMs plus the kernel-install/grub2 steps a normal
// Fedora install performs does the real installation.
func renderUltramarineInstall(p *Profile, hash string, keys []string, port int) string {
	u := p.Identity.Username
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
	var b strings.Builder
	b.WriteString(`#!/bin/bash
# Ultramarine live-anaconda -> installed system (see provider_serial_um.go).
set -x
mount -t proc proc /proc 2>/dev/null || true
mount -t sysfs sysfs /sys 2>/dev/null || true
mount -t devtmpfs devtmpfs /dev 2>/dev/null || true
mount -t devpts devpts /dev/pts 2>/dev/null || true

fail() { echo __UM_INSTALL_F''AIL__ "$*"; sync; sleep 2; poweroff -f; }

# === clone mode: live rootfs image -> disk ==============================
# Fedora-live hybrids ship the installed rootfs two ways: an ext4
# LiveOS/rootfs.img loop-mounted as the live root (risios) — dd it
# straight onto the target, no repos needed — or a squashfs live env
# where anaconda must resolve RPMs from whatever repos the image
# carries (ultramarine). The image wins when present: it is already a
# complete installed system, so the whole anaconda/repo question
# disappears (risios's Fedora 38 repos are EOL and its anaconda
# reports "Found no CD-ROM" anyway).
CLONE_SRC=""
for c in /LiveOS/rootfs.img /run/initramfs/live/LiveOS/rootfs.img; do
  [ -f "$c" ] && { CLONE_SRC=$c; break; }
done
LOOP=$(losetup -a 2>/dev/null | grep 'rootfs\.img' \
  | grep -o '/dev/loop[0-9]*' | head -1)
[ -n "$LOOP" ] && CLONE_SRC=$LOOP
if [ -n "$CLONE_SRC" ]; then
  echo "__UM_MODE__ clone $CLONE_SRC"
  DISK=/dev/vda; [ -b "$DISK" ] || DISK=/dev/sda
  for m in $(findmnt -rn -o TARGET,SOURCE 2>/dev/null \
      | awk '$2 ~ /^\/dev\/vd[a-z][0-9]*$/{print $1}' | sort -u) \
      /mnt/sysroot /mnt/dst /mnt/esp /tmp/efi-stage; do
    umount -R "$m" 2>/dev/null || umount -l "$m" 2>/dev/null || true
  done
  wipefs -a "$DISK" 2>/dev/null || true
  parted -s "$DISK" mklabel gpt \
    mkpart ESP fat32 1MiB 601MiB set 1 esp on \
    mkpart root ext4 601MiB 100%
  partprobe "$DISK" 2>/dev/null || blockdev --rereadpt "$DISK"
  sleep 2
  mkfs.vfat -F32 -n ESP "${DISK}1" || { fail mkfsesp; exit 1; }
  dd if="$CLONE_SRC" of="${DISK}2" bs=8M conv=fsync status=progress \
    || { fail ddclone; exit 1; }
  resize2fs "${DISK}2" >/dev/null 2>&1 || true
  RU=$(blkid -s UUID -o value "${DISK}2")
  EU=$(blkid -s UUID -o value "${DISK}1")
  T=/mnt/sysroot
  mkdir -p "$T"
  mount "${DISK}2" "$T" || { fail mountroot; exit 1; }
  mkdir -p "$T/boot/efi"
  for d in proc sys dev run; do mkdir -p "$T/$d"; done
  mount --bind /proc "$T/proc" 2>/dev/null || mount -t proc proc "$T/proc"
  mount --bind /sys "$T/sys" 2>/dev/null || mount -t sysfs sysfs "$T/sys"
  mount --bind /dev "$T/dev" 2>/dev/null || mount -t devtmpfs devtmpfs "$T/dev"
  mount --bind /run "$T/run" 2>/dev/null || true
  # The cloned rootfs carries its own EFI tree under /boot/efi (the
  # same files the live ISO boots from). Stage it aside BEFORE
  # mounting the ESP — the mount would shadow the source directory.
  # Fallback: the live ISO's own /EFI/BOOT on the initramfs mount.
  mkdir -p /tmp/efi-stage
  cp -a "$T"/boot/efi/EFI /tmp/efi-stage/ 2>/dev/null || true
  if [ ! -d /tmp/efi-stage/EFI/BOOT ]; then
    B=$(find /run/initramfs /mnt /media -maxdepth 6 -name 'BOOTX64.EFI' \
      2>/dev/null | head -1)
    [ -n "$B" ] && { mkdir -p /tmp/efi-stage/EFI; \
      cp -a "$(dirname "$B")" /tmp/efi-stage/EFI/BOOT 2>/dev/null || true; }
  fi
  mount "${DISK}1" "$T/boot/efi" || { fail mountesp; exit 1; }
  [ -d /tmp/efi-stage/EFI ] && cp -a /tmp/efi-stage/EFI "$T/boot/efi/" || true
  rm -rf /tmp/efi-stage
  # Static grub.cfg: the cloned rootfs has no EFI grub modules, so
  # grub2-mkconfig cannot run — the image's removable stub plus a
  # hand-written config is the deterministic path. Written to the
  # rootfs config dir and both ESP entries.
  KERN=$(ls "$T"/boot/vmlinuz-* 2>/dev/null | head -1)
  INITRD=$(ls "$T"/boot/initramfs-*.img 2>/dev/null | head -1)
  [ -n "$KERN" ] && [ -n "$INITRD" ] || { fail nobootfiles; exit 1; }
  cat > /tmp/grub.cfg <<EOF
serial --speed=115200 --unit=0 --word=8 --parity=no --stop=1
terminal_input serial console
terminal_output serial console
search --no-floppy --fs-uuid --set=root $RU
set prefix=(\$root)/boot/grub2
linux /boot/$(basename "$KERN") root=UUID=$RU ro console=ttyS0 earlyprintk=ttyS0
initrd /boot/$(basename "$INITRD")
boot
EOF
  mkdir -p "$T/boot/grub2" "$T/boot/efi/EFI/BOOT" "$T/boot/efi/EFI/fedora"
  cp /tmp/grub.cfg "$T/boot/grub2/grub.cfg"
  cp /tmp/grub.cfg "$T/boot/efi/EFI/BOOT/grub.cfg"
  cp /tmp/grub.cfg "$T/boot/efi/EFI/fedora/grub.cfg"
  { [ -f "$T/boot/efi/EFI/BOOT/BOOTX64.EFI" ] \
    || [ -f "$T/boot/efi/EFI/fedora/grubx64.efi" ] \
    || [ -f "$T/boot/efi/EFI/fedora/shimx64.efi" ]; } \
    || { fail nobootloader; exit 1; }
  # The cloned initramfs was built host-only for the image's original
  # storage and can lack virtio_blk — the disk then never appears and
  # dracut drops to an emergency shell (seen on the manual UEFI probe:
  # /sys/block showed only sr0). Rebuild it generic inside the chroot;
  # if virtio_blk still isn't packaged, swap in the live ISO's own
  # initrd — proven to boot this exact root=UUID.
  KVER=$(basename "$KERN" | sed 's/^vmlinuz-//')
  chroot "$T" dracut --force --no-hostonly \
    "/boot/initramfs-${KVER}.img" "${KVER}" 2>&1 | tail -5 || true
  if ! chroot "$T" lsinitrd "/boot/initramfs-${KVER}.img" 2>/dev/null \
      | grep -q virtio_blk; then
    for cand in /run/initramfs/live/images/pxeboot/initrd.img \
        /run/initramfs/live/images/pxeboot/initramfs.img \
        /run/initramfs/live/boot/initramfs.img \
        /run/initramfs/live/isolinux/initrd.img; do
      [ -f "$cand" ] && cp "$cand" "$T/boot/initramfs-${KVER}.img" \
        && echo "__UM_INITRD__ live-fallback" && break
    done
  fi

  # --- fstab, identity, network, services (same contract as below) ---
  cat > "$T/etc/fstab" <<EOF
UUID=$RU / ext4 defaults 0 1
UUID=$EU /boot/efi vfat umask=0077 0 2
EOF
  echo "` + host + `" > "$T/etc/hostname"
  grep -q "` + host + `" "$T/etc/hosts" 2>/dev/null || echo "127.0.1.1 ` + host + `" >> "$T/etc/hosts"
  cat > "$T/etc/locale.conf" <<EOF
LANG=` + lang + `
EOF
  ln -sf "/usr/share/zoneinfo/` + tz + `" "$T/etc/localtime" 2>/dev/null || true
  cat > "$T/etc/vconsole.conf" <<EOF
KEYMAP=` + kbd + `
EOF
  mkdir -p "$T/etc/NetworkManager/system-connections"
  cat > "$T/etc/NetworkManager/system-connections/quickprovision.nmconnection" <<'EOF'
[connection]
id=quickprovision
uuid=1b6f8a2c-9d4e-4f7a-b2c1-3e5f7a9b0d2c
type=ethernet
autoconnect=true
autoconnect-priority=10

[ethernet]

[ipv4]
method=auto

[ipv6]
method=auto
EOF
  chmod 600 "$T/etc/NetworkManager/system-connections/quickprovision.nmconnection"

  chroot "$T" bash -s <<'CHROOT'
set -x
cat /proc/sys/kernel/random/uuid > /etc/machine-id 2>/dev/null || true
useradd -m -s /bin/bash ` + u + ` 2>/dev/null || true
usermod -p '` + hash + `' ` + u + `
usermod -aG wheel ` + u + ` 2>/dev/null || true
mkdir -p /home/` + u + `/.ssh
cat > /home/` + u + `/.ssh/authorized_keys <<'KEYS'
` + strings.Join(keys, "\n") + `
KEYS
chmod 700 /home/` + u + `/.ssh
chmod 600 /home/` + u + `/.ssh/authorized_keys
chown -R ` + u + `:` + u + ` /home/` + u + `/.ssh
echo '` + u + ` ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/` + u + `
chmod 440 /etc/sudoers.d/` + u + `
passwd -l root 2>/dev/null || true
passwd -l liveuser 2>/dev/null || true
# systemctl enable would talk to the LIVE systemd over the
# bind-mounted /run and write wants-links into the live overlay —
# plain symlinks are the offline-safe equivalent.
linkunit() {
  local link=$1 wants=$2 src=""
  for d in /etc/systemd/system /usr/local/lib/systemd/system \
      /usr/lib/systemd/system /lib/systemd/system; do
    [ -f "$d/$link" ] && { src="$d/$link"; break; }
  done
  if [ -z "$src" ] && [[ $link == *@* ]]; then
    local tpl="${link%%@*}@.service"
    for d in /etc/systemd/system /usr/local/lib/systemd/system \
        /usr/lib/systemd/system /lib/systemd/system; do
      [ -f "$d/$tpl" ] && { src="$d/$tpl"; break; }
    done
  fi
  [ -n "$src" ] || return 0
  mkdir -p "/etc/systemd/system/$wants"
  ln -sf "$src" "/etc/systemd/system/$wants/$link"
}
linkunit sshd.service multi-user.target.wants
linkunit qemu-guest-agent.service multi-user.target.wants
linkunit ssh.socket sockets.target.wants
linkunit serial-getty@ttyS0.service getty.target.wants
firewall-cmd --permanent --add-service=ssh 2>/dev/null || true
sed -i 's/^SELINUX=.*/SELINUX=permissive/' /etc/selinux/config 2>/dev/null || true
CHROOT

  sync
  echo __UM_INSTALL_D''ONE__
  umount -R "$T" 2>/dev/null || true
  poweroff -f
  exit 0
fi
echo "__UM_MODE__ anaconda"

PORT=` + fmt.Sprint(port) + `
curl -sf "http://10.0.2.2:$PORT/ks.cfg" -o /tmp/ks.cfg \
  || { fail noks; exit 1; }

# The live image ships anaconda with the Subscription module listed
# under optional_modules — but optional only tolerates START
# failures. Once the module runs, install_with_tasks() dereferences
# the RHSM DBus API, which does not exist in this live environment
# (no rhsm.service), and the whole install aborts at the Progress
# phase. Forbid the module outright: the product repos the live
# image carries need no subscription.
cat > /etc/anaconda/conf.d/99-quickprovision.conf <<'EOF'
[Anaconda]
forbidden_modules =
    org.fedoraproject.Anaconda.Modules.Subscription
EOF

# --- anaconda attempt ---------------------------------------------------
# anaconda resolves the package set and downloads the payload RPMs,
# but its libdnf5 transaction wedges at "Preparing transaction" —
# reproduced twice: single-core spin, zero writes to the target disk,
# no per-package progress for 30+ minutes. It is therefore used only
# as resolver+downloader: a watchdog kills it once the RPM cache
# stops growing, and the rpm --root path below does the real install.
# ks 'poweroff' still ends the VM if anaconda ever completes on its
# own; reaching the code after 'wait' means it exited without
# finishing and the manual path takes over.
#
# anaconda MUST inherit the serial tty for BOTH stdout and stderr:
# with output redirected to a file its TUI dies and the install
# "finishes" in ~200ms with an RHSM DBus error (seen twice). Left
# unredirected it behaves exactly like the proven manual run — its
# progress lands on the serial console (captured in serial.log).
(
  set +x
  last=-1; stable=0; seen=0
  while :; do
    sz=$(find /var/tmp /var/cache /tmp /run /root /home -name '*.rpm' \
      -printf '%s\n' 2>/dev/null | awk '{s+=$1} END{print s+0}')
    [ "${sz:-0}" -gt 134217728 ] && seen=1
    if [ "$seen" = 1 ]; then
      if [ "$sz" = "$last" ]; then stable=$((stable+1)); else stable=0; fi
      if [ "$stable" -ge 18 ]; then
        for p in $(pgrep -f 'anaconda -T -C'); do
          head -c 7 "/proc/$p/cmdline" 2>/dev/null | grep -q timeout \
            || kill -TERM "$p" 2>/dev/null
        done
        break
      fi
    fi
    last=$sz
    sleep 5
  done
) &
WPID=$!
# anaconda can sit silent for tens of minutes in depsolve/repo-sync
# (risios fc38: 20+ min, zero serial output, CPU spinning). Mirror a
# heartbeat of its own logs onto the console so serial.log shows the
# real phase instead of a dead-looking gap.
(
  set +x
  while :; do
    sleep 90
    echo "__UM_ANACONDA_HEARTBEAT__ $(date +%s)"
    for f in anaconda.log dnf.log; do
      if [ -f "/tmp/$f" ]; then
        echo "=== /tmp/$f tail ==="
        tail -5 "/tmp/$f" 2>/dev/null
      fi
    done
  done
) &
HPID=$!
timeout -k 30 2400 anaconda -T -C --kickstart /tmp/ks.cfg
ARC=$?
kill "$WPID" "$HPID" 2>/dev/null
echo "__UM_ANACONDA_RC__ $ARC"
# anaconda keeps structured logs under /tmp — mirror the tails onto
# the serial console so a failed attempt leaves the real payload
# error in serial.log instead of dying with the powered-off guest.
echo "__UM_ANACONDA_LOGTAIL__"
for f in anaconda.log dnf.log packaging.log program.log; do
  echo "=== /tmp/$f ==="
  tail -80 "/tmp/$f" 2>/dev/null || true
done

# If anaconda managed a complete install, its ks 'poweroff' still
# fails inside the live env (systemctl poweroff -> Access denied) —
# don't wipe its work, just power off and let the second boot happen.
for T in /mnt/sysimage /mnt/sysroot; do
  if rpm --root "$T" -q kernel-core >/dev/null 2>&1; then
    echo "__UM_ANACONDA_INSTALLED__"
    sync; sleep 2; poweroff -f
  fi
done

# --- payload RPMs anaconda resolved and downloaded ---------------------
# anaconda's dnf backend caches payloads flat under
# /var/tmp/dnf.package.cache; other resolvers may scatter them per
# repo — collect every dir that holds RPMs so nothing is missed.
RPMARGS=()
if ls /var/tmp/dnf.package.cache/*.rpm >/dev/null 2>&1; then
  RPMARGS+=(/var/tmp/dnf.package.cache/*.rpm)
else
  while IFS= read -r d; do
    RPMARGS+=("$d"/*.rpm)
  done < <(find /var/tmp /var/cache /tmp /run /root /home \
    -name '*.rpm' -printf '%h\n' 2>/dev/null | sort -u)
fi
echo "RPMARGS=${#RPMARGS[@]} files"
[ "${#RPMARGS[@]}" -gt 0 ] || { fail norpms; exit 1; }

# --- fresh GPT: ESP + one ext4 root (the layout proven to boot) --------
# anaconda partitions and mounts the target early; a watchdog-killed
# transaction can leave busy mounts (and stray module workers) behind,
# so detach every vda* mount — lazily if needed — before repartitioning.
DISK=/dev/vda; [ -b "$DISK" ] || DISK=/dev/sda
pkill -f 'pyanaconda.modules' 2>/dev/null
for p in $(pgrep -f 'anaconda -T -C'); do kill -9 "$p" 2>/dev/null; done
for m in $(findmnt -rn -o TARGET,SOURCE 2>/dev/null \
    | awk '$2 ~ /^\/dev\/vd[a-z][0-9]*$/ {print $1}' | sort -u) \
    /mnt/sysimage /mnt/sysroot /mnt/install /mnt/dst /mnt/t /media/*; do
  umount -R "$m" 2>/dev/null || umount -l "$m" 2>/dev/null || true
done
wipefs -a "$DISK" 2>/dev/null || true
parted -s "$DISK" mklabel gpt \
  mkpart ESP fat32 1MiB 601MiB set 1 esp on \
  mkpart root ext4 601MiB 100%
partprobe "$DISK" 2>/dev/null || blockdev --rereadpt "$DISK"
sleep 2
mkfs.vfat -F32 -n ESP "${DISK}1" || { fail mkfsesp; exit 1; }
mkfs.ext4 -F -L ultraroot "${DISK}2" || { fail mkfsroot; exit 1; }

T=/mnt/sysroot
mount "${DISK}2" "$T" || { fail mountroot; exit 1; }
mkdir -p "$T/boot/efi"
mount "${DISK}1" "$T/boot/efi" || { fail mountesp; exit 1; }
for d in proc sys dev run; do mkdir -p "$T/$d"; done
mount --bind /proc "$T/proc" 2>/dev/null || mount -t proc proc "$T/proc"
mount --bind /sys "$T/sys" 2>/dev/null || mount -t sysfs sysfs "$T/sys"
mount --bind /dev "$T/dev" 2>/dev/null || mount -t devtmpfs devtmpfs "$T/dev"
mount --bind /run "$T/run" 2>/dev/null || true

rpm --root "$T" --initdb 2>/dev/null || true
rpm --root "$T" -ivh --replacepkgs --nosignature "${RPMARGS[@]}" \
  > /tmp/rpm-install.log 2>&1
echo "__UM_RPM_DONE__ rc=$?"
tail -8 /tmp/rpm-install.log
rpm --root "$T" -q kernel-core >/dev/null 2>&1 \
  || { fail nokernel; exit 1; }
rpm --root "$T" -q grub2-efi-x64-modules openssh-server \
  NetworkManager sudo systemd >/dev/null 2>&1 \
  || echo "__UM_PKG_WARN__ critical package query failed"

# --- bootloader + initramfs inside the target ---------------------------
chroot "$T" bash -s <<'CHROOT'
set -x
cat /proc/sys/kernel/random/uuid > /etc/machine-id 2>/dev/null || true
kernel-install add-all 2>&1 | tail -6 || true
ls /boot/loader/entries/*.conf >/dev/null 2>&1 || echo "__UM_NO_BLS__"
grub2-install --target=x86_64-efi --efi-directory=/boot/efi \
  --removable --no-nvram --force 2>&1 | tail -6 || true
[ -f /boot/efi/EFI/BOOT/BOOTX64.EFI ] || { echo __UM_INSTALL_F''AIL__ nobootloader; exit 1; }
grub2-mkconfig -o /boot/grub2/grub.cfg 2>&1 | tail -5 || true
[ -s /boot/grub2/grub.cfg ] || { echo __UM_INSTALL_F''AIL__ nogrubcfg; exit 1; }
CHROOT

# --- fstab, ESP grub stub, serial console -------------------------------
RU=$(blkid -s UUID -o value "${DISK}2")
EU=$(blkid -s UUID -o value "${DISK}1")
cat > "$T/etc/fstab" <<EOF
UUID=$RU / ext4 defaults 0 1
UUID=$EU /boot/efi vfat umask=0077 0 2
EOF
mkdir -p "$T/boot/efi/EFI/fedora"
cat > "$T/boot/efi/EFI/fedora/grub.cfg" <<EOF
serial --speed=115200 --unit=0 --word=8 --parity=no --stop=1
terminal_input serial console
terminal_output serial console
search --no-floppy --fs-uuid --set=root $RU
set prefix=(\$root)/boot/grub2
configfile \$prefix/grub.cfg
EOF
if [ -f "$T/boot/grub2/grub.cfg" ]; then
  { printf 'serial --speed=115200 --unit=0 --word=8 --parity=no --stop=1\nterminal_input serial console\nterminal_output serial console\n'; cat "$T/boot/grub2/grub.cfg"; } \
    > "$T/boot/grub2/grub.cfg.new" && mv "$T/boot/grub2/grub.cfg.new" "$T/boot/grub2/grub.cfg"
fi
for e in "$T"/boot/loader/entries/*.conf; do
  [ -f "$e" ] && sed -i 's/^options \(.*\)$/options \1 console=ttyS0 earlyprintk=ttyS0/' "$e"
done

# --- identity, network, services ----------------------------------------
echo "` + host + `" > "$T/etc/hostname"
grep -q "` + host + `" "$T/etc/hosts" 2>/dev/null || echo "127.0.1.1 ` + host + `" >> "$T/etc/hosts"
cat > "$T/etc/locale.conf" <<EOF
LANG=` + lang + `
EOF
mkdir -p "$T/etc"
ln -sf "/usr/share/zoneinfo/` + tz + `" "$T/etc/localtime" 2>/dev/null || true
cat > "$T/etc/vconsole.conf" <<EOF
KEYMAP=` + kbd + `
EOF
mkdir -p "$T/etc/NetworkManager/system-connections"
cat > "$T/etc/NetworkManager/system-connections/quickprovision.nmconnection" <<'EOF'
[connection]
id=quickprovision
uuid=1b6f8a2c-9d4e-4f7a-b2c1-3e5f7a9b0d2c
type=ethernet
autoconnect=true
autoconnect-priority=10

[ethernet]

[ipv4]
method=auto

[ipv6]
method=auto
EOF
chmod 600 "$T/etc/NetworkManager/system-connections/quickprovision.nmconnection"

chroot "$T" bash -s <<'CHROOT'
set -x
useradd -m -s /bin/bash ` + u + ` 2>/dev/null || true
usermod -p '` + hash + `' ` + u + `
usermod -aG wheel ` + u + ` 2>/dev/null || true
mkdir -p /home/` + u + `/.ssh
cat > /home/` + u + `/.ssh/authorized_keys <<'KEYS'
` + strings.Join(keys, "\n") + `
KEYS
chmod 700 /home/` + u + `/.ssh
chmod 600 /home/` + u + `/.ssh/authorized_keys
chown -R ` + u + `:` + u + ` /home/` + u + `/.ssh
echo '` + u + ` ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/` + u + `
chmod 440 /etc/sudoers.d/` + u + `
passwd -l root 2>/dev/null || true
# systemctl enable talks to the LIVE systemd over the bind-mounted
# /run and writes wants-links into the live overlay — plain symlinks
# are the offline-safe equivalent.
linkunit() {
  local link=$1 wants=$2 src=""
  for d in /etc/systemd/system /usr/local/lib/systemd/system \
      /usr/lib/systemd/system /lib/systemd/system; do
    [ -f "$d/$link" ] && { src="$d/$link"; break; }
  done
  if [ -z "$src" ] && [[ $link == *@* ]]; then
    local tpl="${link%%@*}@.service"
    for d in /etc/systemd/system /usr/local/lib/systemd/system \
        /usr/lib/systemd/system /lib/systemd/system; do
      [ -f "$d/$tpl" ] && { src="$d/$tpl"; break; }
    done
  fi
  [ -n "$src" ] || return 0
  mkdir -p "/etc/systemd/system/$wants"
  ln -sf "$src" "/etc/systemd/system/$wants/$link"
}
linkunit sshd.service multi-user.target.wants
linkunit qemu-guest-agent.service multi-user.target.wants
linkunit ssh.socket sockets.target.wants
linkunit serial-getty@ttyS0.service getty.target.wants
firewall-cmd --permanent --add-service=ssh 2>/dev/null || true
sed -i 's/^SELINUX=.*/SELINUX=permissive/' /etc/selinux/config 2>/dev/null || true
CHROOT

sync
echo __UM_INSTALL_D''ONE__
umount -R "$T" 2>/dev/null || true
poweroff -f
`)
	return b.String()
}
