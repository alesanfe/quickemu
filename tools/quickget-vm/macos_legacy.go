// macos_legacy.go: MACLEG-002/003/004 — typed profiles for pre-Mojave
// macOS releases. Each old release is its own platform: machine type,
// CPU, firmware, bootloader, storage, media and E2E profile are
// versioned separately so "the URL resolves" never masquerades as
// "it installs". High Sierra is the first vertical-slice candidate
// (OSX-KVM documents q35+Penryn+OVMF+OpenCore+AHAСI for 10.13.6).
package main

// MacosMachineProfile is the virtual-hardware contract for one release
// (MACLEG-002). Every QEMU argument lives here — nothing hides in
// UI-specific logic — so a profile can be serialized, inspected before
// boot, and inherited without sharing incompatible values.
type MacosMachineProfile struct {
	ID                  string   `json:"id"`
	DisplayName         string   `json:"displayName"`
	GuestVersionRange   string   `json:"guestVersionRange"`
	MachineType         string   `json:"qemuMachineType"`
	CPUModel            string   `json:"cpuModel"`
	CPUVendor           string   `json:"cpuVendor"`
	CPUFeaturesRequired []string `json:"cpuFeaturesRequired,omitempty"`
	CPUFeaturesDisabled []string `json:"cpuFeaturesDisabled,omitempty"`
	SMBIOSProduct       string   `json:"smbiosProduct"`
	BoardID             string   `json:"boardId"`
	FirmwareProfile     string   `json:"firmwareProfile"`
	BootloaderProfile   string   `json:"bootloaderProfile"`
	StorageController   string   `json:"storageController"`
	DiskBus             string   `json:"diskBus"`
	InstallMediaBus     string   `json:"installMediaBus"`
	NetworkDevice       string   `json:"networkDevice"`
	USBControllers      []string `json:"usbControllers,omitempty"`
	AudioDevice         string   `json:"audioDevice,omitempty"`
	DisplayDevice       string   `json:"displayDevice"`
	RTCHPMode           string   `json:"rtcHpetMode,omitempty"`
	KVMHidden           bool     `json:"kvmHidden"`
	ExtraQEMUArgs       []string `json:"extraQemuArgs,omitempty"`
	KnownLimitations    []string `json:"knownLimitations,omitempty"`
}

// MacosBootloaderProfile pins one bootloader build + its config inputs
// (MACLEG-003): drivers, kexts, quirks, SMBIOS source and boot-args are
// data, not code paths, so an OpenCore update cannot silently change
// every profile at once.
type MacosBootloaderProfile struct {
	ID            string   `json:"id"`
	Type          string   `json:"type"` // opencore | clover | direct-efi
	Version       string   `json:"version"`
	ImageSHA256   string   `json:"imageSha256,omitempty"`
	ConfigPlist   string   `json:"configPlist"`
	Drivers       []string `json:"drivers,omitempty"`
	Kexts         []string `json:"kexts,omitempty"`
	ACPI          []string `json:"acpi,omitempty"`
	Quirks        []string `json:"quirks,omitempty"`
	SMBIOSSource  string   `json:"smbiosSource"`
	NVRAMRequired bool     `json:"nvramRequired"`
	BootArgs      string   `json:"bootArgs,omitempty"`
	Verbose       bool     `json:"verbose"`
	SecureBoot    string   `json:"secureBootPolicy"` // disabled | adhoc | full
	FSFeatures    []string `json:"fsFeatures,omitempty"`
}

// MacosInstallMediaProfile describes how the install medium is obtained
// and validated (MACLEG-004). Recovery installers for old releases need
// network during install — that dependency is declared, not discovered
// mid-run.
type MacosInstallMediaProfile struct {
	ID                           string   `json:"id"`
	Release                      string   `json:"release"`
	MediaType                    string   `json:"mediaType"` // apple-recovery | baseSystem | fullInstaller | dmg | iso | preparedDisk
	RequiresNetworkDuringInstall bool     `json:"requiresNetworkDuringInstall"`
	Validation                   []string `json:"validation"` // magic, size, fs, boot.efi, kernelcache…
	ConversionTool               string   `json:"conversionTool,omitempty"`
	CacheKeyByHash               bool     `json:"cacheKeyByHash"`
}

