// tools/quickemu-launch/storage.go: disk/storage + fileshare arg building (virtiofs, extra_disks)
//
// Error text in this file is the Bash user-facing contract: it is
// printed verbatim to stdout, so it keeps its punctuation.
//
//lint:file-ignore ST1005 Bash parity error strings keep punctuation.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// prepareStorage: configure_storage — create a missing disk_img via
// qemu-img (preallocation whitelist + per-format create options),
// write-lock probe on existing images, and the DISK_USED heuristic:
// an effectively-empty disk keeps booting the installer media while a
// used one drops iso/img so the guest boots from disk.
// STO-10: disk_img may be a remote URI — QEMU's block layer speaks
// iscsi://, rbd:, nbd://, ssh:// and gluster:// natively through the
// file= protocol drivers. A URI is passed through untouched instead
// of being joined to the VM dir, stated, created or lock-probed:
// existence and locking live on the remote store.
func remoteDiskURI(d string) bool {
	return strings.Contains(d, "://") || strings.HasPrefix(d, "rbd:")
}

func diskPath(c Conf, dir, d string) string {
	if remoteDiskURI(d) {
		return d
	}
	return joinConf(dir, d)
}

// remoteDialTarget extracts the host:port TCP endpoint from a remote
// disk URI for a best-effort reachability probe. Returns "" for URIs
// without a dialable endpoint — rbd: addresses its monitor cluster via
// librbd's own config, not the image string.
func remoteDialTarget(d string) string {
	i := strings.Index(d, "://")
	if i < 0 {
		return "" // rbd: and non-URI schemes carry no TCP endpoint
	}
	scheme := d[:i]
	rest := d[i+3:]
	if j := strings.Index(rest, "@"); j >= 0 {
		rest = rest[j+1:] // drop userinfo
	}
	hostport := strings.SplitN(rest, "/", 2)[0]
	if hostport == "" {
		return ""
	}
	if !strings.Contains(hostport, ":") {
		def := map[string]string{
			"iscsi": "3260", "nbd": "10809", "ssh": "22", "gluster": "24007",
		}[scheme]
		if def == "" {
			return ""
		}
		hostport += ":" + def
	}
	return hostport
}

// iscsiSecretArgs: STO-10 credential handling — a CHAP password
// embedded in an iscsi:// URI lands verbatim in QEMU's argv (visible
// in `ps`). iscsi_secret_file=<0600 file> keeps it off the cmdline:
// QEMU reads it through -object secret and -iscsi password-secret.
func iscsiSecretArgs(c Conf) []string {
	// Inline iscsi credentials work but land in argv — nudge to the
	// secret file (applies to disk_img and every remote extra_disks).
	for _, d := range append([]string{c.get("disk_img", "")}, confList(c, "extra_disks")...) {
		if iscsiInlineSecret(d) {
			fmt.Print(" - WARNING! iSCSI credential in URI is visible in `ps` — prefer iscsi_secret_file=\n")
			break
		}
	}
	f := c.get("iscsi_secret_file", "")
	if f == "" {
		return nil
	}
	if _, err := os.Stat(f); err != nil {
		fmt.Printf("ERROR! iscsi_secret_file=%s unreadable: %v\n", f, err)
		os.Exit(1)
	}
	return []string{
		"-object", "secret,id=isec0,file=" + qemuOptEsc(f),
		"-iscsi", "password-secret=isec0",
	}
}

// iscsiInlineSecret reports whether a remote URI embeds a password
// (user:pass@host) — works but exposes the secret in argv.
func iscsiInlineSecret(d string) bool {
	i := strings.Index(d, "://")
	if i < 0 || d[:i] != "iscsi" {
		return false
	}
	rest := d[i+3:]
	if j := strings.Index(rest, "@"); j >= 0 {
		return strings.Contains(rest[:j], ":")
	}
	return false
}

