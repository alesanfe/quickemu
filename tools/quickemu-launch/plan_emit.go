package main

import (
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"os"
	"runtime"
	"strings"
)

// plan_emit.go: launchPlan → QEMU argv emission — the full arg
// assembly, monitor/serial channel appenders, direct-kernel boot
// args and the spawn.

func (p *launchPlan) emit() []string {
	conf, osName, arch, accel := p.conf, p.osName, p.arch, p.accel
	args := []string{"qemu-system-" + arch}
	// -name first, Linux only (process renaming is a Linux QEMU feature).
	if runtime.GOOS == "linux" {
		args = append(args, "-name", p.vmname+",process="+p.vmname+",debug-threads=on")
	}
	if accel == "tcg" {
		// tb-size tiers by host RAM: 512M on 16GB+ hosts (vm_boot).
		// tcg_thread="single" opts a guest out of MTTCG — some kernels
		// hang mid-boot on TCG's multi-threaded SMP emulation.
		tb := 256
		if (hostTotalMemMB()+512)/1024 >= 16 {
			tb = 512
		}
		thr := conf.get("tcg_thread", "multi")
		args = append(args, "-accel", fmt.Sprintf("tcg,tb-size=%d,thread=%s", tb, thr))
	}
	switch {
	case arch == "aarch64" && accel == "tcg":
		// SMM/vmport are x86-only; ARM64 emits neither.
		args = append(args, "-machine", p.machine+p.t.Machine)
	case arch == "aarch64":
		args = append(args, "-machine", p.machine+p.t.Machine+",accel="+accel)
	case accel == "tcg":
		args = append(args, "-machine", p.machine+p.t.Machine+",smm="+p.t.SMM+",vmport=off")
	default:
		args = append(args, "-machine", p.machine+p.t.Machine+",smm="+p.t.SMM+",vmport=off,accel="+accel)
	}
	// GUEST_TWEAKS goes right after -machine, before CPU (vm_boot):
	// the kvm-pit global on non-Darwin hosts plus the OS-quirk extras.
	if runtime.GOOS != "darwin" {
		args = append(args, "-global", "kvm-pit.lost_tick_policy=discard")
	}
	args = append(args, p.t.ExtraArgs...)
	args = append(args, p.cpuA...)
	args = append(args, p.ramA...)
	if p.t.Balloon != "" {
		args = append(args, strings.Fields(p.t.Balloon)...)
	}
	// -pidfile closes the machine args+=() group in vm_boot.
	args = append(args, "-pidfile", dotdir(p.vmdir)+p.vmname+".pid")
	args = append(args, rtcArgs(osName)...)
	args = append(args, p.displayA...)
	// The guest-agent channel is display-independent (QE-010): bus +
	// chardev + org.qemu.guest_agent.0 port for every launch. It must
	// precede p.spiceA — QEMU instantiates -device in argv order, so
	// the virtio-serial-pci bus has to exist before the vdagent/
	// webdav virtserialports that attach to it.
	args = append(args, qgaArgs(conf, p.vmdir, p.vmname)...)
	args = append(args, p.spiceA...)
	// rng: device first, then the object it references (vm.sh order).
	args = append(args, "-device", "virtio-rng-pci,rng=rng0", "-object", "rng-random,id=rng0,filename=/dev/urandom")
	args = append(args, spiceUSBArgs(arch, p.t)...)
	args = append(args, inputArgs(conf, p.t)...)
	args = append(args, brailleArgs(conf, arch)...)
	args = append(args, p.audioA...)
	args = append(args, networkArgs(conf, p.t)...)
	// qenet taps: fds registered by networkArgs ride in conf and are
	// passed to the QEMU child at 3+i by runQEMU (tap,fd=N lines up).
	args = append(args, p.biosA...)
	args = append(args, bootMediaArgs(conf, p.dir)...)
	// boot_esp: a generated mini-ESP must win the boot order —
	// bootindex=0 placed before storageArgs emits the disks it beats.
	args = append(args, bootESPArgs(conf, p.dir)...)
	// pxe=on nets boots before the disk — emitted last so -boot is
	// last-wins over the per-guest order tweaks.
	args = append(args, pxeArgs(conf)...)
	// -object iothread before the virtio-blk devices that use it.
	args = append(args, iothreadArgs(conf)...)
	// STO-10: -object secret must exist before any -iscsi/-drive arg
	// references password-secret=isec0.
	args = append(args, iscsiSecretArgs(conf)...)
	args = append(args, storageArgs(conf, p.dir, p.t)...)
	args = append(args, p.memBackendA...)
	args = append(args, p.shareA...)
	args = append(args, usbArgs(conf, p.t)...)
	args = append(args, passthruArgs(conf)...)
	args = append(args, tpmArgs(conf, arch)...)
	args = append(args, watchdogArgs(conf)...)
	args = append(args, vsockArgs(conf)...)
	args = p.monitorChan(args)
	args = p.serialChan(args)
	// QE-020: -incoming for resume-from-suspend — emitted before the
	// extra_args escape hatch so a user override can still win.
	args = append(args, resumeArgs(conf)...)
	// -incoming <uri> for an incoming live migration — mutually
	// exclusive with resume_from's exec: channel (resume wins).
	if conf.get("resume_from", "") == "" {
		args = append(args, incomingArgs(conf)...)
	}
	// QE-021: -loadvm <tag> cold-boots into a memory snapshot —
	// mutually exclusive with either -incoming path.
	if conf.get("resume_from", "") == "" && conf.get("incoming", "") == "" {
		args = append(args, loadvmArgs(conf)...)
	}
	// QE-100: seccomp sandbox — before the escape hatch so
	// extra_args="-sandbox off" can still disable it last-wins.
	args = append(args, sandboxArgs(conf)...)
	// extra_args verbatim append (vm.sh): word-split like the unquoted
	// Bash expansion — the escape hatch for any QEMU flag quickemu
	// does not model (e.g. extra_args="-accel tcg" to force TCG).
	if ea := conf.get("extra_args", ""); ea != "" {
		args = append(args, strings.Fields(ea)...)
	}
	args = append(args, vncArgs(conf, p.vmdir)...)
	return p.directBootArgs(args)
}

