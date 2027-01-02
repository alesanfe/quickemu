// tools/quickget-vm/conf_gen.go: guest-OS profile selection + .conf generation (mkconf)
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// guestFor: the OS -> guest_os/IMAGE_TYPE case table.
// guestTypes maps OSes with a fixed guest_os/media-type pair;
// release-dependent OSes are resolved in guestFor directly.
var guestTypes = map[string][2]string{
	"batocera":       {"batocera", "img"},
	"custom":         {"custom", "iso"},
	"dragonflybsd":   {"dragonflybsd", "iso"},
	"easyos":         {"linux", "img"},
	"openfyde":       {"linux", "img"},
	"freebsd":        {"freebsd", "iso"},
	"ghostbsd":       {"freebsd", "iso"},
	"haiku":          {"haiku", "iso"},
	"freedos":        {"freedos", "iso"},
	"kolibrios":      {"kolibrios", "iso"},
	"netbsd":         {"netbsd", "iso"},
	"openbsd":        {"openbsd", "iso"},
	"reactos":        {"reactos", "iso"},
	"templeos":       {"templeos", "iso"},
	"macos":          {"macos", "img"},
	"openindiana":    {"solaris", "iso"},
	"windows":        {"windows", "iso"},
	"windows-server": {"windows-server", "iso"},
	// vom guests span DOS→modern Linux; generic linux quirks apply
	// and the disk-image branch of mediaLines wires disk_img= anyway.
	"vom": {"linux", "img"},
}

func guestFor(osName, release string) (guest, imgType string) {
	// ubuntu-touch is a UBports PDK disk image, not a cdimage ISO —
	// the *buntu release-number heuristic would misfile it as
	// linux_old; it takes the generic linux guest like mobian.
	if strings.HasPrefix(osName, "ubuntu") && osName != "ubuntu-touch" {
		if !strings.Contains(release, "daily") {
			num := strings.ReplaceAll(release, ".", "")
			n := 0
			fmt.Sscanf(num, "%d", &n)
			if n > 0 && n < 1604 {
				return "linux_old", "iso"
			}
		}
		return "linux", "iso"
	}
	if g, ok := guestTypes[osName]; ok {
		return g[0], g[1]
	}
	return "linux", "iso"
}

// osTweaks: the per-OS conf append block (config.sh case ${OS}).
func osTweaks(osName, release, edition string, arch ...string) []string {
	t := append(gatedTweaks(osName, release, edition), staticTweaks[osName]...)
	if len(arch) > 0 && arch[0] == "arm64" {
		// aarch64 has no legacy BIOS at all — qemu-system-aarch64's
		// virt machine only boots UEFI firmware or a direct kernel,
		// so a boot="legacy" conf produces a VM that never executes
		// (empty serial; openbsd-8.0-arm64 in the provision matrix).
		// Drop the pin and let the efi default carry the boot.
		filtered := make([]string, 0, len(t))
		for _, l := range t {
			if l != `boot="legacy"` {
				filtered = append(filtered, l)
			}
		}
		t = filtered
		if osName == "openbsd" {
			// OpenBSD/arm64 panics during cpu0 attach under TCG with
			// the aarch64 base model "max": the kernel enumerates the
			// SVE2/BF16 feature set and dies with an FP exception in
			// kernel mode before the installer ramdisk ever loads
			// (reproduced live on qemu 6.2/10.x with the 8.0 install
			// ISO; cortex-a57 — the documented working model — boots
			// through to the (A)utoinstall prompt). The pin only
			// applies under TCG, so native arm64 KVM hosts keep their
			// host CPU.
			t = append(t, `tcg_cpu_model="cortex-a57"`)
			// The default ehci input controller panics the OpenBSD/
			// arm64 kernel mid-attach — ehci0 at pci0, then uvm_fault
			// before the irq line even prints (reproduced live on the
			// 7.7 and 8.0 ramdisk kernels; real arm64 hardware is
			// xhci-only, so the ehci path is effectively untested
			// upstream). qemu-xhci attaches cleanly on the same media
			// and keeps usb input working.
			t = append(t, `usb_controller="xhci"`)
		}
	}
	if osName == "ubuntu" && strings.Contains(release, "daily") {
		t = append(t, `disk_size="32G"`)
	}
	if strings.HasPrefix(osName, "windows") {
		t = append(t, `disk_size="64G"`)
	}
	if osName == "windows" && release == "11" || osName == "windows-server" && release == "2022" {
		t = append(t, `tpm="on"`, `secureboot="off"`)
	}
	return t
}

