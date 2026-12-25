// args_storage_ports_test — storage/conf/ports arg-generation tests (split of args_storage_ports_test.go).
package main

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
	"github.com/alesanfe/quickemu/tools/qelib/qetest"
)

func has(args []string, sub string) bool {
	for _, a := range args {
		if strings.Contains(a, sub) {
			return true
		}
	}
	return false
}

func TestUsbAndStorageArgs(t *testing.T) {
	c := Conf{"usb_devices": "046d:c52b 05ac:12a8 bad"}
	a := usbArgs(c, OsTuning{})
	if !has(a, "qemu-xhci") || !has(a, "vendorid=0x046d") || !has(a, "productid=0x12a8") {
		t.Fatalf("usbArgs %v", a)
	}
	a = usbArgs(c, OsTuning{UsbPassthrough: "nec-usb-xhci"})
	if !has(a, "nec-usb-xhci") {
		t.Fatalf("ctl %v", a)
	}
	if usbArgs(Conf{}, OsTuning{}) != nil {
		t.Fatal("empty devs should be nil")
	}

	dir := t.TempDir()
	sc := Conf{"disk_img": "d.qcow2", "iso": "i.iso", "img": "r.img",
		"fixed_iso": "f.iso", "storage": "nvme"}
	a = storageArgs(sc, dir, OsTuning{})
	// STO-09: storage=nvme attaches the system disk to an NVMe
	// controller instead of virtio-blk — nvme0 was a dangling
	// device with no -drive before.
	for _, want := range []string{"nvme,drive=SystemDisk,serial=nvme0"} {
		if !has(a, want) {
			t.Fatalf("storageArgs missing %q in %v", want, a)
		}
	}
	for _, bad := range []string{"virtio-blk-pci,drive=SystemDisk", "drive=nvme0"} {
		if has(a, bad) {
			t.Fatalf("storageArgs must not emit %q in %v", bad, a)
		}
	}
	for _, tc := range []struct {
		storage string
		want    string
	}{
		{"ide", "if=ide,index=0,media=disk,file="},
		{"sata", "ide-hd,bus=qesata.0,drive=SystemDisk"},
		{"scsi", "scsi-hd,bus=qescsi.0,drive=SystemDisk"},
	} {
		aa := storageArgs(Conf{"disk_img": "d.qcow2", "storage": tc.storage}, dir, OsTuning{})
		if !has(aa, tc.want) {
			t.Fatalf("storage=%s missing %q in %v", tc.storage, tc.want, aa)
		}
	}
	// iso/fixed_iso emit moved to bootMediaArgs (vm_boot_media order).
	bm := bootMediaArgs(sc, dir)
	// Generic ISO now rides index=2 (ide2-cd0 → guest sr0): index=0
	// left an empty ide2-cd0 racing for sr0 and installers saw "No
	// medium found". fixed_iso keeps index=1.
	for _, want := range []string{"index=2", "index=1", "f.iso", "i.iso"} {
		if !has(bm, want) {
			t.Fatalf("bootMediaArgs missing %q in %v", want, bm)
		}
	}
	a = storageArgs(Conf{"disk_img": "d"}, dir, OsTuning{MacDiskDev: "virtio-blk-device"})
	if !has(a, "virtio-blk-device") {
		t.Fatalf("mac dev %v", a)
	}
}

