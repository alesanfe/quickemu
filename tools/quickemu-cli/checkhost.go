package main

// checkhost.go — QE-051/QE-053: compare host capabilities against a
// VM's requirements WITHOUT starting it. `--validate` checks conf
// syntax; `--check-host` answers the other question — "can THIS host
// run THIS VM as configured, and if not, why not?" Every row carries
// the reasoned detail/howto style of the Host Capability Report so
// QuickGUI can guide instead of greying out buttons.
//
// Architecture mirrors hostcaps: evalHostFit is a pure function of
// (conf, hostFacts) — the whole matrix is unit-testable without
// mocking the host. The action probes once, evaluates, emits.

import (
	"fmt"
	"os"
	"strconv"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// hostFitRow is one requirement verdict. Status vocabulary is closed:
// ok / warn / fail — the same severity ladder as doctor.
type hostFitRow struct {
	Requirement string `json:"requirement"`
	Status      string `json:"status"`
	Detail      string `json:"detail,omitempty"`
	HowTo       string `json:"howto,omitempty"`
}

// evalHostFit is the pure requirement matrix. conf keys absent mean
// "default" exactly as quickemu-launch resolves them (ram tiering is
// host-derived, so the check uses the conf value when present and
// skips the fit test when absent — the launcher will pick a tier the
// host provably satisfies).
func evalHostFit(conf map[string]string, f hostFacts) []hostFitRow {
	var rows []hostFitRow
	row := func(req, status, detail, howto string) {
		rows = append(rows, hostFitRow{Requirement: req, Status: status, Detail: detail, HowTo: howto})
	}

	// --- RAM fit ---
	if ram := conf["ram"]; ram != "" {
		mb := qelib.MemMB(ram)
		switch {
		case mb <= 0:
			row("ram", "warn", "ram="+ram+" does not parse as a size — the launcher will reject or misread it", "use values like 4G or 2048M")
		case f.memTotalKb > 0 && mb*1024 > f.memTotalKb:
			row("ram", "fail", fmt.Sprintf("ram=%s (%dM) exceeds TOTAL host memory (%dM) — cannot fit even on an idle host", ram, mb, f.memTotalKb/1024),
				"lower ram= in the conf")
		case f.memAvailKb > 0 && mb*1024 > f.memAvailKb:
			row("ram", "fail", fmt.Sprintf("ram=%s (%dM) exceeds available memory (%dM free) — launch would thrash the host", ram, mb, f.memAvailKb/1024),
				"lower ram= or free host memory first")
		default:
			row("ram", "ok", fmt.Sprintf("ram=%s fits (%dM available)", ram, f.memAvailKb/1024), "")
		}
		// Guest-OS minimums mirror the launcher's configure_ram gates.
		var osPretty string
		var minRAM int
		switch conf["guest_os"] {
		case "windows", "windows-server":
			osPretty, minRAM = "Windows", 4
		case "macos":
			osPretty, minRAM = "macOS", 8
		}
		if minRAM > 0 && mb > 0 && mb < minRAM*1024 {
			row("ram.minimum", "warn", fmt.Sprintf("%s guests need at least %dG — conf allocates %s", osPretty, minRAM, ram),
				fmt.Sprintf("raise to ram=%dG or more", minRAM))
		}
	}

	// --- vCPU fit ---
	if v := conf["cpu_cores"]; v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			switch {
			case f.cpuThreads > 0 && n > f.cpuThreads:
				row("cpu", "warn", fmt.Sprintf("cpu_cores=%d exceeds host logical CPUs (%d) — QEMU allows it but the scheduler will thrash", n, f.cpuThreads),
					"allocate at most the host's logical CPU count")
			case f.cpuThreads > 0 && n == f.cpuThreads:
				row("cpu", "warn", fmt.Sprintf("cpu_cores=%d consumes every host thread (%d) — the host itself will starve under guest load", n, f.cpuThreads),
					"leave at least one core for the host")
			default:
				row("cpu", "ok", fmt.Sprintf("cpu_cores=%d within host capacity (%d threads)", n, f.cpuThreads), "")
			}
		}
	}

	// --- Architecture fit (QE-048/456) ---
	guestArch := conf["arch"]
	if guestArch == "" {
		guestArch = "x86_64"
	}
	hostIsX86 := f.arch == "x86_64" || f.arch == "amd64"
	guestIsX86 := guestArch == "x86_64" || guestArch == "amd64"
	switch {
	case guestIsX86 == hostIsX86:
		row("arch", "ok", "guest arch matches host — hardware acceleration path available", "")
	case guestIsX86 && !f.qemuX86:
		row("arch", "fail", "x86_64 guest on non-x86 host requires qemu-system-x86_64", "install qemu-system-x86_64")
	case !guestIsX86 && !f.qemuArm:
		row("arch", "fail", "aarch64 guest on x86 host requires qemu-system-aarch64", "install qemu-system-aarch64")
	default:
		row("arch", "warn", "cross-architecture guest runs under TCG emulation — expect 5-20x slowdown, no KVM", "")
	}

	// --- Firmware / Secure Boot / TPM ---
	boot := conf["boot"]
	if boot == "efi" || boot == "uefi" || conf["secureboot"] == "true" {
		switch {
		case !f.ovmf && !f.aavmf:
			row("firmware", "fail", "EFI boot requested but no OVMF/AAVMF firmware found on the host",
				"install the ovmf (x86) or aavmf (arm64) package")
		case conf["secureboot"] == "true" && !f.ovmfSecboot && guestIsX86:
			row("firmware", "fail", "secureboot=true requires the secboot OVMF variant (OVMF_CODE.secboot.fd)",
				"install ovmf with secure-boot firmware images")
		default:
			row("firmware", "ok", "EFI firmware available", "")
		}
	}
	if conf["tpm"] == "true" && !f.swtpm {
		row("tpm", "fail", "tpm=true requires swtpm on the host", "install swtpm — required for Windows 11 guests")
	} else if conf["tpm"] == "true" {
		row("tpm", "ok", "swtpm present", "")
	}

	// --- Acceleration ---
	if hw, ok := evalFeatures(f)["hardwareAccel"]; ok && !hw.Available {
		row("acceleration", "warn", "no hardware acceleration usable — guest will run under TCG emulation",
			hw.HowTo)
	}

	// --- Shares (virtiofs/9p) ---
	hasShares := conf["shared_folder"] != "" || conf["share_dirs"] != "" ||
		conf["public_shared_folder"] != "" || conf["shares"] != ""
	if hasShares && !f.virtiofsd {
		row("shares", "warn", "folder sharing configured but virtiofsd is absent — the launcher will fall back to 9p/webdav where possible or skip the share",
			"install virtiofsd for the best-performing share backend")
	}

	// --- Display ---
	switch conf["display"] {
	case "spice":
		if !f.spicy && !f.remoteView {
			row("display", "warn", "display=spice but no SPICE viewer (spicy/remote-viewer) found — the VM runs but nothing can attach",
				"install spice-gtk / virt-viewer")
		}
	case "sdl", "gtk":
		if f.goos == "linux" && !f.x11 && !f.wayland {
			row("display", "fail", "display="+conf["display"]+" needs a graphical session but neither DISPLAY nor WAYLAND_DISPLAY is set",
				"use --display none/headless on headless hosts")
		}
	}

	// --- Network ---
	switch conf["network"] {
	case "bridge", "bridged":
		if !f.ipBin {
			row("network", "fail", "bridged networking requires the iproute2 ip binary", "install iproute2")
		} else if !f.devNetTun {
			row("network", "fail", "bridged networking requires /dev/net/tun", "load the tun module or check container permissions")
		} else {
			row("network", "warn", "bridged networking requires host bridge setup — verify the bridge exists before launch", "")
		}
	}

	// --- Hugepages ---
	if conf["hugepages"] == "true" {
		mb := qelib.MemMB(conf["ram"])
		switch {
		case !f.hugetlbfsMounted:
			row("hugepages", "fail", "hugepages=true but no hugetlbfs mount exists",
				"echo <count> | sudo tee /proc/sys/vm/nr_hugepages && sudo mkdir -p /dev/hugepages && sudo mount -t hugetlbfs none /dev/hugepages")
		case mb > 0 && f.hugepageSizeKb > 0:
			need := (mb*1024 + f.hugepageSizeKb - 1) / f.hugepageSizeKb
			if f.hugepagesFree < need {
				row("hugepages", "fail", fmt.Sprintf("need %d free hugepages for %s RAM but only %d are free", need, conf["ram"], f.hugepagesFree),
					fmt.Sprintf("echo %d | sudo tee /proc/sys/vm/nr_hugepages", need))
			} else {
				row("hugepages", "ok", fmt.Sprintf("%d/%d hugepages available for %s", f.hugepagesFree, need, conf["ram"]), "")
			}
		default:
			row("hugepages", "ok", "hugetlbfs mounted", "")
		}
	}

	// --- USB passthrough ---
	if conf["usb_devices"] != "" && f.usbDevices == 0 {
		row("usb", "warn", "usb_devices configured but the host exposes no USB device visibility (WSL/container?) — passthrough will fail or attach nothing",
			"verify usbipd or host USB access")
	}

	return rows
}

