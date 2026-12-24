package main

import (
	"strings"
	"testing"
)

// The report's value is the reasoning — evalFeatures is pure, so every
// rung of the why-ladder gets a fixture test here.

func feat(feats map[string]featureReport, name string) featureReport {
	f, ok := feats[name]
	if !ok {
		return featureReport{Reason: "row missing"}
	}
	return f
}

func fullLinuxFacts() hostFacts {
	return hostFacts{
		goos: "linux", arch: "x86_64",
		cpuVendor: "GenuineIntel", cpuModel: "Xeon", cpuCores: 8, cpuThreads: 16,
		cpuVirt: "vmx", kvmDevice: true, kvmUsable: true,
		memTotalKb: 1 << 24, memAvailKb: 1 << 23,
		iommuGroups: 12, usbDevices: 5,
		qemuX86: true, qemuArm: true, qemuImg: true, swtpm: true,
		virtiofsd: true, smbd: true, spicy: true, passt: true, lsusb: true,
		ovmf: true, ovmfSecboot: true, aavmf: true,
		dri: true, x11: true, pipewire: true,
		devNetTun: true, ipBin: true, slirp: true,
		hugetlbfsMounted: true, hugepagesFree: 512, hugepageSizeKb: 2048,
	}
}

func TestEvalFeaturesFullHost(t *testing.T) {
	feats := evalFeatures(fullLinuxFacts())
	for name, f := range feats {
		if !f.Available {
			t.Errorf("%s unavailable on a fully-equipped host: %s", name, f.Reason)
		}
	}
	// accel detail resolves to kvm — the launch decision surfacing.
	if d := feat(feats, "hardwareAccel").Detail; d != "kvm" {
		t.Fatalf("accel detail = %q", d)
	}
}

func TestEvalAccelLadder(t *testing.T) {
	base := fullLinuxFacts()
	cases := []struct {
		name   string
		mutate func(*hostFacts)
		reason string
	}{
		{"nested guest explains missing flags", func(f *hostFacts) {
			f.cpuVirt, f.kvmDevice, f.kvmUsable = "", false, false
			f.hypervisor = "qemu"
		}, "nested_virt_unavailable"},
		{"wsl without nested virt", func(f *hostFacts) {
			f.cpuVirt, f.kvmDevice, f.kvmUsable = "", false, false
			f.wsl = true
		}, "wsl_without_nested_virt"},
		{"cpu flags absent on bare metal", func(f *hostFacts) {
			f.cpuVirt, f.kvmDevice, f.kvmUsable = "", false, false
		}, "cpu_virt_disabled"},
		{"module not loaded", func(f *hostFacts) {
			f.kvmDevice, f.kvmUsable = false, false
		}, "kvm_module_not_loaded"},
		{"device present but not openable", func(f *hostFacts) {
			f.kvmUsable = false
		}, "kvm_permission_denied"},
	}
	for _, tc := range cases {
		f := base
		tc.mutate(&f)
		got := feat(evalFeatures(f), "hardwareAccel")
		if got.Available || got.Reason != tc.reason {
			t.Errorf("%s: got %+v, want reason %s", tc.name, got, tc.reason)
		}
		if got.HowTo == "" {
			t.Errorf("%s: unavailable without actionable howTo", tc.name)
		}
	}
}

func TestEvalAccelPrecedence(t *testing.T) {
	// The ladder is ordered: a nested guest without flags must NOT
	// report cpu_virt_disabled — the hypervisor explanation is more
	// actionable and must win.
	f := fullLinuxFacts()
	f.cpuVirt, f.kvmDevice, f.kvmUsable = "", false, false
	f.hypervisor, f.wsl = "virtualbox", true // both apply — hypervisor first
	if r := feat(evalFeatures(f), "hardwareAccel").Reason; r != "nested_virt_unavailable" {
		t.Fatalf("precedence = %s", r)
	}
}

func TestEvalSharedFolderFallback(t *testing.T) {
	f := fullLinuxFacts()
	f.virtiofsd = false
	if d := feat(evalFeatures(f), "sharedFolders").Detail; !strings.Contains(d, "samba") {
		t.Fatalf("samba fallback detail = %q", d)
	}
	f.smbd = false
	if r := feat(evalFeatures(f), "sharedFolders").Reason; r != "no_share_backend" {
		t.Fatalf("no backend reason = %s", r)
	}
}

func TestEvalAudioPrecedence(t *testing.T) {
	f := fullLinuxFacts()
	if d := feat(evalFeatures(f), "audio").Detail; d != "pipewire" {
		t.Fatalf("pipewire first = %q", d)
	}
	f.pipewire = false
	f.pulseaudio = true
	if d := feat(evalFeatures(f), "audio").Detail; d != "pulseaudio" {
		t.Fatalf("pulse fallback = %q", d)
	}
	f.pulseaudio = false
	f.alsa = true
	if d := feat(evalFeatures(f), "audio").Detail; !strings.HasPrefix(d, "alsa") {
		t.Fatalf("alsa last resort = %q", d)
	}
}