func TestBootChannelPassthruArgs(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		os   string
		want string
	}{
		{"freedos", "order=dc"},
		{"kolibrios", "index=2"},
		{"reactos", "order=d"},
	}
	for _, tc := range cases {
		a := bootMediaArgs(Conf{"iso": "i.iso", "guest_os": tc.os}, dir)
		if !has(a, tc.want) {
			t.Fatalf("%s: %v", tc.os, a)
		}
	}
	// Generic boot_order= key: the explicit curator order wins over the
	// per-OS cases (freedos would otherwise get order=dc).
	ba := bootMediaArgs(Conf{"iso": "i.iso", "guest_os": "freedos", "boot_order": "a"}, dir)
	if !has(ba, "order=a") || has(ba, "order=dc") {
		t.Fatalf("boot_order override %v", ba)
	}
	// Values outside QEMU's [abcdn] letter set are rejected, not passed
	// through to -boot.
	ba = bootMediaArgs(Conf{"boot_order": "d;echo pwned"}, dir)
	if has(ba, "-boot") {
		t.Fatalf("invalid boot_order emitted %v", ba)
	}
	// windows + unattended.iso present → extra drive.
	os.WriteFile(filepath.Join(dir, "unattended.iso"), []byte("x"), 0o600)
	a := bootMediaArgs(Conf{"iso": "i", "guest_os": "windows"}, dir)
	if !has(a, "unattended.iso") {
		t.Fatalf("unattended %v", a)
	}
	// quickget flat layout: unattended.iso sits in the disk dir (_vmdir),
	// not beside the conf — the lookup must reach both.
	sub := filepath.Join(dir, "subvm")
	os.MkdirAll(sub, 0o755)
	os.Remove(filepath.Join(dir, "unattended.iso"))
	os.WriteFile(filepath.Join(sub, "unattended.iso"), []byte("x"), 0o600)
	a = bootMediaArgs(Conf{"iso": "i", "guest_os": "windows", "_vmdir": sub}, dir)
	if !has(a, filepath.Join(sub, "unattended.iso")) {
		t.Fatalf("unattended _vmdir %v", a)
	}
	// Windows unattended must attach three distinct cdroms: the install
	// ISO (index=2, boot), virtio-win fixed_iso (index=1), and the answer
	// media (index=3). A second drive at index=2 makes QEMU refuse the
	// whole launch ("drive with bus=2, unit=0 exists") and a missed
	// unattended stat leaves Setup interactive forever.
	wdir := t.TempDir()
	install := filepath.Join(wdir, "install.iso")
	virtio := filepath.Join(wdir, "virtio-win.iso")
	unatt := filepath.Join(wdir, "unattended.iso")
	for _, f := range []string{install, virtio, unatt} {
		os.WriteFile(f, []byte("x"), 0o600)
	}
	wc := Conf{
		"iso":            install,
		"fixed_iso":      virtio,
		"unattended_iso": unatt,
		"guest_os":       "windows",
	}
	wa := bootMediaArgs(wc, wdir)
	joined := strings.Join(wa, " ")
	for _, want := range []string{"index=2", "index=1", "index=3"} {
		if n := strings.Count(joined, want); n != 1 {
			t.Fatalf("%s must appear exactly once, got %d in %v", want, n, wa)
		}
	}
	for _, f := range []string{install, virtio, unatt} {
		if n := strings.Count(joined, f); n != 1 {
			t.Fatalf("%s must attach once, got %d in %v", f, n, wa)
		}
	}
	// Three distinct indices for three files proves no slot collision —
	// QEMU rejects a second drive on an occupied bus/unit pair.
	a = bootMediaArgs(Conf{"floppy": "f.img", "fixed_iso": "d.iso"}, dir)
	if !has(a, "if=floppy") || !has(a, "index=1") {
		t.Fatalf("floppy/fixed_iso %v", a)
	}
	a = passthruArgs(Conf{"gpu_passthrough": "0000:01:00.0 0000:01:00.1"})
	if len(a) != 4 || !has(a, "host=0000:01:00.1") {
		t.Fatalf("passthru %v", a)
	}
	// The guest-agent channel moved out of the SPICE block (QE-010):
	// qgaArgs emits it for every display mode, and the SPICE block
	// keeps only the spicevmc/webdav ports.
	a = spiceArgs(Conf{"display": "spice"}, dir, "vm", "linux")
	if has(a, "org.qemu.guest_agent.0") || !has(a, "spicevmc") {
		t.Fatalf("spice block should not carry the agent channel %v", a)
	}
}

func TestValidateConfMatrix(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "v.conf")
	os.WriteFile(conf, nil, 0o644)
	errs := validateConf(Conf{}, conf)
	if len(errs) != 0 {
		t.Fatalf("empty conf errs %v", errs)
	}
	errs = validateConf(Conf{
		"guest_os":      "BAD OS",
		"cpu_cores":     "999",
		"efi":           "maybe",
		"disk_img":      "missing.qcow2",
		"iso":           "missing.iso",
		"port_forwards": "abc",
		"ssh_port":      "99999",
		"spice_port":    "0",
	}, conf)
	if len(errs) < 6 {
		t.Fatalf("expected many errors, got %v", errs)
	}
	os.WriteFile(filepath.Join(dir, "ok.qcow2"), nil, 0o600)
	errs = validateConf(Conf{"guest_os": "linux", "cpu_cores": "4",
		"efi": "true", "disk_img": "ok.qcow2", "ssh_port": "2222",
		"port_forwards": "8080:80"}, conf)
	if len(errs) != 0 {
		t.Fatalf("valid conf errs %v", errs)
	}
}

// Bash ports/cpu checks are strict [0-9]+ — fmt.Sscanf("%d") reads a
// numeric PREFIX, so "22x" validates and then reaches QEMU verbatim.
func TestValidateConfStrictDigits(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "v.conf")
	os.WriteFile(conf, nil, 0o644)
	for k, v := range map[string]string{
		"ssh_port": "22x", "spice_port": "5930bad", "cpu_cores": "4x",
	} {
		if errs := validateConf(Conf{k: v}, conf); len(errs) == 0 {
			t.Fatalf("%s=%q accepted — junk suffix must fail", k, v)
		}
	}
}