func prepareStorage(c Conf, dir string) error {
	d := c.get("disk_img", "")
	if d == "" {
		return nil
	}
	if remoteDiskURI(d) {
		// Remote disk: no file ops apply. Treat it as provisioned —
		// installer media detaches exactly like a used local disk
		// (keep_media=1 retains it — quickprovision's macOS recovery
		// pass needs the installer attached to an installed disk).
		if c.get("guest_os", "") != "kolibrios" && !confOn(c, "keep_media") {
			c["iso"] = ""
			c["img"] = ""
		}
		// STO-10: surface a dead endpoint before QEMU reports a cryptic
		// block-layer failure — warn, never fatal (a filtered port can
		// be reachable by QEMU through another path).
		if target := remoteDialTarget(d); target != "" {
			if conn, err := net.DialTimeout("tcp", target, 2*time.Second); err != nil {
				fmt.Printf(" - WARNING! Remote disk endpoint %s unreachable: %v\n", target, err)
			} else {
				conn.Close()
			}
		}
		return nil
	}
	p := joinConf(dir, d)
	dfmt := c.get("disk_format", "qcow2")
	size := c.get("disk_size", "16G")
	pre := c.get("preallocation", "off")
	if _, err := os.Stat(p); err != nil {
		if c["_run"] != "1" {
			fmt.Printf("             Would create %s (%s, %s)\n", p, dfmt, size)
			return nil
		}
		return createDisk(c, p, dfmt, size, pre)
	}
	// Existing image: the launch path implies the VM is stopped, so
	// probe the write lock (qemu-img info) — a held lock means another
	// process has the disk open.
	done, err := checkDiskLock(p, c, pre)
	if err != nil || done {
		return err
	}
	// DISK_USED=yes: a used disk means the OS is installed — detach
	// installer media so the guest boots from disk (kolibrios keeps
	// its floppy/iso attached on every boot; keep_media=1 does the
	// same for guests that must re-enter installer media on an
	// already-provisioned disk, e.g. macOS recovery guest-setup).
	if c.get("guest_os", "") != "kolibrios" && !confOn(c, "keep_media") {
		c["iso"] = ""
		c["img"] = ""
	}
	// STATUS_QUO: -snapshot means writes are ephemeral — announce it
	// once the installer media has settled.
	if confOn(c, "snapshot") && c.get("iso", "") == "" && c.get("img", "") == "" {
		fmt.Printf("             Existing disk state will be preserved, no writes will be committed.\n")
	}
	return nil
}

// storageEcho: configure_storage echoes — printed during the configure
// phase (before Display/Sound/PORTS), while the drive args they
// describe are emitted much later by bootMediaArgs/storageArgs.
func storageEcho(c Conf, dir string) {
	if d := c.get("disk_img", ""); d != "" {
		l := ""
		if c.get("disk_encrypt", "") == "luks" {
			l = ", LUKS"
		}
		fmt.Printf(" - Disk:     %s (%s%s)\n", diskPath(c, dir, d), c.get("disk_size", "16G"), l)
	}
	// Boot ISO / Recovery are an if/elif in Bash — Recovery only
	// echoes when there is no ISO.
	if d := c.get("iso", ""); d != "" {
		if _, err := os.Stat(joinConf(dir, d)); err == nil {
			fmt.Printf(" - Boot ISO: %s\n", joinConf(dir, d))
		}
	} else if d := c.get("img", ""); d != "" {
		if _, err := os.Stat(joinConf(dir, d)); err == nil {
			fmt.Printf(" - Recovery: %s\n", joinConf(dir, d))
		}
	}
	if d := c.get("fixed_iso", ""); d != "" {
		if _, err := os.Stat(joinConf(dir, d)); err == nil {
			fmt.Printf(" - CD-ROM:   %s\n", joinConf(dir, d))
		}
	}
}

