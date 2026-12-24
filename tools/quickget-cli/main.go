// quickget-cli: the `quickget` entry point in Go — replaces
// bin/quickget + lib/quickget/cli/*. Parses the same flag surface and
// dispatches to the Go backend tools (quickget-catalog for catalog
// queries, quickget-vm for fetch/config). Zero Bash delegation.
package main

import (
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"os"
	"strings"
)

var (
	arch = hostArch()
	// MINIMUM_TRUST env seeds the trust gate. Fail-closed default:
	// unset/invalid env → D, so trust E (the source could not even be
	// graded) needs an explicit --minimum-trust E opt-in. Diverges
	// from Bash's permissive ${MINIMUM_TRUST:-E} on purpose.
	minTrust          = trustDefault(os.Getenv("MINIMUM_TRUST"))
	insecure          = false
	cloudInit         = false
	unattended        = false
	disableUnattended = false
	checkAllArc       = false
	// Download-store toggles forwarded to quickget-vm get: --cache
	// routes through the shared LRU dl cache, --offline serves cache
	// hits only, --overlay sends qcow2s to the shared base cache.
	cacheGet   = false
	offlineGet = false
	overlayGet = false
	// profile: QE-110 installation-profile registration — forwarded to
	// quickget-vm, which writes profile="x" into the generated conf.
	profile = ""
)

var _ = globDir // retained for future use
func usage() {
	// help_message parity: ASCII banner + flag reference + the
	// supported-OS list wrapped at 80 columns.
	curlVer := ""
	if out, err := execCommand("curl", "--version").Output(); err == nil {
		if f := strings.Fields(strings.SplitN(string(out), "\n", 2)[0]); len(f) > 1 {
			curlVer = f[1]
		}
	}
	fmt.Printf(`
             _      _              _
  __ _ _   _(_) ___| | ____ _  ___| |_
 / _`+"`"+` | | | | |/ __| |/ / _`+"`"+` |/ _ \ __|
| (_| | |_| | | (__|   < (_| |  __/ |_
 \__, |\__,_|_|\___|_|\_\__, |\___|\__|
    |_|                 |___/ v%s, using curl %s
--------------------------------------------------------------------------------
 Project - https://github.com/quickemu-project/quickemu
 Discord - https://wimpysworld.io/discord
--------------------------------------------------------------------------------

Usage:
  quickget <os> <release> [edition]
  quickget ubuntu 22.04

Advanced usage:
  quickget <arg> [path] <os> [release] [edition]
  quickget --download ubuntu 22.04

Arguments:
   --arch           <arch>                    : Set architecture (arm64, aarch64, amd64, x86_64)
   --download       <os> <release> [edition]  : Download image; no VM configuration
   --create-config  <os> [path/url] [flags]   : Create VM config for an OS image
   --insecure                                 : Skip SSL certificate verification (or set QUICKGET_INSECURE=1)
   --cloud-init                               : Generate a NoCloud seed.iso for the downloaded VM
   --profile        <name>                    : Record the hardware profile the VM is installed with
   --unattended                               : Configure unattended install (ubuntu-server)
   --update        <os>                        : Show newest upstream release vs local VMs
   --open-homepage  <os>                      : Open homepage for the OS
   --show           [os]                      : Show OS information
   --version                                  : Show version
   --help                                     : Show this help message
------------------------------------ Flags -------------------------------------
--create-config:
  --disable-unattended                        : Force quickget not to set up an unattended installation
-------------------------- For testing & development ---------------------------
   --minimum-trust  <A+/A-E>                  : Require minimum download source trust (default: D)
   --url            [os] [release] [edition]  : Show image URL(s)
   --check          [os] [release] [edition]  : Check image URL(s)
   --check-json     [os] [release] [edition]  : Check image URL(s), v1 JSON envelope
   --check-artifact [os] [release] [edition]  : Check + verify image magic bytes
   --check-all-arch [os] [release] [edition]  : Check downloads for all architectures (amd64 and arm64)
   --list                                     : List all supported systems
   --list-csv                                 : List everything in csv format
   --list-json                                : List everything in json format
   macos-support  [release]                   : Live macOS provider support matrix (recovery links + golden images)
--------------------------------------------------------------------------------

Supported Operating Systems:

`, qelib.QEVersion, curlVer)
	var names []string
	for _, e := range loadCatalog() {
		names = append(names, e.OS)
	}
	fmt.Println(wrapCols(strings.Join(names, " "), 80))
}

