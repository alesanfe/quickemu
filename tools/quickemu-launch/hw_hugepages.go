package main

// hw_hugepages.go — QE-06/07 hugepages-backed guest memory.
// hugepages="true" uses the first hugetlbfs mount in /proc/mounts
// (conventionally /dev/hugepages); hugepages="/path" pins one. The
// validation is reasoned (QE-02 philosophy): not "missing dependency"
// but exactly why and what to provision. NUMA itself stays out of
// scope — exposing host topology to a desktop guest buys nothing the
// hypervisor doesn't already schedule around, and the memory-backend
// node wiring here is only the share=on vehicle virtiofs needs.
//
// Composition rule: exactly one memory-backend-file with id=mem per
// launch, emitted by memoryBackendArgs — virtiofs shares it (share=on)
// or hugepages owns it. fileshareArgs no longer emits its own copy.

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// procMounts/procMeminfo: fixture seams — tests point them at canned
// files because the real /proc shape is a host property.
var (
	procMounts  = "/proc/mounts"
	procMeminfo = "/proc/meminfo"
)

// hugepagesConf: the conf value normalized — "" off, "true/on/yes"
// auto-discover, anything else is an explicit mount path (matched
// case-insensitively for the booleans, but the path keeps its
// original case — paths are case-sensitive).
func hugepagesConf(c Conf) string {
	raw := strings.TrimSpace(c.get("hugepages", ""))
	switch strings.ToLower(raw) {
	case "", "false", "off", "no":
		return ""
	case "true", "on", "yes":
		return "auto"
	default:
		return raw
	}
}

// hugepagesMount resolves the backing mount: the explicit path, or the
// first hugetlbfs entry in /proc/mounts.
func hugepagesMount(c Conf) (path, err string) {
	v := hugepagesConf(c)
	if v == "" {
		return "", ""
	}
	if v != "auto" {
		return hugepagesValidateMount(v)
	}
	mounts, err2 := os.ReadFile(procMounts)
	if err2 != nil {
		return "", "cannot read /proc/mounts to discover a hugetlbfs mount: " + err2.Error()
	}
	for _, l := range strings.Split(string(mounts), "\n") {
		f := strings.Fields(l)
		if len(f) >= 3 && f[2] == "hugetlbfs" {
			return hugepagesValidateMount(f[1])
		}
	}
	return "", "hugepages requested but no hugetlbfs is mounted — " +
		"mount one (usually automatic at /dev/hugepages once nr_hugepages is provisioned): " +
		"echo <count> | sudo tee /proc/sys/vm/nr_hugepages && sudo mkdir -p /dev/hugepages && " +
		"sudo mount -t hugetlbfs none /dev/hugepages — or point hugepages= at an existing mount"
}

// hugepagesValidateMount confirms path is a live hugetlbfs mount —
// a plain directory silently falls back to non-huge pagecache memory,
// which is exactly the kind of silent degradation this feature exists
// to avoid.
func hugepagesValidateMount(path string) (string, string) {
	mounts, err2 := os.ReadFile(procMounts)
	if err2 != nil {
		return "", "cannot read /proc/mounts: " + err2.Error()
	}
	for _, l := range strings.Split(string(mounts), "\n") {
		f := strings.Fields(l)
		if len(f) >= 3 && f[1] == path {
			if f[2] != "hugetlbfs" {
				return "", path + " is mounted as " + f[2] + ", not hugetlbfs — remount with: sudo mount -t hugetlbfs none " + path
			}
			return path, ""
		}
	}
	return "", path + " is not a mountpoint — hugepages requires a hugetlbfs mount: sudo mkdir -p " + path + " && sudo mount -t hugetlbfs none " + path
}

// hugePagesFits parses /proc/meminfo for the free hugepage pool and
// compares it against the requested RAM — insufficient pages is fatal
// with the exact count to provision, because QEMU's own mmap failure
// deep in spawn is a far worse way to find out.
func hugePagesFits(ram string) error {
	b, err := os.ReadFile(procMeminfo)
	if err != nil {
		return nil // cannot assess — let QEMU report its own error
	}
	var free, sizeKb int64
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		switch strings.TrimSuffix(f[0], ":") {
		case "HugePages_Free":
			free, _ = strconv.ParseInt(f[1], 10, 64)
		case "Hugepagesize":
			sizeKb, _ = strconv.ParseInt(f[1], 10, 64)
		}
	}
	if sizeKb == 0 {
		return nil
	}
	ramBytes, err2 := parseRAMSize(ram)
	if err2 != nil {
		return nil // unparseable RAM is the conf validator's problem, not ours
	}
	need := (ramBytes + sizeKb*1024 - 1) / (sizeKb * 1024)
	if free < need {
		return fmt.Errorf("hugepages: need %d free hugepages of %d kB for %s RAM but only %d are free — provision with: echo %d | sudo tee /proc/sys/vm/nr_hugepages",
			need, sizeKb, ram, free, need)
	}
	return nil
}

// parseRAMSize: "4G"/"512M"/"2048" (mebibytes, QEMU convention) to bytes.
func parseRAMSize(ram string) (int64, error) {
	ram = strings.TrimSpace(strings.ToUpper(ram))
	mult := int64(1)
	switch {
	case strings.HasSuffix(ram, "G"):
		mult, ram = 1<<30, strings.TrimSuffix(ram, "G")
	case strings.HasSuffix(ram, "M"):
		mult, ram = 1<<20, strings.TrimSuffix(ram, "M")
	default:
		mult = 1 << 20 // bare numbers are MiB in QEMU -m
	}
	n, err := strconv.ParseInt(strings.TrimSpace(ram), 10, 64)
	if err != nil {
		return 0, err
	}
	return n * mult, nil
}

// hugepagesCheck: the fatal validation rung — platform, mount and
// pool sizing in one pass, positioned with the other paramCheck* gate
// functions so misconfiguration never reaches spawn.
func hugepagesCheck(c Conf) error {
	if hugepagesConf(c) == "" {
		return nil
	}
	if runtime.GOOS != "linux" {
		return fmt.Errorf("hugepages is Linux-only — hugetlbfs does not exist on %s", runtime.GOOS)
	}
	if _, errStr := hugepagesMount(c); errStr != "" {
		return fmt.Errorf("%s", errStr)
	}
	return hugePagesFits(c.get("ram", "4G"))
}

// memoryBackendArgs: the single owner of the guest memory backend.
// virtiofs needs share=on IPC memory (its historical /dev/shm file
// backend); hugepages re-points the same backend at the hugetlbfs
// mount whether or not virtiofs rides along. Neither active means the
// plain -m anonymous memory QEMU has always used.
func memoryBackendArgs(c Conf) []string {
	hp, hpErr := hugepagesMount(c)
	osn := c.get("guest_os", "")
	virtiofs := c["_public"] != "" && osn != "windows" &&
		c["_virtiofsd"] == "1" && qemuHasVhostFS(c)
	if hpErr != "" {
		hp = "" // validation already died upstream — plan/dry paths tolerate
	}
	if hp == "" && !virtiofs {
		return nil
	}
	memPath := "/dev/shm"
	if hp != "" {
		memPath = hp
	}
	obj := "-object"
	spec := "memory-backend-file,id=mem,size=" + qemuOptEsc(c.get("ram", "4G")) + ",mem-path=" + qemuOptEsc(memPath)
	if virtiofs {
		spec += ",share=on"
	}
	return []string{obj, spec, "-numa", "node,memdev=mem"}
}