func storageArgs(c Conf, dir string, t OsTuning) []string {
	var a []string
	osn := c.get("guest_os", "")
	mac := osn == "macos"
	dfmt := c.get("disk_format", "qcow2")
	// STATUS_QUO: Bash appends "-snapshot" right after each writable
	// disk drive (SystemDisk, ExtraDisk, if=ide) — not to cdrom,
	// pflash, BootLoader, RecoveryImage, BootDisk or seed drives.
	sq := ""
	if confOn(c, "snapshot") {
		sq = "-snapshot"
	}
	if mac {
		a = emitMacStorage(a, c, dir)
	}
	if d := c.get("disk_img", ""); d != "" {
		dev := "virtio-blk-pci"
		if t.MacDiskDev != "" {
			dev = t.MacDiskDev
		}
		ioth := iothreadCount(c)
		// -drive and its spec must be separate argv elements: Bash's
		// SHELL_ARGS relied on shell word-splitting, exec.Command does not.
		sec, suf := luksDrive(c, "sec-SystemDisk", diskPath(c, dir, d))
		a = append(a, sec...)
		sys := "id=SystemDisk,if=none,format=" + dfmt + ",file=" +
			qemuOptEsc(diskPath(c, dir, d)) + suf +
			",discard=unmap,detect-zeroes=unmap,cache=writeback,aio=threads"
		a = emitSystemDisk(a, c, dir, d, sys, sq, dev, ioth, osn, mac)
	}
	// extra_disks: optional :format suffix (default qcow2); missing
	// files warn and skip, never fatal. Remote URIs (STO-10) pass
	// through like disk_img: the :format suffix only parses when the
	// tail is a known format word — URIs carry their own ':' options —
	// and the remote default is raw (LUNs/protocol volumes).
	for i, ed := range confList(c, "extra_disks") {
		if ed == "" {
			continue
		}
		edu, ef := ed, "qcow2"
		if remoteDiskURI(ed) {
			edu, ef = ed, "raw"
			if j := strings.LastIndex(ed, ":"); j >= 0 {
				if tail := ed[j+1:]; tail == "qcow2" || tail == "raw" ||
					tail == "vmdk" || tail == "vdi" || tail == "vhdx" {
					edu, ef = ed[:j], tail
				}
			}
		} else if j := strings.LastIndex(ed, ":"); j >= 0 {
			edu, ef = ed[:j], ed[j+1:]
		}
		ep := diskPath(c, dir, edu)
		if !remoteDiskURI(edu) {
			if _, err := os.Stat(ep); err != nil {
				fmt.Printf(" - WARNING! extra_disks[%d] '%s' not found; skipping.\n", i, edu)
				continue
			}
		}
		id := fmt.Sprintf("ExtraDisk%d", i)
		sec, suf := luksDrive(c, "sec-"+id, ep)
		a = append(a, sec...)
		a = append(a, "-device", iothreadAttach("virtio-blk-pci,drive="+id, i, iothreadCount(c)),
			"-drive", "id="+id+",if=none,format="+ef+",file="+qemuOptEsc(ep)+suf+
				",discard=unmap,detect-zeroes=unmap,cache=writeback,aio=threads")
		if sq != "" {
			a = append(a, sq)
		}
	}
	return a
}

// resolvePublic: fileshare_param_check parity — resolves PUBLIC early
// (called before arg building; the user netdev reads it for ,smb=).
func resolvePublic(c Conf) {
	pub := c.get("public_dir", "")
	if pub == "none" {
		return
	}
	if pub == "" {
		pub = xdgUserDir("PUBLICSHARE")
		if pub == "" {
			if h := os.Getenv("HOME"); h != "" {
				if _, err := os.Stat(filepath.Join(h, "Public")); err == nil {
					pub = filepath.Join(h, "Public")
				}
			}
		}
	}
	if pub == "" {
		return
	}
	if st, err := os.Stat(pub); err != nil || !st.IsDir() {
		fmt.Fprintf(os.Stderr, " - WARNING! Public directory does not exist: %s\n", pub)
		return
	}
	c["_public"] = pub
}