// macosMachineProfile builds one per-release machine profile on the
// shared OSX-KVM q35/OVMF/OpenCore/AHCI/E1000 baseline. Only the fields
// that genuinely differ per release are parameters — SMBIOS identity,
// CPU feature gates, USB generation, audio, the advertised version
// range and the known limitations. The runtime launch path
// (tools/quickemu-launch/quirks.go) remains the source of truth for
// device/CPU selection; these profiles document the intended contract
// and mirror its per-release device/feature matrix so the two stay
// reconcilable by inspection and by TestLegacyProfilesWellFormed.
//
// CPUModel is "host" because on Intel bare-metal the launcher passes
// the host CPU through (quirkMacosCPU); non-Intel/hypervisor guests
// fall back to @Haswell-v2. A dedicated per-release OpenCore image
// (MACLEG-031) is still required before SMBIOSProduct/BoardID below
// take effect — the shared OSX-KVM OpenCore.qcow2 injects one fixed
// SMBIOS for every release.
func macosMachineProfile(id, versionRange, smbios, boardID string,
	cpuReq []string, usb []string, audio string, notes ...string) MacosMachineProfile {
	return MacosMachineProfile{
		ID:                  id,
		DisplayName:         versionRange + " — " + smbios,
		GuestVersionRange:   versionRange,
		MachineType:         "q35",
		CPUModel:            "host",
		CPUVendor:           "GenuineIntel",
		CPUFeaturesRequired: cpuReq,
		CPUFeaturesDisabled: []string{"hle", "rtm"},
		SMBIOSProduct:       smbios,
		BoardID:             boardID,
		FirmwareProfile:     "ovmf-4m",
		BootloaderProfile:   "opencore-legacy-v1",
		StorageController:   "ahci",
		DiskBus:             "ide",
		InstallMediaBus:     "ide",
		NetworkDevice:       "e1000",
		USBControllers:      usb,
		AudioDevice:         audio,
		DisplayDevice:       "vmware-svga",
		RTCHPMode:           "hpet=off",
		KVMHidden:           true,
		KnownLimitations:    notes,
	}
}

// Shared limitation strings — appended to every profile so the draft
// state and the shared-firmware constraint are never silently dropped.
var (
	limNoGPU       = "no GPU acceleration — headless only"
	limNetInstall  = "recovery installers need network during install"
	limSharedOC    = "shared OSX-KVM OpenCore.qcow2 injects a fixed SMBIOS — per-release identity needs a dedicated EFI build (MACLEG-031)"
	limSMBIPair    = "SMBIOS product/board-id pairing is the researched target; verify against boards.json before E2E"
	limOpenCoreOld = "OpenCore/OVMF support for this era is unverified — may need a legacy firmware path"
	limPreSSE41    = "pre-Sierra CPU baseline is lower than the sse4.1 gate used for newer releases"
)

