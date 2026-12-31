package main

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestConfListBashArray(t *testing.T) {
	c := Conf{"extra_nics": `("user" "restrict" "bridge:br1")`}
	got := confList(c, "extra_nics")
	want := []string{"user", "restrict", "bridge:br1"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("idx %d: got %q want %q", i, got[i], want[i])
		}
	}
}

func TestExtraNicsArgs(t *testing.T) {
	regEnv(t)
	oldListen := netListen
	netListen = func(_, _ string) (net.Listener, error) {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	defer func() { netListen = oldListen }()
	c := Conf{
		"network":    "",
		"extra_nics": `("restrict" "user")`,
		"extra_macs": `("52:54:00:aa:bb:cc" "")`,
		"_vmname":    "vm",
	}
	a := networkArgs(c, OsTuning{NetDevice: "virtio-net"})
	joined := strings.Join(a, " ")
	if !strings.Contains(joined, "netdev=nic0,mac=52:54:00:aa:bb:cc") {
		t.Fatalf("extra mac missing: %s", joined)
	}
	// 'restrict' is not a netdev type — QEMU rejects a bare
	// '-netdev restrict'; the valid form is user,restrict=y.
	if !strings.Contains(joined, "user,restrict=y,id=nic0") ||
		!strings.Contains(joined, "user,id=nic1") {
		t.Fatalf("extra netdevs missing: %s", joined)
	}
}

// extra_nics slirp entries inherit the ipv6 flags of the conf;
// passt does not (it inherits the host's IPv6 reachability).
func TestExtraNicsIpv6(t *testing.T) {
	regEnv(t)
	oldListen := netListen
	netListen = func(_, _ string) (net.Listener, error) {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	defer func() { netListen = oldListen }()
	c := Conf{
		"network":    "",
		"extra_nics": `("user" "restrict" "passt")`,
		"ipv6":       "on",
		"_vmname":    "vm",
	}
	joined := strings.Join(networkArgs(c, OsTuning{NetDevice: "virtio-net"}), " ")
	if !strings.Contains(joined, "user,ipv6=on,id=nic0") {
		t.Fatalf("extra user NIC missing ipv6: %s", joined)
	}
	if !strings.Contains(joined, "user,restrict=y,ipv6=on,id=nic1") {
		t.Fatalf("extra restrict NIC missing ipv6: %s", joined)
	}
	if !strings.Contains(joined, "passt,id=nic2") {
		t.Fatalf("passt NIC must not take ipv6: %s", joined)
	}
}

func TestSpiceVariants(t *testing.T) {
	regEnv(t)
	// firstFreePort probes real TCP ports — the host may legitimately
	// have the whole SPICE range bound (other VMs, forwarded ports).
	// Stub the probe: any scanned port reads as free.
	oldListen := netListen
	netListen = func(_, _ string) (net.Listener, error) {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	defer func() { netListen = oldListen }()
	base := Conf{"_vmdir": "/vms/x", "_vmname": "x"}
	mk := func(display, access string) string {
		c := Conf{}
		for k, v := range base {
			c[k] = v
		}
		c["display"] = display
		if access != "" {
			c["access"] = access
		}
		a := spiceArgs(c, "/vms/x", "x", "linux")
		for i, tok := range a {
			if tok == "-spice" && i+1 < len(a) {
				return a[i+1]
			}
		}
		return ""
	}
	if s := mk("spice", "local"); !strings.Contains(s, "unix=on") || !strings.Contains(s, ".s/spice") {
		t.Fatalf("spice local should use unix socket: %s", s)
	}
	if s := mk("spice", "remote"); !strings.Contains(s, "port=") || strings.Contains(s, "unix") {
		t.Fatalf("spice remote should use tcp: %s", s)
	}
	if s := mk("none", ""); !strings.Contains(s, "port=") || !strings.Contains(s, "addr=127.0.0.1") {
		t.Fatalf("headless should bind 127.0.0.1: %s", s)
	}
	if s := mk("spice-app", ""); !strings.HasSuffix(s, ",gl=on") {
		t.Fatalf("spice-app should carry gl: %s", s)
	}
}

func TestFileshareVirtiofs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub script needs a POSIX shell")
	}
	// The vhost-user-fs probe must be hermetic: a host QEMU is
	// ambient state — absent on some CI runners (optimistic true),
	// present but genuinely lacking the device on macOS. Stub it.
	stub := t.TempDir()
	os.WriteFile(filepath.Join(stub, "qemu-system-x86_64"),
		[]byte("#!/bin/sh\necho 'name \"vhost-user-fs-pci\", bus PCI'\n"), 0o755)
	t.Setenv("PATH", stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	c := Conf{
		"guest_os": "linux", "_public": "/home/u/Public",
		"_vmdir": "/vms/x", "_vmname": "x", "_virtiofsd": "1", "ram": "8G",
	}
	a := fileshareArgs(c, "/vms/x")
	joined := strings.Join(a, " ")
	if !strings.Contains(joined, "vhost-user-fs-pci") {
		t.Fatalf("virtiofs stack missing: %s", joined)
	}
	// The memory backend has a single owner since QE-06/07 —
	// memoryBackendArgs, composed here exactly like the plan does.
	mb := strings.Join(memoryBackendArgs(c), " ")
	if !strings.Contains(mb, "memory-backend-file") || !strings.Contains(mb, "share=on") {
		t.Fatalf("virtiofs memory backend missing: %s", mb)
	}
	if !strings.Contains(mb, "size=8G") {
		t.Fatalf("backend size should mirror RAM: %s", mb)
	}
	// 9p fallback when virtiofsd flag is not set
	c["_virtiofsd"] = ""
	a = fileshareArgs(c, "/vms/x")
	joined = strings.Join(a, " ")
	if !strings.Contains(joined, "virtio-9p-pci") {
		t.Fatalf("9p fallback missing: %s", joined)
	}
}

func TestParseTomlConfArrays(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "vm.toml")
	doc := `guest_os = "linux"
cpu_cores = 4
extra_nics = ["user", "restrict"]
`
	if err := os.WriteFile(p, []byte(doc), 0644); err != nil {
		t.Fatal(err)
	}
	c := parseTomlConf(p)
	if c.get("cpu_cores", "") != "4" {
		t.Fatalf("cpu_cores=%q", c["cpu_cores"])
	}
	got := confList(c, "extra_nics")
	if len(got) != 2 || got[0] != "user" || got[1] != "restrict" {
		t.Fatalf("toml array -> confList: %v", got)
	}
}