func fileshareArgs(c Conf, dir string) []string {
	osn := c.get("guest_os", "")
	pub := c["_public"]
	// configure_file_sharing echoes run whenever PUBLIC resolves —
	// even for windows guests (WebDAV hint still prints there).
	if pub != "" {
		switch osn {
		case "macos":
			if d := c.get("display", "none"); d == "none" || spiceLike(d) {
				fmt.Printf(" - WebDAV:   On guest: build spice-webdavd (https://gitlab.gnome.org/GNOME/phodav/-/merge_requests/24)\n")
				fmt.Printf(" - WebDAV:   On guest: Finder -> Connect to Server -> http://localhost:9843/\n")
			}
		default:
			fmt.Printf(" - WebDAV:   On guest: dav://localhost:9843/\n")
		}
	}
	// no 9p for windows (Samba via netdev instead); windows-server keeps it.
	// The primary pair is conditional on PUBLIC resolving, but the extra
	// [[share]]/share_dirs entries and the smbd echo are not — they emit
	// regardless (an absent ~/Public must not silently drop user shares).
	var a []string
	if pub != "" && osn != "windows" {
		tag := "Public-" + strings.ToLower(os.Getenv("USER"))
		if len(tag) > 31 {
			tag = tag[:31]
		}
		// virtiofs preferred over 9p (vm_boot_fileshare): _virtiofsd is
		// set in main when the guest is linux, no ISO is attached, and
		// the daemon is running (--run) or merely resolvable (plan mode).
		if c["_virtiofsd"] == "1" && qemuHasVhostFS(c) {
			sock := qelib.SockBind(dotdir(c["_vmdir"]), qelib.SockVirtiofsd)
			fmt.Printf(" - virtiofs: On guest: sudo mount -t virtiofs %s ~/%s\n", tag, filepath.Base(pub))
			// The memory backend + numa wiring moved to memoryBackendArgs
			// (hw_hugepages.go) — the single owner that also re-points
			// mem-path when hugepages backing is configured.
			a = []string{
				"-chardev", "socket,id=char0,path=" + qemuOptEsc(sock),
				"-device", "vhost-user-fs-pci,queue-size=1024,chardev=char0,tag=" + qemuOptEsc(tag),
			}
		} else {
			if c["_virtiofsd"] == "1" {
				// QEMU lacks the device — warn, stop the daemon, fall to 9p.
				// Plan mode never started that daemon: an existing pidfile can
				// belong to a live launch, so dry-run must not treat it as a
				// cleanup target.
				fmt.Printf(" - WARNING! QEMU does not support vhost-user-fs-pci; falling back to 9p.\n")
				if c["_run"] == "1" {
					stopDaemon(c["_vmdir"], c["_vmname"], "virtiofsd")
				}
				c["_virtiofsd"] = ""
			}
			switch osn {
			case "linux":
				fmt.Printf(" - 9P:       On guest: sudo mount -t 9p -o trans=virtio,version=9p2000.L,msize=512000 %s ~/%s\n", tag, filepath.Base(pub))
			case "macos":
				fmt.Printf(" - 9P:       On guest: sudo mount_9p %s\n", tag)
				if fi, err := os.Stat(pub); err == nil && fi.Mode().Perm() != 0o777 {
					fmt.Printf(" - 9P:       On host:  chmod 777 %s\n", pub)
					fmt.Printf("             Required for macOS integration 👆\n")
				}
			}
			a = []string{
				"-fsdev", "local,id=fsdev0,path=" + qemuOptEsc(pub) + ",security_model=mapped-xattr",
				"-device", "virtio-9p-pci,fsdev=fsdev0,mount_tag=" + qemuOptEsc(tag),
			}
		}
	}
	// QE-060/061: extra [[share]] entries + guest→host inboxes emit
	// their own 9p pairs (fsdev1+), independent of the primary share.
	a = append(a, extraShareArgs(c)...)
	// configure_file_sharing's smbd echo runs last for every guest —
	// the ,smb= option itself is already on the user netdev. The echo
	// must follow the same probe as the netdev wiring: a bare PATH
	// lookup lies on macOS, where the OS ships an smbd QEMU never
	// execs (brew builds bake <prefix>/sbin/samba-dot-org-smbd).
	if smbdUsableForQemu(c.get("arch", "x86_64")) {
		fmt.Printf(" - smbd:     On guest: smb://10.0.2.4/qemu\n")
	}
	return a
}

// qemuHasVhostFS: vm_boot_fileshare parity — probe `qemu -device help`
// for the quoted device name; an unresolvable binary keeps the
// virtiofs decision (QEMU will report its own error at spawn).
func qemuHasVhostFS(c Conf) bool {
	qemu, err := exec.LookPath("qemu-system-" + c.get("arch", "x86_64"))
	if err != nil {
		return true
	}
	out, _ := execCommand(qemu, "-device", "help").CombinedOutput()
	return strings.Contains(string(out), `"vhost-user-fs-pci"`)
}