func TestResolvePublicAndXDG(t *testing.T) {
	// public_dir=none → early return.
	c := Conf{"public_dir": "none"}
	resolvePublic(c)
	if c["_public"] != "" {
		t.Fatal("none should stay empty")
	}
	// missing dir → warning, unset.
	c = Conf{"public_dir": filepath.Join(t.TempDir(), "nope")}
	resolvePublic(c)
	if c["_public"] != "" {
		t.Fatal("missing dir should warn+skip")
	}
	// existing dir → resolved.
	pub := t.TempDir()
	c = Conf{"public_dir": pub}
	resolvePublic(c)
	if c["_public"] != pub {
		t.Fatalf("public %q", c["_public"])
	}
	// xdgUserDir via XDG_CONFIG_HOME user-dirs.dirs.
	xc := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xc)
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.WriteFile(filepath.Join(xc, "user-dirs.dirs"),
		[]byte(`XDG_PUBLICSHARE_DIR="$HOME/Public"`+"\n"), 0o600)
	if got := xdgUserDir("PUBLICSHARE"); got != filepath.Join(home, "Public") {
		t.Fatalf("xdgUserDir %q", got)
	}
	// disabled → "".
	os.WriteFile(filepath.Join(xc, "user-dirs.conf"), []byte("enabled=False\n"), 0o600)
	if xdgUserDir("PUBLICSHARE") != "" {
		t.Fatal("disabled dirs should be empty")
	}
	// fallback: ~/Public exists → _public resolves.
	os.WriteFile(filepath.Join(xc, "user-dirs.conf"), []byte(""), 0o600)
	os.Remove(filepath.Join(xc, "user-dirs.dirs"))
	os.MkdirAll(filepath.Join(home, "Public"), 0o755)
	c = Conf{}
	resolvePublic(c)
	if c["_public"] != filepath.Join(home, "Public") {
		t.Fatalf("home fallback %q", c["_public"])
	}
}

func TestPresetsPortsAndMisc(t *testing.T) {
	regEnv(t) // firstFreePort reservations stay off the real registry
	c := applyPresets(Conf{"profile": "windows-gaming"})
	if c["guest_os"] != "windows" || c["ram"] == "" {
		t.Fatalf("preset %+v", c)
	}
	c = applyPresets(Conf{"network_preset": "bridge"})
	if c["network"] != "bridge" {
		t.Fatalf("net preset %+v", c)
	}
	c = applyPresets(Conf{"profile": "nope"})
	if c["guest_os"] != "" {
		t.Fatal("unknown profile should not set keys")
	}
	// explicit conf key wins over preset.
	c = applyPresets(Conf{"profile": "minimal", "ram": "16G"})
	if c["ram"] != "16G" {
		t.Fatalf("override ram=%s", c["ram"])
	}
	// getPort: explicit, then free-range.
	if p := firstFreePort("22220", 22220, 22229, "vm"); p != "22220" {
		t.Fatalf("firstFreePort %s", p)
	}
	if p := getPort(22900, 9, os.Getpid(), "vm"); p <= 0 {
		t.Fatalf("getPort %d", p)
	}
	portRegistryRelease(os.Getpid())
	// firstFreePort busy path: hold a bound ephemeral port — the scan
	// must skip it. A fixed port would silently skip the assertion
	// whenever a host already occupies it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	busy := ln.Addr().(*net.TCPAddr).Port
	hi := busy + 9
	if hi > 65535 {
		hi = 65535
	}
	if p := firstFreePort("", busy, hi, "vm"); p == strconv.Itoa(busy) || p == "" {
		t.Fatalf("busy firstFreePort %q", p)
	}
	// osQuirks direct sweep over more guest branches.
	for _, g := range []string{"macos", "windows", "windows-server", "freebsd",
		"openbsd", "netbsd", "dragonflybsd", "solaris", "haiku", "kolibrios",
		"reactos", "freedos", "ubuntu", "nixos", "batocera", "linux"} {
		_ = osQuirks(Conf{"guest_os": g}, g, "x86_64")
		_ = osQuirks(Conf{"guest_os": g}, g, "aarch64")
	}
	// hostMacosTSCUnstable: linux guest → false quickly.
	if b, _ := hostMacosTSCUnstable(Conf{"guest_os": "linux"}); b {
		t.Fatal("linux should not need tsc workaround")
	}
	// joinConf relative + absolute.
	if joinConf("/d", "rel.qcow2") != "/d/rel.qcow2" {
		t.Fatal("joinConf rel")
	}
	if joinConf("/d", "/abs.qcow2") != "/abs.qcow2" {
		t.Fatal("joinConf abs")
	}
}

func TestStorageArgsMacOS(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "OpenCore.qcow2"), []byte("qc"), 0o644)
	c := Conf{"guest_os": "macos", "disk_img": "disk.qcow2", "img": "RecoveryImage.img", "_vmdir": dir}
	a := storageArgs(c, dir, OsTuning{MacDiskDev: "virtio-blk-pci"})
	joined := strings.Join(a, " ")
	for _, want := range []string{"ahci", "BootLoader", "bootindex=0", "RecoveryImage", "SystemDisk"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("macOS storage missing %q: %v", want, a)
		}
	}
	// img must be the ide RecoveryImage, never the virtio raw disk.
	if strings.Contains(joined, "if=virtio") {
		t.Fatalf("macOS img must not use virtio: %v", a)
	}
}