func TestEvalDarwin(t *testing.T) {
	f := hostFacts{goos: "darwin", arch: "aarch64", cpuVirt: "hvf"}
	feats := evalFeatures(f)
	if !feat(feats, "hardwareAccel").Available {
		t.Fatal("darwin always accelerates through hvf")
	}
	if r := feat(feats, "usbPassthrough").Reason; r != "linux_only" {
		t.Fatalf("darwin usb reason = %s", r)
	}
}

func TestEvalEveryUnavailableRowExplains(t *testing.T) {
	// The master-backlog mandate as a contract test: on an empty host
	// every unavailable feature carries BOTH a machine reason and a
	// human hint — never a bare false.
	feats := evalFeatures(hostFacts{goos: "linux", arch: "x86_64"})
	for name, f := range feats {
		if f.Available {
			continue
		}
		if f.Reason == "" || f.HowTo == "" {
			t.Errorf("%s: unavailable without explanation: %+v", name, f)
		}
	}
}

func TestParseCpuinfo(t *testing.T) {
	body := "processor\t: 0\n" +
		"vendor_id\t: AuthenticAMD\n" +
		"model name\t: AMD Ryzen 9 5900X\n" +
		"cpu cores\t: 12\n" +
		"flags\t\t: fpu vme de pse tsc svm nx\n" +
		"\n" +
		"processor\t: 1\n" +
		"vendor_id\t: AuthenticAMD\n"
	var f hostFacts
	parseCpuinfo(body, &f)
	if f.cpuVendor != "AuthenticAMD" {
		t.Fatalf("vendor = %q", f.cpuVendor)
	}
	if f.cpuModel != "AMD Ryzen 9 5900X" {
		t.Fatalf("model = %q", f.cpuModel)
	}
	if f.cpuCores != 12 {
		t.Fatalf("cores = %d", f.cpuCores)
	}
	if f.cpuVirt != "svm" {
		t.Fatalf("virt = %q", f.cpuVirt)
	}
}

func TestParseCpuinfoArm(t *testing.T) {
	// arm64 cpuinfo uses "Features" and no vendor_id — must not panic
	// nor misreport virt flags.
	body := "processor\t: 0\nFeatures\t: fp asimd evtstrm aes pmull\n"
	var f hostFacts
	parseCpuinfo(body, &f)
	if f.cpuVirt != "" {
		t.Fatalf("arm virt misparse = %q", f.cpuVirt)
	}
}

// The hugepages row ladder: platform → mount → empty pool — each rung
// names a different fix, exactly the QE-02 contract.
func TestEvalHugepagesLadder(t *testing.T) {
	base := fullLinuxFacts()
	if f := feat(evalFeatures(base), "hugepages"); !f.Available {
		t.Fatalf("full host must have hugepages available: %+v", f)
	} else if f.Detail == "" {
		t.Fatal("available hugepages must detail the pool shape")
	}

	noMount := base
	noMount.hugetlbfsMounted = false
	if f := feat(evalFeatures(noMount), "hugepages"); f.Reason != "no_hugetlbfs_mount" {
		t.Fatalf("missing mount rung: %+v", f)
	} else if !strings.Contains(f.HowTo, "nr_hugepages") {
		t.Fatalf("howTo must carry the provisioning command: %s", f.HowTo)
	}

	emptyPool := base
	emptyPool.hugepagesFree = 0
	if f := feat(evalFeatures(emptyPool), "hugepages"); f.Reason != "pool_not_provisioned" {
		t.Fatalf("empty pool rung: %+v", f)
	}

	mac := base
	mac.goos = "darwin"
	if f := feat(evalFeatures(mac), "hugepages"); f.Reason != "linux_only" {
		t.Fatalf("darwin rung: %+v", f)
	}
}

// QE-012: QEMU version parsing — the --version output formats of
// qemu-system-* and qemu-img differ only in the prefix words.
func TestParseQemuVersion(t *testing.T) {
	cases := []struct{ in, want string }{
		{"QEMU emulator version 8.2.2 (Debian 1:8.2.2+dfsg-3ubuntu1.20)", "8.2.2"},
		{"QEMU emulator version 9.2.2\nCopyright blah", "9.2.2"},
		{"qemu-img version 8.2.2 (Debian 1:8.2.2+dfsg-3ubuntu1.20)\nCopyright (c)", "8.2.2"},
		{"QEMU emulator version 10.0.0-rc3", "10.0.0-rc3"},
		{"garbage output", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := parseQemuVersion(c.in); got != c.want {
			t.Errorf("parseQemuVersion(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// QE-012: qemuVersionOf returns "" for a binary that does not exist —
// absence must never be fatal to the probe.
func TestQemuVersionOfMissing(t *testing.T) {
	if got := qemuVersionOf("qemu-definitely-not-a-real-binary-qexx"); got != "" {
		t.Errorf("missing binary: got %q, want empty", got)
	}
}
