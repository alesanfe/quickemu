package main

// checkhost_test.go — QE-051/053 host-fit matrix: every rule of
// evalHostFit is pure (conf + hostFacts in, verdict rows out), so the
// whole matrix is exercised here without touching the host.

import (
	"strings"
	"testing"
)

// fitFacts is a capable-host baseline: individual tests mutate the
// one fact their rule consumes.
func fitFacts() hostFacts {
	return hostFacts{
		goos:             "linux",
		arch:             "x86_64",
		cpuThreads:       16,
		memTotalKb:       32 * 1024 * 1024,
		memAvailKb:       16 * 1024 * 1024,
		qemuX86:          true,
		qemuArm:          true,
		ovmf:             true,
		ovmfSecboot:      true,
		swtpm:            true,
		virtiofsd:        true,
		spicy:            true,
		x11:              true,
		ipBin:            true,
		devNetTun:        true,
		usbDevices:       4,
		hugetlbfsMounted: true,
		hugepagesFree:    4096,
		hugepageSizeKb:   2048,
	}
}

func fitRow(t *testing.T, rows []hostFitRow, req string) hostFitRow {
	t.Helper()
	for _, r := range rows {
		if r.Requirement == req {
			return r
		}
	}
	t.Fatalf("no row for requirement %q in %v", req, rows)
	return hostFitRow{}
}

func TestHostFitRamExceedsTotal(t *testing.T) {
	f := fitFacts()
	rows := evalHostFit(map[string]string{"ram": "64G"}, f)
	r := fitRow(t, rows, "ram")
	if r.Status != "fail" || !strings.Contains(r.Detail, "TOTAL") {
		t.Errorf("ram over total: %+v", r)
	}
}

func TestHostFitRamExceedsAvailable(t *testing.T) {
	f := fitFacts()
	rows := evalHostFit(map[string]string{"ram": "24G"}, f)
	r := fitRow(t, rows, "ram")
	if r.Status != "fail" || !strings.Contains(r.Detail, "available") {
		t.Errorf("ram over available: %+v", r)
	}
	if r.HowTo == "" {
		t.Error("fail rows must carry a howto")
	}
}

func TestHostFitRamFits(t *testing.T) {
	rows := evalHostFit(map[string]string{"ram": "4G"}, fitFacts())
	if r := fitRow(t, rows, "ram"); r.Status != "ok" {
		t.Errorf("fitting ram: %+v", r)
	}
}

func TestHostFitRamWindowsMinimum(t *testing.T) {
	rows := evalHostFit(map[string]string{"ram": "2G", "guest_os": "windows"}, fitFacts())
	if r := fitRow(t, rows, "ram.minimum"); r.Status != "warn" {
		t.Errorf("windows minimum: %+v", r)
	}
	rows = evalHostFit(map[string]string{"ram": "8G", "guest_os": "windows"}, fitFacts())
	for _, r := range rows {
		if r.Requirement == "ram.minimum" {
			t.Errorf("8G windows must not warn: %+v", r)
		}
	}
}

func TestHostFitCPUOvercommit(t *testing.T) {
	rows := evalHostFit(map[string]string{"cpu_cores": "32"}, fitFacts())
	if r := fitRow(t, rows, "cpu"); r.Status != "warn" {
		t.Errorf("overcommit: %+v", r)
	}
	rows = evalHostFit(map[string]string{"cpu_cores": "4"}, fitFacts())
	if r := fitRow(t, rows, "cpu"); r.Status != "ok" {
		t.Errorf("fits: %+v", r)
	}
}

func TestHostFitCrossArchNeedsQemu(t *testing.T) {
	f := fitFacts()
	f.qemuArm = false
	rows := evalHostFit(map[string]string{"arch": "aarch64"}, f)
	if r := fitRow(t, rows, "arch"); r.Status != "fail" {
		t.Errorf("missing qemu-arm: %+v", r)
	}
	// with the binary present cross-arch is a warn (TCG slow, not impossible)
	rows = evalHostFit(map[string]string{"arch": "aarch64"}, fitFacts())
	if r := fitRow(t, rows, "arch"); r.Status != "warn" {
		t.Errorf("cross-arch with qemu present: %+v", r)
	}
	// matching arch is ok
	rows = evalHostFit(map[string]string{"arch": "x86_64"}, fitFacts())
	if r := fitRow(t, rows, "arch"); r.Status != "ok" {
		t.Errorf("same arch: %+v", r)
	}
}

func TestHostFitFirmwareAndTPM(t *testing.T) {
	f := fitFacts()
	f.ovmfSecboot = false
	rows := evalHostFit(map[string]string{"secureboot": "true", "boot": "efi"}, f)
	if r := fitRow(t, rows, "firmware"); r.Status != "fail" {
		t.Errorf("secboot without secboot-ovmf: %+v", r)
	}
	f = fitFacts()
	f.swtpm = false
	rows = evalHostFit(map[string]string{"tpm": "true"}, f)
	if r := fitRow(t, rows, "tpm"); r.Status != "fail" {
		t.Errorf("tpm without swtpm: %+v", r)
	}
}

func TestHostFitHugepagesPool(t *testing.T) {
	f := fitFacts()
	f.hugepagesFree = 0
	rows := evalHostFit(map[string]string{"hugepages": "true", "ram": "4G"}, f)
	if r := fitRow(t, rows, "hugepages"); r.Status != "fail" {
		t.Errorf("empty pool: %+v", r)
	}
	rows = evalHostFit(map[string]string{"hugepages": "true", "ram": "4G"}, fitFacts())
	if r := fitRow(t, rows, "hugepages"); r.Status != "ok" {
		t.Errorf("sufficient pool: %+v", r)
	}
}

func TestHostFitDisplayHeadless(t *testing.T) {
	f := fitFacts()
	f.x11, f.wayland = false, false
	rows := evalHostFit(map[string]string{"display": "gtk"}, f)
	if r := fitRow(t, rows, "display"); r.Status != "fail" {
		t.Errorf("gtk on headless host: %+v", r)
	}
}

func TestHostFitUSBVisibility(t *testing.T) {
	f := fitFacts()
	f.usbDevices = 0
	rows := evalHostFit(map[string]string{"usb_devices": "1234:abcd"}, f)
	if r := fitRow(t, rows, "usb"); r.Status != "warn" {
		t.Errorf("usb without visibility: %+v", r)
	}
}

func TestHostFitBridgeNeedsTun(t *testing.T) {
	f := fitFacts()
	f.devNetTun = false
	rows := evalHostFit(map[string]string{"network": "bridge"}, f)
	if r := fitRow(t, rows, "network"); r.Status != "fail" {
		t.Errorf("bridge without tun: %+v", r)
	}
}