func main() {
	op, pos := parseArgs()
	_ = insecure // consumed by quickget-vm via env when needed
	if insecure {
		os.Setenv("QUICKGET_INSECURE", "1")
	}
	var osName, release, edition string
	if len(pos) > 0 {
		osName = strings.ToLower(pos[0])
	}
	if len(pos) > 1 {
		release = pos[1]
	}
	if osName != "" {
		release = resolveLatest(osName, release)
	}
	if len(pos) > 2 {
		edition = strings.Join(pos[2:], " ")
	}
	// os_supported gate (main.sh:194): any positional OS is validated
	// before dispatch. --create-config positionals are vm-path+input
	// and chunkcheck's is a vmdir — neither is an OS, so exempt.
	// checkjson is exempt too: actCheckJSON codes unknown OSes as
	// {status:error} rows inside the envelope — prose here would break
	// the machine-readable contract the GUI parses fail-closed.
	if osName != "" && !osGateExempt(op) && !validateOS(osName) {
		os.Exit(1)
	}
	os.Exit(dispatchOp(op, osName, release, edition, pos))
}

// opFlags maps each operation flag to its dispatch op name.
var opFlags = map[string]string{
	"--download":            "download",
	"-download":             "download",
	"--create-config":       "config",
	"-create-config":        "config",
	"--url":                 "url",
	"-url":                  "url",
	"--check":               "check",
	"-check":                "check",
	"--check-json":          "checkjson",
	"-checkjson":            "checkjson",
	"--check-artifact":      "checkartifact",
	"-check-artifact":       "checkartifact",
	"--check-artifact-json": "checkartifactjson",
	"-check-artifact-json":  "checkartifactjson",
	"--variants":            "variants",
	"-variants":             "variants",
	"--show":                "show",
	"-show":                 "show",
	"--open-homepage":       "homepage",
	"-open-homepage":        "homepage",
	"--update":              "update",
	"-update":               "update",
	"--chunkcheck":          "chunkcheck",
	"-chunkcheck":           "chunkcheck",
	"chunkcheck":            "chunkcheck",
	"macos-support":         "macos-support",
	"macos_support":         "macos-support",
	"vom-shots":             "vom-shots",
	"vom_shots":             "vom-shots",
	"vom-capture":           "vom-capture",
	"vom_capture":           "vom-capture",
	"vom-probe":             "vom-probe",
	"vom_probe":             "vom-probe",
}

// listActions maps --list* flags to their terminal actions.
var listActions = map[string]func() int{
	"--list":      actList,
	"-list":       actList,
	"--list-csv":  actListCSV,
	"-list-csv":   actListCSV,
	"list":        actListCSV,
	"list_csv":    actListCSV,
	"--list-json": actListJSON,
	"-list-json":  actListJSON,
	"list_json":   actListJSON,
}

// boolFlags maps simple toggles to the globals they set.
var boolFlags = map[string]*bool{
	"--insecure":           &insecure,
	"-insecure":            &insecure,
	"--cloud-init":         &cloudInit,
	"-cloud-init":          &cloudInit,
	"--unattended":         &unattended,
	"-unattended":          &unattended,
	"--disable-unattended": &disableUnattended,
	"-disable-unattended":  &disableUnattended,
	"--cache":              &cacheGet,
	"-cache":               &cacheGet,
	"--offline":            &offlineGet,
	"-offline":             &offlineGet,
	"--overlay":            &overlayGet,
	"-overlay":             &overlayGet,
}