func TestSystemDiskFormat(t *testing.T) {
	a := storageArgs(Conf{"disk_img": "d.raw", "disk_format": "raw"}, t.TempDir(), OsTuning{})
	if !has(a, "format=raw,file=") {
		t.Fatalf("disk_format=raw must reach SystemDisk: %v", a)
	}
}

// vm_boot_fileshare: probe qemu -device help for "vhost-user-fs-pci";
// a QEMU that lacks it falls back to 9p (daemon stopped, flag cleared).
func TestFileshareVhostFSProbe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub script needs a POSIX shell")
	}
	dir, pub, stub := t.TempDir(), t.TempDir(), t.TempDir()
	mkq := func(line string) {
		os.WriteFile(filepath.Join(stub, "qemu-system-x86_64"),
			[]byte("#!/bin/sh\necho '"+line+"'\n"), 0o755)
	}
	t.Setenv("PATH", stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("USER", "qe")
	mkq(`name "e1000", bus PCI`)
	c := Conf{"_public": pub, "_virtiofsd": "1", "_vmdir": dir,
		"_vmname": "vm", "guest_os": "linux"}
	a := fileshareArgs(c, dir)
	if !has(a, "virtio-9p-pci") || has(a, "vhost-user-fs-pci") {
		t.Fatalf("unsupported QEMU must fall back to 9p: %v", a)
	}
	if c["_virtiofsd"] != "" {
		t.Fatal("fallback must clear _virtiofsd")
	}
	mkq(`name "vhost-user-fs-pci", bus PCI`)
	c["_virtiofsd"] = "1"
	if a := fileshareArgs(c, dir); !has(a, "vhost-user-fs-pci") {
		t.Fatalf("supported QEMU must emit virtiofs: %v", a)
	}
}

func TestFileshareFallbackDoesNotStopDaemonInPlanMode(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("renamed-sleep comm probe is linux-specific")
	}
	dir, pub, stub := t.TempDir(), t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(stub, "qemu-system-x86_64"),
		[]byte("#!/bin/sh\necho 'name \"e1000\", bus PCI'\n"), 0o755)
	t.Setenv("PATH", stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("USER", "qe")

	bin := filepath.Join(dir, "virtiofsd")
	data, err := os.ReadFile("/bin/sleep")
	if err != nil {
		t.Skip("/bin/sleep unavailable")
	}
	if err := os.WriteFile(bin, data, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "60")
	// stderr capture: the runner-only instant death (2ms, exit 1) needs
	// the binary's own dying words — multicall-applet rejection, loader
	// failure and missing-lib errors each look different here.
	var daemonErr bytes.Buffer
	cmd.Stderr = &daemonErr
	if err := cmd.Start(); err != nil {
		t.Skip("spawn: " + err.Error())
	}
	defer cmd.Process.Kill()
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	pidfile := filepath.Join(dir, "vm.virtiofsd-pid")
	if err := os.WriteFile(pidfile, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}

	c := Conf{"_public": pub, "_virtiofsd": "1", "_vmdir": dir,
		"_vmname": "vm", "guest_os": "linux"}
	started := time.Now()
	fileshareArgs(c, dir)
	select {
	case err := <-waitCh:
		// CI forensics: this failure is runner-only (never reproduced in
		// the docker replica, root or not) — capture the death timing and
		// post-mortem process state so the next CI run discriminates
		// "died instantly at exec" from "killed mid-test".
		death := time.Since(started)
		procState := "gone"
		if st, serr := os.Stat(fmt.Sprintf("/proc/%d", cmd.Process.Pid)); serr == nil && st.IsDir() {
			procState = "still-in-proc"
		}
		comm, _ := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/comm")
		sleepInfo := ""
		if target, lerr := os.Readlink("/bin/sleep"); lerr == nil {
			sleepInfo = " symlink->" + target
		}
		if fi, serr := os.Stat("/bin/sleep"); serr == nil {
			sleepInfo += fmt.Sprintf(" size=%d", fi.Size())
		}
		t.Fatalf("plan-mode fallback stopped the existing daemon: %v "+
			"(death after %s, /proc %s, comm %q, stderr %q, /bin/sleep%s)",
			err, death, procState, strings.TrimSpace(string(comm)),
			strings.TrimSpace(daemonErr.String()), sleepInfo)
	case <-time.After(150 * time.Millisecond):
	}

	c["_virtiofsd"] = "1"
	c["_run"] = "1"
	fileshareArgs(c, dir)
	select {
	case <-waitCh:
	case <-time.After(3 * time.Second):
		t.Fatal("run-mode fallback did not stop the daemon it owns")
	}
}

