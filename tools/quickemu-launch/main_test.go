// main_test.go — helper-exec harness for main(): --dry-run arg
// assembly over rich confs, --validate, --reap, usage errors.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib/qetest"
)

func TestMain(m *testing.M) {
	// Pin the SPICE probe suite-wide: brew/macports QEMU builds lack
	// spice-server entirely, so on macOS CI hosts the real probe
	// degrades the -spice stack away and every dry-run golden that
	// asserts it becomes environment-dependent — meaningless as a
	// render-path assertion (same rationale as the gtkAvailable pin).
	// Tests for the spiceless degradation pin the var false locally.
	// The pin precedes the helper-exec dispatch because the re-exec'd
	// main() assembles the same argv the goldens assert.
	qemuHasSpice = func(string) bool { return true }
	// Fake virtiofsd for the fileshare fallback test: the copy of this
	// binary is launched under the name "virtiofsd" and must simply
	// stay alive until stopDaemon kills it. A copied /bin/sleep does
	// NOT survive the rename on hosts where sleep is a multicall
	// applet (GitHub runners symlink it to the cargo-installed Rust
	// coreutils — dispatching on argv[0], it exits 1 instantly with
	// "unknown program 'virtiofsd'"), so the daemon is the test binary
	// itself re-executed with this env branch.
	if os.Getenv("QE_FAKE_VIRTIOFSD_SLEEPER") == "1" {
		time.Sleep(60 * time.Second)
		return
	}
	// The detached reaper re-execs this binary with `--reap …` while
	// inheriting the helper env — dispatch it before the QE_HELPER
	// rewrite, exactly like the real binary's main() does, or it
	// would relaunch the VM instead of watching it.
	if len(os.Args) > 1 && os.Args[1] == "--reap" {
		main()
		return
	}
	if os.Getenv("QE_HELPER") == "1" {
		os.Args = append([]string{"quickemu-launch"},
			strings.Split(os.Getenv("QL_ARGS"), "\x1f")...)
		main()
		return
	}
	// Suite-wide safety net: un-isolated port scans must never touch the
	// user's real registry (tests that scan ports should still call
	// regEnv to avoid intra-suite exhaustion).
	reg, _ := os.MkdirTemp("", "qelaunch-test-reg")
	os.Setenv("QE_PORT_REGISTRY", reg)
	// macOS test tempdirs live deep under /var/folders; even the
	// compact .s/<kind> socket names can exceed the 107-byte unix
	// socket limit there. Launch tests use a short TMPDIR so they
	// exercise the same relative layout real VMs use.
	if runtime.GOOS == "darwin" {
		if d, err := os.MkdirTemp("/tmp", "ql-"); err == nil {
			os.Setenv("TMPDIR", d)
		}
	}
	os.Exit(m.Run())
}

// fwStubEnv: paramCheckFirmware exits when no EFI firmware pair
// resolves (configure_bios — even on --dry-run), so every launch gets
// a deterministic QE_FIRMWARE_DIR unless the caller pins one. The
// stub covers every basename in the x86/aarch64 pair tables.
func fwStubEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range []string{
		"OVMF_CODE_4M.fd", "OVMF_VARS_4M.fd",
		"OVMF_CODE.fd", "OVMF_VARS.fd",
		"OVMF_CODE_4M.secboot.fd", "OVMF_VARS_4M.ms.fd",
		"OVMF_CODE.secboot.fd", "OVMF_VARS.secboot.fd",
		"ovmf-x86_64-4m-code.bin", "ovmf-x86_64-4m-vars.bin",
		"ovmf-x86_64-smm-ms-code.bin", "ovmf-x86_64-smm-ms-vars.bin",
		"edk2-x86_64-code.fd", "edk2-x86_64-secure-code.fd", "edk2-i386-vars.fd",
		"OVMF_CODE.4m.fd", "OVMF_VARS.4m.fd", "OVMF_CODE.secboot.4m.fd",
		"AAVMF_CODE.fd", "AAVMF_VARS.fd",
		"QEMU_CODE.fd", "QEMU_VARS.fd",
		"QEMU_EFI-pflash.raw", "vars-template-pflash.raw",
		"edk2-aarch64-code.fd", "edk2-arm-vars.fd",
		"QEMU_EFI.fd",
	} {
		os.WriteFile(filepath.Join(dir, n), []byte{1}, 0o644)
	}
	return "QE_FIRMWARE_DIR=" + dir
}