// staticTweaks maps OSes whose conf tweaks are unconditional to
// their key="value" additions.
var staticTweaks = map[string][]string{
	"alma":          {`disk_size="32G"`},
	"centos-stream": {`disk_size="32G"`},
	"endless":       {`disk_size="32G"`},
	"garuda":        {`disk_size="32G"`},
	"gentoo":        {`disk_size="32G"`},
	"kali":          {`disk_size="32G"`},
	"nixos":         {`disk_size="32G"`},
	"omarchy":       {`disk_size="32G"`},
	"oraclelinux":   {`disk_size="32G"`},
	"popos":         {`disk_size="32G"`},
	"rockylinux":    {`disk_size="32G"`},
	// Arch install media is not Secure-Boot signed (no shim, unsigned
	// systemd-boot) — with secureboot=on OVMF rejects the loader and
	// falls through to PXE ("No bootable option or device was found",
	// seen on real KVM with the 2026.12 ISO). tpm stays: harmless.
	"archlinux":    {`secureboot="off"`, `tpm="on"`, `disk_size="32G"`},
	"openindiana":  {`boot="legacy"`, `disk_size="32G"`},
	"batocera":     {`disk_size="8G"`},
	"bazzite":      {`disk_size="64G"`},
	"qubes":        {`disk_size="128G"`},
	"dragonflybsd": {`boot="legacy"`},
	"haiku":        {`boot="legacy"`},
	"openbsd":      {`boot="legacy"`},
	"netbsd":       {`boot="legacy"`},
	"slackware":    {`boot="legacy"`},
	"slax":         {`boot="legacy"`},
	"tinycore":     {`boot="legacy"`},
	"cirros":       {`boot="legacy"`},
	"alpine-cloud": {`boot="legacy"`},
	"mikrotik-chr": {`boot="legacy"`},
	"deepin":       {`disk_size="64G"`, `ram="4G"`},
	"freedos":      {`boot="legacy"`, `disk_size="4G"`, `ram="256M"`},
	"kolibrios":    {`boot="legacy"`, `disk_size="2G"`, `ram="128M"`},
	"templeos":     {`boot="legacy"`, `disk_size="2G"`, `ram="512M"`},
	"slint":        {`disk_size="50G"`},
	"slitaz":       {`boot="legacy"`, `disk_size="4G"`, `ram="512M"`},
	// OMV's d-i cannot satisfy partman constraints under OVMF —
	// its ISO's installer never produces a working ESP layout in a
	// VM (real KVM: "Unable to satisfy all constraints on the
	// partition"), while the identical preseed completes unattended
	// under SeaBIOS. OMV is a server OS; legacy boot is supported.
	"openmediavault": {`boot="legacy"`},
	"vanillaos":      {`disk_size="64G"`},
	"reactos":        {`boot="legacy"`, `disk_size="12G"`, `ram="2048M"`},
	"proxmox-ve":     {`disk_size="20G"`, `ram="4G"`},
	// Museum guests are overwhelmingly BIOS-era; SeaBIOS boots nearly
	// everything including the few UEFI-capable stragglers via CSM.
	"vom": {`boot="legacy"`},
	// The live squashfs uncompresses to ~22GiB — the 16G default
	// cannot hold the cloned install.
	"parrotsec": {`disk_size="40G"`},
	// Fedora Core 1–6 (2003–2006) predate UEFI entirely — their
	// El Torito media is BIOS-only, so the default efi firmware
	// finds no boot option and falls through to network boot
	// (real KVM: "No bootable option or device was found").
	"fedoracore": {`boot="legacy"`},
}