// configure_usb_passthrough: a vid:pid lsusb cannot resolve is dropped
// from the passthrough list (the accessible/permission paths need a
// real /dev/bus/usb node, so they stay untestable here).
func TestCheckUSBPassthrough(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("lsusb gate is linux-only")
	}
	stub := t.TempDir()
	os.WriteFile(filepath.Join(stub, "lsusb"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	c := Conf{"usb_devices": "046d:c52b dead:beef"}
	checkUSBPassthrough(c)
	if c["usb_devices"] != "" {
		t.Fatalf("unresolved devices must all be dropped: %q", c["usb_devices"])
	}
}

// configure_storage: existing disk > DISK_MIN_SIZE counts as used →
// iso/img detach (installed guests boot from disk); a small disk stays
// unused and keeps the installer media; preallocation is whitelisted.
func TestPrepareStorage(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.qcow2")
	f, _ := os.Create(big)
	f.WriteAt([]byte("d"), 2<<20)
	f.Close()
	c := Conf{"disk_img": "big.qcow2", "iso": "i.iso", "guest_os": "linux"}
	if err := prepareStorage(c, dir); err != nil {
		t.Fatal(err)
	}
	if c["iso"] != "" {
		t.Fatalf("used disk must detach iso: %v", c)
	}
	// kolibrios keeps the media attached.
	c = Conf{"disk_img": "big.qcow2", "iso": "i.iso", "guest_os": "kolibrios"}
	prepareStorage(c, dir)
	if c.get("iso", "") == "" {
		t.Fatal("kolibrios must keep installer media")
	}
	// Tiny disk + no iso/img → unused → hard error (Bash exits).
	small := filepath.Join(dir, "small.qcow2")
	os.WriteFile(small, []byte("d"), 0o600)
	c = Conf{"disk_img": "small.qcow2"}
	if err := prepareStorage(c, dir); err == nil {
		t.Fatal("unused disk without media must error")
	}
	// Tiny disk + iso → ok, media stays.
	c = Conf{"disk_img": "small.qcow2", "iso": "i.iso"}
	if err := prepareStorage(c, dir); err != nil || c.get("iso", "") == "" {
		t.Fatalf("unused disk must keep iso: %v %v", err, c)
	}
	// Bad preallocation fails only in run mode.
	c = Conf{"disk_img": "missing.qcow2", "preallocation": "bogus", "_run": "1"}
	if err := prepareStorage(c, dir); err == nil {
		t.Fatal("bad preallocation must error")
	}
	c = Conf{"disk_img": "missing.qcow2", "preallocation": "bogus"}
	if err := prepareStorage(c, dir); err != nil {
		t.Fatalf("plan mode must not validate preallocation: %v", err)
	}
	// STO-06: bad disk_compress fails in run mode just like prealloc.
	c = Conf{"disk_img": "missing.qcow2", "disk_compress": "bogus", "_run": "1"}
	if err := prepareStorage(c, dir); err == nil {
		t.Fatal("bad disk_compress must error")
	}
}

// vm_boot_media: kolibrios/reactos emit the ISO at index=2 instead of
// the generic index=0 (phantom-iso workaround); aarch64 hangs CD-ROMs
// off virtio-scsi with bootindex.
func TestBootMediaSpecialCases(t *testing.T) {
	dir := t.TempDir()
	for _, osn := range []string{"kolibrios", "reactos"} {
		bm := bootMediaArgs(Conf{"guest_os": osn, "iso": "i.iso"}, dir)
		if has(bm, "index=0") {
			t.Fatalf("%s must not emit generic index=0 iso: %v", osn, bm)
		}
		if !has(bm, "index=2") {
			t.Fatalf("%s must emit index=2 iso: %v", osn, bm)
		}
	}
	// aarch64: scsi-cd + bootindex, plus the virtio-scsi controller.
	a := bootMediaArgs(Conf{"guest_os": "linux", "iso": "i.iso",
		"fixed_iso": "f.iso", "arch": "aarch64"}, dir)
	for _, want := range []string{"virtio-scsi-pci", "scsi-cd", "bootindex=1", "bootindex=3"} {
		if !has(a, want) {
			t.Fatalf("aarch64 media missing %q: %v", want, a)
		}
	}
	// floppy carries format=raw.
	if b := bootMediaArgs(Conf{"floppy": "f.img"}, dir); !has(b, "format=raw") {
		t.Fatalf("floppy: %v", b)
	}
}

// hasBootMedia/bootMediaLabel: the unused-disk gate must accept any
// removable boot device — floppy-only guests (Virtual OS Museum
// machines whose payload is a single floppy image) have no iso=/img=
// yet still boot.
func TestHasBootMedia(t *testing.T) {
	cases := []struct {
		name string
		conf Conf
		want bool
		lbl  string
	}{
		{"empty", Conf{}, false, ""},
		{"iso", Conf{"iso": "i.iso"}, true, "i.iso"},
		{"img", Conf{"img": "r.img"}, true, "r.img"},
		{"floppy only", Conf{"floppy": "f.img"}, true, "f.img"},
		{"floppy + iso", Conf{"floppy": "f.img", "iso": "i.iso"}, true, "i.iso"},
		{"floppy + img", Conf{"floppy": "f.img", "img": "r.img"}, true, "r.img"},
	}
	for _, tc := range cases {
		if got := hasBootMedia(tc.conf); got != tc.want {
			t.Fatalf("%s: hasBootMedia=%v want %v", tc.name, got, tc.want)
		}
		if got := bootMediaLabel(tc.conf); got != tc.lbl {
			t.Fatalf("%s: bootMediaLabel=%q want %q", tc.name, got, tc.lbl)
		}
	}
}

// SystemDisk emit matrix (vm.sh): windows-server ide-hd, reactos/
// templeos plain if=ide, aarch64 bootindex=2, batocera BootDisk,
// extra_disks with :format + missing-file skip.
func TestSystemDiskMatrix(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "d.qcow2"), []byte("d"), 0o600)
	cases := []struct {
		os     string
		arch   string
		want   string
		absent string
	}{
		{"windows-server", "x86_64", "ide-hd,drive=SystemDisk", "virtio-blk-pci,drive=SystemDisk"},
		{"reactos", "x86_64", "if=ide,index=0,media=disk", "drive=SystemDisk"},
		{"templeos", "x86_64", "if=ide,index=0,media=disk", "drive=SystemDisk"},
		{"linux", "aarch64", "bootindex=2", ""},
		{"batocera", "x86_64", "BootDisk", ""},
	}
	for _, tc := range cases {
		c := Conf{"guest_os": tc.os, "arch": tc.arch, "disk_img": "d.qcow2",
			"img": "b.img"}
		a := storageArgs(c, dir, OsTuning{})
		if !has(a, tc.want) {
			t.Fatalf("%s/%s missing %q: %v", tc.os, tc.arch, tc.want, a)
		}
		if tc.absent != "" && has(a, tc.absent) {
			t.Fatalf("%s/%s must not emit %q: %v", tc.os, tc.arch, tc.absent, a)
		}
	}
	// batocera img must not double-emit a generic virtio drive too.
	a := storageArgs(Conf{"guest_os": "batocera", "disk_img": "d.qcow2",
		"img": "b.img"}, dir, OsTuning{})
	if has(a, "if=virtio") {
		t.Fatalf("batocera img must be BootDisk only: %v", a)
	}
	// extra_disks: :fmt suffix + missing skip.
	os.WriteFile(filepath.Join(dir, "x.raw"), []byte("x"), 0o600)
	a = storageArgs(Conf{"extra_disks": "x.raw:raw missing.qcow2"}, dir, OsTuning{})
	if !has(a, "ExtraDisk0") || !has(a, "format=raw") || has(a, "missing.qcow2") {
		t.Fatalf("extra_disks: %v", a)
	}
}