// emitMacStorage: vm.sh macOS emit — AHCI bus + OpenCore/ESP bootloader
// at bootindex 0, RecoveryImage on ahci.1, SystemDisk last.
func emitMacStorage(a []string, c Conf, dir string) []string {
	vmdir := c["_vmdir"]
	bl := filepath.Join(vmdir, "OpenCore.qcow2")
	if _, err := os.Stat(bl); err != nil {
		bl = filepath.Join(vmdir, "ESP.qcow2")
	}
	a = append(a, "-device", "ahci,id=ahci",
		"-device", "ide-hd,bus=ahci.0,drive=BootLoader,bootindex=0",
		"-drive", "id=BootLoader,if=none,format=qcow2,file="+qemuOptEsc(bl))
	if d := c.get("img", ""); d != "" {
		a = append(a, "-device", "ide-hd,bus=ahci.1,drive=RecoveryImage",
			"-drive", "id=RecoveryImage,if=none,format=raw,file="+qemuOptEsc(joinConf(dir, d)))
	}
	return a
}

// emitSystemDisk: per-guest SystemDisk emit (vm.sh) — ahci/ide
// variants, then the virtio default; aarch64 gets bootindex=2 so the
// installer CD-ROM (bootindex=1) wins during installation.
func emitSystemDisk(a []string, c Conf, dir, d, sys, sq, dev string, ioth int, osn string, mac bool) []string {
	sysDevice := func(devspec string) {
		a = append(a, "-device", devspec, "-drive", sys)
		if sq != "" {
			a = append(a, sq)
		}
	}
	storage := c.get("storage", "")
	switch {
	case mac:
		sysDevice(iothreadAttach(dev+",drive=SystemDisk", 0, ioth))
	case storage == "ide":
		// STO-09: ATA/IDE — the plain if=ide form (no -device), like
		// the reactos/templeos emit but user-selected for any guest.
		_, suf := luksDrive(c, "sec-SystemDisk", diskPath(c, dir, d))
		a = append(a, "-drive", "if=ide,index=0,media=disk,file="+qemuOptEsc(diskPath(c, dir, d))+suf)
		if sq != "" {
			a = append(a, sq)
		}
	case storage == "sata":
		// AHCI behind its own id so it never collides with the macOS
		// OpenCore/Recovery controller.
		a = append(a, "-device", "ahci,id=qesata",
			"-device", "ide-hd,bus=qesata.0,drive=SystemDisk", "-drive", sys)
		if sq != "" {
			a = append(a, sq)
		}
	case storage == "scsi":
		a = append(a, "-device", "virtio-scsi-pci,id=qescsi",
			"-device", "scsi-hd,bus=qescsi.0,drive=SystemDisk", "-drive", sys)
		if sq != "" {
			a = append(a, sq)
		}
	case storage == "nvme":
		// STO-09: attach the system disk to an NVMe controller — the
		// previous emit created nvme0 with no -drive backing it, which
		// QEMU rejects at startup.
		sysDevice("nvme,drive=SystemDisk,serial=nvme0")
	case osn == "kolibrios":
		a = append(a, "-device", "ahci,id=ahci",
			"-device", "ide-hd,bus=ahci.0,drive=SystemDisk", "-drive", sys)
		if sq != "" {
			a = append(a, sq)
		}
	case osn == "batocera":
		if img := c.get("img", ""); img != "" {
			a = append(a, "-device", iothreadAttach("virtio-blk-pci,drive=BootDisk", 0, ioth),
				"-drive", "id=BootDisk,if=none,format=raw,file="+qemuOptEsc(joinConf(dir, img)))
		}
		sysDevice(iothreadAttach("virtio-blk-pci,drive=SystemDisk", 0, ioth))
	case osn == "reactos" || osn == "templeos":
		// ATA/IDE only — no -device, a plain if=ide disk.
		a = append(a, "-drive", "if=ide,index=0,media=disk,file="+qemuOptEsc(diskPath(c, dir, d)))
		if sq != "" {
			a = append(a, sq)
		}
	case osn == "windows-server":
		// bus=ide.0,unit=0 pinned explicitly: the install boot fills
		// every other IDE slot with cdrom indices 1-3 (virtio-win,
		// install ISO, unattended.iso), and QEMU auto-placement does
		// not fall back across buses — with ide.1 full it dies with
		// "IDE unit 1 is in use" and the VM never starts (verified
		// live on windows-server-2016: launch-install no-pidfile).
		// ide.0 unit 0 is free in every windows-server layout: the
		// cdrom indices start at 1 and nothing else claims the slot.
		sysDevice("ide-hd,bus=ide.0,unit=0,drive=SystemDisk")
	case c.get("arch", "x86_64") == "aarch64":
		sysDevice(iothreadAttach("virtio-blk-pci,drive=SystemDisk,bootindex=2", 0, ioth))
	default:
		sysDevice(iothreadAttach(dev+",drive=SystemDisk", 0, ioth))
	}
	return a
}