func parseArgs() (string, []string) {
	args := os.Args[1:]
	var op string
	var pos []string
	i := 0
	// --arch may precede the operation (Bash parses it first).
	for i < len(args) {
		a := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch a {
		case "--version", "-version":
			// QE-011 unified version exposure: bare string stays for
			// scripts; `--format json` (either spelling) emits the v1
			// envelope — same shape as quickemu --version.
			if versionJSONRequested(os.Args[1:]) {
				qelib.EmitOK("quickget.version", "quickget/"+qelib.QEVersion,
					map[string]any{
						"tool":          "quickget",
						"version":       qelib.QEVersion,
						"schemaVersion": 1,
					})
			} else {
				fmt.Println(qelib.QEVersion)
			}
			os.Exit(0)
		case "--help", "-help", "--h", "-h":
			usage()
			os.Exit(0)
		}
		if act, ok := listActions[a]; ok {
			os.Exit(act())
		}
		if b, ok := boolFlags[a]; ok {
			*b = true
		} else if o, ok := opFlags[a]; ok {
			op = o
		} else {
			switch a {
			case "--arch", "-arch":
				switch next() {
				case "arm64", "aarch64":
					arch = "arm64"
				case "amd64", "x86_64":
					arch = "amd64"
				default:
					fmt.Fprintln(os.Stdout, "ERROR! Unsupported architecture")
					os.Exit(1)
				}
			case "--profile", "-profile":
				profile = next()
			case "--minimum-trust", "-minimum-trust":
				minTrust = strings.ToUpper(next())
				switch minTrust {
				case "A+", "A", "B", "C", "D", "E":
				default:
					fmt.Fprintln(os.Stderr, "ERROR! invalid trust level '"+minTrust+"' (A+/A-E)")
					os.Exit(1)
				}
			case "--check-all-arch", "-check-all-arch":
				checkAllArc = true
				if op == "" {
					op = "check"
				}
			default:
				if strings.HasPrefix(a, "-") {
					// error_not_supported_argument: no arg echo, help hint.
					fmt.Fprintln(os.Stdout, "ERROR! Not supported argument")
					fmt.Fprintln(os.Stdout, "To see all possible arguments, use:")
					fmt.Fprintln(os.Stdout, "   quickget -h  or  quickget --help")
					os.Exit(1)
				}
				pos = append(pos, a)
			}
		}
		i++
	}
	return op, pos
}

// osGateExempt lists ops that skip the prose os_supported gate:
// positionals that aren't OS names (config/homepage/chunkcheck/
// macos-support) and ops whose machine-readable path codes unknown
// OSes itself (checkjson → actCheckJSON "unknown os" error row).
func osGateExempt(op string) bool {
	switch op {
	case "config", "homepage", "chunkcheck", "macos-support", "checkjson",
		"checkartifactjson", "variants", "vom-shots", "vom-capture",
		"vom-probe":
		return true
	}
	return false
}

