// hw.go: cpu/ram/bios/network arg building — migrates configure_cpu,
// configure_ram, configure_bios, configure_network from launch.sh.
//
// Error text in this file is the Bash user-facing contract: it is
// printed verbatim to stdout, so it keeps its punctuation.
//
//lint:file-ignore ST1005 Bash parity error strings keep punctuation.
package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// guestCoresAdj resolves the vCPU count — conf cpu_cores or the
// host-tier default, then the per-OS adjustments cpuArgs applies.
// The second return is the pre-adjustment count when the Windows 11
// floor fired (0 otherwise) so cpuArgs can keep its Bash echo.
func guestCoresAdj(c Conf, osName string) (n, adjFrom int) {
	cores := c.get("cpu_cores", "")
	if cores != "" {
		// Bash parity: Sscanf reads a numeric prefix and a
		// non-numeric value degrades to the historical fallback.
		if fmt.Sscanf(cores, "%d", &n); n <= 0 {
			n = 2
		}
	} else {
		switch h := hostNCores(); {
		case h >= 32:
			n = 16
		case h >= 16:
			n = 8
		case h >= 8:
			n = 4
		case h >= 4:
			n = 2
		default:
			n = 1
		}
	}
	// Windows 11 minimum: 2 cores (issue #1423) — keyed off the VM
	// name, same as Bash.
	if osName == "windows" && n < 2 {
		vm := c["_vmname"]
		if strings.Contains(vm, "windows-11") || strings.Contains(vm, "win11") {
			adjFrom, n = n, 2
		}
	}
	// macOS only boots with power-of-2 core counts — nearest lower one.
	if osName == "macos" {
		for p := 1024; p >= 1; p >>= 1 {
			if p <= n {
				n = p
				break
			}
		}
	}
	return n, adjFrom
}

// guestCores is guestCoresAdj for callers that only need the number
// (mq clamp, validation) — no echoes.
func guestCores(c Conf, osName string) int {
	n, _ := guestCoresAdj(c, osName)
	return n
}

func cpuArgs(c Conf, osName, arch string, t OsTuning) []string {
	n, adj := guestCoresAdj(c, osName)
	if adj > 0 {
		fmt.Printf(" - CPU:      Adjusting CPU cores from %d to 2 (Windows 11 minimum requirement)\n", adj)
	}
	cpu := "host"
	if m := os.Getenv("CPU_MODEL"); m != "" {
		cpu = m
	}
	if strings.HasPrefix(t.CPUFlags, "@") {
		cpu = strings.TrimPrefix(t.CPUFlags, "@") // qemu32 etc: model replaces
	} else {
		cpu += t.CPUFlags
	}
	// nested=on: explicit vmx/svm exposure on -cpu host (KVM passes
	// host flags through, the explicit bit is belt-and-braces), plus
	// the host-readiness warnings. Under TCG there is no nested virt
	// — warn and keep the fallback model.
	if confOn(c, "nested") {
		nestedCheck(c)
		if f := nestedCPUFlag(cpu); f != "" && c["_accel"] == "kvm" {
			cpu += f
		} else if c["_accel"] != "kvm" {
			fmt.Println(" - CPU:      WARNING! nested=on needs KVM (-cpu host); the TCG fallback cannot provide nested virt.")
		}
	}
	// AMD hosts get topoext for every non-macOS x86_64 guest.
	if arch == "x86_64" && osName != "macos" && hostCPUVendor() == "AuthenticAMD" {
		cpu += ",topoext"
	}
	var a []string
	a = append(a, "-cpu", cpu)
	threads := 1
	if n >= 2 && hostSMT() {
		threads = 2
	}
	// cpu_pinning consumes the logical core count + thread factor later
	// (validate in run, apply post-spawn).
	c["_lcores"] = fmt.Sprint(n / threads)
	c["_threads"] = fmt.Sprint(threads)
	sockets := hostSockets()
	a = append(a, "-smp", fmt.Sprintf("cores=%d,threads=%d,sockets=%d", n/threads, threads, sockets))
	fmt.Printf(" - CPU:      %s\n", hostCPUModel())
	fmt.Printf(" - CPU VM:   %s, %d Socket(s), %d Core(s), %d Thread(s)\n",
		strings.SplitN(cpu, ",", 2)[0], sockets, n/threads, threads)
	return a
}