// gatedTweaks resolves tweaks that depend on the release or edition.
func gatedTweaks(osName, release, edition string) []string {
	var t []string
	switch osName {
	case "debian":
		if strings.Contains(release, "12") || strings.Contains(release, "13") {
			t = append(t, `tpm="on"`)
		}
		t = append(t, `secureboot="on"`)
	case "ubuntu-server":
		t = append(t, `disk_size="10G"`, `ram="4G"`)
		if strings.Contains(release, "22.04") {
			t = append(t, `tpm="on"`)
		}
	case "fedora-cloud", "fedora":
		// Fedora's systemd wedges mid-boot under TCG (qemu64 is
		// x86-64-v1-only and MTTCG hits guest SMP races): pin the
		// TCG model to `max` and force the single-thread loop.
		// Both keys are TCG-scoped; KVM runs ignore them. Seen on
		// 42 and 43.
		if release != "" && release >= "42" {
			t = append(t, `tcg_cpu_model="max"`, `tcg_thread="single"`)
		}
	case "zorin":
		if edition == "education64" || edition == "edulite64" {
			t = append(t, `disk_size="32G"`)
		}
	case "turnkeylinux":
		// <=18.x ISOs are BIOS-only (single El Torito BIOS image) and
		// the squashfs ships grub-pc with no EFI payload — the default
		// efi firmware would never find a bootloader. 19+ ISOs are
		// still BIOS El Torito but tkl-installer targets the running
		// firmware, so leave them on the efi default.
		if release != "" && release < "19" {
			t = append(t, `boot="legacy"`)
		}
	case "macos":
		if gr := macosGoldenRelease(release); gr != "" {
			// Pre-imaged cocoon-macos guest: no installer media, the disk
			// is already the installed system. macos_cpu pins the exact
			// Skylake-Client recipe the image was built/verified under —
			// a stripped or host-passthrough CPU spins the first boot.
			// macos_net=virtio-net-pci matches the VirtioNet.kext baked into
			// the image (its OpenCore has no IntelMausi).
			t = append(t, `macos_release="`+gr+`"`, `macos_net="virtio-net-pci"`,
				`macos_cpu="Skylake-Client,-hle,-rtm,kvm=on,vendor=GenuineIntel,+invtsc,`+
					`vmware-cpuid-freq=on,+ssse3,+sse4.2,+popcnt,+avx,+aes,+xsave,+xsaveopt,`+
					`+pcid,+invpcid,+tsc-deadline,+rdtscp,+xsavec,check"`)
			break
		}
		// OSX-KVM's OpenCore injects IntelMausi (e1000), not VirtioNet —
		// pin the NIC to e1000 or the guest gets no interface in either
		// RecoveryOS or the installed system.
		t = append(t, `disk_size="128G"`, `macos_release="`+release+`"`,
			`macos_net="e1000"`)
		if release == "monterey" {
			t = append(t, "cpu_cores=2")
		}
	case "elementary":
		if release == "8.1" {
			t = append(t, `display="spice"`)
		}
	}
	return t
}

var goArch = runtime.GOARCH

// hostArch: Bash NORMALISED_HOST_ARCH parity — quickget names
// (amd64/arm64), not QEMU's (x86_64/aarch64).
func hostArch() string { return qelib.QuickgetArch(goArch) }

// diskFormatFor guesses a disk image's format from its extension, then
// sniffs the QCOW magic (QFI\xfb) on the file itself — extensions lie:
// CirrOS ships a qcow2 file named .img, and a raw file named .qcow2
// would be just as wrong. The file's truth wins.
func diskFormatFor(dir, imageFile string) string {
	format := "qcow2"
	switch strings.ToLower(filepath.Ext(imageFile)) {
	case ".vmdk":
		format = "vmdk"
	case ".raw", ".img":
		format = "raw"
	case ".vdi":
		format = "vdi"
	}
	if f, err := os.Open(filepath.Join(dir, imageFile)); err == nil {
		var hdr [4]byte
		if _, err := io.ReadFull(f, hdr[:]); err == nil {
			switch {
			case hdr == [4]byte{'Q', 'F', 'I', 0xfb}:
				format = "qcow2"
			case string(hdr[:]) == "KDMV": // vmdk sparse extent
				format = "vmdk"
			case format == "qcow2":
				// Named .qcow2 but no QCOW magic — treat as raw.
				format = "raw"
			}
		}
		f.Close()
	}
	return format
}

