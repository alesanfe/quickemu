package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// actIgnoreMSRsAlways: ignore_msrs_always — persist kvm ignore_msrs=Y
// via /etc/modprobe.d and rebuild initramfs (update-initramfs or
// mkinitcpio). Requires sudo, same as Bash.
func actIgnoreMSRsAlways() int {
	if !qelib.FileExists("/etc/modprobe.d") {
		fmt.Fprintln(os.Stderr, "ERROR! /etc/modprobe.d was not found, I don't know how to configure this system.")
		return 1
	}
	if b, err := os.ReadFile("/etc/modprobe.d/kvm-quickemu.conf"); err == nil && strings.Contains(string(b), "ignore_msrs=Y") {
		return 0 // already enabled (initramfs rebuilt previously)
	}
	sh := execCommand("sudo", "tee", "/etc/modprobe.d/kvm-quickemu.conf")
	sh.Stdin = strings.NewReader("options kvm ignore_msrs=Y\n")
	sh.Stdout, sh.Stderr = os.Stdout, os.Stderr
	if err := sh.Run(); err != nil {
		return 1
	}
	switch {
	case toolExists("update-initramfs"):
		return rc(execCommand("sudo", "update-initramfs", "-k", "all", "-u").Run())
	case toolExists("mkinitcpio"):
		return rc(execCommand("sudo", "mkinitcpio", "-P").Run())
	default:
		fmt.Fprintln(os.Stderr, "ERROR! User does not have update-initramfs or mkinitcpio installed, please find out respective utility to update/regenrate intiramfs.")
		fmt.Fprintln(os.Stderr, "Run respective command for rebuilding initramfs: 'sudo update-initramfs -k all -u'(debian) or 'sudo mkinitcpio -P'(arch)")
		return 1
	}
}

func toolExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// vmVerifyInvariants: lifecycle.sh parity — a state claims only what's
// true: running/paused need pidfile+runtime.json; stopped/archived
// must not have a stale pidfile.
func vmVerifyInvariants() bool {
	st, _ := state()
	dir, name := vmdir(), vmname()
	pf := filepath.Join(dir, name+".pid")
	rt := filepath.Join(dir, name+".runtime.json")
	switch st {
	case "running", "paused":
		if !qelib.FileExists(pf) {
			fmt.Fprintf(os.Stderr, "INVARIANT: %s without pidfile\n", st)
			return false
		}
		if !qelib.FileExists(rt) {
			fmt.Fprintf(os.Stderr, "INVARIANT: %s without runtime.json\n", st)
			return false
		}
	case "stopped", "archived":
		if qelib.FileExists(pf) {
			fmt.Fprintf(os.Stderr, "INVARIANT: %s with stale pidfile\n", st)
			return false
		}
	}
	return true
}

// qeDoctor: doctor.sh parity — diagnoses stale/corrupt runtime state;
// fix==true repairs what's safe (never touches disks or the conf).
// Returns the findings; the caller decides text lines vs envelope.
func qeDoctor(fix bool) []string {
	vmVerifyInvariants()
	findings := []string{}
	dir, name := vmdir(), vmname()

	findings = append(findings, doctorRuntime(filepath.Join(dir, name+".runtime.json"), fix)...)
	live, pidFindings := doctorPidfile(filepath.Join(dir, name+".pid"), dir, name, fix)
	findings = append(findings, pidFindings...)
	findings = append(findings, doctorLocks(dir, name, fix)...)
	findings = append(findings, doctorSockets(dir, name, live, fix)...)
	findings = append(findings, doctorEventLog(filepath.Join(dir, name+".events.jsonl"), fix)...)
	findings = append(findings, doctorOrphanOps(dir, fix)...)
	return findings
}

// doctorRuntime: a runtime.json without schemaVersion is corrupt
// (interrupted write); fix removes it so state() re-derives.
func doctorRuntime(rt string, fix bool) []string {
	var findings []string
	if b, err := os.ReadFile(rt); err == nil && !strings.Contains(string(b), `"schemaVersion"`) {
		findings = append(findings, "runtime-corrupt:"+rt)
		if fix {
			os.Remove(rt)
			findings = append(findings, "fixed:removed-corrupt-runtime")
		}
	}
	return findings
}

// doctorPidfile: reports whether the pidfile names a live process;
// a stale pid is a finding and fix also drops the .paused marker the
// dead VM can no longer honour.
func doctorPidfile(pf, dir, name string, fix bool) (bool, []string) {
	var findings []string
	live := false
	if b, err := os.ReadFile(pf); err == nil {
		p := strings.TrimSpace(string(b))
		if n, err := strconv.Atoi(p); err == nil && alive(n) {
			live = true
		} else if p != "" {
			findings = append(findings, "stale-pidfile:"+p)
			if fix {
				os.Remove(pf)
				os.Remove(filepath.Join(dir, name+".paused"))
				findings = append(findings, "fixed:removed-stale-pid")
			}
		}
	}
	return live, findings
}

