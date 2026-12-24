package main

// hostcaps.go — Host Capability Report (QE-02/QE-026..050). The core
// mandate from the master backlog: the report must explain WHY a
// feature is unavailable — a missing /dev/kvm on a CPU without vmx is
// a different problem from one where the user simply lacks group
// permissions, and the GUI cannot guide the user without the reason.
//
// Architecture: hostProbe collects raw facts (cheap, best-effort,
// never fatal), then evalFeatures maps facts to the feature matrix in
// one pure function — the reasoning is unit-testable without mocking
// the host. Detection is Linux-first; macOS reports what its platform
// can know and everything else degrades to absent-with-reason instead
// of disappearing.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// hostFacts is the raw evidence bag — every field best-effort, zero
// values mean "could not determine" unless documented otherwise.
type hostFacts struct {
	goos       string
	arch       string // uname spelling (x86_64/aarch64)
	cpuVendor  string // GenuineIntel / AuthenticAMD / Apple …
	cpuModel   string // model name / brand string
	cpuCores   int    // physical cores (cpu cores field; 0 unknown)
	cpuThreads int    // logical processors
	cpuVirt    string // vmx / svm / "" — CPU virtualization flag
	hypervisor string // qemu / virtualbox when nested inside a VM
	wsl        bool

	kvmDevice  bool // /dev/kvm exists
	kvmUsable  bool // /dev/kvm opens rw for this user
	memTotalKb int
	memAvailKb int

	iommuGroups int
	usbDevices  int

	qemuX86    bool
	qemuArm    bool
	qemuImg    bool
	qemuX86Ver string // parsed from `qemu-system-x86_64 --version` ("" absent/unknown)
	qemuArmVer string
	qemuImgVer string
	swtpm      bool
	virtiofsd  bool
	smbd       bool
	spicy      bool
	remoteView bool
	passt      bool
	slirp      bool // qemu slirp networking comes with qemu itself
	lsusb      bool

	ovmf        bool
	ovmfSecboot bool
	aavmf       bool

	dri        bool // /dev/dri — virgl-capable render nodes
	x11        bool // DISPLAY set
	wayland    bool // WAYLAND_DISPLAY set
	pipewire   bool
	pulseaudio bool
	alsa       bool

	devNetTun bool
	ipBin     bool

	hugetlbfsMounted bool // a hugetlbfs mount exists in /proc/mounts
	hugepagesFree    int  // HugePages_Free from /proc/meminfo
	hugepageSizeKb   int  // Hugepagesize from /proc/meminfo
}