// captureStdout: capture fmt.Print output produced by fn.
func captureStdout(t *testing.T, fn func()) string {
	return qetest.CaptureStdout(t, fn)
}

// STATUS_QUO (vm.sh): -snapshot is appended right after each writable
// disk drive — SystemDisk, ExtraDisk, if=ide — never to cdrom/pflash.
func TestStatusQuoPerDrive(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"d.qcow2", "x.qcow2", "i.iso"} {
		os.WriteFile(filepath.Join(dir, f), make([]byte, 2<<20), 0o644)
	}
	c := Conf{"guest_os": "linux", "disk_img": "d.qcow2",
		"extra_disks": "x.qcow2", "iso": "i.iso", "snapshot": "on"}
	a := storageArgs(c, dir, OsTuning{})
	j := strings.Join(a, " ")
	if n := strings.Count(j, "-snapshot"); n != 2 {
		t.Fatalf("snapshot count=%d want 2 (SystemDisk+ExtraDisk): %v", n, a)
	}
	// Each -snapshot must immediately follow its two-token
	// "-drive <spec>" element (single-token "-drive id=…" elements are
	// rejected by exec-style spawning — no shell word-splitting).
	for i, s := range a {
		if s == "-snapshot" && !(i > 1 && a[i-2] == "-drive") {
			t.Fatalf("-snapshot does not follow a -drive: %v", a)
		}
	}
	for _, s := range a {
		if strings.HasPrefix(s, "-drive ") {
			t.Fatalf("single-token -drive element would break exec spawn: %v", a)
		}
	}
	// reactos if=ide drive also carries it.
	r := storageArgs(Conf{"guest_os": "reactos", "disk_img": "d.qcow2",
		"snapshot": "on"}, dir, OsTuning{})
	if !has(r, "-snapshot") {
		t.Fatalf("reactos if=ide missing -snapshot: %v", r)
	}
	// snapshot off: no args at all.
	o := storageArgs(Conf{"guest_os": "linux", "disk_img": "d.qcow2"}, dir, OsTuning{})
	if has(o, "-snapshot") {
		t.Fatalf("snapshot=off emitted -snapshot: %v", o)
	}
}