// doctorLocks: lock dirs owned by dead processes are reclaimed by fix.
func doctorLocks(dir, name string, fix bool) []string {
	var findings []string
	lockPaths := []string{filepath.Join(dir, name+".lock")}
	// Literal path, not a glob: a vm name may legitimately contain
	// glob metacharacters — treating it as a pattern would sweep a
	// sibling VM's lock dir.
	if ents, _ := os.ReadDir(filepath.Join(dir, name+".lock.shared")); len(ents) > 0 {
		for _, e := range ents {
			lockPaths = append(lockPaths, filepath.Join(dir, name+".lock.shared", e.Name()))
		}
	}
	for _, l := range lockPaths {
		st, err := os.Stat(l)
		if err != nil || !st.IsDir() {
			continue
		}
		lp := ""
		if b, err := os.ReadFile(filepath.Join(l, "pid")); err == nil {
			lp = strings.TrimSpace(string(b))
		} else {
			lp = filepath.Base(l)
		}
		if n, err := strconv.Atoi(lp); err == nil && !alive(n) {
			findings = append(findings, "stale-lock:"+l)
			if fix {
				os.RemoveAll(l)
				findings = append(findings, "fixed:reclaimed-lock")
			}
		}
	}
	return findings
}

// doctorSockets: monitor/qmp/*.socket files are stale when no live
// pidfile exists; fix removes them so reconnects re-create cleanly.
// Both layouts count: legacy <vm>*.socket and the .s/<kind> dir.
func doctorSockets(dir, name string, live, fix bool) []string {
	var findings []string
	var socks []string
	if ents, _ := os.ReadDir(dir); len(ents) > 0 {
		for _, e := range ents {
			// Literal prefix/exact matching — see lock.shared note.
			if strings.HasPrefix(e.Name(), name) && strings.HasSuffix(e.Name(), ".socket") ||
				e.Name() == name+".monitor" || e.Name() == name+".qmp" {
				socks = append(socks, filepath.Join(dir, e.Name()))
			}
		}
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, qelib.SockSubdir)); len(ents) > 0 {
		for _, e := range ents {
			socks = append(socks, filepath.Join(dir, qelib.SockSubdir, e.Name()))
		}
	}
	for _, s := range socks {
		st, err := os.Stat(s)
		if err != nil || st.Mode()&os.ModeSocket == 0 {
			continue
		}
		if !live {
			findings = append(findings, "stale-socket:"+s)
			if fix {
				os.Remove(s)
				findings = append(findings, "fixed:removed-socket")
			}
		}
	}
	return findings
}

// doctorEventLog: any line starting with '{' that is not valid JSON is
// a mid-write fragment (or a pre-fix glued hybrid) — scan the whole
// file, not just the tail: an append between the crash and the doctor
// run moves the fragment off the last line. Fix drops only the
// malformed lines, preserving valid records.
func doctorEventLog(ev string, fix bool) []string {
	var findings []string
	if b, err := os.ReadFile(ev); err == nil && len(b) > 0 {
		lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		bad := map[int]bool{}
		for i, l := range lines {
			t := strings.TrimSpace(l)
			if !strings.HasPrefix(t, "{") {
				continue
			}
			var v any
			if json.Unmarshal([]byte(t), &v) != nil {
				bad[i] = true
			}
		}
		if len(bad) > 0 {
			findings = append(findings, "event-truncated:"+ev)
			if fix {
				keep := make([]string, 0, len(lines))
				for i, l := range lines {
					if !bad[i] {
						keep = append(keep, l)
					}
				}
				rest := strings.Join(keep, "\n")
				if rest != "" {
					rest += "\n"
				}
				if os.WriteFile(ev, []byte(rest), 0644) == nil {
					findings = append(findings, "fixed:dropped-truncated-event")
				}
			}
		}
	}
	return findings
}

// doctorOrphanOps: queued/running ops whose worker died are orphans;
// fix marks them interrupted (never deletes the journal entry).
func doctorOrphanOps(dir string, fix bool) []string {
	var findings []string
	for _, op := range func() []string {
		m, _ := filepath.Glob(filepath.Join(dir, "ops", "*.json"))
		return m
	}() {
		b, err := os.ReadFile(op)
		if err != nil {
			continue
		}
		var o struct {
			State     string `json:"state"`
			WorkerPid int    `json:"workerPid"`
		}
		if json.Unmarshal(b, &o) != nil ||
			(o.State != "queued" && o.State != "running") ||
			(o.WorkerPid > 0 && alive(o.WorkerPid)) {
			continue
		}
		findings = append(findings, "orphan-operation:"+op)
		if fix {
			s := stateRe.ReplaceAllString(string(b), `"state":"interrupted"`)
			if os.WriteFile(op, []byte(s), 0644) == nil {
				findings = append(findings, "fixed:marked-interrupted")
			}
		}
	}
	return findings
}