// createDisk runs qemu-img create for a missing disk_img and reports
// the installer-media state — nil means DISK_USED=no (media stays).
func createDisk(c Conf, p, dfmt, size, pre string) error {
	os.MkdirAll(filepath.Dir(p), 0o755)
	switch pre {
	case "off", "metadata", "falloc", "full":
	default:
		return fmt.Errorf("ERROR! %s is an unsupported disk preallocation option.", pre)
	}
	opts := ""
	switch dfmt {
	case "qcow2":
		opts = "lazy_refcounts=on,preallocation=" + pre + ",nocow=on"
		// STO-06: disk_compress= requests qcow2 compression at create
		// time (zlib|zstd) — raw has no such option.
		switch comp := c.get("disk_compress", ""); comp {
		case "":
		case "zstd", "zlib":
			opts += ",compression_type=" + comp
		default:
			return fmt.Errorf("ERROR! %s is an unsupported disk_compress option (zstd|zlib).", comp)
		}
	case "raw":
		opts = "preallocation=" + pre
	}
	// STO-05: disk_encrypt=luks creates the image under a qcow2 LUKS
	// layer. The passphrase lives in <disk>.key next to the image
	// (0600, freshly random on first use) — possession of the file is
	// the credential, the same model as an SSH private key.
	var secret []string
	switch enc := c.get("disk_encrypt", ""); enc {
	case "":
	case "luks":
		if dfmt != "qcow2" {
			return fmt.Errorf("ERROR! disk_encrypt=luks requires disk_format=qcow2.")
		}
		key, err := ensureLuksKey(luksKeyPath(p))
		if err != nil {
			return fmt.Errorf("ERROR! Cannot write LUKS key file %s.", key)
		}
		opts += ",encrypt.format=luks,encrypt.key-secret=sec0"
		secret = []string{"--object", "secret,id=sec0,file=" + key}
	default:
		return fmt.Errorf("ERROR! %s is an unsupported disk_encrypt option (luks).", enc)
	}
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		return fmt.Errorf("ERROR! qemu-img not found — cannot create %s", p)
	}
	argv := append([]string{"create", "-q", "-f", dfmt}, secret...)
	argv = append(argv, "-o", opts, p, size)
	cctx, ccancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer ccancel()
	if err := exec.CommandContext(cctx, qi, argv...).Run(); err != nil {
		return fmt.Errorf("ERROR! Failed to create %s using %s format.", p, dfmt)
	}
	if !hasBootMedia(c) {
		return fmt.Errorf("ERROR! You haven't specified a .iso, .img or floppy image to boot from.")
	}
	if len(secret) > 0 {
		fmt.Printf("             LUKS encrypted — key file %s (0600; losing it loses the disk).\n", luksKeyPath(p))
	}
	fmt.Printf("             Just created, booting from %s\n", bootMediaLabel(c))
	return nil // DISK_USED=no — installer media stays attached.
}

// luksKeyPath: STO-05 convention — the passphrase sidecar for a LUKS
// image is <image>.key next to it.
func luksKeyPath(p string) string { return p + ".key" }

// hasBootMedia reports whether the conf attaches removable boot media
// — installer ISO, recovery img or floppy. A floppy-only guest (e.g.
// Virtual OS Museum machines whose payload is a single floppy image)
// still has a boot device even though no iso=/img= is set.
func hasBootMedia(c Conf) bool {
	return c.get("iso", "") != "" || c.get("img", "") != "" ||
		c.get("floppy", "") != ""
}

// bootMediaLabel names the boot media for the "booting from" echo —
// iso wins, then the recovery img, then the floppy.
func bootMediaLabel(c Conf) string {
	if d := c.get("iso", ""); d != "" {
		return d
	}
	if d := c.get("img", ""); d != "" {
		return d
	}
	return c.get("floppy", "")
}