func dispatchOp(op, osName, release, edition string, pos []string) int {
	rc := 0
	switch op {
	case "show":
		if osName == "" {
			for _, e := range loadCatalog() {
				actShow(e.OS)
			}
			return 0
		}
		rc = actShow(osName)
	case "homepage":
		if osName == "" {
			fmt.Fprintln(os.Stdout, "ERROR! You must specify a valid OS.")
			os.Exit(1)
		}
		rc = actOpenHomepage(osName)
	case "url":
		if osName == "" {
			for _, e := range loadCatalog() {
				actURL(e.OS, "", "", arch)
			}
			return 0
		}
		rc = actURL(osName, release, edition, arch)
	case "check":
		rc = runChecks(osName, release, edition)
	case "checkjson":
		rc = runChecksJSON(osName, release, edition)
	case "checkartifact":
		rc = runChecksArtifact(osName, release, edition)
	case "checkartifactjson":
		rc = runChecksArtifactJSON(osName, release, edition)
	case "variants":
		rc = runVariantsJSON(osName, release)
	case "download":
		if osName == "" || release == "" {
			fmt.Fprintln(os.Stdout, "ERROR! You must specify an OS and release.")
			os.Exit(1)
		}
		rc = actGet(osName, release, edition, true)
	case "config":
		// create_config <vm-path> <input>: positional args are the VM
		// dir name and the image path/URL.
		if osName == "" || release == "" {
			fmt.Fprintln(os.Stdout, "ERROR! --create-config needs <vm-path> <input>.")
			os.Exit(1)
		}
		rc = actCreateConfig(osName, release)
	case "update":
		rc = actUpdate(osName)
	case "chunkcheck":
		// Public surface for the libexec chunkcheck.py contract:
		// `quickget chunkcheck <vmdir>` delegates to quickget-vm.
		if len(pos) == 0 {
			fmt.Fprintln(os.Stdout, "ERROR! chunkcheck needs a <vmdir>.")
			os.Exit(1)
		}
		rc = runPassthru("quickget-vm", append([]string{"chunkcheck"}, pos...)...)
	case "vom-shots":
		// Museum deb-bundled screenshots: fetch the machine's -info
		// deb and extract INFO*/screenshots to a cache dir. Passes the
		// slug (+ optional outdir) straight through to quickget-vm.
		if len(pos) == 0 {
			fmt.Fprintln(os.Stdout, "ERROR! vom-shots needs a <slug>.")
			os.Exit(1)
		}
		rc = runPassthru("quickget-vm", append([]string{"vom-shots"}, pos...)...)
	case "vom-capture":
		// Self-generated screenshots: boot the downloaded machine
		// headless under QEMU and screendump frames at the given wait
		// points (comma-separated seconds, default 45). Maps to
		// `vom-shots --capture <slug> [waits]` on quickget-vm.
		if len(pos) == 0 {
			fmt.Fprintln(os.Stdout, "ERROR! vom-capture needs a <slug>.")
			os.Exit(1)
		}
		rc = runPassthru("quickget-vm", append([]string{"vom-shots", "--capture"}, pos...)...)
	case "vom-probe":
		// Headless boot test: classify how far a downloaded museum
		// machine gets under QEMU (os-booted/bios-only/shutdown/…).
		// Positional slug goes straight through; --all/--wait/--report
		// live on `quickget-vm vom-probe` directly.
		if len(pos) == 0 {
			fmt.Fprintln(os.Stdout, "ERROR! vom-probe needs a <slug> (or use quickget-vm vom-probe --all).")
			os.Exit(1)
		}
		rc = runPassthru("quickget-vm", append([]string{"vom-probe"}, pos...)...)
	case "macos-support":
		// Live provider×release support matrix (Apple recovery links +
		// ghcr golden manifests). An optional positional narrows to one
		// release; --json/--deep live on quickget-vm directly.
		args := []string{"macos-support"}
		if len(pos) > 0 {
			args = append(args, "--release", pos[0])
		}
		rc = runPassthru("quickget-vm", args...)
	default:
		// Positional default: download + create config (create_vm parity).
		if osName == "" {
			errSpecifyOS()
			os.Exit(1)
		}
		rc = actGet(osName, release, edition, false)
	}
	return rc
}

// runChecks runs actCheck for the selected arch(es); an empty osName
// sweeps the whole catalog like the Bash original.
func runChecks(osName, release, edition string) int {
	archs := []string{arch}
	if checkAllArc {
		archs = []string{"amd64", "arm64"}
	}
	if osName == "" {
		for _, a := range archs {
			for _, e := range loadCatalog() {
				actCheck(e.OS, "", "", a)
			}
		}
		return 0
	}
	rc := 0
	for _, a := range archs {
		if r := actCheck(osName, release, edition, a); r != 0 {
			rc = r
		}
	}
	return rc
}

// versionJSONRequested scans raw args for `--format json` in either
// spelling — the version flag short-circuits before the main parse,
// so it cannot rely on parsed state.
func versionJSONRequested(args []string) bool {
	for i, a := range args {
		if a == "--format=json" {
			return true
		}
		if a == "--format" && i+1 < len(args) && args[i+1] == "json" {
			return true
		}
	}
	return false
}