// featureReport is one row of the capability matrix. Reason is a
// machine-stable snake_case code the GUI switches on; howTo is the
// actionable human hint — both empty when available.
type featureReport struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	HowTo     string `json:"howTo,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

func probeHost() hostFacts {
	f := hostFacts{
		goos:       runtime.GOOS,
		arch:       unameArch(),
		cpuThreads: runtime.NumCPU(),
		wsl:        qelib.IsWSL(),
	}
	probeCPU(&f)
	probeKVM(&f)
	probeMemory(&f)
	probeIOMMUUSB(&f)
	probeTools(&f)
	probeFirmware(&f)
	probeDisplayAudio(&f)
	probeNet(&f)
	return f
}

func probeCPU(f *hostFacts) {
	if runtime.GOOS == "darwin" {
		out, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output()
		if err == nil {
			f.cpuModel = strings.TrimSpace(string(out))
			if flds := strings.Fields(f.cpuModel); len(flds) > 0 {
				f.cpuVendor = flds[0]
			}
		}
		// Apple Silicon and Intel Macs both virtualize through the
		// hypervisor framework — there is no flag file to read.
		f.cpuVirt = "hvf"
		return
	}
	b, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return
	}
	parseCpuinfo(string(b), f)
	// DMI sys_vendor — qemu/virtualbox mean the host itself is a guest,
	// which explains missing CPU virt flags better than "broken CPU".
	if vb, err := os.ReadFile("/sys/class/dmi/id/sys_vendor"); err == nil {
		v := strings.ToLower(strings.TrimSpace(string(vb)))
		if v == "qemu" || v == "virtualbox" {
			f.hypervisor = v
		}
	}
}

// parseCpuinfo fills cpu fields from a /proc/cpuinfo body — split out
// for fixture-driven unit tests.
func parseCpuinfo(body string, f *hostFacts) {
	for _, l := range strings.Split(body, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "vendor_id":
			if f.cpuVendor == "" {
				f.cpuVendor = v
			}
		case "model name":
			if f.cpuModel == "" {
				f.cpuModel = v
			}
		case "cpu cores":
			if f.cpuCores == 0 {
				f.cpuCores, _ = strconv.Atoi(v)
			}
		case "flags", "Features":
			if f.cpuVirt == "" {
				for _, fl := range strings.Fields(v) {
					if fl == "vmx" || fl == "svm" {
						f.cpuVirt = fl
						break
					}
				}
			}
		}
	}
}

func probeKVM(f *hostFacts) {
	const dev = "/dev/kvm"
	if !qelib.FileExists(dev) {
		return
	}
	f.kvmDevice = true
	// The permissions question (QE-034) can only be answered by trying:
	// stat bits lie about ACLs and group membership resolution is its
	// own rabbit hole.
	if h, err := os.OpenFile(dev, os.O_RDWR, 0); err == nil {
		h.Close()
		f.kvmUsable = true
	}
}

func probeMemory(f *hostFacts) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "MemTotal:"); ok {
			parseKbField(v, &f.memTotalKb)
		}
		if v, ok := strings.CutPrefix(l, "MemAvailable:"); ok {
			parseKbField(v, &f.memAvailKb)
		}
		if v, ok := strings.CutPrefix(l, "HugePages_Free:"); ok {
			fmt.Sscanf(strings.TrimSpace(v), "%d", &f.hugepagesFree)
		}
		if v, ok := strings.CutPrefix(l, "Hugepagesize:"); ok {
			parseKbField(v, &f.hugepageSizeKb)
		}
	}
	if m, err := os.ReadFile("/proc/mounts"); err == nil {
		for _, l := range strings.Split(string(m), "\n") {
			if flds := strings.Fields(l); len(flds) >= 3 && flds[2] == "hugetlbfs" {
				f.hugetlbfsMounted = true
				break
			}
		}
	}
}

// parseKbField parses the "  16384000 kB" body of a meminfo line.
func parseKbField(s string, out *int) {
	for _, fld := range strings.Fields(s) {
		if n, err := strconv.Atoi(fld); err == nil {
			*out = n
			return
		}
	}
}

func probeIOMMUUSB(f *hostFacts) {
	if ents, err := os.ReadDir("/sys/kernel/iommu_groups"); err == nil {
		for _, e := range ents {
			if sub, err := os.ReadDir(filepath.Join("/sys/kernel/iommu_groups", e.Name())); err == nil && len(sub) > 0 {
				f.iommuGroups++
			}
		}
	}
	if ents, err := os.ReadDir("/sys/bus/usb/devices"); err == nil {
		for _, e := range ents {
			// usb device entries carry a idVendor file; interfaces don't.
			if qelib.FileExists(filepath.Join("/sys/bus/usb/devices", e.Name(), "idVendor")) {
				f.usbDevices++
			}
		}
	}
}

// qemuVersionOf runs `<tool> --version` and parses the version token
// (QE-012). Output is "QEMU emulator version 9.2.2 (…)" for
// qemu-system-* and "qemu-img version 9.2.2 (…)" for qemu-img — the
// version is the whitespace field that starts with a digit. Returns ""
// when the tool is absent or the output does not parse; probing is
// best-effort and cheap (one exec per present binary).
func qemuVersionOf(tool string) string {
	path, err := exec.LookPath(tool)
	if err != nil {
		return ""
	}
	out, err := execCommand(path, "--version").Output()
	if err != nil {
		return ""
	}
	return parseQemuVersion(string(out))
}

// parseQemuVersion extracts the dotted version from --version output —
// pure for unit tests.
func parseQemuVersion(out string) string {
	first := out
	if i := strings.IndexByte(out, '\n'); i >= 0 {
		first = out[:i]
	}
	for _, f := range strings.Fields(first) {
		if len(f) > 1 && f[0] >= '0' && f[0] <= '9' && strings.Contains(f, ".") {
			return strings.TrimRight(f, ".,;)")
		}
	}
	return ""
}

func probeTools(f *hostFacts) {
	has := func(name string) bool { _, e := exec.LookPath(name); return e == nil }
	f.qemuX86 = has("qemu-system-x86_64")
	f.qemuArm = has("qemu-system-aarch64")
	f.qemuImg = has("qemu-img")
	f.qemuX86Ver = qemuVersionOf("qemu-system-x86_64")
	f.qemuArmVer = qemuVersionOf("qemu-system-aarch64")
	f.qemuImgVer = qemuVersionOf("qemu-img")
	f.swtpm = has("swtpm")
	f.virtiofsd = has("virtiofsd")
	f.smbd = has("smbd")
	f.spicy = has("spicy")
	f.remoteView = has("remote-viewer")
	f.passt = has("passt")
	f.lsusb = has("lsusb")
	f.ipBin = has("ip")
	f.slirp = f.qemuX86 // user-mode networking ships with qemu itself
}

func probeFirmware(f *hostFacts) {
	globAny := func(pats ...string) bool {
		for _, p := range pats {
			if m, _ := filepath.Glob(p); len(m) > 0 {
				return true
			}
		}
		return false
	}
	f.ovmf = globAny("/usr/share/OVMF*/OVMF_CODE.fd", "/usr/share/edk2/ovmf/OVMF_CODE.fd",
		"/usr/share/OVMF/OVMF_CODE*.fd")
	f.ovmfSecboot = globAny("/usr/share/OVMF*/OVMF_CODE.secboot.fd",
		"/usr/share/edk2/ovmf/OVMF_CODE.secboot.fd", "/usr/share/OVMF/OVMF_CODE*secboot*.fd")
	// A secboot-less distro build still does EFI; secboot capability is
	// the stricter row. Fedora splits variants as *.secboot.fd, Debian
	// ships one build with secboot enabled — treat plain OVMF on Linux
	// as secboot-capable only when the explicit variant exists.
	f.aavmf = globAny("/usr/share/AAVMF*", "/usr/share/edk2/aarch64/QEMU_EFI.fd")
	if os.Getenv("QE_FIRMWARE_DIR") != "" {
		if globAny(filepath.Join(os.Getenv("QE_FIRMWARE_DIR"), "*OVMF*")) {
			f.ovmf = true
		}
		if globAny(filepath.Join(os.Getenv("QE_FIRMWARE_DIR"), "*AAVMF*"), filepath.Join(os.Getenv("QE_FIRMWARE_DIR"), "*QEMU_EFI*")) {
			f.aavmf = true
		}
	}
}

func probeDisplayAudio(f *hostFacts) {
	if ents, err := filepath.Glob("/dev/dri/renderD*"); err == nil && len(ents) > 0 {
		f.dri = true
	}
	f.x11 = os.Getenv("DISPLAY") != ""
	f.wayland = os.Getenv("WAYLAND_DISPLAY") != ""
	// Session sockets are the reliable probe — binaries can be installed
	// without a running daemon, and it is the daemon the guest needs.
	uid := os.Getuid()
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		rt = "/run/user/" + strconv.Itoa(uid)
	}
	f.pipewire = qelib.FileExists(filepath.Join(rt, "pipewire-0"))
	f.pulseaudio = qelib.FileExists(filepath.Join(rt, "pulse", "native"))
	f.alsa = qelib.FileExists("/dev/snd")
}

func probeNet(f *hostFacts) {
	f.devNetTun = qelib.FileExists("/dev/net/tun")
}

// evalFeatures is the pure reasoning core — facts in, verdicts out.
// Every row must answer the master-backlog question "why is this
// unavailable" with a reason a user can act on.
func evalFeatures(f hostFacts) map[string]featureReport {
	feats := map[string]featureReport{}

	// hardwareAccel — the showcase row (QE-031..035). The reason ladder
	// matters: each rung is a different fix.
	switch {
	case f.goos == "darwin":
		feats["hardwareAccel"] = featureReport{Available: true, Detail: "hvf"}
	case f.kvmUsable:
		feats["hardwareAccel"] = featureReport{Available: true, Detail: "kvm"}
	case f.cpuVirt == "" && f.hypervisor != "":
		feats["hardwareAccel"] = featureReport{Reason: "nested_virt_unavailable",
			HowTo: "the host is itself a " + f.hypervisor + " guest — enable nested virtualization in the outer hypervisor"}
	case f.cpuVirt == "" && f.wsl:
		feats["hardwareAccel"] = featureReport{Reason: "wsl_without_nested_virt",
			HowTo: "WSL2 needs nested virtualization enabled on the Windows host; WSL1 has no KVM at all"}
	case f.cpuVirt == "":
		feats["hardwareAccel"] = featureReport{Reason: "cpu_virt_disabled",
			HowTo: "enable VT-x/AMD-V (SVM) in the firmware/BIOS setup"}
	case !f.kvmDevice:
		feats["hardwareAccel"] = featureReport{Reason: "kvm_module_not_loaded",
			HowTo: "load the kernel module: sudo modprobe kvm_intel or kvm_amd"}
	default:
		feats["hardwareAccel"] = featureReport{Reason: "kvm_permission_denied",
			HowTo: "add this user to the kvm group (or udev rule) and re-login"}
	}

	// EFI firmware rows (QE-145/146).
	if f.ovmf {
		feats["efiBoot"] = featureReport{Available: true}
	} else {
		feats["efiBoot"] = featureReport{Reason: "ovmf_missing",
			HowTo: "install the ovmf/edk2 firmware package"}
	}
	if f.ovmfSecboot {
		feats["secureBoot"] = featureReport{Available: true}
	} else if !f.ovmf {
		feats["secureBoot"] = featureReport{Reason: "ovmf_missing",
			HowTo: "install the ovmf/edk2 firmware package"}
	} else {
		feats["secureBoot"] = featureReport{Reason: "secboot_variant_missing",
			HowTo: "the distro OVMF build lacks the secboot variant — install edk2-ovmf with secboot or use a distro build that ships it"}
	}

	// TPM (QE-152/155).
	if f.swtpm {
		feats["tpm"] = featureReport{Available: true}
	} else {
		feats["tpm"] = featureReport{Reason: "swtpm_missing",
			HowTo: "install swtpm — required for Windows 11 guests"}
	}

	// Cross-arch (QE-048).
	if f.arch == "aarch64" || f.qemuArm {
		feats["arm64Guests"] = featureReport{Available: true}
	} else {
		feats["arm64Guests"] = featureReport{Reason: "qemu_aarch64_missing",
			HowTo: "install qemu-system-aarch64"}
	}

	// hugepages (QE-06/07) — the ladder: platform, mount, pool.
	switch {
	case f.goos != "linux":
		feats["hugepages"] = featureReport{Reason: "linux_only",
			HowTo: "hugetlbfs is a Linux host feature"}
	case !f.hugetlbfsMounted:
		feats["hugepages"] = featureReport{Reason: "no_hugetlbfs_mount",
			HowTo: "provision and mount: echo <count> | sudo tee /proc/sys/vm/nr_hugepages && sudo mkdir -p /dev/hugepages && sudo mount -t hugetlbfs none /dev/hugepages"}
	case f.hugepagesFree == 0:
		feats["hugepages"] = featureReport{Reason: "pool_not_provisioned",
			HowTo: "the hugetlbfs mount exists but the pool is empty — echo <count> | sudo tee /proc/sys/vm/nr_hugepages"}
	default:
		feats["hugepages"] = featureReport{Available: true,
			Detail: strconv.Itoa(f.hugepagesFree) + " free pages of " + strconv.Itoa(f.hugepageSizeKb) + " kB"}
	}

	// USB passthrough (QE-321/323).
	switch {
	case f.goos != "linux":
		feats["usbPassthrough"] = featureReport{Reason: "linux_only",
			HowTo: "usb passthrough is a Linux host feature"}
	case !f.lsusb:
		feats["usbPassthrough"] = featureReport{Reason: "usbutils_missing",
			HowTo: "install usbutils (lsusb) for device enumeration"}
	default:
		feats["usbPassthrough"] = featureReport{Available: true,
			Detail: strconv.Itoa(f.usbDevices) + " devices visible"}
	}

	// Console viewers (QE-043/297).
	switch {
	case f.spicy || f.remoteView:
		feats["spiceConsole"] = featureReport{Available: true}
	default:
		feats["spiceConsole"] = featureReport{Reason: "no_spice_viewer",
			HowTo: "install spice-gtk (spicy) or virt-viewer (remote-viewer); headless operation still works"}
	}

	// VirGL (QE-293).
	switch {
	case f.goos != "linux":
		feats["virgl"] = featureReport{Reason: "linux_only"}
	case !f.dri:
		feats["virgl"] = featureReport{Reason: "no_dri_render_node",
			HowTo: "no /dev/dri render node — needs a host GPU with mesa drivers"}
	default:
		feats["virgl"] = featureReport{Available: true}
	}

	// Shared folders (QE-350).
	if f.virtiofsd {
		feats["sharedFolders"] = featureReport{Available: true, Detail: "virtiofs"}
	} else if f.smbd {
		feats["sharedFolders"] = featureReport{Available: true, Detail: "samba only — virtiofs preferred",
			Reason: "", HowTo: "install virtiofsd for the faster virtio-fs backend"}
	} else {
		feats["sharedFolders"] = featureReport{Reason: "no_share_backend",
			HowTo: "install virtiofsd (preferred) or samba"}
	}

	// Samba row of its own (QE-045) — Windows guests use it even when
	// virtiofs exists.
	if f.smbd {
		feats["smbSharing"] = featureReport{Available: true}
	} else {
		feats["smbSharing"] = featureReport{Reason: "smbd_missing",
			HowTo: "install samba for Windows guest file sharing"}
	}

	// Networking (QE-243..245): user-mode always when qemu exists;
	// bridge needs tun+ip.
	if f.qemuX86 || f.qemuArm {
		feats["userNetworking"] = featureReport{Available: true}
	} else {
		feats["userNetworking"] = featureReport{Reason: "qemu_missing",
			HowTo: "install qemu-system"}
	}
	switch {
	case f.goos != "linux":
		feats["bridgedNetworking"] = featureReport{Reason: "linux_only"}
	case !f.devNetTun:
		feats["bridgedNetworking"] = featureReport{Reason: "tun_missing",
			HowTo: "load the tun module or run on a kernel with /dev/net/tun"}
	case !f.ipBin:
		feats["bridgedNetworking"] = featureReport{Reason: "iproute2_missing",
			HowTo: "install iproute2"}
	default:
		feats["bridgedNetworking"] = featureReport{Available: true}
	}

	// Disk tooling (QE-047) — the hard dependency.
	if f.qemuImg {
		feats["diskImages"] = featureReport{Available: true}
	} else {
		feats["diskImages"] = featureReport{Reason: "qemu_img_missing",
			HowTo: "install qemu-utils — nothing storage-related works without qemu-img"}
	}

	// Audio (QE-315).
	switch {
	case f.pipewire:
		feats["audio"] = featureReport{Available: true, Detail: "pipewire"}
	case f.pulseaudio:
		feats["audio"] = featureReport{Available: true, Detail: "pulseaudio"}
	case f.alsa:
		feats["audio"] = featureReport{Available: true, Detail: "alsa (no mixer daemon)"}
	default:
		feats["audio"] = featureReport{Reason: "no_audio_backend",
			HowTo: "no pipewire/pulse session socket — audio is optional; VMs run silent"}
	}

	// Graphical display (QE-042): headless is valid, so this row
	// reports session capability, not a failure.
	switch {
	case f.wayland:
		feats["graphicalSession"] = featureReport{Available: true, Detail: "wayland"}
	case f.x11:
		feats["graphicalSession"] = featureReport{Available: true, Detail: "x11"}
	default:
		feats["graphicalSession"] = featureReport{Reason: "headless_session",
			HowTo: "no DISPLAY/WAYLAND_DISPLAY — use --display none or SPICE remotely"}
	}
	return feats
}