// actDoctor: doctor_vm parity — findings first, then the config vs
// host capabilities report. JSON mode emits a single vm.doctor
// envelope carrying both (findings structured, report as text).
func actDoctor() int {
	findings := qeDoctor(cli.doctorFix)
	if cli.outFmt == "json" {
		report, _ := captureStdout(func() int { return doctorReport() })
		emitOK("vm.doctor", map[string]any{"vm": vmname(), "fix": cli.doctorFix,
			"findings": findings, "report": strings.TrimSpace(report)})
		return 0
	}
	if len(findings) == 0 {
		fmt.Println(" - " + vmname() + ": healthy.")
	}
	for _, f := range findings {
		fmt.Println(" - " + f)
	}
	return doctorReport()
}

// doctorReport: the capability half of doctor — prints "o/x" lines.
func doctorReport() int {
	conf := confKV()
	issues := 0
	fmt.Println("Checking " + vmname() + " against host capabilities:")
	issues += checkKVM()
	qemu := "qemu-system-x86_64"
	if a := conf["arch"]; a != "" {
		qemu = "qemu-system-" + a
	} else if runtime.GOARCH == "arm64" {
		qemu = "qemu-system-aarch64"
	}
	if _, err := exec.LookPath(qemu); err != nil {
		fmt.Println(" x QEMU: " + qemu + " not executable")
		issues++
	}
	if d := conf["disk_img"]; d != "" && !qelib.FileExists(d) {
		fmt.Printf(" x Disk: %s missing (will be created, %s)\n", d, conf["disk_size"])
	}
	if i := conf["iso"]; i != "" && !qelib.FileExists(i) {
		fmt.Println(" x ISO:  " + i + " missing")
		issues++
	}
	issues += checkFirmware(conf, qemu)
	issues += checkRAM(conf)
	issues += checkTPM(conf)
	issues += checkBridge(conf)
	if issues == 0 {
		fmt.Println(" - No problems detected.")
	} else {
		fmt.Printf(" - %d issue(s) found.\n", issues)
	}
	return 0
}

// checkKVM: macOS accelerates via HVF; elsewhere /dev/kvm must be
// *writable* ([ -w /dev/kvm ]) — an existing but inaccessible device
// still forces TCG.
func checkKVM() int {
	if runtime.GOOS == "darwin" {
		fmt.Println(" o Host: macOS (HVF acceleration)")
		return 0
	}
	if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err == nil {
		f.Close()
		fmt.Println(" o KVM:  /dev/kvm available")
		return 0
	}
	fmt.Println(" x KVM:  /dev/kvm not writable, VM will use slow TCG emulation")
	return 1
}

// checkFirmware: ls OVMF*/AAVMF* || command -v "${QEMU}" — Bash also
// passes the check when the QEMU binary itself is on PATH (system
// firmware lookup happens at launch).
func checkFirmware(conf map[string]string, qemu string) int {
	if !strings.Contains(conf["boot"], "efi") {
		return 0
	}
	found := false
	for _, g := range []string{"OVMF_CODE*.fd", "AAVMF*.fd"} {
		if m, _ := filepath.Glob(filepath.Join(vmdir(), g)); len(m) > 0 {
			found = true
		}
	}
	if found {
		fmt.Println(" o EFI:  firmware files present")
		return 0
	}
	if _, err := exec.LookPath(qemu); err == nil {
		fmt.Println(" o EFI:  firmware files present")
		return 0
	}
	fmt.Println(" x EFI:  no OVMF/AAVMF firmware found")
	return 1
}

// checkRAM: VM-requested vs host-free memory.
func checkRAM(conf map[string]string) int {
	ram := conf["ram"]
	if ram == "" {
		return 0
	}
	want := memMB(ram)
	if want <= 0 {
		return 0
	}
	if free := hostFreeMemMB(); free > 0 && want*1024 > free*1024 {
		fmt.Printf(" x RAM:  VM wants %s but only %dM available\n", ram, free)
		return 1
	}
	fmt.Printf(" o RAM:  %s requested (%dM free)\n", ram, hostFreeMemMB())
	return 0
}

// checkTPM: tpm=on needs swtpm on PATH.
func checkTPM(conf map[string]string) int {
	if conf["tpm"] != "on" {
		return 0
	}
	if _, err := exec.LookPath("swtpm"); err != nil {
		fmt.Println(" x TPM:  tpm=on but swtpm not installed")
		return 1
	}
	return 0
}

// checkBridge: non-virtual networks must exist as host interfaces.
func checkBridge(conf map[string]string) int {
	switch conf["network"] {
	case "", "none", "restrict", "passt", "slirp":
		return 0
	}
	if _, err := os.Stat("/sys/class/net/" + conf["network"]); err == nil {
		fmt.Println(" o NET:  bridge " + conf["network"] + " up")
		return 0
	}
	fmt.Println(" x NET:  bridge interface " + conf["network"] + " does not exist")
	return 1
}
