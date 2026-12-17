package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/kdomanski/iso9660"
)

// provider_kiwi_raw.go — KIWI ".install.iso" appliances (grommunio):
// the install medium is a bootable ISO whose payload is a COMPLETE
// GPT disk image, not a live rootfs. /<name>.raw.squashfs on the ISO
// carries <name>.raw (partition table + filesystems, journal dirty —
// the kernel replays it at mount) plus a .sha256 sidecar. There is no
// installer to drive: prepare() extracts the raw image, patches the
// EFI System Partition's grub.cfg for a serial console (the stock
// config is gfxterm-only — serial is the sole provisioning channel),
// converts to qcow2 and drops iso= so the launch boots the appliance
// itself. bootstrapSSH then bridges the appliance's empty root
// password over serial into the run keypair — SSH password auth stays
// disabled upstream, so the key must land via console.
type kiwiRaw struct{}

func (k *kiwiRaw) id() string            { return "kiwi-raw" }
func (k *kiwiRaw) needsSecondBoot() bool { return false }
func (k *kiwiRaw) interactive() bool     { return false }
func (k *kiwiRaw) selfCompletes() bool   { return false }
func (k *kiwiRaw) completion() completion {
	// Never consulted — needsSecondBoot=false takes the launch →
	// bootstrap-ssh → wait-ssh path with no await-install step.
	return completion{kind: completePoweroff}
}
func (k *kiwiRaw) postInstallFiles() []string { return nil }
func (k *kiwiRaw) dropConfKeys() []string {
	return []string{"iso", "fixed_iso", "seed"}
}
func (k *kiwiRaw) sshUser(p *Profile) string { return "root" }

func (k *kiwiRaw) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a KIWI install ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	for _, tool := range []string{"unsquashfs", "mtype", "mcopy", "qemu-img"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("kiwi-raw needs %s on the host: %w", tool, err)
		}
	}
	work := filepath.Join(r.vmDir, ".kiwiwork")
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(work)
	raw, err := extractKiwiRawDisk(iso, work)
	if err != nil {
		return fmt.Errorf("kiwi-raw disk image: %w", err)
	}
	if err := patchKiwiESPGrub(raw, work); err != nil {
		return fmt.Errorf("kiwi-raw ESP grub patch: %w", err)
	}
	disk := filepath.Join(r.vmDir, "disk.qcow2")
	if out, err := exec.Command("qemu-img", "convert", "-O", "qcow2",
		raw, disk).CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img convert: %w: %s", err,
			strings.TrimSpace(string(out)))
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["disk_img"] = "disk.qcow2"
	edits["disk_format"] = "qcow2"
	// openSUSE userland is built for x86-64-v3 — under TCG the
	// default qemu64 model SIGILLs ld-linux before init (same class
	// of failure Fedora needed tcg_cpu_model=max for). KVM boots
	// -cpu host regardless; these only pin the TCG fallback. The
	// single-thread loop avoids the MTTCG SMP races that wedge
	// systemd — same recipe as conf_gen's Fedora case.
	edits["tcg_cpu_model"] = "max"
	edits["tcg_thread"] = "single"
	if err := confSet(r.confPath, edits); err != nil {
		return err
	}
	if err := confDrop(r.confPath, "iso", "fixed_iso", "seed"); err != nil {
		return err
	}
	r.e.progress("prepare",
		"kiwi raw appliance — extracted GPT disk image, ESP grub patched for serial")
	return resizeDiskToSpec(r)
}

// extractKiwiRawDisk pulls <name>.raw.squashfs out of the install ISO,
// unsquashfs's it, and returns the path to the contained raw GPT disk
// image after verifying it against the shipped .sha256 sidecar.
func extractKiwiRawDisk(isoPath, work string) (string, error) {
	sqPath, err := extractKiwiSquashfs(isoPath, work)
	if err != nil {
		return "", err
	}
	rawDir := filepath.Join(work, "rawfs")
	if err := os.MkdirAll(rawDir, 0o755); err != nil {
		return "", err
	}
	if out, err := exec.Command("unsquashfs", "-f", "-d", rawDir,
		sqPath).CombinedOutput(); err != nil {
		return "", fmt.Errorf("unsquashfs: %w: %s", err,
			strings.TrimSpace(string(out)))
	}
	ents, err := os.ReadDir(rawDir)
	if err != nil {
		return "", err
	}
	var rawPath, sumPath string
	for _, e := range ents {
		n := e.Name()
		switch {
		case strings.HasSuffix(n, ".raw"):
			rawPath = filepath.Join(rawDir, n)
		case strings.HasSuffix(n, ".sha256"):
			sumPath = filepath.Join(rawDir, n)
		}
	}
	if rawPath == "" {
		return "", fmt.Errorf("unsquashfs produced no .raw image in %s", rawDir)
	}
	if sumPath != "" {
		if err := verifyKiwiRawSum(rawPath, sumPath); err != nil {
			return "", err
		}
	}
	return rawPath, nil
}