func mkconf(osName, release, edition, imageFile, isoFile, dir, arch, catTags string, vom vomFacts, cloudInit ...bool) int {
	if dir == "" {
		dir = osName + "-" + release
		if edition != "" {
			dir += "-" + edition
		}
	}
	// Values below land inside key="value" conf lines: a quote or
	// newline would corrupt the file or inject extra settings.
	for _, v := range []string{dir, osName, release, edition, imageFile, isoFile, arch, catTags, vom.Addr} {
		if strings.ContainsAny(v, "\"\n\r") {
			fmt.Printf("invalid VM configuration value %q\n", v)
			return 1
		}
	}
	guest, imgType := guestFor(osName, release)
	diskLine, typeLine, diskFormat := mediaLines(dir, imageFile, imgType)

	confFile := dir + ".conf"
	if _, err := os.Stat(confFile); err == nil {
		fmt.Println(confFile + " already exists")
		return 0
	}
	var b strings.Builder
	b.WriteString("#!" + resolveQuickemu() + " --vm\n")
	b.WriteString("guest_os=\"" + guest + "\"\n")
	// catalog_tags carries the artifact's taxonomy ids (desktop env,
	// installer kind, category…) resolved from catalog metadata —
	// instance-level provenance distinct from user-managed tags=.
	if catTags != "" {
		b.WriteString("catalog_tags=\"" + catTags + "\"\n")
	}
	if arch != "" && arch != hostArch() {
		if arch == "arm64" {
			b.WriteString("arch=\"aarch64\"\n")
		} else {
			b.WriteString("arch=\"x86_64\"\n")
		}
	}
	b.WriteString(diskLine + "\n")
	if typeLine == "" {
		b.WriteString("disk_format=\"" + diskFormat + "\"\n")
	} else {
		b.WriteString(typeLine + "\n")
	}
	// Bash appends fixed_iso right after the base conf block (before the
	// per-OS tweaks land).
	if isoFile != "" {
		b.WriteString("fixed_iso=\"" + dir + "/" + isoFile + "\"\n")
	}
	// QE-110: record the installation profile when quickget was told
	// one — the registration drift detection and restore compare
	// against later. Quotes/newlines would corrupt the conf or inject
	// extra settings, same contract as the values checked above.
	if profileFlag != "" {
		if strings.ContainsAny(profileFlag, "\"\n\r") {
			fmt.Printf("invalid profile value %q\n", profileFlag)
			return 1
		}
		b.WriteString("profile=\"" + profileFlag + "\"\n")
	}
	for _, l := range osTweaks(osName, release, edition, arch) {
		b.WriteString(l + "\n")
	}
	// Museum packages can carry floppy/cdrom payloads alongside the
	// system disk — wire them as aux media when present.
	if osName == "vom" {
		for _, l := range vomExtraMediaLines(dir) {
			b.WriteString(l + "\n")
		}
		// The museum's -info package can document the guest's
		// original network address — keep it visible in the conf
		// as provenance (curator metadata, not live configuration).
		if vom.Addr != "" {
			b.WriteString("# museum guest address: " + vom.Addr + "\n")
		}
		// …and the boot script names the device the museum boots
		// first (qemu_hd/fd/cd) — emit it as boot_order= so machines
		// shipping several media boot the curator's choice, not the
		// firmware's default order. Non-QEMU scripts (86box/bochs/…)
		// carry no mapping; fall back to the order extraction
		// derived from the package's own emulator config (.vom-boot).
		o := vom.bootOrder()
		if o == "" {
			o = vomBootOrderFile(dir)
		}
		if o != "" {
			b.WriteString("boot_order=\"" + o + "\"\n")
		}
	}
	// webOS OSE images may ship kernel/initrd payloads next to the
	// disk for direct boot — wire them when the tarball carried them.
	if osName == "webos-ose" {
		for _, l := range webosBootLines(dir) {
			b.WriteString(l + "\n")
		}
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Println(err)
		return 1
	}
	if err := os.WriteFile(confFile, []byte(b.String()), 0755); err != nil {
		fmt.Println(err)
		return 1
	}
	fmt.Println(" - Setting " + confFile + " executable")
	// gen_seed_iso parity: --cloud-init appends seed="..." to the conf
	// and builds user-data/meta-data/seed.iso inside the VM dir. The
	// seedOpts package flags (--user-data, --packages, --user …) shape
	// the generated seed (QE-040). *-cloud catalog entries are
	// pre-imaged disks with no installer — cloud-init is mandatory for
	// them, so the seed is generated even without the flag (QE-041).
	wantSeed := (len(cloudInit) > 0 && cloudInit[0]) || strings.HasSuffix(osName, "-cloud")
	if wantSeed {
		if rc := genSeedISOOpts(dir, confFile, &seedOpts); rc != 0 {
			return rc
		}
	}
	fmt.Println("Making " + confFile)
	fmt.Println("\nTo start your " + osName + " virtual machine run:")
	if osName == "slint" {
		fmt.Println("    quickemu --vm " + confFile + "\nTo start Slint with braille support run:")
		fmt.Println("    quickemu --vm --braille --display sdl " + confFile)
	} else {
		fmt.Println("    quickemu --vm " + confFile)
	}
	printProvisionHint(osName, release, edition, confFile)
	return 0
}

