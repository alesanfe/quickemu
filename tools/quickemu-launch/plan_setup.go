package main

import (
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// plan_setup.go: launchPlan population — conf load, socket
// preflight, host/accel resolution, configure+TSC checks and the
// virtiofs/swtpm sub-plans.

func loadPlan() *launchPlan {
	confPath := os.Args[1]
	conf := applyPresets(consumeEnvOverrides(parseConf(confPath)))
	conf["_vmdir"] = vmDir(conf, confPath)
	conf["_vmname"] = cliName(strings.TrimSuffix(filepath.Base(confPath), filepath.Ext(confPath)))
	// display_param_check (commands.sh): braille->sdl+xhci, platform
	// display whitelist, glxinfo gl default — before any arg assembly.
	if err := paramCheckDisplay(conf); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// The name goes verbatim into -name (whose parser splits on ','
	// with no escape) — a comma-bearing conf name cannot be launched
	// correctly, so fail here rather than boot under a mangled name.
	if strings.Contains(conf["_vmname"], ",") {
		fmt.Fprintf(os.Stderr, "ERROR! VM name %q contains a comma — rename the conf file.\n", conf["_vmname"])
		os.Exit(1)
	}
	if len(os.Args) > 2 && os.Args[2] == "--validate" {
		if errs := validateConf(conf, confPath); len(errs) > 0 {
			for _, e := range errs {
				fmt.Fprintln(os.Stderr, "invalid:", e)
			}
			os.Exit(1)
		}
		fmt.Println("valid")
		return nil
	}
	p := &launchPlan{confPath: confPath, conf: conf}
	p.dir = filepath.Dir(confPath)
	p.vmdir = conf["_vmdir"]
	// The virtiofsd/swtpm spawns happen at their configure-sequence
	// positions: run mode creates the state scaffolding and starts the
	// daemons so the sockets exist when QEMU launches; plan mode only
	// resolves the paths it prints and must leave the filesystem as it
	// found it (QE-021 dry-run purity).
	p.runMode = len(os.Args) > 2 && os.Args[2] == "--run"
	conf["_run"] = ""
	if p.runMode {
		conf["_run"] = "1"
	}
	if p.runMode {
		if err := os.MkdirAll(p.vmdir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR! Cannot create VM dir %s: %v\n", p.vmdir, err)
			os.Exit(1)
		}
	}
	resolvePublic(conf)

	p.vmname = cliName(strings.TrimSuffix(filepath.Base(confPath), filepath.Ext(confPath)))
	p.osName = strings.ToLower(conf.get("guest_os", "linux"))
	p.arch = conf.get("arch", "x86_64")
	// .s/: per-VM socket dir — fixed short basenames keep every bound
	// path under the unix sun_path limit no matter how long the VM
	// name or deep the workdir (<vm>-agent.sock overflowed it). The
	// vm sidecar lets socket-only readers attribute the dir when
	// basename(dir) != vm name. Both are launch state, so plan mode
	// neither creates the directory nor writes the sidecar.
	if p.runMode {
		if err := os.MkdirAll(filepath.Join(p.vmdir, qelib.SockSubdir), 0o700); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR! Cannot create socket dir %s: %v\n", p.vmdir, err)
			os.Exit(1)
		}
		os.WriteFile(filepath.Join(p.vmdir, qelib.SockSubdir, "vm"), []byte(p.vmname+"\n"), 0o600)
	}
	p.sockPreflight()
	return p
}

// sockPreflight: every unix channel QEMU or a companion daemon binds
// must fit sockaddr_un's ~107 usable bytes — QEMU only reports the
// overflow deep in <vm>.log ("UNIX socket path ... is too long"), so
// fail here with the offending path named. Relative vmdirs emit
// relative paths, which are short by construction.
func (p *launchPlan) sockPreflight() {
	kinds := []string{qelib.SockAgent}
	if p.conf.get("monitor", "socket") == "socket" {
		kinds = append(kinds, qelib.SockMonitor, qelib.SockQMP)
	}
	if ser := p.conf.get("serial", ""); ser == "socket" ||
		(ser == "" && p.osName != "macos" && p.osName != "windows" && p.osName != "windows-server") {
		kinds = append(kinds, qelib.SockSerial)
	}
	if (p.conf.get("display", "none") == "spice" || p.conf.get("display", "none") == "spice+vnc") && p.conf.get("access", "local") == "local" {
		kinds = append(kinds, qelib.SockSpice)
	}
	if p.conf.get("guest_os", "linux") == "linux" && p.conf["_public"] != "" && p.conf.get("iso", "") == "" {
		kinds = append(kinds, qelib.SockVirtiofsd)
	}
	if confOn(p.conf, "tpm") {
		kinds = append(kinds, qelib.SockSwtpm)
	}
	bad := false
	for _, k := range kinds {
		if s := qelib.SockBind(dotdir(p.vmdir), k); len(s) > 107 {
			fmt.Fprintf(os.Stderr,
				"ERROR! %s socket path %q is %d bytes — over the 107-byte unix limit; move the VM to a shorter directory.\n",
				k, s, len(s))
			bad = true
		}
	}
	if bad {
		os.Exit(1)
	}
}

