package main

// hw_hugepages_test.go — QE-06/07 hugepages backing: conf parsing,
// mount validation against canned /proc fixtures, pool sizing math
// with the actionable provisioning message, and the memory-backend
// composition matrix (exactly one id=mem; virtiofs legacy shape
// preserved byte-for-byte).

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// mountFixture plants canned /proc/mounts + /proc/meminfo for the test.
func mountFixture(t *testing.T, mounts, meminfo string) {
	t.Helper()
	d := t.TempDir()
	mp := filepath.Join(d, "mounts")
	mi := filepath.Join(d, "meminfo")
	os.WriteFile(mp, []byte(mounts), 0o600)
	os.WriteFile(mi, []byte(meminfo), 0o600)
	oldM, oldI := procMounts, procMeminfo
	procMounts, procMeminfo = mp, mi
	t.Cleanup(func() { procMounts, procMeminfo = oldM, oldI })
}

const hugetlbMounts = "none /dev/hugepages hugetlbfs rw,relatime 0 0\nproc /proc proc rw 0 0\n"
const noHugetlbMounts = "proc /proc proc rw 0 0\ntmpfs /dev/shm tmpfs rw 0 0\n"

func meminfoWith(free, sizeKb int64) string {
	return "MemTotal: 65536 kB\nHugePages_Total: 4096\nHugePages_Free: " +
		strconv.Itoa(int(free)) + "\nHugepagesize: " + strconv.Itoa(int(sizeKb)) + " kB\n"
}

func TestHugepagesConfParsing(t *testing.T) {
	for v, want := range map[string]string{
		"": "", "false": "", "off": "", "no": "",
		"true": "auto", "on": "auto", "yes": "auto", "TRUE": "auto",
		"/mnt/hp": "/mnt/hp", "/mnt/MixedCase": "/mnt/MixedCase",
	} {
		if got := hugepagesConf(Conf{"hugepages": v}); got != want {
			t.Errorf("hugepagesConf(%q) = %q want %q", v, got, want)
		}
	}
}

func TestHugepagesMountDiscovery(t *testing.T) {
	mountFixture(t, hugetlbMounts, "")
	p, errStr := hugepagesMount(Conf{"hugepages": "true"})
	if errStr != "" || p != "/dev/hugepages" {
		t.Fatalf("discovery = %q err=%q", p, errStr)
	}
}

func TestHugepagesNoMountReasoned(t *testing.T) {
	mountFixture(t, noHugetlbMounts, "")
	_, errStr := hugepagesMount(Conf{"hugepages": "true"})
	if errStr == "" {
		t.Fatal("no hugetlbfs mount must be fatal")
	}
	if !strings.Contains(errStr, "nr_hugepages") || !strings.Contains(errStr, "mount -t hugetlbfs") {
		t.Fatalf("the refusal must carry the provisioning commands: %s", errStr)
	}
}

func TestHugepagesWrongFSType(t *testing.T) {
	mountFixture(t, "tmpfs /mnt/hp tmpfs rw 0 0\n", "")
	_, errStr := hugepagesMount(Conf{"hugepages": "/mnt/hp"})
	if !strings.Contains(errStr, "tmpfs") || !strings.Contains(errStr, "not hugetlbfs") {
		t.Fatalf("wrong fstype must be named: %s", errStr)
	}
}

func TestHugePagesFitsMath(t *testing.T) {
	// 2048 pages of 2048kB = 4G free — exactly fits 4G.
	mountFixture(t, hugetlbMounts, meminfoWith(2048, 2048))
	if err := hugePagesFits("4G"); err != nil {
		t.Fatalf("exact fit must pass: %v", err)
	}
	// One page short — fatal with the exact count to provision.
	mountFixture(t, hugetlbMounts, meminfoWith(2047, 2048))
	err := hugePagesFits("4G")
	if err == nil {
		t.Fatal("undersized pool must be fatal")
	}
	if !strings.Contains(err.Error(), "echo 2048") {
		t.Fatalf("the message must carry the exact provisioning count: %v", err)
	}
	// Bare MiB numbers: 4096 = 4G.
	mountFixture(t, hugetlbMounts, meminfoWith(2048, 2048))
	if err := hugePagesFits("4096"); err != nil {
		t.Fatalf("bare-MiB fit must pass: %v", err)
	}
}