// ensureLuksKey creates <disk>.key (0600) holding 32 random bytes as
// hex. An existing file is kept so a retried create does not rekey.
func ensureLuksKey(key string) (string, error) {
	if _, err := os.Stat(key); err == nil {
		return key, nil
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return key, os.WriteFile(key, []byte(hex.EncodeToString(b[:])+"\n"), 0o600)
}

// luksProbe reports whether the image at p is qcow2-encrypted, using
// qemu-img info — its header scan works without the passphrase.
func luksProbe(p string) bool {
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, qi, "info", "--output=json", p).Output()
	if err != nil {
		return false
	}
	var ji struct {
		Encrypted bool `json:"encrypted"`
	}
	return json.Unmarshal(out, &ji) == nil && ji.Encrypted
}

// luksDrive emits the -object secret pair and the encrypt.key-secret
// drive suffix for a LUKS image. The verdict is cached in
// c["_luks:"+p]: checkDiskLock sets it during configure; a lazy probe
// covers plan mode and extra_disks paths it never saw.
func luksDrive(c Conf, id, p string) (obj []string, suf string) {
	v, ok := c["_luks:"+p]
	if !ok {
		v = "0"
		if _, err := os.Stat(luksKeyPath(p)); err == nil && luksProbe(p) {
			v = "1"
		}
		c["_luks:"+p] = v
	}
	if v != "1" {
		return nil, ""
	}
	return []string{"-object", "secret,id=" + id + ",file=" + qemuOptEsc(luksKeyPath(p))},
		",encrypt.key-secret=" + id
}

// checkDiskLock probes the qemu-img write lock and, for prealloc=off,
// the used-vs-empty heuristic. done=true means the caller must return
// early: an unused disk keeps installer media attached (skipping the
// used-disk detach path); a held lock or an empty disk with no
// installer media is an error.
func checkDiskLock(p string, c Conf, pre string) (done bool, err error) {
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		return false, fmt.Errorf("ERROR! qemu-img not found — cannot inspect %s", p)
	}
	ictx, icancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer icancel()
	if err := exec.CommandContext(ictx, qi, "info", p).Run(); err != nil {
		return false, fmt.Errorf("             Failed to get \"write\" lock. Is another process using the disk?")
	}
	// STO-05: the .key sidecar marks a LUKS image. disk_encrypt=luks
	// with a missing key can never unlock — and an encrypted image
	// without one is equally dead — so both fail loudly here instead
	// of letting QEMU report a cipher error mid-boot.
	key := luksKeyPath(p)
	_, keyErr := os.Stat(key)
	wantLuks := c.get("disk_encrypt", "") == "luks"
	if wantLuks && keyErr != nil {
		return false, fmt.Errorf("ERROR! disk_encrypt=luks but the key file %s is missing — the disk cannot be unlocked.", key)
	}
	out, _ := exec.CommandContext(ictx, qi, "info", "--output=json", p).Output()
	var ji struct {
		Encrypted bool `json:"encrypted"`
	}
	enc := json.Unmarshal(out, &ji) == nil && ji.Encrypted
	switch {
	case enc && keyErr != nil:
		return false, fmt.Errorf("ERROR! %s is LUKS-encrypted but the key file %s is missing.", p, key)
	case enc:
		if fi, err := os.Stat(key); err == nil && fi.Mode().Perm()&0o077 != 0 {
			fmt.Fprintf(os.Stderr, " - WARNING! LUKS key file %s is readable by other users — chmod 600 it.\n", key)
		}
		c["_luks:"+p] = "1"
	case wantLuks:
		fmt.Printf(" - WARNING! disk_encrypt=luks ignored — %s already exists unencrypted; the flag only applies at disk creation.\n", p)
	}
	if pre != "off" {
		return false, nil
	}
	used := true
	// A qcow2 overlay is physically small but fully populated via
	// its backing file — treat as used regardless of size.
	if !strings.Contains(string(out), `"backing-filename"`) {
		if fi, err := os.Stat(p); err == nil && fi.Size() <= 197632*8 {
			used = false
		}
	}
	if !used {
		fmt.Printf("             Looks unused, booting from %s\n", bootMediaLabel(c))
		if !hasBootMedia(c) {
			return true, fmt.Errorf("ERROR! You haven't specified a .iso, .img or floppy image to boot from.")
		}
		return true, nil // unused: installer media stays attached.
	}
	return false, nil
}