// actCheckHost is the `--vm x.conf --check-host` action: probe once,
// evaluate, emit. Human mode prints the same rows; JSON mode carries
// rows + a summary with a runnable verdict (no fail rows).
func actCheckHost() int {
	if _, err := os.Stat(cli.vmConf); err != nil {
		if cli.outFmt == "json" {
			emitFail("vm.host-check", "not_found", cli.vmConf+" not found.")
		} else {
			fmt.Fprintf(os.Stderr, "ERROR! %s not found.\n", cli.vmConf)
		}
		return 1
	}
	rows := evalHostFit(confKV(), probeHost())
	var fails, warns int
	for _, r := range rows {
		switch r.Status {
		case "fail":
			fails++
		case "warn":
			warns++
		}
	}
	runnable := fails == 0
	if cli.outFmt == "json" {
		emitOK("vm.host-check", map[string]any{
			"conf":     cli.vmConf,
			"runnable": runnable,
			"summary":  map[string]any{"ok": len(rows) - fails - warns, "warn": warns, "fail": fails},
			"checks":   rows,
		})
	} else {
		fmt.Printf("Host-fit check for %s:\n", cli.vmConf)
		for _, r := range rows {
			mark := map[string]string{"ok": " ✓", "warn": " !", "fail": " ✗"}[r.Status]
			fmt.Printf("  %s %-14s %s\n", mark, r.Requirement, r.Detail)
			if r.HowTo != "" {
				fmt.Printf("      → %s\n", r.HowTo)
			}
		}
		if runnable {
			fmt.Printf("Host-fit: runnable (%d warnings)\n", warns)
		} else {
			fmt.Printf("Host-fit: NOT runnable as configured — %d blocking requirement(s)\n", fails)
		}
	}
	if runnable {
		return 0
	}
	return 1
}