// extractKiwiSquashfs walks the ISO9660 tree for the payload squashfs —
// <name>.raw.squashfs preferred, any other *.squashfs accepted — and
// copies it into work.
func extractKiwiSquashfs(isoPath, work string) (string, error) {
	var sq *iso9660.File
	var sqName string
	f, err := os.Open(isoPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return "", err
	}
	root, err := img.RootDir()
	if err != nil {
		return "", err
	}
	// The offline edition's .raw.squashfs runs ~2.5GiB — past the
	// default 2GiB file cap — so this walk carries its own budget.
	// Still bounded: a KIWI payload beyond 8GiB is not plausible.
	budget := &isoBudget{maxFile: 8 << 30, maxTotal: 8 << 30}
	var walk func(dir *iso9660.File, depth int) error
	walk = func(dir *iso9660.File, depth int) error {
		if err := budget.enter(depth); err != nil {
			return err
		}
		kids, err := isoChildren(dir)
		if err != nil {
			return nil
		}
		for _, k := range kids {
			if k.IsDir() {
				if err := walk(k, depth+1); err != nil {
					return err
				}
				continue
			}
			if k.Mode()&os.ModeSymlink != 0 {
				continue
			}
			nn := strings.ToLower(k.Name())
			nn = strings.TrimSuffix(strings.SplitN(nn, ";", 2)[0], ".")
			if !strings.HasSuffix(nn, ".squashfs") {
				continue
			}
			// Prefer the .raw.squashfs payload over helper squashfs
			// images — first raw match wins outright.
			if strings.HasSuffix(nn, ".raw.squashfs") {
				sq, sqName = k, nn
				return nil
			}
			if sq == nil {
				sq, sqName = k, nn
			}
		}
		return nil
	}
	if err := walk(root, 0); err != nil {
		return "", err
	}
	if sq == nil {
		return "", fmt.Errorf("%s: no .squashfs payload found", isoPath)
	}
	dst := filepath.Join(work, sqName)
	w, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	defer w.Close()
	if err := budget.copy(w, sq.Reader(), sq.Size()); err != nil {
		return "", err
	}
	return dst, nil
}

// verifyKiwiRawSum checks the extracted raw image against the KIWI
// sidecar — first whitespace-separated field is the sha256 hex.
func verifyKiwiRawSum(rawPath, sumPath string) error {
	b, err := os.ReadFile(sumPath)
	if err != nil {
		return err
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return fmt.Errorf("%s: empty checksum file", sumPath)
	}
	want, err := hex.DecodeString(fields[0])
	if err != nil || len(want) != sha256.Size {
		return fmt.Errorf("%s: unparsable sha256 %q", sumPath, fields[0])
	}
	f, err := os.Open(rawPath)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if !bytes.Equal(h.Sum(nil), want) {
		return fmt.Errorf("%s: sha256 mismatch — upstream image corrupt", rawPath)
	}
	return nil
}

// gptPart is one GPT partition entry.
type gptPart struct {
	typ   [16]byte
	first int64 // first LBA
	last  int64 // last LBA (inclusive)
	name  string
}

// gptPartitions parses the GPT entry array of a disk image.
func gptPartitions(path string) ([]gptPart, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var hdr [512]byte
	if _, err := f.ReadAt(hdr[:], 512); err != nil {
		return nil, fmt.Errorf("GPT header: %w", err)
	}
	if string(hdr[0:8]) != "EFI PART" {
		return nil, fmt.Errorf("%s: not a GPT disk image", path)
	}
	entLBA := int64(binary.LittleEndian.Uint64(hdr[72:80]))
	numEnt := int64(binary.LittleEndian.Uint32(hdr[80:84]))
	entSz := int64(binary.LittleEndian.Uint32(hdr[84:88]))
	if numEnt <= 0 || numEnt > 16384 || entSz < 128 {
		return nil, fmt.Errorf("%s: implausible GPT entry table", path)
	}
	buf := make([]byte, numEnt*entSz)
	if _, err := f.ReadAt(buf, entLBA*512); err != nil {
		return nil, fmt.Errorf("GPT entries: %w", err)
	}
	var parts []gptPart
	for i := int64(0); i < numEnt; i++ {
		e := buf[i*entSz : (i+1)*entSz]
		var p gptPart
		copy(p.typ[:], e[0:16])
		if bytes.Equal(p.typ[:], make([]byte, 16)) {
			continue
		}
		p.first = int64(binary.LittleEndian.Uint64(e[32:40]))
		p.last = int64(binary.LittleEndian.Uint64(e[40:48]))
		if p.last < p.first {
			continue
		}
		// UTF-16LE name, 36 chars max.
		for j := 0; j+1 < 72; j += 2 {
			c := binary.LittleEndian.Uint16(e[56+j : 58+j])
			if c == 0 {
				break
			}
			if c < 128 {
				p.name += string(rune(c))
			}
		}
		parts = append(parts, p)
	}
	return parts, nil
}

