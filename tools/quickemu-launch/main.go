// quickemu-launch: generate the qemu-system command line from a .conf.
// Migrates the arg-building core of launch.sh — reads the VM config and
// emits the exact QEMU invocation. Launch itself stays Bash-spawned.
package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/alesanfe/quickemu/tools/qelib"
)

type Conf map[string]string

// joinConf resolves a conf-file value against the conf's directory.
// filepath.Join does NOT reset on an absolute second operand (unlike
// POSIX path resolution), so absolute values must be kept verbatim —
// a conf may point anywhere on the filesystem (disk_img="/tmp/...").
func joinConf(dir, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

// warnTelnetExposure flags telnet monitor/serial endpoints bound to a
// non-loopback address — the QEMU monitor has no authentication, so a
// network-reachable binding hands HMP control to the whole network.
// Only provably-loopback bindings stay silent (no DNS lookups here —
// resolving names would stall launch on unreachable resolvers).
func warnTelnetExposure(kind, host string) {
	if host == "" || host == "localhost" {
		return
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return
	}
	fmt.Fprintf(os.Stderr, "WARNING! %s telnet endpoint bound to %q — QEMU monitor is unauthenticated; prefer loopback or %s=socket.\n", kind, host, kind)
}

// launchPlan carries the per-invocation state through the phases —
// conf load → host resolve → configure → emit → launch. Fields fill in
// the same order vm_boot resolves them; the arg slices are configure_*
// outputs the emit phase appends in vm_boot order.
type launchPlan struct {
	confPath    string
	conf        Conf
	dir         string
	vmdir       string
	vmname      string
	osName      string
	arch        string
	runMode     bool
	accel       string
	hypervisor  string
	baseModel   string
	machine     string
	t           OsTuning
	cpuA        []string
	ramA        []string
	biosA       []string
	displayA    []string
	audioA      []string
	spiceA      []string
	shareA      []string
	memBackendA []string
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: quickemu-launch <conf> [--dry-run]")
		os.Exit(2)
	}
	// --reap <pid> <dir> <name>: detached cleanup watcher spawned by
	// runQEMU — the disowned `while kill -0` + vm_runtime_cleanup loop.
	if os.Args[1] == "--reap" && len(os.Args) >= 5 {
		pid := 0
		fmt.Sscanf(os.Args[2], "%d", &pid)
		if len(os.Args) >= 6 {
			fmt.Sscanf(os.Args[5], "%d", &launcherPid)
		}
		if len(os.Args) >= 7 {
			reaperConfPath = os.Args[6]
		}
		reapVM(pid, os.Args[3], os.Args[4])
		return
	}
	p := loadPlan()
	if p == nil {
		return // --validate already reported
	}
	// QE-438 hook_pre_start — fail-closed, and it must precede
	// configure(): companion daemons (swtpm/virtiofsd) spawn there,
	// so a hook abort afterwards would orphan them with no reaper to
	// clean up. Run mode only — plan/dry-run never fires hooks. The
	// error text carries the QE_NO_HOOKS escape hatch because this
	// hook can brick every launch of the VM until fixed.
	if p.runMode {
		if herr := qelib.RunHook(qelib.HookPreStart, p.conf["hook_pre_start"],
			p.vmname, p.vmdir, p.confPath, qelib.HookTimeout(p.conf["hook_timeout"])); herr != nil {
			fmt.Fprintf(os.Stderr, "ERROR! %v — launch aborted (bypass with "+qelib.HookEnvNoHooks+"=1 or fix the hook)\n", herr)
			os.Exit(1)
		}
	}
	p.resolveHost()
	p.configure()
	p.launch(p.emit())
}

// loadPlan: the conf-load phase — parse + presets, early param checks,
// --validate mode, VM-dir creation and PUBLIC resolution. Returns nil
// when the invocation was fully handled (validate printed its verdict).