// monitorChan: the monitor channel emit — vm_boot_channels parity.
// monitor=socket also gives the QMP socket; telnet/none have no
// structured channel.
func (p *launchPlan) monitorChan(args []string) []string {
	conf, vmdir, vmname := p.conf, p.vmdir, p.vmname
	switch mon := conf.get("monitor", "socket"); mon {
	case "none":
		args = append(args, "-monitor", "none")
		fmt.Printf(" - Monitor:  (off)\n")
	case "telnet":
		args = telnetChan(args, conf, vmdir, vmname, p.runMode,
			"monitor", " - Monitor:  ", "Monitor-Telnet", 4440)
	case "socket":
		args = append(args, "-monitor",
			"unix:"+qemuOptEsc(qelib.SockBind(dotdir(vmdir), qelib.SockMonitor))+",server,nowait")
		// Machine control channel (QMP) next to the HMP socket.
		args = append(args, "-qmp",
			"unix:"+qemuOptEsc(qelib.SockBind(dotdir(vmdir), qelib.SockQMP))+",server,nowait")
		sockHint(" - Monitor:  ", qelib.SockBind(dotdir(vmdir), qelib.SockMonitor))
	default:
		fmt.Printf("ERROR! \"%s\" is an unknown monitor option.\n", mon)
		os.Exit(1)
	}
	return args
}

// serialChan: the serial channel emit — none for macos/windows
// default; socket otherwise.
func (p *launchPlan) serialChan(args []string) []string {
	conf, vmdir, vmname := p.conf, p.vmdir, p.vmname
	ser := conf.get("serial", "")
	if ser == "" {
		switch p.osName {
		case "macos", "windows", "windows-server":
			ser = "none"
		default:
			ser = "socket"
		}
	}
	switch ser {
	case "none":
		args = append(args, "-serial", "none")
	case "telnet":
		args = telnetChan(args, conf, vmdir, vmname, p.runMode,
			"serial", " - Serial:   ", "Serial Telnet", 6660)
	case "socket":
		args = append(args, "-serial",
			"unix:"+qemuOptEsc(qelib.SockBind(dotdir(vmdir), qelib.SockSerial))+",server,nowait")
		sockHint(" - Serial:   ", qelib.SockBind(dotdir(vmdir), qelib.SockSerial))
	default:
		fmt.Printf("ERROR! \"%s\" is an unknown serial option.\n", ser)
		os.Exit(1)
	}
	return args
}