// effectiveRAM resolves the -m value ramArgs will emit: the conf's
// ram= or the host-tiered default. Shared with the pre-spawn memory
// guard so the check tests the same number QEMU gets.
func effectiveRAM(c Conf) string {
	if ram := c.get("ram", ""); ram != "" {
		return ram
	}
	// configure_ram tiering on host GiB: ≥128→32G, ≥64→16G,
	// ≥16→8G, ≥8→4G, else 2G.
	switch gb := hostTotalMemMB() / 1024; {
	case gb >= 128:
		return "32G"
	case gb >= 64:
		return "16G"
	case gb >= 16:
		return "8G"
	case gb >= 8:
		return "4G"
	}
	return "2G"
}

func ramArgs(c Conf, osName, vm string) []string {
	ram := effectiveRAM(c)
	a := []string{"-m", ram}
	if c.get("balloon", "") == "true" {
		a = append(a, "-device", "virtio-balloon")
	}
	fmt.Printf(" - RAM VM:   %s RAM\n", ram)

	// configure_ram min_ram: auto-tiered RAM below the guest minimum
	// is fatal; an explicit-but-low ram= only warns. ${RAM_VM//G/}
	// strips G suffixes only — non-G values are not comparable in
	// Bash either (the -lt test errors and the gate skips).
	var osPretty string
	var minRAM int
	switch osName {
	case "windows", "windows-server":
		osPretty, minRAM = "Windows", 4
	case "macos":
		osPretty, minRAM = "macOS", 8
	}
	if minRAM > 0 {
		// MemMB understands G/M/K — the old ${RAM_VM//G/} strip
		// only caught bare-G values, so "3072M" (3 GiB, valid QEMU
		// syntax) slipped under the Windows/macOS floor.
		if mb := qelib.MemMB(ram); mb > 0 && mb < minRAM*1024 {
			if c.get("ram", "") == "" {
				fmt.Printf("             ERROR! The guest virtual machine has been allocated insufficient RAM to run %s.\n", osPretty)
				fmt.Printf("             You can override the guest RAM allocation by adding 'ram=%dG' to %s\n", minRAM, vm)
				os.Exit(1)
			}
			fmt.Printf("             WARNING! You have allocated less than the recommended amount of RAM to run %s.\n", osPretty)
		}
	}
	return a
}

// resolvedBoot: the conf `boot` value with the upstream "efi" default —
// vm_boot lowercases it, and configure_bios forces macos to efi before
// the *efi* glob decides the branch.
func resolvedBoot(c Conf, osName string) string {
	if osName == "macos" {
		return "efi"
	}
	return strings.ToLower(c.get("boot", "efi"))
}

// directKernel: conf kernel= selects QEMU's built-in boot stub, which
// bypasses firmware. On aarch64 a pflash pair would win the reset
// vector instead — AAVMF runs and the -kernel image never executes,
// so serial sits on the UEFI banner while the guest spins at 100% CPU.
func directKernel(c Conf) bool { return c.get("kernel", "") != "" }