// resolveHost: the vm_boot resolution steps between conf load and the
// configure phase — guest_os recognition warning, run-mode port-state
// reset, accelerator/CPU-model resolution, os_quirks, storage prep and
// the -machine base string.
func (p *launchPlan) resolveHost() {
	conf, osName, arch := p.conf, p.osName, p.arch
	// vm_boot warns on unrecognised guest_os values — 'custom' configs
	// may use arbitrary values, so warn only (generic defaults apply).
	switch osName {
	case "batocera", "freedos", "haiku", "kolibrios", "linux", "linux_old",
		"macos", "reactos", "solaris", "templeos", "windows", "windows-server":
	default:
		if !strings.HasSuffix(osName, "bsd") {
			fmt.Printf(" - WARNING!  '%s' is not a recognised guest_os value; using generic defaults.\n", osName)
		}
	}
	// configure_ports resets the per-boot state files before any port
	// record is written (run mode only — plan mode must not touch them).
	if p.runMode {
		os.WriteFile(filepath.Join(p.vmdir, p.vmname+".ports"), nil, 0o644)
		os.Remove(filepath.Join(p.vmdir, p.vmname+".spice"))
		os.Remove(dotdir(p.vmdir) + p.vmname + ".sock")
	}
	p.accel, p.hypervisor, p.baseModel = resolveAccel(conf, arch)
	conf["_accel"] = p.accel
	conf["_hypervisor"] = p.hypervisor
	p.t = osQuirks(conf, osName, arch)
	// configure_storage sits between os_quirks and display in Bash:
	// create missing disks, probe write locks, and drop iso/img when
	// the disk is already used (installed guests boot from disk).
	if err := prepareStorage(conf, p.dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	p.machine = p.t.MachineType
	if arch == "aarch64" {
		// highmem=on lets virt guests address RAM above 4GB (configure_cpu).
		p.machine = "virt,highmem=on"
		// ARM64 pflash firmware exposes code/vars as named blockdev
		// nodes on the virt machine (vm_boot MACHINE_TYPE suffix) —
		// only when EFI_MODE stayed pflash, i.e. not the -bios path
		// and not a direct -kernel boot (the stub must take reset).
		if strings.Contains(resolvedBoot(conf, osName), "efi") &&
			a64MonolithicEDK2(conf, osName) == "" &&
			!directKernel(conf) {
			p.machine += ",pflash0=rom,pflash1=efivars"
		}
	}
}

// resolveAccel: the configure_cpu accelerator decision — user QEMU_ACCEL
// override, cross-arch/hypervisor TCG forcing and the /dev/kvm
// reality-check. Returns the accel mode, detected hypervisor and the
// fallback CPU base model ("" when the guest keeps its default).
func resolveAccel(conf Conf, arch string) (accel, hypervisor, baseModel string) {
	// accel resolves in configure_cpu — before os_quirks, whose KVM-only
	// hv_* windows flags need it. TCG is a separate -accel arg; kvm goes
	// inside -machine (the two args+= paths in vm.sh). User QEMU_ACCEL
	// override wins for native guests; cross-arch and qemu/virtualbox
	// hypervisors force tcg.
	// An explicit user override wins on every host; absent one, macOS
	// uses hvf and Linux defaults to kvm (with the reality-check below).
	accel = "kvm"
	if u := conf.get("qemu_accel", os.Getenv("QEMU_ACCEL")); u != "" {
		accel = u
	} else if runtime.GOOS == "darwin" {
		accel = "hvf"
	}
	hypervisor = hostHypervisor()
	switch {
	case arch == "aarch64":
		baseModel = "max"
		if hostArch() != "aarch64" {
			accel = "tcg"
		}
	case arch != hostArch(), hypervisor != "":
		accel = "tcg"
		baseModel = "qemu64"
	}
	// Accelerator reality-check for the kvm default: macOS accelerates
	// via hvf (there is no /dev/kvm), and a Linux host without the
	// device — WSL1, containers, VT-x off — used to emit accel=kvm
	// and fail inside QEMU. Fall back to TCG with a visible warning.
	switch {
	case accel != "kvm":
		// user override, hvf, or already downgraded — keep.
	case !hasKVM():
		accel = "tcg"
		if qelib.IsWSL() {
			fmt.Fprintln(os.Stderr, "WARNING! WSL without /dev/kvm — using slow TCG emulation.")
			fmt.Fprintln(os.Stderr, "         KVM on WSL2 needs nested virtualization; WSL1 has no KVM.")
		} else {
			fmt.Fprintln(os.Stderr, "WARNING! /dev/kvm unavailable — using slow TCG emulation.")
		}
	}
	// User-forced TCG on a native x86 guest also drops to qemu64 —
	// the `host` CPU model exists only under KVM (configure_cpu).
	if accel == "tcg" && baseModel == "" && arch == "x86_64" {
		baseModel = "qemu64"
	}
	// Windows guests need the fuller TCG feature set: qemu64 lacks
	// POPCNT/SSE4.x-class features and winload.efi hangs before its
	// first disk write (observed live: HLT vCPU, zero block I/O).
	// "-cpu max" is the documented TCG model for feature-hungry
	// guests; -cpu help confirms it is TCG-safe.
	if accel == "tcg" && arch == "x86_64" && baseModel == "qemu64" {
		switch strings.ToLower(conf.get("guest_os", "linux")) {
		case "windows", "windows-server":
			baseModel = "max"
		}
	}
	return accel, hypervisor, baseModel
}

// ============ configure phase ============
// Bash runs every configure_* first (CPU→RAM→TSC→BIOS→quirks→
// storage→display→audio→ports→fileshare→usb→tpm); each builder
// prints its echoes here so they precede the emit phase, then the
// returned arg slices are appended below in vm_boot order.
func (p *launchPlan) configure() {
	conf, osName, arch := p.conf, p.osName, p.arch
	// baseModel (TCG/cross-arch/aarch64) replaces the "host" CPU
	// model — but only when CPUFlags doesn't already pin one (@).
	// Flags-only tuning (",+hypervisor,…" — every Windows guest)
	// used to block this entirely: the old =="" guard left
	// `-cpu host` under TCG and QEMU died on start. The @ form
	// takes the whole tail as the -cpu string, so appending the
	// flag suffix keeps model AND flags: "@qemu64,+hypervisor,…".
	if p.baseModel != "" && !strings.HasPrefix(p.t.CPUFlags, "@") {
		p.t.CPUFlags = "@" + p.baseModel + p.t.CPUFlags
	}
	p.cpuA = cpuArgs(conf, osName, arch, p.t)
	// MSR alert (ignore_msrs_alert inside configure_cpu): macOS/
	// Windows guests only, Linux hosts only — echoed even on --dry-run.
	if runtime.GOOS != "darwin" &&
		(osName == "macos" || osName == "windows" || osName == "windows-server") {
		if b, err := os.ReadFile("/sys/module/kvm/parameters/ignore_msrs"); err == nil && strings.TrimSpace(string(b)) == "N" {
			fmt.Println(" - MSR:      WARNING! Ignoring unhandled Model-Specific Registers is disabled.")
			fmt.Println("")
			fmt.Println("             echo 1 | sudo tee /sys/module/kvm/parameters/ignore_msrs")
			fmt.Println("")
			fmt.Println("             If you are unable to run macOS or Windows VMs then run the above 👆")
			fmt.Println("             This will enable ignoring of unhandled MSRs until you reboot the host.")
			fmt.Println("             You can make this change permanent by running: 'quickemu --ignore-msrs-always'")
		}
	}
	// vm.sh validates cpu_pinning against the logical core count
	// mid-assembly — same position.
	if err := paramCheckPinning(conf); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// hugepages validation sits with the memory sizing context: mount,
	// platform and pool sizing are fatal here with the provisioning
	// command in the message — never a mmap failure deep inside spawn.
	if err := hugepagesCheck(conf); err != nil {
		fmt.Fprintln(os.Stderr, "ERROR! "+err.Error())
		os.Exit(1)
	}
	p.ramA = ramArgs(conf, osName, p.confPath)
	p.checkTSC()
	// configure_bios fatal checks: macOS firmware/bootloader presence +
	// sizes, missing EFI firmware, EFI vars writability. Bash position —
	// after the CPU/RAM/TSC echoes, before the BOOT echo. echo → stdout.
	if err := paramCheckFirmware(conf, osName, arch); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	p.biosA = biosArgs(conf, osName, arch)
	// configure_os_quirks SSE/AVX2 fatals fire after the BOOT echo —
	// osQuirks resolved them earlier but Bash ordering puts the check
	// here (echo → stdout).
	if p.t.FatalErr != "" {
		fmt.Println(p.t.FatalErr)
		os.Exit(1)
	}
	storageEcho(conf, p.dir)
	p.planVirtiofs()
	p.displayA = displayArgs(conf, p.dir, osName, arch)
	p.audioA = audioArgs(conf, osName, p.t)
	planPorts(conf, p.t) // -ssh:/-PORTS: echoes + resolve _fwd
	planVsock(conf)      // vsock CID reservation (registry sibling of ports)
	p.spiceA = spiceArgs(conf, p.vmdir, p.vmname, osName)
	// The memory backend resolves at share time — every fact it needs
	// (_public, _virtiofsd, vhost-fs support, hugepages) is final here.
	p.memBackendA = memoryBackendArgs(conf)
	p.shareA = fileshareArgs(conf, p.dir)
	// configure_usb + configure_tpm close the Bash configure sequence.
	// swtpm mirrors virtiofsd: spawn before emit on --run so the socket
	// exists when the chardev lands (swtpm_socket_ready); plan always.
	checkUSBPassthrough(conf)
	p.planSwtpm()
}

// checkTSC — plan_check_tsc: macOS Ventura+ on AMD hosts with an unstable
// clocksource can freeze — warns in every mode; dry-run only
// reports, run mode prompts on a TTY or aborts non-interactively.
func (p *launchPlan) checkTSC() {
	conf := p.conf
	tsc, clock := hostMacosTSCUnstable(conf)
	if !tsc {
		return
	}
	fmt.Printf(" - TSC:      WARNING! Unstable TSC detected (clocksource: %s)\n", clock)
	if conf.get("ignore_tsc_warning", "") != "" {
		fmt.Println("             Proceeding anyway due to --ignore-tsc-warning flag.")
		return
	}
	fmt.Printf("             macOS %s may freeze on AMD Ryzen mobile CPUs.\n",
		title(conf.get("macos_release", "")))
	fmt.Println("")
	fmt.Println("             Fix: Add 'tsc=reliable' to kernel boot parameters and reboot.")
	fmt.Println("             Or:  Use macOS Big Sur (11) or Monterey (12) instead.")
	fmt.Println("             See: https://github.com/quickemu-project/quickemu/wiki/03-Create-macOS-virtual-machines#tsc-instability-on-amd-ryzen-mobile-cpus")
	fmt.Println("")
	if !p.runMode {
		return
	}
	if f, err := os.OpenFile(filepath.Join(p.vmdir, p.vmname+".log"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		if _, werr := fmt.Fprintf(f, "TSC_WARNING: clocksource=%s macos_release=%s cpu_vendor=%s\n",
			clock, conf.get("macos_release", ""), hostCPUVendor()); werr != nil {
			fmt.Fprintf(os.Stderr, "WARNING: could not log TSC warning: %v\n", werr)
		}
		f.Close()
	}
	if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		fmt.Print("Do you want to continue anyway? [y/N] ")
		var resp string
		fmt.Scanln(&resp)
		switch strings.ToLower(resp) {
		case "y", "yes":
			fmt.Println(" - TSC:      Proceeding despite unstable TSC warning.")
		default:
			fmt.Println(" - TSC:      Aborting. Please apply one of the solutions above.")
			os.Exit(1)
		}
	} else {
		fmt.Println("ERROR! Non-interactive mode detected. Use --ignore-tsc-warning to bypass this check.")
		os.Exit(1)
	}
}

// planVirtiofs — start_virtiofsd runs between configure_storage and
// configure_display in vm_boot: run mode spawns the daemon now so
// the socket exists when QEMU starts; plan mode prints the planned
// socket. Failure falls back to 9p with a warning.
func (p *launchPlan) planVirtiofs() {
	conf := p.conf
	if conf.get("guest_os", "") != "linux" || conf["_public"] == "" || conf.get("iso", "") != "" {
		return
	}
	bin, err := exec.LookPath("virtiofsd")
	if err != nil {
		return
	}
	if p.runMode {
		if startVirtiofsd(bin, conf) {
			conf["_virtiofsd"] = "1"
			conf["_virtiofsd_bin"] = bin
		}
	} else {
		fmt.Printf(" - virtiofsd: %s (planned)\n",
			qelib.SockBind(dotdir(p.vmdir), qelib.SockVirtiofsd))
		conf["_virtiofsd"] = "1"
	}
}

// planSwtpm — configure_tpm: plan mode prints the (planned) line
// without spawning; run mode spawns the daemon now so the socket
// exists when the chardev lands (swtpm_socket_ready).
func (p *launchPlan) planSwtpm() {
	conf := p.conf
	// tpm_dev passthrough needs no daemon — skip the swtpm spawn.
	if conf.get("tpm_dev", "") != "" {
		return
	}
	if !confOn(conf, "tpm") {
		return
	}
	// plan mode prints the (planned) line without spawning.
	if !p.runMode {
		fmt.Printf(" - TPM:      %s (planned)\n", qelib.SockBind(p.vmdir, qelib.SockSwtpm))
		conf["_swtpm"] = "1"
	} else if startSwtpm(conf) {
		conf["_swtpm"] = "1"
	}
}

// ============ emit phase (vm_boot args+= order) ============