// qemuImgStub installs a minimal inspection-only qemu-img when the
// real binary is absent. Dry-run launch tests need `info` to succeed
// so storage planning reaches the behavior under test; tests that
// depend on real image transformations still probe for qemu-img in
// the unmodified parent environment and skip on minimal hosts.
func qemuImgStub(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	stub := filepath.Join(dir, "qemu-img")
	body := `#!/bin/sh
if [ "$1" = info ]; then
	if [ "$2" = "--output=json" ]; then
		printf '{}\n'
	else
		printf 'image: stub\nfile format: qcow2\n'
	fi
	exit 0
fi
exit 0
`
	if err := os.WriteFile(stub, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func qemuImgStubEnv(t *testing.T, env []string) []string {
	t.Helper()
	if _, err := exec.LookPath("qemu-img"); err == nil {
		return env
	}
	dir := qemuImgStub(t)
	out := append([]string(nil), env...)
	for i, e := range out {
		if strings.HasPrefix(e, "PATH=") {
			out[i] = "PATH=" + dir + string(os.PathListSeparator) + strings.TrimPrefix(e, "PATH=")
			return out
		}
	}
	return append(out, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func stubQemuImgWhenMissing(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("qemu-img"); err == nil {
		return
	}
	t.Setenv("PATH", qemuImgStub(t)+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// launch runs the binary as a helper; rc comes from the process exit.
func launch(t *testing.T, env []string, args ...string) (string, int) {
	t.Helper()
	hasFW, hasXDG, hasReg := false, false, false
	for _, e := range env {
		if strings.HasPrefix(e, "QE_FIRMWARE_DIR=") {
			hasFW = true
		}
		if strings.HasPrefix(e, "XDG_DATA_HOME=") {
			hasXDG = true
		}
		if strings.HasPrefix(e, "QE_PORT_REGISTRY=") {
			hasReg = true
		}
	}
	if !hasFW {
		env = append(env, fwStubEnv(t))
	}
	// --run launches spawn detached reapers that touch the global
	// vms.json registry — keep them off the real user XDG in tests.
	if !hasXDG {
		env = append(env, "XDG_DATA_HOME="+t.TempDir())
	}
	// Port reservations land in the shared registry — isolate so test
	// VMs don't hold real ports hostage for the rest of the suite.
	if !hasReg {
		env = append(env, "QE_PORT_REGISTRY="+t.TempDir())
	}
	env = qemuImgStubEnv(t, env)
	return qetest.RunExit(t, "QL_ARGS", env, args...)
}

func richConf(t *testing.T, extra string) string {
	t.Helper()
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	// DISK_USED heuristic: >197632*8 bytes counts as an installed disk
	// (a sparse file is enough for the stat size check).
	if f, err := os.Create(filepath.Join(dir, "disk.qcow2")); err == nil {
		f.WriteAt([]byte("d"), 2<<20)
		f.Close()
	}
	display := "sdl"
	if runtime.GOOS == "darwin" {
		display = "none"
	}
	os.WriteFile(conf, []byte(`guest_os="linux"
disk_img="disk.qcow2"
cpu_cores="4"
ram="4G"
machine_type="q35"
display="`+display+`"
usb_devices="046d:c52b"
port_forwards="8080:80"
ssh_port="22229"
agent="true"
serial="socket"
sound="true"
efi="true"
`+extra), 0o644)
	return conf
}

// noLsusbEnv: the usb_devices lsusb gate depends on the host's USB
// tree — stub lsusb to resolve nothing so the declared device is
// dropped deterministically (Bash prints the same "!" warnings).
func noLsusbEnv(t *testing.T) []string {
	t.Helper()
	stub := t.TempDir()
	os.WriteFile(filepath.Join(stub, "lsusb"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	return []string{"PATH=" + stub + string(os.PathListSeparator) + os.Getenv("PATH")}
}

func TestDryRunArgAssembly(t *testing.T) {
	conf := richConf(t, "")
	out, rc := launch(t, noLsusbEnv(t), conf, "--dry-run")
	if rc != 0 {
		t.Fatalf("dry-run rc=%d out=%s", rc, out)
	}
	for _, want := range []string{
		"qemu-system-x86_64", "SystemDisk", "virtio-blk",
		"8080-:80", "-serial", "OVMF", "-pidfile", "virtio-balloon",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if runtime.GOOS == "linux" && !strings.Contains(out, "! USB device 046d:c52b") {
		t.Fatalf("missing unresolved-USB warning in:\n%s", out)
	}
}

func TestDryRunLeavesLaunchStateUntouched(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	body := "guest_os=\"linux\"\n" +
		"disk_img=\"vm/disk.qcow2\"\n" +
		"iso=\"vm/stub.iso\"\n" +
		"ram=\"256M\"\n" +
		"display=\"none\"\n" +
		"boot=\"efi\"\n" +
		"secureboot=\"true\"\n" +
		"vsock=\"auto\"\n"
	if err := os.WriteFile(conf, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := filepath.Join(t.TempDir(), "ports")
	out, rc := launch(t, []string{"QE_PORT_REGISTRY=" + reg}, conf, "--dry-run")
	if rc != 0 {
		t.Fatalf("dry-run rc=%d out=%s", rc, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "vm")); !os.IsNotExist(err) {
		t.Errorf("dry-run created the VM directory: %v", err)
	}
	if _, err := os.Stat(reg); !os.IsNotExist(err) {
		t.Errorf("dry-run created the port registry: %v", err)
	}
	cidReg := filepath.Join(filepath.Dir(reg), "vsock-cids")
	if _, err := os.Stat(cidReg); !os.IsNotExist(err) {
		t.Errorf("dry-run created the vsock CID registry: %v", err)
	}
}

func TestDryRunVariants(t *testing.T) {
	var out string
	var rc int
	// spice + usb passthrough + windows guest + tpm + iso + floppy.
	// Spice itself is not a supported Darwin display backend, so that
	// emission matrix is meaningful only where the backend can launch.
	if runtime.GOOS != "darwin" {
		conf := richConf(t, `display="spice"
guest_os="windows"
tpm="true"
iso="win.iso"
floppy="vfd.img"
fixed_iso="drv.iso"
gpu_passthrough="0000:01:00.0"
spice_port="5930"
boot="efi"
secureboot="true"
`)
		dir := filepath.Dir(conf)
		os.WriteFile(filepath.Join(dir, "win.iso"), []byte("i"), 0o600)
		out, rc = launch(t, noLsusbEnv(t), conf, "--dry-run")
		if rc != 0 {
			t.Fatalf("spice rc=%d out=%s", rc, out)
		}
		for _, want := range []string{"spice", ".s/spice", "vfio-pci", "floppy", "drv.iso", "tpm"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in:\n%s", want, out)
			}
		}
	}
	// aarch64 cross → tcg + virt machine. spice_port is pinned so the
	// headless display path skips the real TCP port probe — host port
	// state is outside this test's contract.
	conf2 := richConf(t, `arch="aarch64"
display="none"
network="none"
spice_port="5930"
`)
	out, rc = launch(t, nil, conf2, "--dry-run")
	if rc != 0 {
		t.Fatalf("aarch64 rc=%d %s", rc, out)
	}
	if !strings.Contains(out, "qemu-system-aarch64") {
		t.Fatalf("aarch64 out:\n%s", out)
	}
	// accel is host-dependent: cross-arch hosts must emulate (tcg),
	// while an aarch64 host accelerates natively — hvf on macOS,
	// kvm-or-tcg on Linux depending on /dev/kvm (absent in CI
	// containers). Pin only what the host arch decides.
	if runtime.GOARCH != "arm64" && !strings.Contains(out, "tcg") {
		t.Fatalf("cross-arch aarch64 must emulate with tcg:\n%s", out)
	}
	if runtime.GOARCH == "arm64" && runtime.GOOS == "darwin" && !strings.Contains(out, "accel=hvf") {
		t.Fatalf("native aarch64 on darwin must accelerate with hvf:\n%s", out)
	}
	// guest-OS quirk sweep — each dry-run exercises a different
	// osQuirks branch (net device, machine, disk dev, rtc).
	quirkDisplay := "gtk"
	if runtime.GOOS == "darwin" {
		quirkDisplay = "none"
	}
	for _, g := range []string{"freebsd", "windows-server", "ubuntu",
		"reactos", "kolibrios", "freedos", "haiku", "solaris"} {
		c := richConf(t, "guest_os=\""+g+"\"\nnetwork=\"bridge\"\ndisplay=\""+quirkDisplay+"\"\n")
		if out, rc := launch(t, nil, c, "--dry-run"); rc != 0 {
			t.Fatalf("%s rc=%d %s", g, rc, out)
		}
	}
	// monitor variants + tcg accel + extra_args.
	mon := richConf(t, "monitor=\"telnet\"\nmonitor_telnet_port=\"4440\"\n")
	out, rc = launch(t, nil, mon, "--dry-run")
	if rc != 0 || !strings.Contains(out, "telnet:") {
		t.Fatalf("monitor telnet rc=%d %s", rc, out)
	}
	for _, v := range []string{"none", "bogus"} {
		c := richConf(t, "monitor=\""+v+"\"\n")
		_, rc = launch(t, nil, c, "--dry-run")
		if v == "none" && rc != 0 {
			t.Fatalf("monitor none rc=%d", rc)
		}
		if v == "bogus" && rc != 1 {
			t.Fatalf("monitor bogus rc=%d", rc)
		}
	}
	tcg := richConf(t, "qemu_accel=\"tcg\"\nextra_args=\"-object rng-random,id=x,filename=/dev/null\"\n")
	out, rc = launch(t, nil, tcg, "--dry-run")
	if rc != 0 || !strings.Contains(out, "-accel tcg") {
		t.Fatalf("tcg rc=%d %s", rc, out)
	}
	// display none + macos + telnet serial — spice_port pinned as in
	// conf2 so the headless path never probes host TCP state. macOS
	// needs the quickget firmware + bootloader even on dry-run
	// (configure_bios MAC_MISSING is not DRY_RUN-gated).
	conf3 := richConf(t, `guest_os="macos"
display="none"
serial="telnet"
serial_telnet_port="6660"
spice_port="5930"
`)
	macdir := filepath.Dir(conf3)
	os.WriteFile(filepath.Join(macdir, "OVMF_CODE.fd"), make([]byte, 2<<20), 0o644)
	os.WriteFile(filepath.Join(macdir, "OVMF_VARS-1920x1080.fd"), make([]byte, 1<<17), 0o644)
	os.WriteFile(filepath.Join(macdir, "OpenCore.qcow2"), []byte("qc"), 0o644)
	out, rc = launch(t, nil, conf3, "--dry-run")
	if rc != 0 {
		t.Fatalf("dry-run rc=%d", rc)
	}
	if !strings.Contains(out, "telnet") {
		t.Fatalf("telnet serial missing:\n%s", out)
	}
}

func TestValidateAndErrors(t *testing.T) {
	// The ram gate reads live MemAvailable — pin it via env so a rich
	// conf validates regardless of the host's memory pressure.
	env := []string{"QE_HOST_FREE_MEM_MB=1048576"}
	conf := richConf(t, "")
	out, rc := launch(t, env, conf, "--validate")
	if rc != 0 || !strings.Contains(out, "valid") {
		t.Fatalf("validate rc=%d %s", rc, out)
	}
	bad := filepath.Join(t.TempDir(), "bad.conf")
	os.WriteFile(bad, []byte("cpu_cores=\"9999\"\nguest_os=\"BAD\"\n"), 0o644)
	if _, rc := launch(t, nil, bad, "--validate"); rc != 1 {
		t.Fatalf("invalid rc=%d", rc)
	}
	// Unknown serial option → fatal exit 1.
	badser := richConf(t, "serial=\"bogus\"\n")
	if _, rc := launch(t, nil, badser, "--dry-run"); rc != 1 {
		t.Fatalf("bad serial rc=%d", rc)
	}
	// --reap with dead pid → cleanup path returns quickly.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "vm.pid"), []byte("99999999"), 0o600)
	os.WriteFile(filepath.Join(dir, "vm.sock"), []byte("x"), 0o600)
	if _, rc := launch(t, nil, "--reap", "99999999", dir, "vm", "0"); rc != 0 {
		t.Fatalf("reap rc=%d", rc)
	}
	if _, err := os.Stat(filepath.Join(dir, "vm.sock")); err == nil {
		t.Fatal("reap did not clean state")
	}
}

func TestRunPathWithRealQEMU(t *testing.T) {
	if _, err := exec.LookPath("qemu-system-x86_64"); err != nil {
		t.Skip("qemu-system-x86_64 not installed")
	}
	conf := richConf(t, "")
	dir := filepath.Dir(conf)
	// Real disk: qemu must genuinely open the image — a sparse file
	// of zeros is not a qcow2.
	if qi, err := exec.LookPath("qemu-img"); err == nil {
		if out, err := exec.Command(qi, "create", "-q", "-f", "qcow2",
			filepath.Join(dir, "disk.qcow2"), "8M").CombinedOutput(); err != nil {
			t.Fatalf("qemu-img create: %v\n%s", err, out)
		}
	}
	// Reap whatever the launcher spawns — a real guest must not
	// outlive the test (its pidfile lands under the conf dir).
	t.Cleanup(func() {
		if b, err := os.ReadFile(filepath.Join(dir, "vm.pid")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	out, rc := launch(t, nil, conf, "--run")
	// A real qemu that launches stays up — Started; may fail on the
	// VT-x/firmware gate on hosts without kvm — both paths exercise
	// the run branch. The contract pairs the marker with the rc:
	// "Started" means rc=0 and an "ERROR" line must not exit
	// successfully.
	started := strings.Contains(out, "Started") && rc == 0
	failed := strings.Contains(out, "ERROR") && rc != 0
	if !started && !failed {
		t.Fatalf("run rc=%d %s", rc, out)
	}
}

func TestRunMemoryGuard(t *testing.T) {
	// A guest bigger than MemAvailable would thrash the host — --run
	// must refuse before touching QEMU. No PATH stub: the guard fires
	// before binary resolution, so nothing fake is needed.
	conf := richConf(t, "ram=\"64G\"\n")
	env := []string{"QE_HOST_FREE_MEM_MB=256"}
	out, rc := launch(t, env, conf, "--run")
	if rc != 1 || !strings.Contains(out, "exceeds available memory") {
		t.Fatalf("memory guard rc=%d %s", rc, out)
	}
}

func TestDotdirParseToml(t *testing.T) {
	if got := dotdir("/vmdir"); !strings.HasSuffix(got, "/") {
		t.Fatalf("dotdir noslash %q", got)
	}
	dir := t.TempDir()
	toml := filepath.Join(dir, "vm.toml")
	os.WriteFile(toml, []byte("guest_os=\"linux\"\nram=\"2G\"\n"), 0o644)
	c := parseTomlConf(toml)
	if c["guest_os"] != "linux" || c["ram"] != "2G" {
		t.Fatalf("toml %+v", c)
	}
}