func TestRemoteDiskURI(t *testing.T) {
	dir := t.TempDir()
	// STO-10: iscsi/rbd URIs pass through untouched — no dir join, no
	// stat/create/lock, and the drive emits file=<uri>.
	for _, uri := range []string{
		"iscsi://nas.local:3260/iqn.2024-01.local.nas:vm1/0",
		"rbd:vms/vm1",
		"nbd://nas.local:10809/export1",
	} {
		a := storageArgs(Conf{"disk_img": uri, "disk_format": "raw"}, dir, OsTuning{})
		if !has(a, "file="+uri) {
			t.Fatalf("%s must reach file= untouched: %v", uri, a)
		}
		if has(a, dir+"/") {
			t.Fatalf("%s must not be joined to the VM dir: %v", uri, a)
		}
	}
	// prepareStorage skips remote disks without touching the fs or
	// creating anything, and detaches installer media like a used disk.
	c := Conf{"disk_img": "rbd:vms/vm1", "iso": "i.iso", "img": "r.img"}
	if err := prepareStorage(c, dir); err != nil {
		t.Fatalf("remote prepareStorage: %v", err)
	}
	if c["iso"] != "" || c["img"] != "" {
		t.Fatalf("remote disk must detach installer media: %v", c)
	}
	// A local missing disk still takes the create path.
	c2 := Conf{"disk_img": "new.qcow2"}
	if err := prepareStorage(c2, dir); err != nil {
		t.Fatalf("local prepareStorage: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.qcow2")); err == nil {
		// _run unset → "would create", nothing written.
		t.Fatalf("missing local disk must not be created in dry-run")
	}
}

func TestRemoteDialTarget(t *testing.T) {
	for _, tc := range []struct{ uri, want string }{
		{"iscsi://nas.local:3260/iqn.x:lun/0", "nas.local:3260"},
		{"iscsi://nas.local/iqn.x:lun/0", "nas.local:3260"},
		{"iscsi://user@nas.local:3260/iqn.x/0", "nas.local:3260"},
		{"nbd://nas.local/export", "nas.local:10809"},
		{"ssh://host/vol", "host:22"},
		{"rbd:vms/vm1", ""},
		{"gluster://10.0.0.1/vol1/img", "10.0.0.1:24007"},
	} {
		if got := remoteDialTarget(tc.uri); got != tc.want {
			t.Fatalf("remoteDialTarget(%q)=%q want %q", tc.uri, got, tc.want)
		}
	}
}

func TestRemoteExtraDisks(t *testing.T) {
	dir := t.TempDir()
	// Remote extra_disks: URI passes through with raw default; a
	// :format suffix parses only when the tail is a format word.
	a := storageArgs(Conf{"extra_disks": `"iscsi://n/iqn/0" "rbd:pool/vol:qcow2"`},
		dir, OsTuning{})
	if !has(a, "file=iscsi://n/iqn/0") || !has(a, "format=raw,file=iscsi") {
		t.Fatalf("remote extra disk missing/raw: %v", a)
	}
	if !has(a, "file=rbd:pool/vol") || !has(a, "format=qcow2,file=rbd") {
		t.Fatalf("rbd extra disk with :qcow2: %v", a)
	}
	// An rbd option tail is not misread as a format.
	a = storageArgs(Conf{"extra_disks": `"rbd:pool/vol:conf=/etc/ceph/x"`},
		dir, OsTuning{})
	if !has(a, "file=rbd:pool/vol:conf=/etc/ceph/x") {
		t.Fatalf("rbd option tail must stay in the URI: %v", a)
	}
	// Local extras still stat-and-skip.
	a = storageArgs(Conf{"extra_disks": `"missing.qcow2"`}, dir, OsTuning{})
	if has(a, "missing.qcow2") {
		t.Fatalf("missing local extra disk must be skipped: %v", a)
	}
}

// NET-07: qenet:<name>:<vid> splits the 802.1Q vid tail; a non-digit
// or out-of-range tail stays part of the net name.
func TestQenetArg(t *testing.T) {
	for _, c := range []struct {
		in, name string
		vid      int
	}{
		{"lab", "lab", 0},
		{"lab:20", "lab", 20},
		{"lab:1", "lab", 1},
		{"lab:4094", "lab", 4094},
		{"lab:0", "lab:0", 0},       // vid 0 invalid → part of name
		{"lab:5000", "lab:5000", 0}, // out of range → name
		{"lab:x", "lab:x", 0},
		{"a:b:10", "a:b", 10},
	} {
		nm, vid := qenetArg(c.in)
		if nm != c.name || vid != c.vid {
			t.Fatalf("qenetArg(%q) = (%q,%d) want (%q,%d)", c.in, nm, vid, c.name, c.vid)
		}
	}
}