func TestParseRAMSize(t *testing.T) {
	for in, want := range map[string]int64{
		"4G": 4 << 30, "512M": 512 << 20, "2048": 2048 << 20, "2g": 2 << 30,
	} {
		got, err := parseRAMSize(in)
		if err != nil || got != want {
			t.Errorf("parseRAMSize(%q) = %d,%v want %d", in, got, err, want)
		}
	}
}

func TestMemoryBackendComposition(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub script needs a POSIX shell")
	}
	mountFixture(t, hugetlbMounts, meminfoWith(8192, 2048))
	// Hermetic vhost-user-fs probe — a real host QEMU is ambient
	// state: absent on some CI runners (optimistic true), present
	// but genuinely lacking the device on macOS.
	stub := t.TempDir()
	os.WriteFile(filepath.Join(stub, "qemu-system-x86_64"),
		[]byte("#!/bin/sh\necho 'name \"vhost-user-fs-pci\", bus PCI'\n"), 0o755)
	t.Setenv("PATH", stub+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Neither virtiofs nor hugepages: no backend at all (plain -m).
	if a := memoryBackendArgs(Conf{"ram": "4G"}); a != nil {
		t.Fatalf("plain config must not grow a backend: %v", a)
	}

	// virtiofs alone: the legacy byte-exact shape — /dev/shm share=on.
	vf := Conf{"ram": "4G", "guest_os": "linux", "_public": "/pub", "_virtiofsd": "1"}
	a := memoryBackendArgs(vf)
	joined := strings.Join(a, " ")
	if !strings.Contains(joined, "memory-backend-file,id=mem,size=4G,mem-path=/dev/shm,share=on") {
		t.Fatalf("virtiofs legacy shape drifted: %v", a)
	}
	if !strings.Contains(joined, "-numa node,memdev=mem") {
		t.Fatalf("numa wiring missing: %v", a)
	}

	// hugepages alone: backend at the hugetlbfs mount, NO share flag.
	hp := Conf{"ram": "4G", "hugepages": "true"}
	a = memoryBackendArgs(hp)
	joined = strings.Join(a, " ")
	if !strings.Contains(joined, "mem-path=/dev/hugepages") {
		t.Fatalf("hugepages path missing: %v", a)
	}
	if strings.Contains(joined, "share=on") {
		t.Fatalf("share=on without virtiofs is wrong: %v", a)
	}

	// Both: one backend, hugepages path, share=on — never two id=mem.
	both := Conf{"ram": "4G", "guest_os": "linux", "_public": "/pub", "_virtiofsd": "1", "hugepages": "true"}
	a = memoryBackendArgs(both)
	joined = strings.Join(a, " ")
	if strings.Count(joined, "id=mem") != 1 {
		t.Fatalf("exactly one memory backend allowed: %v", a)
	}
	if !strings.Contains(joined, "mem-path=/dev/hugepages") || !strings.Contains(joined, "share=on") {
		t.Fatalf("composition wrong: %v", a)
	}
}

func TestHugepagesCheckPlatformAndPool(t *testing.T) {
	// Off: always nil.
	if err := hugepagesCheck(Conf{}); err != nil {
		t.Fatalf("off must be nil: %v", err)
	}
	// Undersized pool surfaces through the gate.
	mountFixture(t, hugetlbMounts, meminfoWith(1, 2048))
	if err := hugepagesCheck(Conf{"hugepages": "true", "ram": "16G"}); err == nil {
		t.Fatal("undersized pool must fail the gate")
	}
}