// printProvisionHint points at the unattended path when it exists —
// the zero-config answer to "download, then what": for distros with
// an automation provider, quickprovision drives the installer and
// verifies the result, so the user never types into a boot menu.
// Gated on the sibling tool resolving (a bare quickget install
// without quickprovision stays quiet) and skipped for windows/macos
// — those carry their own answer-file/zero-touch flows.
//
// DP-06.1/6.3: when the sibling is present we go beyond the hint —
// the profile is generated in place as <confbase>.provision.toml,
// which quickemu's launch path picks up on the first boot: the user
// types `quickemu --vm x.conf` and the install drives itself. The
// file is plain TOML the user can edit before that first boot.
func printProvisionHint(osName, release, edition, confFile string) {
	if strings.HasPrefix(osName, "windows") || strings.HasPrefix(osName, "macos") {
		return
	}
	qp, err := qelib.FindTool("quickprovision")
	if err != nil {
		return
	}
	args := osName + " " + release
	if edition != "" {
		args += " " + edition
	}
	profilePath := strings.TrimSuffix(confFile, ".conf") + ".provision.toml"
	if writeProvisionProfile(qp, osName, release, edition, profilePath) {
		fmt.Println()
		fmt.Println("Unattended install profile written to " + profilePath)
		fmt.Println("Boot with `quickemu --vm " + confFile + "` and the install drives itself,")
		fmt.Println("or run it explicitly: quickprovision run --profile " + profilePath)
		// DP-03.4: the generated profile carries a random password —
		// the user should know where it lives; desktop editions
		// autologin, so it is never needed at the glass.
		fmt.Println("(the random password in the TOML's [identity] section is for sudo/ssh —")
		fmt.Println(" desktop editions log in automatically, so you never need it at the desktop)")
		return
	}
	fmt.Println()
	fmt.Println("Unattended install (supported distros) — no installer questions:")
	fmt.Println("    quickprovision profile " + args + " > " + osName + ".toml")
	fmt.Println("    quickprovision run --profile " + osName + ".toml")
}

// writeProvisionProfile renders the zero-config profile through the
// quickprovision sibling itself — the generator validates provider
// support at generation time, so an unsupported OS simply yields no
// file (and the generic hint above stays the fallback). Returns
// false on any failure — profile generation must never break the
// download flow it decorates.
func writeProvisionProfile(qp, osName, release, edition, profilePath string) bool {
	args := []string{"profile", osName, release}
	if edition != "" {
		args = append(args, edition)
	}
	cmd := exec.Command(qp, args...)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return false
	}
	// A "visual" inference means the provider boots the SAME
	// interactive installer the plain quickemu launch would — the
	// auto-drive adds pipeline weight for zero automation. Only
	// real unattended providers earn the first-boot handoff.
	if strings.Contains(string(out), "inferred automation provider: visual") {
		return false
	}
	return os.WriteFile(profilePath, out, 0o644) == nil
}

// mediaLines resolves the conf's disk lines: disk-image downloads
// (qcow2/vmdk/raw/img/vdi) override the media type — the file becomes
// the VM disk itself rather than installer media.
func mediaLines(dir, imageFile, imgType string) (diskLine, typeLine, diskFormat string) {
	diskLine = `disk_img="` + dir + `/disk.qcow2"`
	typeLine = imgType + `="` + dir + `/` + imageFile + `"`
	diskFormat = "qcow2"
	lower := strings.ToLower(imageFile)
	if lower == "" {
		return diskLine, "", diskFormat
	}
	switch {
	case strings.HasSuffix(lower, ".qcow2"),
		strings.HasSuffix(lower, ".vmdk"),
		strings.HasSuffix(lower, ".raw"),
		strings.HasSuffix(lower, ".img"),
		strings.HasSuffix(lower, ".vdi"):
		diskFormat = diskFormatFor(dir, imageFile)
		diskLine = `disk_img="` + dir + `/` + imageFile + `"`
		return diskLine, "", diskFormat
	}
	return diskLine, typeLine, diskFormat
}

// resolveQuickemu mirrors resolve_quickemu: sibling/dev-tree quickemu
// wins, PATH is checked inside FindTool, QG_BINDIR is the packaging
// override — falling back to a bare "quickemu" name.
func resolveQuickemu() string {
	if p, err := qelib.FindTool("quickemu"); err == nil {
		return p
	}
	// ./quickemu then $QG_BINDIR — the resolve_quickemu fallbacks
	// for running from a source tree or a custom install dir.
	if st, err := os.Stat("./quickemu"); err == nil && !st.IsDir() {
		qe, _ := filepath.Abs("./quickemu")
		return qe
	}
	if bd := os.Getenv("QG_BINDIR"); bd != "" {
		if st, err := os.Stat(filepath.Join(bd, "quickemu")); err == nil && !st.IsDir() {
			return filepath.Join(bd, "quickemu")
		}
	}
	return "quickemu"
}