func TestQenetTapPlanDoesNotAllocateOrProvision(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdg)
	c := Conf{"_run": ""}
	if got := qenetTap(c, "missing", "nic", 0); got != "tap,fd=3,id=nic" {
		t.Fatalf("first planned qenet tap: %q", got)
	}
	if got := qenetTap(c, "missing", "nic1", 20); got != "tap,fd=4,id=nic1" {
		t.Fatalf("second planned qenet tap: %q", got)
	}
	if c["_tapfd_0"] != "" {
		t.Fatalf("plan mode recorded a live tap fd: %v", c)
	}
	ents, err := os.ReadDir(xdg)
	if err != nil || len(ents) != 0 {
		t.Fatalf("plan mode touched managed-network state: entries=%v err=%v", ents, err)
	}
}

// NET-07: vlan= is validated — range and managed-net requirement.
func TestValidateConfVlan(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "v.conf")
	os.WriteFile(conf, nil, 0o644)
	for _, bad := range []Conf{
		{"vlan": "10"},                        // no qenet net
		{"vlan": "10", "network": "user"},     // wrong backend
		{"vlan": "0", "network": "qenet:lan"}, // below range
		{"vlan": "4095", "network": "qenet:lan"},
		{"vlan": "x", "network": "qenet:lan"},
		{"network": "qenet:lan", "extra_nics": "qenet:lab:7000"},
	} {
		if errs := validateConf(bad, conf); len(errs) == 0 {
			t.Fatalf("%v accepted", bad)
		}
	}
	for _, good := range []Conf{
		{"vlan": "10", "network": "qenet:lan"},
		{"network": "qenet:lan:20"},
		{"network": "qenet:lan", "extra_nics": "qenet:lab:4094"},
	} {
		if errs := validateConf(good, conf); len(errs) != 0 {
			t.Fatalf("%v rejected: %v", good, errs)
		}
	}
}

// STO-10: iscsi_secret_file emits -object secret + password-secret —
// the credential never reaches QEMU's argv.
func TestIscsiSecretArgs(t *testing.T) {
	if a := iscsiSecretArgs(Conf{"disk_img": "iscsi://h/l/0"}); a != nil {
		t.Fatalf("no key set should emit nothing: %v", a)
	}
	f := filepath.Join(t.TempDir(), "sec")
	os.WriteFile(f, []byte("pw\n"), 0o600)
	a := iscsiSecretArgs(Conf{"iscsi_secret_file": f})
	joined := strings.Join(a, " ")
	if !strings.Contains(joined, "-object secret,id=isec0,file="+f) ||
		!strings.Contains(joined, "-iscsi password-secret=isec0") {
		t.Fatalf("bad args %v", a)
	}
}

func TestIscsiInlineSecret(t *testing.T) {
	for _, in := range []string{
		"iscsi://u:p@nas/iqn/0", "iscsi://u:pa:ss@nas/t/0",
	} {
		if !iscsiInlineSecret(in) {
			t.Fatalf("%q not flagged", in)
		}
	}
	for _, ok := range []string{
		"iscsi://u@nas/iqn/0", "iscsi://nas/iqn/0",
		"rbd:vms/x", "nbd://h:10809/e",
	} {
		if iscsiInlineSecret(ok) {
			t.Fatalf("%q flagged", ok)
		}
	}
}

// QE-05: a user-defined profile in $XDG_CONFIG_HOME/quickemu/profiles
// resolves through the same applyPresets path — conf keys still win,
// and a user file shadows the built-in of the same name.
func TestPresetsUserDefined(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := qelib.SaveProfile("gaming-rig", map[string]string{
		"ram": "32G", "cpu_cores": "12", "video": "virtio-vga-gl",
	}); err != nil {
		t.Fatal(err)
	}
	c := applyPresets(Conf{"profile": "gaming-rig"})
	if c["ram"] != "32G" || c["cpu_cores"] != "12" {
		t.Fatalf("user profile not applied: %+v", c)
	}
	// conf still wins over the user profile.
	c = applyPresets(Conf{"profile": "gaming-rig", "ram": "8G"})
	if c["ram"] != "8G" {
		t.Fatalf("conf override lost: ram=%s", c["ram"])
	}
	// Shadowing: user "minimal" replaces the built-in in launch too.
	if err := qelib.SaveProfile("minimal", map[string]string{"ram": "128M"}); err != nil {
		t.Fatal(err)
	}
	c = applyPresets(Conf{"profile": "minimal"})
	if c["ram"] != "128M" {
		t.Fatalf("shadowing not honoured in launch: ram=%s", c["ram"])
	}
}