func biosArgs(c Conf, osName, arch string) []string {
	var a []string
	vmdir := c["_vmdir"]
	mac := osName == "macos"
	efi := strings.Contains(resolvedBoot(c, osName), "efi")
	if !efi {
		fmt.Printf(" - BOOT:     Legacy BIOS (%s)\n", title(osName))
		return a
	}
	if arch == "aarch64" {
		// Direct kernel boot on virt goes through QEMU's internal stub —
		// a pflash pair would capture the reset vector and the -kernel
		// image would never run (serial sits on the UEFI banner).
		if directKernel(c) {
			fmt.Printf(" - BOOT:     direct kernel (%s), firmware bypassed.\n", title(osName))
			return a
		}
		// Fedora's monolithic EDK2 for Windows ARM64 — loaded via -bios,
		// no persistent pflash store (configure_bios EFI_MODE=bios).
		if f := a64MonolithicEDK2(c, osName); f != "" {
			fmt.Printf(" - BOOT:     EFI (%s), firmware (%s), mode (-bios), SecureBoot (off).\n",
				title(osName), f)
			return []string{"-bios", f}
		}
		code, tmpl := firmwarePair(aarch64FirmwarePairs())
		vars := seedEFIVars(c, tmpl)
		if code == "" {
			code = tmpl
			if code == "" {
				code = "/usr/share/AAVMF/AAVMF_CODE.fd"
			}
		}
		fmt.Printf(" - BOOT:     EFI (%s), OVMF (%s), EFI Vars (%s), SecureBoot (%s).\n",
			title(osName), code, vars, c.get("secureboot", "off"))
		// ARM64 pflash uses named blockdev nodes on the virt machine —
		// no cfi.pflash01 secure global (x86 SMM-specific).
		return []string{
			"-blockdev", "node-name=rom,driver=file,filename=" + qemuOptEsc(code) + ",read-only=true",
			"-blockdev", "node-name=efivars,driver=file,filename=" + qemuOptEsc(vars),
		}
	}
	var code, vars string
	if mac {
		// macOS uses the OSX-KVM firmware quickget downloaded into the
		// vmdir (paramCheckFirmware already enforced presence/sizes).
		code = filepath.Join(vmdir, "OVMF_CODE.fd")
		vars = filepath.Join(vmdir, "OVMF_VARS-1024x768.fd")
		if _, err := os.Stat(vars); err != nil {
			vars = filepath.Join(vmdir, "OVMF_VARS-1920x1080.fd")
		}
	} else {
		// Bash configure_bios: OVMF uses TWO pflash drives — CODE
		// (unit=0, readonly) + VARS (unit=1, writable per-VM copy).
		// paramCheckFirmware already exits when no pair resolves, so
		// the firmwareFile fallback only fires for direct callers.
		var tmpl string
		code, tmpl = firmwarePair(x86FirmwarePairs(confOn(c, "secureboot")))
		if code == "" {
			if confOn(c, "secureboot") {
				code = firmwareFile("OVMF_CODE_4M.secboot.fd", "OVMF_CODE.secboot.fd", "OVMF_CODE.fd")
			} else {
				code = firmwareFile("OVMF_CODE_4M.fd", "OVMF_CODE.fd")
			}
		}
		vars = seedEFIVars(c, tmpl)
	}
	// configure_bios resolves an EFI_CODE symlink before emitting —
	// QEMU gets the real file, with a warning echo.
	if fi, err := os.Lstat(code); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		fmt.Printf(" - EFI:      WARNING! %s is a symlink.\n", code)
		fmt.Print("             Resolving to... ")
		if rp, err := filepath.EvalSymlinks(code); err == nil {
			code = rp
		}
		fmt.Println(code)
	}
	codeFmt, varsFmt := "raw", "raw"
	if isFirmwareQcow2(code) {
		codeFmt = "qcow2"
	}
	if isFirmwareQcow2(vars) {
		varsFmt = "qcow2"
	}
	if mac {
		fmt.Printf(" - BOOT:     EFI (macOS), OVMF (%s), SecureBoot (%s).\n",
			filepath.Base(code), c.get("secureboot", "off"))
	} else {
		fmt.Printf(" - BOOT:     EFI (%s), OVMF (%s), EFI Vars (%s), SecureBoot (%s).\n",
			title(osName), code, vars, c.get("secureboot", "off"))
	}
	a = append(a, "-global", "driver=cfi.pflash01,property=secure,value=on")
	a = append(a, "-drive", "if=pflash,format="+codeFmt+",unit=0,file="+qemuOptEsc(code)+",readonly=on")
	a = append(a, "-drive", "if=pflash,format="+varsFmt+",unit=1,file="+qemuOptEsc(vars))
	return a
}