// legacyMachineProfiles: one profile per macOS release, Lion→Tahoe.
// SMBIOS products are real Mac models that officially support the
// target release; board-ids are the verified platform identifiers.
// Releases sharing a firmware generation share an SMBIOS (MacPro7,1
// covers 10.14.5→current) but keep distinct version ranges, CPU gates
// and device matrices so each stays an independent platform profile.
var legacyMachineProfiles = map[string]MacosMachineProfile{
	// --- Pre-OpenCore era: recovery download works, but booting
	// 10.7/10.8 under OpenCore+OVMF is unverified and may need a
	// legacy BIOS/Clover path instead. ---
	"macos-lion-q35-v1": macosMachineProfile(
		"macos-lion-q35-v1", "10.7", "iMac12,1", "Mac-942B5BF58194151B",
		[]string{"sse3"}, []string{"ehci"}, "",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair, limOpenCoreOld,
		limPreSSE41),
	"macos-mountainlion-q35-v1": macosMachineProfile(
		"macos-mountainlion-q35-v1", "10.8", "iMac12,2", "Mac-942B59F58194171B",
		[]string{"sse3"}, []string{"ehci"}, "",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair, limOpenCoreOld,
		limPreSSE41),
	// --- Ivy/Haswell era: OpenCore+OVMF baseline, sse4.1 gate. ---
	"macos-mavericks-q35-v1": macosMachineProfile(
		"macos-mavericks-q35-v1", "10.9", "iMac13,1", "Mac-00BE6ED71E35EB86",
		[]string{"sse4.1"}, []string{"ehci"}, "",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	"macos-yosemite-q35-v1": macosMachineProfile(
		"macos-yosemite-q35-v1", "10.10", "iMac14,1", "Mac-031B6874CF7F642A",
		[]string{"sse4.1"}, []string{"ehci"}, "",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	"macos-elcapitan-q35-v1": macosMachineProfile(
		"macos-elcapitan-q35-v1", "10.11", "iMac15,1", "Mac-42FD25EABCABB274",
		[]string{"sse4.1"}, []string{"ehci"}, "",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	"macos-sierra-q35-v1": macosMachineProfile(
		"macos-sierra-q35-v1", "10.12", "iMac16,1", "Mac-A369DDC4E67F1C45",
		[]string{"sse4.1"}, []string{"ehci"}, "",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	// --- High Sierra: first OSX-KVM-proven release (10.13.6 on
	// q35+Penryn+OVMF+OpenCore+AHCI). Kept on iMac13,1 — a 2012 iMac
	// that officially runs 10.13 — with the verified board-id. ---
	"macos-high-sierra-q35-v1": macosMachineProfile(
		"macos-high-sierra-q35-v1", "10.13", "iMac13,1", "Mac-00BE6ED71E35EB86",
		[]string{"sse4.1"}, []string{"ehci"}, "",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	// --- Mojave/Catalina: transitional — still the pre-virtio device
	// branch (usb-ehci, no balloon) but the CPU gate rises to sse4.2
	// for Catalina. MacPro6,1/MacPro7,1 are the era-correct towers. ---
	"macos-mojave-q35-v1": macosMachineProfile(
		"macos-mojave-q35-v1", "10.14", "MacPro6,1", "Mac-F60DEB81FF30ACF6",
		[]string{"sse4.1"}, []string{"ehci"}, "",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	"macos-catalina-q35-v1": macosMachineProfile(
		"macos-catalina-q35-v1", "10.15", "MacPro7,1", "Mac-27AD2F918AE68F61",
		[]string{"sse4.2"}, []string{"ehci"}, "",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	// --- Big Sur+: virtio device branch (xhci + virtio-balloon).
	// Big Sur keeps ich9-intel-hda; Monterey+ moves to virtio-sound and
	// adds the AVX2 gate for Ventura and later. ---
	"macos-big-sur-q35-v1": macosMachineProfile(
		"macos-big-sur-q35-v1", "11", "MacPro7,1", "Mac-27AD2F918AE68F61",
		[]string{"sse4.2"}, []string{"xhci", "nec-usb-xhci"}, "ich9-intel-hda",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	"macos-monterey-q35-v1": macosMachineProfile(
		"macos-monterey-q35-v1", "12", "MacPro7,1", "Mac-27AD2F918AE68F61",
		[]string{"sse4.2"}, []string{"xhci", "nec-usb-xhci"}, "virtio-sound-pci",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	"macos-ventura-q35-v1": macosMachineProfile(
		"macos-ventura-q35-v1", "13", "MacPro7,1", "Mac-27AD2F918AE68F61",
		[]string{"sse4.2", "avx2"}, []string{"xhci", "nec-usb-xhci"}, "virtio-sound-pci",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	"macos-sonoma-q35-v1": macosMachineProfile(
		"macos-sonoma-q35-v1", "14", "MacPro7,1", "Mac-27AD2F918AE68F61",
		[]string{"sse4.2", "avx2"}, []string{"xhci", "nec-usb-xhci"}, "virtio-sound-pci",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	"macos-sequoia-q35-v1": macosMachineProfile(
		"macos-sequoia-q35-v1", "15", "MacPro7,1", "Mac-27AD2F918AE68F61",
		[]string{"sse4.2", "avx2"}, []string{"xhci", "nec-usb-xhci"}, "virtio-sound-pci",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair),
	// --- Tahoe: newest release — board-id/SMBIOS target is a draft
	// pending a published recovery/EFI profile. ---
	"macos-tahoe-q35-v1": macosMachineProfile(
		"macos-tahoe-q35-v1", "26", "MacPro7,1", "Mac-27AD2F918AE68F61",
		[]string{"sse4.2", "avx2"}, []string{"xhci", "nec-usb-xhci"}, "virtio-sound-pci",
		limNoGPU, limNetInstall, limSharedOC, limSMBIPair,
		"Tahoe profile is a draft — verify board-id and OpenCore support against the latest OSX-KVM/boards.json"),
}

// legacyReleaseMachineProfile maps a catalog release slug to its
// machine profile ID so support reporting and the launcher can resolve
// the per-release contract without hardcoding a single profile.
var legacyReleaseMachineProfile = map[string]string{
	"lion":         "macos-lion-q35-v1",
	"mountainlion": "macos-mountainlion-q35-v1",
	"mavericks":    "macos-mavericks-q35-v1",
	"yosemite":     "macos-yosemite-q35-v1",
	"elcapitan":    "macos-elcapitan-q35-v1",
	"sierra":       "macos-sierra-q35-v1",
	"high-sierra":  "macos-high-sierra-q35-v1",
	"mojave":       "macos-mojave-q35-v1",
	"catalina":     "macos-catalina-q35-v1",
	"big-sur":      "macos-big-sur-q35-v1",
	"monterey":     "macos-monterey-q35-v1",
	"ventura":      "macos-ventura-q35-v1",
	"sonoma":       "macos-sonoma-q35-v1",
	"sequoia":      "macos-sequoia-q35-v1",
	"tahoe":        "macos-tahoe-q35-v1",
}

// machineProfileForRelease resolves the per-release machine profile
// ID, falling back to the High Sierra slice (the first E2E-verified
// candidate) for unknown slugs so callers never get an empty profile.
func machineProfileForRelease(release string) string {
	if id, ok := legacyReleaseMachineProfile[release]; ok {
		return id
	}
	return "macos-high-sierra-q35-v1"
}

// legacyBootloaderProfiles: pinned bootloader definitions. The
// recovery path boots the prebuilt OSX-KVM OpenCore.qcow2 fetched at
// a fixed commit (tools/quickget-vm/macos.go macosFetchFirmware) —
// its config.plist and SMBIOS are baked into the image, so it is one
// shared firmware for every release until per-release EFI builds land
// (MACLEG-031). Version records that pinned upstream commit.
var legacyBootloaderProfiles = map[string]MacosBootloaderProfile{
	"opencore-legacy-v1": {
		ID:            "opencore-legacy-v1",
		Type:          "opencore",
		Version:       "osx-kvm@da4b23b5e92c5b939568700034367e8b7649fe90",
		ConfigPlist:   "baked into OpenCore.qcow2 (shared — per-release quirks pending MACLEG-033)",
		SMBIOSSource:  "OpenCore.qcow2 baked-in PlatformInfo (overrides legacyMachineProfiles until MACLEG-031)",
		NVRAMRequired: true,
		Verbose:       true,
		SecureBoot:    "disabled",
		FSFeatures:    []string{"hfs", "apfs"},
	},
}

// appleRecoveryMedia builds the install-media profile for one release.
// Every macos-recovery release resolves its medium through Apple's
// osrecovery InstallationPayload (apple-recovery), so they share the
// media type, the network-during-install dependency and the same
// validation chain — only the release key differs.
func appleRecoveryMedia(release string) MacosInstallMediaProfile {
	id := release + "-recovery"
	return MacosInstallMediaProfile{
		ID:                           id,
		Release:                      release,
		MediaType:                    "apple-recovery",
		RequiresNetworkDuringInstall: true,
		Validation:                   []string{"magic", "size", "chunklist", "boot.efi", "kernelcache"},
		CacheKeyByHash:               true,
	}
}

// legacyInstallMediaProfiles: media handling per release. Old recovery
// installers download components during install — the flag is what
// keeps the E2E runner honest about the network dependency. Every
// catalog release gets a profile so a resolvable URL never masquerades
// as an installable medium without a declared validation path.
var legacyInstallMediaProfiles = map[string]MacosInstallMediaProfile{
	"lion-recovery":         appleRecoveryMedia("lion"),
	"mountainlion-recovery": appleRecoveryMedia("mountainlion"),
	"mavericks-recovery":    appleRecoveryMedia("mavericks"),
	"yosemite-recovery":     appleRecoveryMedia("yosemite"),
	"elcapitan-recovery":    appleRecoveryMedia("elcapitan"),
	"sierra-recovery":       appleRecoveryMedia("sierra"),
	"high-sierra-recovery":  appleRecoveryMedia("high-sierra"),
	"mojave-recovery":       appleRecoveryMedia("mojave"),
	"catalina-recovery":     appleRecoveryMedia("catalina"),
	"big-sur-recovery":      appleRecoveryMedia("big-sur"),
	"monterey-recovery":     appleRecoveryMedia("monterey"),
	"ventura-recovery":      appleRecoveryMedia("ventura"),
	"sonoma-recovery":       appleRecoveryMedia("sonoma"),
	"sequoia-recovery":      appleRecoveryMedia("sequoia"),
	"tahoe-recovery":        appleRecoveryMedia("tahoe"),
}