// espTypeGUID is the GPT partition-type GUID for the EFI System
// Partition (C12A7328-F81F-11D2-BA4B-00A0C93EC93B), stored in GPT's
// mixed-endian field order.
var espTypeGUID = []byte{
	0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11,
	0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b,
}

// gptFindESP locates the EFI System Partition inside a GPT disk image
// and returns its first-LBA and sector count.
func gptFindESP(path string) (startLBA, sectors int64, err error) {
	parts, err := gptPartitions(path)
	if err != nil {
		return 0, 0, err
	}
	for _, p := range parts {
		if bytes.Equal(p.typ[:], espTypeGUID) {
			return p.first, p.last - p.first + 1, nil
		}
	}
	return 0, 0, fmt.Errorf("%s: no EFI System Partition in GPT", path)
}

// patchKiwiESPGrub rewrites the ESP's grub.cfg so the next OVMF boot
// lands on a serial console. The stock stub sources /boot/grub2/grub.cfg
// inside the XFS root — regenerated by grub2-mkconfig with gfxterm
// output only, so the appliance is unreachable headless. The rewrite
// keeps the same fs-uuid search (UUID is parsed out of the stub so a
// respun image with a fresh filesystem UUID still resolves) and adds a
// self-contained menuentry booting the /boot/vmlinuz + /boot/initrd
// symlinks — version-agnostic across kernel respins.
func patchKiwiESPGrub(rawPath, work string) error {
	startLBA, sectors, err := gptFindESP(rawPath)
	if err != nil {
		return err
	}
	const sector = 512
	espSize := sectors * sector
	if espSize <= 0 || espSize > 1<<30 {
		return fmt.Errorf("implausible ESP size %d sectors", sectors)
	}
	espImg := filepath.Join(work, "esp.img")
	if err := extractDiskRange(rawPath, espImg, startLBA*sector, espSize); err != nil {
		return fmt.Errorf("ESP extract: %w", err)
	}
	oldCfg, err := mtoolsRead(espImg, "::/EFI/BOOT/grub.cfg")
	if err != nil {
		return fmt.Errorf("ESP grub.cfg read: %w", err)
	}
	uuid := kiwiFSUUID(oldCfg)
	if uuid == "" {
		// Fallback: probe partition superblocks directly — covers an
		// ESP stub that ever loses its fs-uuid search line.
		uuid, err = kiwiProbeFSUUID(rawPath, work)
		if err != nil {
			return fmt.Errorf("cannot resolve root filesystem UUID: %w", err)
		}
	}
	cfg := renderKiwiGrubCfg(uuid)
	cfgPath := filepath.Join(work, "grub.cfg")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		return err
	}
	if out, err := exec.Command("mcopy", "-o", "-i", espImg,
		cfgPath, "::/EFI/BOOT/grub.cfg").CombinedOutput(); err != nil {
		return fmt.Errorf("mcopy grub.cfg: %w: %s", err,
			strings.TrimSpace(string(out)))
	}
	// Write the patched FAT image back over the ESP partition range —
	// in-place patch, never truncate the disk image.
	if err := writeDiskRange(espImg, rawPath, startLBA*sector, espSize); err != nil {
		return fmt.Errorf("ESP writeback: %w", err)
	}
	return nil
}

// extractDiskRange copies size bytes at off from src into a fresh dst.
func extractDiskRange(src, dst string, off, size int64) error {
	s, err := os.Open(src)
	if err != nil {
		return err
	}
	defer s.Close()
	buf := make([]byte, size)
	if _, err := s.ReadAt(buf, off); err != nil && err != io.EOF {
		return err
	}
	d, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer d.Close()
	_, err = d.Write(buf)
	return err
}