// tpmArgs: the swtpm chardev emit — vm_boot_passthru emits it after the
// vfio block. swtpm_socket_ready: emit only when the control socket
// will exist — always on --dry-run, only after startSwtpm on --run.
// tpm_dev="passthrough:<dev>" is the explicit hardware-TPM alternative:
// the guest gets raw access to the host device (emulated swtpm via
// tpm=on stays the safer default, and wins nothing when both are set —
// the explicit device does).
func tpmArgs(c Conf, arch string) []string {
	if d := c.get("tpm_dev", ""); d != "" {
		dev := strings.TrimPrefix(d, "passthrough:")
		if confOn(c, "tpm") {
			fmt.Fprintln(os.Stderr, " - WARNING!  tpm=on and tpm_dev both set — tpm_dev passthrough wins.")
		}
		fmt.Fprintf(os.Stderr, " - TPM:      WARNING! passthrough %s gives the guest RAW access to the host TPM (tpm=on emulated swtpm is safer).\n", dev)
		dev_ := "tpm-tis,tpmdev=tpm0"
		if arch == "aarch64" {
			dev_ = "tpm-tis-device,tpmdev=tpm0"
		}
		return []string{"-tpmdev", "passthrough,id=tpm0,path=" + qemuOptEsc(dev),
			"-device", dev_}
	}
	if !confOn(c, "tpm") || (c["_run"] != "" && c["_swtpm"] != "1") {
		return nil
	}
	sock := qelib.SockBind(dotdir(c["_vmdir"]), qelib.SockSwtpm)
	dev := "tpm-tis,tpmdev=tpm0"
	if arch == "aarch64" {
		dev = "tpm-tis-device,tpmdev=tpm0"
	}
	return []string{"-chardev", "socket,id=chrtpm,path=" + qemuOptEsc(sock),
		"-tpmdev", "emulator,id=tpm0,chardev=chrtpm",
		"-device", dev}
}

// planPorts: configure_ports parity — resolves the SSH hostfwd, the
// port_forwards list, the restrict flag and the Samba share into the
// c["_fwd"] netdev suffix, printing the -ssh:/-PORTS: echoes. Called
// during the configure phase so the echoes precede the emit phase.
func planPorts(c Conf, t OsTuning) {
	net := c.get("network", "")
	if b := c.get("bridge", ""); b != "" {
		net = b
	}
	if net != "" && net != "restrict" && net != "slirp" {
		return // none/bridge/passt have no user-netdev forwards
	}
	fwd := ""
	if p := firstFreePortMode(c.get("ssh_port", ""), 22220, 22319, c["_vmname"], c["_run"] == "1", c); p != "" {
		// ssh_access picks the bind address (local→loopback,
		// remote→wildcard, otherwise a specific interface IP).
		addr, sshHost := "127.0.0.1", "localhost"
		switch sa := c.get("ssh_access", ""); sa {
		case "", "local":
		case "remote":
			addr = ""
		default:
			addr, sshHost = sa, sa
		}
		fwd = ",hostfwd=tcp:" + addr + ":" + qemuOptEsc(p) + "-:22"
		// The third .ports field records the bind address so `quickemu
		// ssh` can pick the connect host (empty bind = wildcard →
		// loopback); readers treat a missing field as loopback too.
		bind := addr
		switch {
		case bind == "":
			bind = "0.0.0.0"
		case strings.Contains(bind, ","):
			bind = "0.0.0.0" // a comma would corrupt the CSV record
		}
		portsRecord(c["_vmdir"], c["_vmname"], "ssh,"+p+","+bind, c["_run"] == "1")
		fmt.Printf(" - ssh:      On host:  ssh user@%s -p %s\n", sshHost, p)
	} else {
		// qe_die "vm.port" PORT_BUSY — auto-allocation found no
		// free port in 22220-22229: the launch cannot proceed.
		fmt.Fprintf(os.Stderr, "ERROR! No free SSH forward port (range 22220-22229).\n")
		os.Exit(1)
	}
	if pfs := strings.Fields(c.get("port_forwards", "")); len(pfs) > 0 {
		fmt.Println(" - PORTS:    Port forwards requested:")
		for _, pf := range pfs {
			rule, err := parseFwdRule(pf)
			if err != nil {
				// Loud rather than silent: a malformed token means the
				// user expects a forward that does not exist — the old
				// silent skip was undiagnosable (QE-265).
				fmt.Fprintf(os.Stderr, " - WARNING! ignoring malformed port forward %s\n", err)
				continue
			}
			proto := ""
			if rule.Proto != "both" {
				proto = "/" + rule.Proto
			}
			fmt.Printf("              - %d => %d%s\n", rule.Host, rule.Guest, proto)
			fwd += hostfwdFragments(rule)
		}
	}
	// configure_file_sharing appends smb= to NET for every mode —
	// restrict included — and the emit puts ,restrict=y last:
	// user,hostname=VM,hostfwd...,smb=...,restrict=y
	if pub := c["_public"]; pub != "" && smbdUsableForQemu(c.get("arch", "x86_64")) {
		fwd += ",smb=" + qemuOptEsc(pub) // Samba share on the user netdev
	}
	if net == "restrict" {
		fwd += ",restrict=y"
	}
	c["_fwd"] = fwd
}