// directBootArgs: kernel/initrd/boot_args override (vm.sh) — direct
// kernel boot, the unattended ubuntu-server flow writes these into the
// conf — plus the NoCloud/cloud-init seed image attached as a cdrom.
func (p *launchPlan) directBootArgs(args []string) []string {
	conf, dir := p.conf, p.dir
	if k := conf.get("kernel", ""); k != "" {
		args = append(args, "-kernel", joinConf(dir, k))
		if i := conf.get("initrd", ""); i != "" {
			args = append(args, "-initrd", joinConf(dir, i))
		}
		if b := conf.get("boot_args", ""); b != "" {
			args = append(args, "-append", b)
		}
	}
	// NoCloud/cloud-init seed image attached as a cdrom (vm.sh).
	if s := conf.get("seed", ""); s != "" {
		sp := joinConf(dir, s)
		if _, err := os.Stat(sp); err == nil {
			if p.osName == "macos" {
				// macOS has no virtio-scsi/cdrom driver in these
				// OpenCore images — attach the seed as a SATA CD-ROM
				// on the ich9-ahci controller (bus ahci.3 is free:
				// 0=BootLoader, 1=RecoveryImage, 2=SystemDisk).
				args = append(args,
					"-drive", "if=none,id=seedcd,file="+qemuOptEsc(sp)+",media=cdrom,format=raw,readonly=on",
					"-device", "ide-cd,drive=seedcd,bus=ahci.3")
			} else {
				args = append(args, "-drive", "file="+qemuOptEsc(sp)+",media=cdrom,if=virtio,format=raw")
			}
		} else {
			fmt.Printf(" - WARNING! seed '%s' not found, skipping.\n", s)
		}
	}
	return args
}

// launch: --run spawns QEMU through runQEMU after the hardware-
// virtualisation gate; every other mode prints the assembled argv
// (the --dry-run/plan equivalent of vm_boot).
func (p *launchPlan) launch(args []string) {
	if !p.runMode {
		fmt.Println(strings.Join(args, " "))
		return
	}
	// Memory guard: a guest whose -m exceeds MemAvailable cannot fit —
	// QEMU will swap-thrash the host into a hard freeze (observed
	// twice on a 15G host running a 6G windows guest beside a desktop:
	// UI dead, power-key recovery). validateConf only warns because
	// --validate is advisory; the --run gate refuses to spawn. Runs
	// before the VT-x gate so the error stays reachable on TCG hosts.
	if want := memMB(effectiveRAM(p.conf)); want > 0 {
		if free := hostFreeMemMB(); free > 0 && want > free {
			fmt.Fprintf(os.Stderr,
				"ERROR! ram=%s exceeds available memory (%dM free) — refusing to launch a guest that would thrash the host.\n",
				effectiveRAM(p.conf), free)
			fmt.Fprintln(os.Stderr, "        Lower ram= in the conf or free host memory first.")
			os.Exit(1)
		}
	}
	// Hardware-virtualisation gate (configure_cpu): only enforced on
	// a real launch — argv printing is the --dry-run equivalent and
	// must not hard-fail on hosts without VT-x/SVM.
	if p.hypervisor == "" && p.accel != "tcg" && p.arch == hostArch() &&
		(runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		switch hostCPUVendor() {
		case "GenuineIntel":
			if !hostHasFlag("vmx") {
				fmt.Println("ERROR! Intel VT-x support is required.")
				os.Exit(1)
			}
		case "AuthenticAMD", "HygonGenuine":
			if !hostHasFlag("svm") {
				fmt.Println("ERROR! AMD SVM support is required.")
				os.Exit(1)
			}
		default:
			// ARM hosts have no x86 virt flags (handled by the
			// hypervisor); anything else gets the Bash warning.
			if hostArch() != "aarch64" {
				fmt.Printf("WARNING! Unknown CPU vendor '%s' - cannot verify virtualisation support.\n", hostCPUVendor())
				fmt.Println("         If virtualisation fails, check your CPU supports hardware virtualisation and it's enabled in firmware.")
			}
		}
	}
	if err := runQEMU(p.confPath, p.vmdir, args, p.conf); err != nil {
		fmt.Fprintln(os.Stderr, "launch failed:", err)
		os.Exit(1)
	}
}