// writeDiskRange copies a whole file's contents into dst at off —
// pwrite semantics, dst keeps its size (in-place partition patch).
func writeDiskRange(src, dst string, off, size int64) error {
	buf, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if int64(len(buf)) != size {
		return fmt.Errorf("patch image %d bytes, want %d", len(buf), size)
	}
	d, err := os.OpenFile(dst, os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer d.Close()
	_, err = d.WriteAt(buf, off)
	return err
}

// mtoolsRead pulls one file out of a FAT image via mtype.
func mtoolsRead(img, spec string) (string, error) {
	out, err := exec.Command("mtype", "-i", img, spec).Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

var fsUUIDRe = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// kiwiFSUUID extracts the filesystem UUID the stock stub searches for —
// the same UUID the XFS root carries and the kernel mounts by.
func kiwiFSUUID(cfg string) string {
	for _, line := range strings.Split(cfg, "\n") {
		if !strings.Contains(line, "fs-uuid") {
			continue
		}
		if m := fsUUIDRe.FindString(line); m != "" {
			return strings.ToLower(m)
		}
	}
	return ""
}

// kiwiProbeFSUUID falls back to blkid when the ESP stub carries no
// parseable UUID. blkid can't see inside a GPT image without a loop
// device, so each non-ESP partition gets its first megabytes sliced
// out — every filesystem superblock lives at the partition start.
func kiwiProbeFSUUID(rawPath string, work string) (string, error) {
	parts, err := gptPartitions(rawPath)
	if err != nil {
		return "", err
	}
	// Largest non-ESP partition first — that is the appliance root.
	sort.Slice(parts, func(i, j int) bool {
		return parts[i].last-parts[i].first > parts[j].last-parts[j].first
	})
	for _, p := range parts {
		if bytes.Equal(p.typ[:], espTypeGUID) {
			continue
		}
		sectors := p.last - p.first + 1
		if sectors < 8192 { // <4MiB — BIOS-boot stub, not a filesystem
			continue
		}
		size := sectors * 512
		if size > 4<<20 {
			size = 4 << 20
		}
		tmp := filepath.Join(work, fmt.Sprintf("probe-%d.img", p.first))
		if err := extractDiskRange(rawPath, tmp, p.first*512, size); err != nil {
			continue
		}
		out, err := exec.Command("blkid", "-p", "-o", "value",
			"-s", "UUID", tmp).Output()
		os.Remove(tmp)
		if err != nil {
			continue
		}
		if u := strings.ToLower(strings.TrimSpace(string(out))); u != "" {
			return u, nil
		}
	}
	return "", fmt.Errorf("blkid found no filesystem UUID")
}

// renderKiwiGrubCfg emits the replacement ESP grub.cfg: same fs-uuid
// root discovery as the stock stub, then a menuentry that boots the
// version-agnostic /boot/vmlinuz + /boot/initrd symlinks with a serial
// console. console=tty0 is kept second so the VGA CUI still works.
func renderKiwiGrubCfg(uuid string) string {
	return fmt.Sprintf(`search --no-floppy --fs-uuid --set=root %s
set prefix=(${root})/boot/grub2
insmod xfs
insmod part_gpt
set timeout=3
set default=0
menuentry "appliance" {
    linux /boot/vmlinuz root=UUID=%s console=ttyS0,115200 console=tty0
    initrd /boot/initrd
}
`, uuid, uuid)
}

// bootstrapSSH bridges the appliance's empty root password into the
// run keypair over the serial console. grommunio's sshd refuses
// password auth until the CUI wizard sets one — and PermitRootLogin
// stays prohibit-password — so the only channel in is the serial
// getty, where `login: root` + empty password lands a root shell.
func (k *kiwiRaw) bootstrapSSH(ctx context.Context, r *runCtx) error {
	// First boot under TCG takes ~60-90s to reach the getty; KVM is
	// faster. The panic fail-fast inside waitSerialMatch covers a
	// corrupt upstream image.
	if err := r.waitSerialPattern(ctx, `login:`, 6*time.Minute); err != nil {
		return fmt.Errorf("kiwi-raw: no serial login prompt: %w", err)
	}
	if err := r.ser.write("root\r"); err != nil {
		return fmt.Errorf("kiwi-raw serial login: %w", err)
	}
	// Empty password: getty either drops straight to a shell or asks
	// Password: — accept either, then require the root prompt.
	m, err := r.waitSerialMatch(ctx, `Password:|:[^\n]*# `, 2*time.Minute)
	if err != nil {
		return fmt.Errorf("kiwi-raw: no shell after root login: %w", err)
	}
	if strings.Contains(m, "Password:") {
		if err := r.ser.write("\r"); err != nil {
			return fmt.Errorf("kiwi-raw serial password: %w", err)
		}
		if err := r.waitSerialPattern(ctx, `:[^\n]*# `, 2*time.Minute); err != nil {
			return fmt.Errorf("kiwi-raw: no root prompt after empty password: %w", err)
		}
	}
	// Inject every run pubkey — authorized_keys takes them all.
	if err := r.ser.write(kiwiKeyInjectLine(r.kp.pubLines())); err != nil {
		return fmt.Errorf("kiwi-raw serial key inject: %w", err)
	}
	if err := r.waitSerialPattern(ctx, `__QP_SSHKEY_OK__`, 2*time.Minute); err != nil {
		return fmt.Errorf("kiwi-raw: SSH key injection unconfirmed: %w", err)
	}
	// Hostname: the appliance ships "localhost" — align it with the
	// profile so uname -n envchecks pass without repair.
	if host := strings.TrimSpace(r.p.Identity.Hostname); host != "" {
		if err := r.ser.write(kiwiHostnameLine(host)); err != nil {
			return fmt.Errorf("kiwi-raw serial hostname: %w", err)
		}
		_ = r.waitSerialPattern(ctx, `__QP_HOST_OK__`, 30*time.Second)
	}
	// Identity user: every other provider's contract is that the
	// provisioned system carries the requested account — the envcheck
	// user battery (exists/admin/home/shell) validates it. SSH still
	// lands as root (appliance model); wheel membership is what
	// user-admin greps for on the SUSE family.
	if line := kiwiUserLine(r.p); line != "" {
		if err := r.ser.write(line); err != nil {
			return fmt.Errorf("kiwi-raw serial useradd: %w", err)
		}
		if err := r.waitSerialPattern(ctx, `__QP_USER_OK__`, 60*time.Second); err != nil {
			return fmt.Errorf("kiwi-raw: identity user creation unconfirmed: %w", err)
		}
	}
	r.e.progress("bootstrap-ssh",
		"kiwi-raw: root key authorized over serial console")
	return nil
}

// renderKiwiRawPayload returns the guest-consumed text for the
// capability matrix: the ESP grub.cfg plus the serial bootstrap
// commands (key inject, hostname, identity user).
func renderKiwiRawPayload(p *Profile, keys []string) string {
	var sb strings.Builder
	sb.WriteString(renderKiwiGrubCfg("00000000-0000-4000-8000-000000000000"))
	sb.WriteString(kiwiKeyInjectLine(keys))
	if h := strings.TrimSpace(p.Identity.Hostname); h != "" {
		sb.WriteString(kiwiHostnameLine(h))
	}
	sb.WriteString(kiwiUserLine(p))
	return sb.String()
}

// kiwiKeyInjectLine builds the serial command landing every run pubkey
// in root's authorized_keys. Markers are spliced ('__QP_'X_OK__) so the
// typed line's own tty echo can't satisfy the wait before the command
// actually runs — same trick as the serial envcheck battery's @@SER_.
func kiwiKeyInjectLine(keys []string) string {
	var sb strings.Builder
	sb.WriteString("mkdir -p /root/.ssh && chmod 700 /root/.ssh")
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		sb.WriteString(" && echo '" + key + "' >> /root/.ssh/authorized_keys")
	}
	sb.WriteString(" && chmod 600 /root/.ssh/authorized_keys && echo '__QP_'SSHKEY_OK__\r")
	return sb.String()
}

// kiwiHostnameLine aligns the appliance hostname (ships "localhost")
// with the profile so uname -n envchecks pass without repair.
func kiwiHostnameLine(host string) string {
	return "hostnamectl set-hostname " + host +
		" 2>/dev/null; echo '__QP_'HOST_OK__\r"
}

// kiwiUserLine creates the profile's identity account with wheel/sudo
// group membership — the envcheck user battery validates it exists,
// is admin, has a home dir and a real shell. Returns "" for root or
// empty usernames (nothing to create).
func kiwiUserLine(p *Profile) string {
	user := strings.TrimSpace(p.Identity.Username)
	if user == "" || user == "root" {
		return ""
	}
	var ub strings.Builder
	ub.WriteString("useradd -m -s /bin/bash " + user +
		" 2>/dev/null || useradd -m " + user + " 2>/dev/null || true")
	ub.WriteString("; usermod -aG wheel " + user +
		" 2>/dev/null || usermod -aG sudo " + user + " 2>/dev/null || true")
	if pw := p.Identity.Password; pw != "" {
		ub.WriteString("; echo '" + user + ":" + pw + "' | chpasswd 2>/dev/null || true")
	}
	ub.WriteString("; echo '__QP_'USER_OK__\r")
	return ub.String()
}