// qenetTap: a managed-network tap for network="qenet:NAME" and
// extra_nics entries. The fd arrives from the qenet agent over
// SCM_RIGHTS and must reach the QEMU child as fd 3+i (ExtraFiles
// layout) — registerTapFd returns the child-side number so the
// -netdev tap,fd=N arg lines up with the spawn's ExtraFiles order.
func qenetTap(c Conf, nm, id string, vid int) string {
	if c["_run"] != "1" {
		// A tap fd is execution state: requesting one allocates host TAP
		// plumbing, and the real path may even auto-provision the managed
		// network. Plan mode therefore emits the same fd numbering QEMU
		// would receive without contacting the qenet agent. The printed
		// invocation is a plan, not an executable command with live fds.
		n := 0
		for c["_tapplan_"+strconv.Itoa(n)] != "" {
			n++
		}
		c["_tapplan_"+strconv.Itoa(n)] = "1"
		return "tap,fd=" + strconv.Itoa(3+n) + ",id=" + id
	}
	tap := func() (int, error) {
		if vid > 0 {
			return qelib.NetTapFdVlan(nm, vid)
		}
		return qelib.NetTapFd(nm)
	}
	fd, err := tap()
	if err != nil {
		// Auto-provision: `quickemu-net create` is idempotent — a
		// missing agent gets spawned once, then retried.
		if tool, terr := qelib.FindTool("quickemu-net"); terr == nil {
			if out, cerr := exec.Command(tool, "create", nm, "--no-dhcp").CombinedOutput(); cerr == nil {
				fd, err = tap()
				_ = out
			}
		}
	}
	if err != nil {
		fmt.Printf("ERROR! managed net '%s': %v — is `quickemu-net create %s` up?\n", nm, err, nm)
		os.Exit(1)
	}
	// 3+n: index into the ExtraFiles slice runQEMU will pass — the
	// registration order fixes both the stored fd and the arg number.
	n := 0
	for c["_tapfd_"+strconv.Itoa(n)] != "" {
		n++
	}
	c["_tapfd_"+strconv.Itoa(n)] = fmt.Sprint(fd)
	return "tap,fd=" + strconv.Itoa(3+n) + ",id=" + id
}

// vlanVid parses the conf `vlan=` key (1-4094); 0 = unset/invalid —
// range enforcement happens in validateConf, here we just consume.
func vlanVid(c Conf) int {
	v, _ := strconv.Atoi(c.get("vlan", ""))
	return v
}

// qenetArg splits a "name[:vid]" managed-net reference — the vid tail
// (1-4094, NET-07) tags the NIC into that 802.1Q VLAN on the managed
// bridge. A trailing colon-field that isn't a number stays part of
// the net name.
func qenetArg(s string) (string, int) {
	if i := strings.LastIndex(s, ":"); i > 0 {
		if v, err := strconv.Atoi(s[i+1:]); err == nil && v >= 1 && v <= 4094 {
			return s[:i], v
		}
	}
	return s, 0
}

// tapFds collects the fds recorded by qenetTap in registration order
// — the ExtraFiles slice for the spawn.
func tapFds(c Conf) []*os.File {
	var out []*os.File
	for n := 0; ; n++ {
		s := c["_tapfd_"+strconv.Itoa(n)]
		if s == "" {
			break
		}
		var fd int
		fmt.Sscan(s, &fd)
		out = append(out, os.NewFile(uintptr(fd), "qenet-tap"))
	}
	return out
}

func networkArgs(c Conf, t OsTuning) []string {
	// vm.sh network emit parity:
	//   network=""      -> user: -device D,netdev=nic[M] -netdev user,hostname=VM[fwd],id=nic
	//   network=none    -> -nic none
	//   network=restrict-> -device D,netdev=nic[M] -netdev user,hostname=VM,restrict=y,id=nic
	//   network=passt   -> -device D,netdev=nic[M] -netdev passt,id=nic
	//   network=<X>     -> bridge: -nic bridge,br=X,helper=<h>,model=D[M]
	// 'bridge' conf key overrides network (vm.sh line ~961).
	net := c.get("network", "")
	if b := c.get("bridge", ""); b != "" {
		net = b
	}
	// NET-07: vlan= only makes sense on a managed qenet — on any other
	// backend refuse outright rather than boot a half-configured VM.
	if c.get("vlan", "") != "" && !strings.HasPrefix(net, "qenet:") {
		fmt.Printf("ERROR! vlan=%s requires a managed network (network=\"qenet:<name>\")\n", c.get("vlan", ""))
		os.Exit(1)
	}
	vm := c["_vmname"]
	mac := ""
	if m := c.get("macaddr", c.get("mac_addr", "")); m != "" {
		if net == "none" {
			fmt.Printf(" - WARNING!  macaddr '%s' is ignored because networking is disabled.\n", m)
		} else {
			mac = ",mac=" + qemuOptEsc(m)
		}
	}
	// NET-08: ipv6="on" turns on slirp's IPv6 stack (fec0::/64 with
	// DHCPv6/SLAAC), ipv6_net overrides the built-in prefix. Scoped
	// to user/restrict — bridged and passt guests already inherit
	// the host's IPv6 reachability. Computed once: the primary NIC
	// and every user/restrict entry in extra_nics get the same
	// flags (secondary NICs don't take hostname/forwards).
	v6 := ""
	if confOn(c, "ipv6") {
		v6 = ",ipv6=on"
	}
	if p := c.get("ipv6_net", ""); p != "" {
		v6 += ",ipv6-net=" + qemuOptEsc(p)
		if !confOn(c, "ipv6") {
			fmt.Printf(" - WARNING! ipv6_net set without ipv6=on — enabling IPv6.\n")
			v6 = ",ipv6=on" + v6
		}
	}
	var a []string
	switch net {
	case "none":
		fmt.Printf(" - Network:  Disabled\n")
		a = []string{"-nic", "none"}
	case "restrict", "":
		// fwd is resolved in planPorts at the configure_ports position;
		// callers that skipped it (tests) get the lazy resolve here.
		if _, ok := c["_fwd"]; !ok {
			planPorts(c, t)
		}
		fwd := c["_fwd"]
		if net == "restrict" {
			fmt.Printf(" - Network:  Restricted (%s)\n", t.NetDevice)
		} else {
			fmt.Printf(" - Network:  User (%s)\n", t.NetDevice)
		}
		// hostname= conf key overrides the DHCP hostname slirp
		// advertises: provisioned guests want the profile identity, not
		// the <os>-<release>-<edition> VM name, or their in-guest
		// hostname ends up wrong for verify checks.
		if h := c.get("hostname", ""); h != "" {
			vm = h
		}
		a = []string{"-device", t.NetDevice + ",netdev=nic" + mac,
			"-netdev", "user,hostname=" + qemuOptEsc(vm) + v6 + fwd + ",id=nic"}
	case "passt":
		fmt.Printf(" - Network:  passt (%s)\n", t.NetDevice)
		if v := qemuVersionShort(c.get("arch", "x86_64")); v >= 0 && v < 101 {
			fmt.Printf("ERROR! 'passt' networking requires QEMU 10.1 or newer.\n")
			os.Exit(1)
		}
		a = []string{"-device", t.NetDevice + ",netdev=nic" + mac,
			"-netdev", "passt,id=nic"}
	default:
		if nm, ok := strings.CutPrefix(net, "qenet:"); ok && nm != "" {
			// NET-02/03: managed net — tap fd from the qenet agent.
			// NET-07: qenet:<name>:<vid> or vlan=<vid> tags the NIC.
			nm, vid := qenetArg(nm)
			if vid == 0 {
				vid = vlanVid(c)
			}
			if vid > 0 {
				fmt.Printf(" - Network:  managed '%s' vlan %d (%s)\n", nm, vid, t.NetDevice)
			} else {
				fmt.Printf(" - Network:  managed '%s' (%s)\n", nm, t.NetDevice)
			}
			a = []string{"-device", t.NetDevice + ",netdev=nic" + mac,
				"-netdev", qenetTap(c, nm, "nic", vid)}
			break
		}
		if seg, ok := strings.CutPrefix(net, "internal:"); ok && seg != "" {
			// NET-04: QEMU's socket,mcast backend gives VMs on the same
			// multicast group a shared L2 segment — no host address, no
			// uplink, no root needed. Same segment name → same group.
			fmt.Printf(" - Network:  Internal '%s' (%s) — no DHCP, set IPs manually\n", seg, t.NetDevice)
			a = []string{"-device", t.NetDevice + ",netdev=nic" + mac,
				"-netdev", "socket,id=nic," + internalMcast(seg)}
			break
		}
		// bridge mode: network value IS the interface name
		fmt.Printf(" - Network:  Bridged (%s)\n", net)
		helper, _ := exec.LookPath("qemu-bridge-helper")
		a = []string{"-nic", "bridge,br=" + qemuOptEsc(net) + ",helper=" + helper + ",model=" + t.NetDevice + mac}
	}

	// Secondary NICs (vm.sh extra_nics): user|restrict|passt|bridge:<iface>,
	// optional parallel extra_macs[i] — one netdev id nicN per entry.
	macs := confList(c, "extra_macs")
	for i, en := range confList(c, "extra_nics") {
		if en == "" {
			continue
		}
		emac := ""
		if i < len(macs) && macs[i] != "" {
			emac = ",mac=" + qemuOptEsc(macs[i])
		}
		switch {
		case strings.HasPrefix(en, "bridge:"):
			iface := strings.TrimPrefix(en, "bridge:")
			fmt.Printf(" - Network:  Bridged NIC%d (%s)\n", i, iface)
			helper, _ := exec.LookPath("qemu-bridge-helper")
			a = append(a, "-nic", "bridge,br="+qemuOptEsc(iface)+",helper="+helper+",model="+t.NetDevice+emac)
		case strings.HasPrefix(en, "qenet:"):
			id := fmt.Sprintf("nic%d", i)
			nm, vid := qenetArg(strings.TrimPrefix(en, "qenet:"))
			if vid > 0 {
				fmt.Printf(" - Network:  managed NIC%d '%s' vlan %d (%s)\n", i, nm, vid, t.NetDevice)
			} else {
				fmt.Printf(" - Network:  managed NIC%d '%s' (%s)\n", i, nm, t.NetDevice)
			}
			a = append(a, "-device", t.NetDevice+",netdev="+id+emac,
				"-netdev", qenetTap(c, nm, id, vid))
		case strings.HasPrefix(en, "internal:"):
			id := fmt.Sprintf("nic%d", i)
			seg := strings.TrimPrefix(en, "internal:")
			fmt.Printf(" - Network:  Internal NIC%d '%s' (%s) — no DHCP\n", i, seg, t.NetDevice)
			a = append(a, "-device", t.NetDevice+",netdev="+id+emac,
				"-netdev", "socket,id="+id+","+internalMcast(seg))
		case en == "user" || en == "restrict" || en == "passt":
			id := fmt.Sprintf("nic%d", i)
			fmt.Printf(" - Network:  %s NIC%d (%s)\n", en, i, t.NetDevice)
			// slirp backends take the ipv6 flags; passt inherits the
			// host's IPv6. 'restrict' is not a netdev type — QEMU
			// wants user,restrict=y (a bare '-netdev restrict' is
			// rejected outright).
			nv := en + ",id=" + id
			if en == "restrict" {
				nv = "user,restrict=y" + v6 + ",id=" + id
			} else if en == "user" {
				nv = "user" + v6 + ",id=" + id
			}
			a = append(a, "-device", t.NetDevice+",netdev="+id+emac,
				"-netdev", nv)
		default:
			fmt.Printf(" - WARNING! extra_nics[%d] '%s' unknown (user|restrict|bridge:<iface>); skipping.\n", i, en)
		}
	}
	// virtio-net multiqueue: mq=N|auto appends mq=on,vectors=2N+2 to
	// every virtio-net -device (clamped to vCPUs inside mqQueues).
	a = mqApply(a, mqQueues(c, c.get("guest_os", "")), c.get("mq", ""))
	return a
}

// internalMcast maps a segment name to a deterministic multicast
// group "239.192.<a>.<b>:<port>" — same name lands every VM on the
// same L2 segment (NET-04). 239.192.0.0/14 is the IANA
// organization-local scope, meant for exactly this private use; the
// port stays inside the dynamic range. FNV-1a, pure, unit-tested.
func internalMcast(seg string) string {
	h := uint32(2166136261)
	for i := 0; i < len(seg); i++ {
		h = (h ^ uint32(seg[i])) * 16777619
	}
	return fmt.Sprintf("mcast=239.192.%d.%d:%d",
		(h>>8)&0xff, h&0xff, 49152+(h>>16)&0x3fff)
}

// confList parses a bash/TOML array conf value: `("a" "b")`, `[a,b]`
// flattened upstream, or a plain space-separated list.
func confList(c Conf, key string) []string {
	v := strings.TrimSpace(c.get(key, ""))
	if v == "" {
		return nil
	}
	v = strings.TrimPrefix(v, "(")
	v = strings.TrimSuffix(v, ")")
	var out []string
	for _, f := range strings.Fields(v) {
		if f = strings.Trim(f, `"'`); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// qemuVersionShort: QEMU_VER_SHORT parity — major and minor digits
// concatenated, patch dropped (6.0 → 60, 6.5 → 65, 10.1 → 101).
// Unresolvable binary → -1 so version gates stay permissive.
func qemuVersionShort(arch string) int {
	qemu, err := exec.LookPath("qemu-system-" + arch)
	if err != nil {
		return -1
	}
	out, _ := execCommand(qemu, "--version").Output()
	for _, f := range strings.Fields(string(out)) {
		parts := strings.SplitN(f, ".", 3)
		if len(parts) >= 2 && parts[0] != "" && parts[0][0] >= '0' && parts[0][0] <= '9' {
			v, err := strconv.Atoi(parts[0] + parts[1])
			if err == nil {
				return v
			}
		}
	}
	return -1
}

// var seam: tests stub net.Listen to reserve/free without
// touching real sockets.
var netListen = net.Listen

// firstFreePort returns p if set, else picks the first free TCP port
// in [lo,hi]. Direct unit callers keep the historical reserving
// behavior; production launch paths use firstFreePortMode with _run.
func firstFreePort(p string, lo, hi int, vmname string) string {
	return firstFreePortMode(p, lo, hi, vmname, true)
}

// firstFreePortMode implements the ssh/SPICE get_port parity. Run mode
// takes the registry lock, skips reservations owned by live VMs and
// records its own so concurrent instances cannot double-allocate.
// Plan mode makes the same point-in-time choice without creating or
// mutating the registry (QE-021).
func firstFreePortMode(p string, lo, hi int, vmname string, reserve bool, plan ...Conf) string {
	if p != "" {
		return p
	}
	var planConf Conf
	if len(plan) > 0 {
		planConf = plan[0]
	}
	if !reserve {
		rs := qelib.ReadPortRanges(portRegistry())
		for port := lo; port <= hi; port++ {
			if qelib.PortInRanges(rs, port) || registryTakenReadOnly(portRegistry(), port) || planPortClaimed(planConf, port) ||
				qelib.TCPPortConnectBusy(port) {
				continue
			}
			ln, err := netListen("tcp", fmt.Sprintf(":%d", port))
			if err == nil {
				ln.Close()
				claimPlanPort(planConf, port)
				return fmt.Sprint(port)
			}
		}
	} else {
		if !portRegistryLock() {
			fmt.Fprintln(os.Stderr, "ERROR! Could not acquire the port allocation lock.")
			return ""
		}
		defer portRegistryUnlock()
		rs := qelib.ReadPortRanges(portRegistry())
		for port := lo; port <= hi; port++ {
			if qelib.PortInRanges(rs, port) || portRegistryTaken(port) || qelib.TCPPortConnectBusy(port) {
				continue
			}
			ln, err := netListen("tcp", fmt.Sprintf(":%d", port))
			if err == nil {
				ln.Close()
				portRegistryReserve(port, os.Getpid(), "", vmname)
				return fmt.Sprint(port)
			}
		}
	}
	fmt.Fprintf(os.Stderr, "ERROR! No free host port in range %d-%d.\n", lo, hi)
	return ""
}

// title: Bash ${var^} — capitalize the first letter (guest names in
// the BOOT status line).
func title(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
